---
name: dolly-ldap
description: Use when you run, configure, or troubleshoot Dolly, the one-way Active Directory to OpenLDAP sync tool (the `dolly` command), or when you read its output (plans, summaries, guard, lock, `dolly check` results).
---

# Dolly: AD to OpenLDAP sync

Dolly copies users and groups one way, from Active Directory (AD) to an
OpenLDAP server. It never wipes the target. It writes only the entries,
attributes, and group members that it owns. Ownership records live in the
target under `target.state_base`. Members that were added on the LDAP server
by hand ("local" members) are never removed.

Full documentation: https://dirkpetersen.github.io/dolly/

## Secrets: rules for an agent

- Never print, cat, or quote `dolly.yaml`, `*.secret` files, or editor swap
  files (`.dolly.yaml.swp`). They hold real passwords.
- If you must show config content, mask every `password` field
  (`bind_password`, `notify.password`) as `***`.
- Do not put passwords on a command line. Use `*_password_file` keys.
- An inline password needs the config file to be mode `0600`.

## Config

Lookup order: `--config FILE`, then `./dolly.yaml`, then
`$XDG_CONFIG_HOME/dolly/dolly.yaml` (`~/.config/dolly/dolly.yaml`).
`dolly config` creates or edits it interactively. `dolly install` creates it
from the template if it is missing.

Main keys (example values only):

```yaml
source:
  urls: [ldaps://dc01.example.edu:636]
  bind_dn: svc-dolly@example.edu
  bind_password_file: ad.secret
  groups_base:                       # required; one "- DN" line per base
    - OU=Groups,DC=example,DC=edu
  groups_filter: (objectClass=group)
  users_base:                        # optional unless sync_non_members is true
    - OU=People,DC=example,DC=edu
  users_filter: (&(objectClass=user)(objectCategory=person))
  sync_non_members: false            # false: only members of the synced groups get user entries
target:
  url: ldap://ldap.example.edu:389
  start_tls: true
  bind_dn: cn=admin,dc=local
  bind_password_file: ldap.secret
  users_base: ou=people,dc=local
  groups_base: ou=group,dc=local
  state_base: ou=dolly,dc=local
upg:                                 # optional
  group_name: 'u-{{ .uid }}'         # gidNumber from the AD group of this name
  when: missing                      # or always
```

- Do not write a base list as `[OU=a,DC=b]`: YAML splits it at the commas.
  Use one `- DN` line per base, or quote each DN.
- By default a run finds users as members of the synced groups (DN lookup)
  and does not read `source.users_base`. `sync_non_members: true` (or
  `dolly sync --sync-non-members`) reads the users base and gives every user
  there an entry.
- To take gidNumber from `u-<uid>` groups, add the OU of those groups to
  `source.groups_base` and set `upg.group_name`.

## Safe workflow

1. `dolly check`: tests TLS, binds, search bases, the target containers, the
   size limit, and SMTP. Fix each `✗` line. `!` lines are warnings.
2. `dolly sync --dry-run`: prints the plan, writes nothing, takes no lock.
   Add `-v` to list each operation and ignored entry. Add `--debug` to list
   each skipped member on stderr.
3. `dolly sync --only-groups NAME,...`: a real test run on a few AD groups
   (sAMAccountNames) and their members. Nothing else is treated as gone.
4. `dolly adopt --dry-run`, then `dolly adopt`: only once, for a tree that
   an older tool wrote. It claims the existing entries.
5. `dolly sync`: the real run. `--users` or `--groups` syncs one part only.

## Exit codes

- `0`: success, or the run lock is held by another run (no mail).
- `1`: error (config, connection, or one or more per-entry errors).
- `2`: the mass-deletion guard tripped; nothing was written.

## Reading the output

- `Users: only group members (N found by DN lookup)`: the default mode.
- `ignored: N entries missing required attributes`: AD users or groups
  without a required attribute (for example uidNumber or gidNumber) get no
  entry. `-v` lists them.
- `members skipped: N not on the target, ...`: a group member has no user
  entry on the target, so Dolly does not add it. The line gives the cause per
  count (for example "have no uidNumber in AD"). `--debug` lists each pair.
  Dolly tries again on each run.
- `Warnings: N kind, ...`: counts of conflicts, duplicates, and so on. `-v`
  lists them. A `conflict` is a target entry with the same name but no
  ownership record: run `dolly adopt` or fix it by hand.
- `Guard: TRIPPED`: the run would remove too many owned users or memberships,
  or AD returned no users or groups. Find the cause first (a wrong base or
  filter, an AD problem). Use `--force` only when the removals are correct.
- `dolly: done N of M operations`: progress of a long real run.

## Run lock

A real run takes the lock `cn=lock,<state_base>` on the target. A crashed run
can leave it. A lock older than `sync.lock_ttl` is broken on the next run.
`dolly unlock` shows the lock and removes it after you confirm. Do not remove
a lock while another host runs Dolly.

## Install and schedule

- `dolly install [--users|--groups] [--config FILE]`: copies the binary to
  `~/.local/bin`, creates the config if missing, and writes `dolly.service`
  and `dolly.timer` for `systemd --user`. It does not enable the timer.
- Enable it with `systemctl --user enable --now dolly.timer`. Logs:
  `journalctl --user -u dolly`.
- A service account without a login session needs
  `loginctl enable-linger <user>`.
- `dolly uninstall` removes the units and the binary. It keeps the config.
- `dolly skill` installs this skill to `~/.claude/skills/dolly-ldap/`
  (or `$CLAUDE_CONFIG_DIR/skills/dolly-ldap/`).

## TLS

Every TLS connection is verified. `dolly fetch-cert URL` prints a server's
certificate chain and its `tls_fingerprint` line. `dolly fetch-cert --source
URL --target URL` and `dolly config` write the URLs and choose the trust per
side without a trust question: the system CAs (no `ca_file`, no pins), else a
`source-ca.pem` or `target-ca.pem` from the CA the server sends, else leaf pins.
Run them again when the issuing CA, or a pinned certificate that does not
verify against the system CAs, changes.

A pinned certificate that changes but verifies against the system CAs is
accepted, and a real run (sync, adopt, unlock, check) updates `tls_fingerprint` in the config by itself. A `--dry-run` accepts it too but writes nothing and sends no mail: it prints `--dry-run writes nothing, so the next real run or dolly check updates tls_fingerprint`. Look for
`certificate changed; it verifies against the system CAs, so tls_fingerprint
was updated` in the output or in a mail with the subject `a server certificate
changed`. A `warning: ... updating tls_fingerprint in FILE failed` line means
the run went on but the config is unchanged: fix the file permissions or edit
the pin by hand. A changed certificate that does not verify fails: run
`dolly fetch-cert URL` and compare the fingerprint with the server.

The `source-ca.pem`/`target-ca.pem` gets the root CA too when the servers
send only an intermediate: Dolly follows its AIA `caIssuers` URL and keeps
the root only if it is self-signed and signed the intermediate (it never
fetches an intermediate). Without a root, the
intermediate is the anchor for now: each real run (sync, adopt, unlock,
check) tries again, also through AD's `ldap:///` URLs with the bind account,
and adds the root to Dolly's own `*-ca.pem` (`added the root CA ... to
ca_file`, mailed once; the reason for a failure shows only in `dolly check`,
`unlock`, and `--debug`). A `ca_file` with another name is never changed.

A pinned side whose servers send their CA (an internal AD CA, for example)
switches itself to `ca_file` in a real run (sync, adopt, unlock, check):
every URL must complete a TLS handshake that its pin accepts, the root comes through AIA (`http(s)://`, or
AD's `ldap:///` read with the bind account), and every leaf must verify.
Look for `switched from tls_fingerprint to ca_file` in the output or a mail
with the subject `TLS trust changed` (sent once). `tls_fingerprint
kept, the switch to ca_file failed` is only information: the pins still work,
and the next run tries again. A `--dry-run` writes nothing.
