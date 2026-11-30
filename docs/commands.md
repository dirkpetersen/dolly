# Commands

All commands accept `--config <path>` to override the [config lookup order](configuration.md#config-lookup-order).

## `dolly sync`

Reads all in-scope users and groups from AD and applies the differences to the target.

```text
dolly sync [--users|--groups] [--dry-run] [--force] [--debug] [-v] [--sync-non-members] [--upg-prefix PREFIX] [--only-groups NAME,...]
```

```bash
dolly sync                # both users and groups (default)
dolly sync --users        # users only
dolly sync --groups       # groups only
dolly sync --dry-run      # print the plan, write nothing
dolly sync --force        # apply even if the mass-deletion guard trips
dolly sync --debug        # also print per-entry debug lines to stderr
dolly sync --sync-non-members     # also read source.users_base: an entry for every valid user
dolly sync --upg-prefix u-        # gidNumber from the AD group u-<uid>, for this run
dolly sync --only-groups hpc,staff  # test run: only these AD groups and their members
```

| Flag | Effect |
|---|---|
| `--users` | Sync users only. |
| `--groups` | Sync groups only. The default with neither flag is both. |
| `--dry-run` | Print the plan without writing anything. Add `-v` to list every operation. Takes no run lock. |
| `--force` | Apply the run even if it trips the [mass-deletion guard](how-it-works/index.md#guard). |
| `--debug` | Print debug details to stderr. See [The `--debug` flag](#the-debug-flag). |
| `--sync-non-members` | Same as `source.sync_non_members: true`, for this run. Dolly reads `source.users_base` and gives every valid user an entry, not only the members of the synced groups (the default). See [Group members only](operations/only-group-members.md). The old flag `--only-group-members` is an error: `--only-group-members was removed: it is now the default; use --sync-non-members to sync every user in source.users_base`. |
| `--upg-prefix PREFIX` | Same as `upg.group_name: '<PREFIX>{{ .uid }}'` with `upg.when: always`, for this run. The source of `gidNumber` is also left out of `mapping.users.required`. PREFIX is plain text. It must not be empty or contain `{{`. An `upg.group_name` in the config is replaced for the run, and the first output line says so. See [gidNumber from the user private group](operations/gid-from-upg.md#the-upg-prefix-flag). |
| `--only-groups NAME[,NAME...]` | Test run with only a few groups, given as AD `sAMAccountName` values (any case). AD is read as usual, but only the listed groups and their members get operations, nothing else is treated as gone, and no `cn=status` or mail is written. See [Testing with a few groups](#testing-with-a-few-groups). |

A real run (also `dolly adopt`) prints a progress line to stderr about 10 seconds after it starts to apply the plan, once something has been applied. Then the gap grows by 10 seconds after each line, up to 60 seconds (lines at about 10s, 30s, 60s, 100s, 150s, 210s, and then every 60 seconds), for example `dolly: done 41200 of 194661 operations (21%), 3 failed, 0 skipped, 12m10s elapsed`. A phase that ends before its first line prints none, and these lines are not part of the mail or `cn=status`. Reading AD and the target (also in a dry run) prints the same kind of line on the same schedule, once something has been read, for example `dolly: reading AD: 31500 users, 4200 groups so far, 10s elapsed` (a `--groups` run also counts the members fetched by DN), `dolly: reading target: 8200 entries so far, 10s elapsed`, and `dolly: looking up member uids: 1500 of 6000, 10s elapsed`.

There is no `dolly diff` — use `dolly sync --dry-run` instead.

A groups-only run doesn't read the AD users base or the target's `users_base` in full: it fetches each group member from AD by DN and looks up only the uids it needs on the target, so it works with a huge or size-limited `users_base`. See [Groups-only deployments](configuration.md#groups-only-deployments). A users-only run still reads AD groups, because Dolly needs them to know which out-of-scope users are still referenced; the only group values a `--users` run changes are `member`/`memberUid` fix-ups for a renamed or pruned user. Removing owned memberships from a group happens only in a run that includes groups.

In a `--groups` run, a member's target DN comes from the user's own ownership record (`seeAlso`), not a fresh AD lookup, so a pending user rename causes no group churn. A member is added only if its entry already exists under `users_base` (see [Ownership](how-it-works/ownership.md)); otherwise it is skipped, counted in the summary, and listed with `--debug`. Neither AD users nor target users need `uidNumber`; only groups need `gidNumber`.

`--users` and `--groups` each work standalone and never assume the other ran in the same invocation.

## Testing with a few groups

`dolly sync --only-groups hpc,staff` is a test run for a few groups, for example before the first full run on a new target. The value is a comma-separated list of AD group `sAMAccountName` values, matched without regard to case. Duplicate names are fine. There is no config key.

- **Reads.** AD and the target are read as in a full run. So nested groups still flatten, and [`upg.group_name`](operations/gid-from-upg.md) still finds a `u-<uid>` group that is not listed.
- **What is planned.** Only the listed groups get group operations. A listed group syncs normally: new AD members are added, and owned members that left the AD group are removed. With `upg.from: ad`, a UPG group gets operations only if it is listed.
- **Which users.** Only the members of the listed groups (after flattening) are managed users in this run, also when the users base is read. Other users get no operations.
- **Nothing is gone.** The run treats no group and no user as gone: unlisted groups keep their members and records, and no user gets `missing-since`, loses memberships for being gone, or is pruned. A full run does that. A renamed user of the listed groups is still renamed everywhere, as in any run.
- **Errors.** A name that matches no synced group (not in scope, filtered out, or ignored for a missing or invalid attribute) is an error before any change to users or groups (exit `1`). The message names every unknown name. A missing or empty value, or an empty element (`--only-groups`, `--only-groups=`, `--only-groups ,`), is a flag error before any read.
- **Guard.** Removals count only within the subset. With `sync_non_members` false, the "no users" check counts the members of the listed groups.
- **Status and mail.** A real run with `--only-groups` writes no `cn=status` and sends no mail, so it can't clear a failure of the full runs, send a false recovery, or reset the warnings hash. It still takes the run lock.
- **Output.** The plan header has the line `Groups: only N listed (--only-groups); nothing else is treated as gone`. It works with `--users` and `--groups`. `dolly adopt` does not take it.

## The `--verbose` flag

`--verbose` (`-v`) is accepted by every command that plans (`sync` and `adopt`). Without `--verbose` (`-v`), the plan lists only base creation (the Containers section), each changed `uidNumber`/`gidNumber` under "ID changes" (always listed, because the change is applied in this run and a later `-v` can't show it), one count line for the other warnings, in the order ignored, conflict, duplicate, duplicate-id, pending, invalid (`Warnings: 57 duplicate, 6 duplicate-id (use -v to list them)`; omitted without such warnings), and the Summary, which counts every kind of operation and has `ignored: N entries missing required attributes` (omitted when zero). A tripped guard always prints. The hint `(use -v to list the N operations)` prints after the plan sections, before Warnings; when base creation is listed it reads `(use -v to list the other N operations)`. `-v` lists every operation and every warning. A real run applies the same plan either way, and its per-entry errors always print. The mail body is the run's output, so a timer run without `-v` mails the counts. `cn=status`, the exit code, and the warnings hash that decides a warnings mail never depend on the printed lines and still cover every warning.

## The `--debug` flag

`--debug` is accepted by every command that plans (`sync` and `adopt`). Without it, a group member skipped because it has no matching entry under `users_base` is only counted, in a single run-summary line (`members skipped: N not on the target (use --debug to list them)`, omitted when the count is zero) — it's never a per-entry warning and never triggers a notification. With `--debug`, Dolly also prints one line per skipped member to stderr:

```text
debug: skip <uid> in <group DN>: no entry on the target under <users_base>
```

With `member` in `mapping.groups.membership`, the message instead names the expected member DN:

```text
debug: skip <uid> in <group DN>: no entry on the target at <member DN>
```

In a run that syncs users, a skipped member that gets no user entry because the AD user lacks a required attribute (or has an invalid ID) also says why, and the summary line breaks the count down by that cause:

```text
debug: skip <uid> in <group DN>: no entry on the target under <users_base>; AD user has no uidNumber, so Dolly creates no entry
  members skipped: 34 not on the target, 30 of them have no uidNumber in AD (use --debug to list them)
```

The count is of (group, user) pairs, so a user in three groups counts three times. The cause is `no <attribute>` for missing AD attributes (for example `no uidNumber and gidNumber`) and `no valid uidNumber` or `no valid gidNumber` for an ID that is not an integer from 0 to 4294967294. A `--groups` run does not check user entries, so it shows no cause. A member whose entry exists on the target (local or made by hand) is still added, whatever AD lacks.

A skipped member is re-evaluated on every run and added (and recorded as Dolly-owned) as soon as a matching entry exists — see [Group membership](how-it-works/ownership.md#group-membership).

## `dolly adopt`

One-time takeover of an existing target tree that has no Dolly ownership records, such as one written by [ad2openldap](https://github.com/dirkpetersen/ad2openldap).

```bash
dolly adopt --dry-run -v
dolly adopt
dolly adopt --debug      # also print per-entry debug lines to stderr
```

Adopt reads the users base only with `sync_non_members: true`. Otherwise it claims the users found as members of the synced groups (by DN lookup). See [Adopting an existing tree](operations/adopting.md) for what it does and its caveats.

## `dolly unlock`

Shows the current run lock — who holds it, its age by the server's `createTimestamp`, the holder's `started=` time, and a clock-skew warning if either is in the future — and removes it after confirmation.

```bash
dolly unlock          # prompts for confirmation
dolly unlock --yes    # skips the prompt
```

Without `--yes`, Dolly requires stdin to be a terminal: if it isn't (for example under cron), Dolly refuses and exits `1` rather than guess. `--yes` skips the prompt and works non-interactively.

Use this after a crash that left the lock behind, when no run is active, instead of waiting for `lock_ttl` to expire it. See [Run lock](how-it-works/run-lock.md).

## `dolly check`

Runs every check it can, even after one has failed, and never writes to AD or the target — safe to run at any time.

```bash
dolly check                    # full deployment (users and groups)
dolly check --groups           # groups-only deployment
dolly check --send-test-mail   # also sends one test message to notify.to
```

Each check prints one `✓` / `✗` / `!` line, and `dolly check` exits `1` if any check failed:

- **Config** — loads and validates `dolly.yaml` (including the SMTP validation rules; see [Configuration](configuration.md#config-validation)), and reads every password file: it must exist and be non-empty, and one readable by group or others is a warning.
- **AD** — connects to each DC in `source.urls` (LDAPS, or StartTLS for `ldap://`), and binds. A DC that fails while another answers is a warning, since real runs fail over the same way; none answering is a failure. After an invalid-credentials error the remaining DCs aren't tried, since every attempt counts toward the account's lockout. On the first DC that answered, it runs a one-page search of each users base entry and each groups base entry (and, with `upg.from: ad`, each UPG base entry) with their filters. With no `source.users_base`, it prints `users base: none set (source.users_base); users are found as members of the synced groups`. A base with no matching entries is a failure (the guard stops every sync when AD returns zero users, zero groups, or zero user private groups) — except a users base with `--groups` or with `sync_non_members` false, which those runs never search (a warning then).
- **Target** — TLS and bind (plain `ldap://` without StartTLS is a warning). If `groups_base` exists, a full unpaged read of it must not hit the server's size limit, since every run reads it. If `users_base` exists, it must answer a `(uid=*)` lookup; the same full-read size-limit test applies, but a truncated `users_base` is a failure only without `--groups` — with it, it's a warning, since groups-only runs never read `users_base` in full. Both truncation checks print the `olcLimits` fix; see [Permissions](operations/permissions.md). A missing `users_base`, `groups_base`, or `state_base` is a warning (`!`), `does not exist, or target.bind_dn cannot see it; the first real run creates it, or aborts if it is hidden`, if Dolly can create it: an `ou=` RDN (for `state_base` also `cn=`), and a parent that exists (or is itself a base the run creates first). It is a warning, not a pass, because the server gives the same answer (`noSuchObject`) for a base the bind DN isn't allowed to see. Otherwise it is a failure. Write access there isn't tested, since `check` never writes. A run lock held longer than `lock_ttl` (by `createTimestamp`), or one with a timestamp in the future, is a warning that suggests `dolly unlock` if no run is active. It also reads the server's `posixGroup` definition from the subschema: STRUCTURAL (RFC 2307) or AUXILIARY (rfc2307bis), and warns if it doesn't match `mapping.groups.object_classes` (`groupOfNames` + `posixGroup` on a STRUCTURAL server, or `posixGroup` without `groupOfNames` on an AUXILIARY one) or can't be read.
- **SMTP** (if `notify.smtp_host` is set) — connects, sends `EHLO`, does StartTLS if configured, and authenticates with `AUTH PLAIN` if a username is set, otherwise reports that no authentication will be used. No mail is sent unless `--send-test-mail` is given. See [Notifications](operations/notifications.md#authentication).

Run this after editing the config, and whenever `dolly sync` reports connection or truncation errors.

## `dolly install`

Copies the binary to `~/.local/bin`, creates the config from the built-in template if one doesn't already exist, and writes the `systemd --user` units.

```bash
dolly install
dolly install --groups                            # bake sync --groups into the unit
dolly install --users --config ~/targets/a.yaml    # bake sync --users --config <absolute path>
```

`--users` or `--groups` and `--config FILE` are baked into the unit's `ExecStart` (a relative `--config` path is made absolute; that same path is what `dolly install` creates from the template if it's missing). Without `--config`, the unit relies on the default [config lookup order](configuration.md#config-lookup-order). `dolly install` prints the resulting `ExecStart=` line and ends with the next steps (edit the config, `dolly check`, `dolly sync --dry-run`, then enable the timer) — it never enables the timer itself.

Safe to re-run: it never overwrites an existing config, replaces the binary only when it differs, and only rewrites the systemd units when their content changed (it runs `systemctl --user daemon-reload` every time). See [Scheduling](operations/scheduling.md) for the units it writes and how it handles service-account environments.

## `dolly config`

`dolly config [--config FILE]` creates or edits the config interactively, in seven steps: the AD domain controllers, the AD bind account, the AD search bases, the target server, the target bind account, the target bases, and the group schema with the uid source. Enter keeps the value in `[brackets]`. When you edit a config, that is the current value. A new config has defaults only for the group schema and the uid source (from the template) and for the target bases (from the target's `namingContexts`); the URLs, the bind names, and the AD bases have no default. Right after you enter server URLs, Dolly fetches each certificate chain (no credentials) and decides the trust by itself, per side, with no question: the system CAs (`ca_file` and `tls_fingerprint` removed), a `source-ca.pem` or `target-ca.pem` beside the config (from the CA certificates the servers sent), or leaf pins. The summary shows the decision (`source TLS: ...`, `target TLS: ...`). See [TLS certificates](operations/tls.md). If a fetch fails, you can enter the URLs again or stop. A plaintext target (`ldap://` without StartTLS) can't be set up with `dolly config`: edit `dolly.yaml` by hand. Each bind is tested at once (three tries; each failed AD bind can count toward the account's lockout). The AD bind is tried on every domain controller, with one `✓` or `!` line each, but an invalid-credentials error stops at the first one. Step 3 asks for the groups base OUs first (required; separate several with `;`, since DNs contain commas), then the groups filter, then the users base OUs (optional: leave it empty unless you want to sync non-members, because group members are found by DN without it; `-` clears it). Only if you give a users base does it ask `Sync every user in these bases, not only group members (sync_non_members: true)?` (default no, or yes when the config already has it) and the users filter. It writes `users_base`, `users_filter`, `groups_base`, `groups_filter`, and `sync_non_members`. Each AD base gets a one-entry search, each target base is checked (missing is fine: Dolly creates it). Passwords are read without echo, never printed, and written to `ad.secret` and `ldap.secret` in the config's directory (mode `0600`, `bind_password_file`); the inline `bind_password` is cleared. If `bind_password_file` named another file before, the summary says so, and the old file is left in place. If the schema or the uid source changes, `mapping.users` and `mapping.groups` are rewritten from the template to match, so custom attributes are lost; the summary says so. The `upg` section is not touched. If the current uid source is a template (`{{ ... }}`), a schema change makes you choose `sAMAccountName` or `uid`. Nothing is written until you confirm the summary; then the files are written atomically, validated (an invalid result restores every file), and `dolly check` runs. A symlinked config stays a link: the file it points to is written, and the password files go beside the link. A signal during the write is held until the files are complete, and then ends the run (exit `1`, `interrupted after writing; files are complete`). If `dolly check` finds problems, the exit code is `1` (`files written; dolly check found N problems`). Without `--config` it edits the config Dolly finds, or creates `$XDG_CONFIG_HOME/dolly/dolly.yaml`. In step 7 Dolly reads the target's schema: a STRUCTURAL `posixGroup` makes `rfc2307` the default, an AUXILIARY one `rfc2307bis`, and choosing the other one shows a warning and asks again; if the schema can't be read, the default stays and Dolly says so. The uid source defaults to `sAMAccountName` for a new config, and to the current value when you edit one. Prompts are yellow on a terminal; set `NO_COLOR` to turn this off. A config that is byte-identical to the template (as `dolly install` writes it) is treated as a new config. It needs a terminal, and it does not touch `notify` or `sync`, except that a new config gets `notify.smtp_host: ""` (notifications off, since the template's example host would fail every check and run); edit the `notify` section by hand to get mail.

```bash
dolly config                                  # create or edit the default config
dolly config --config ~/targets/ldap-a.yaml
```

## `dolly skill`

Installs the Dolly skill for Claude Code. The skill text is embedded in the binary. It takes no config and no flags.

```bash
dolly skill
# dolly: installed the dolly-ldap skill to /home/u/.claude/skills/dolly-ldap/SKILL.md
```

The file goes to `<claude dir>/skills/dolly-ldap/SKILL.md`, where `<claude dir>` is `$CLAUDE_CONFIG_DIR` if set, else `~/.claude`. Dolly creates the directories (mode `0755`) as needed, writes the file with mode `0644` atomically, and never touches other files. If the installed file is the same, it says `dolly: the dolly-ldap skill at PATH is up to date`. If it differs, it replaces the file and says `dolly: updated the dolly-ldap skill at PATH`.

## `dolly uninstall`

Stops and disables the timer, removes the systemd units and the binary, and reloads systemd. The config is kept.

```bash
dolly uninstall
```

## `dolly fetch-cert`

Shows the certificate chain a server sends, so you can set `ca_file` or `tls_fingerprint`. With a URL as argument it reads no config; with `--source`/`--target` it writes the URLs and the TLS trust into the config (see below).

```bash
dolly fetch-cert ldaps://dc01.example.edu            # port 636
dolly fetch-cert ldap://ldap.example.edu:389         # StartTLS
dolly fetch-cert ldaps://dc01.example.edu --out ~/.config/dolly/ad-ca.pem
```

Dolly connects to `ldaps://host[:636]`, or to `ldap://host[:389]` with StartTLS. It does not verify the server and sends no credentials. It prints each certificate of the chain (subject, issuer, validity with expired ones flagged, SHA-256 fingerprint), then a ready-to-paste `tls_fingerprint` line for the leaf. `--out FILE` also writes the chain as PEM (mode `0644`, usable as `ca_file`). An existing file is never overwritten. See [TLS certificates](operations/tls.md).

```bash
dolly fetch-cert --source ldaps://dc01.example.edu --source ldaps://dc02.example.edu --target ldap://ldap.example.edu:389
```

With `--source URL` (once per DC) and `--target URL` it fetches each chain and chooses per side: the system CAs (no `ca_file`, no pins), a `source-ca.pem` or `target-ca.pem` beside the config from the CA the server sends, or leaf pins as a last resort (see [TLS certificates](operations/tls.md#automatic-choice)). It shows the changes (old and new URLs, the TLS decision per side, and `start_tls` changes), and after `[y/N]` (or `--yes`; without a terminal, `--yes` is required) writes them: `--source` replaces `source.urls`, and `--target` sets `target.url` and `start_tls` (`true` for `ldap://`). The question is a write confirmation, not a trust question. Comments are kept, the write is atomic with mode `0600`, and an invalid result is rolled back. Flags: `--source`, `--target`, `--config FILE`, `--yes`. A URL argument can't be combined with `--source`/`--target`, and `--out` only works with a URL argument.

## `dolly version`

Prints the version, commit, build date, and the Go version the binary was built with.

```bash
dolly version
```

## Exit codes

| Code | Meaning |
|---|---|
| `0` | Success, or another host already holds the run lock (a quiet, expected outcome). |
| `1` | An error occurred, including a single rejected operation while applying the plan (see [Applying the plan](how-it-works/index.md#applying-the-plan)) or a run stopped by a signal or `run_timeout`. |
| `2` | The [mass-deletion guard](how-it-works/index.md#guard) stopped the run, or would have on a `--dry-run`. Use `--force` to override if the removals are expected — this also turns a would-be `2` from `--dry-run` into `0`. |

The "AD returned zero users or zero groups" guard (and its user private groups case) applies to every `dolly sync`, dry-run or not, but not to `dolly adopt`, which has no guard.
