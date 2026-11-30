# 🐑 Dolly

[![CI](https://github.com/dirkpetersen/dolly/actions/workflows/ci.yml/badge.svg)](https://github.com/dirkpetersen/dolly/actions/workflows/ci.yml)
[![Docs](https://github.com/dirkpetersen/dolly/actions/workflows/docs.yml/badge.svg)](https://dirkpetersen.github.io/dolly/)
[![Release](https://img.shields.io/github/v/release/dirkpetersen/dolly?sort=semver)](https://github.com/dirkpetersen/dolly/releases/latest)
[![Go version](https://img.shields.io/github/go-mod/go-version/dirkpetersen/dolly)](go.mod)
[![Platforms](https://img.shields.io/badge/platforms-linux%20%7C%20macOS-lightgrey)](https://github.com/dirkpetersen/dolly/releases/latest)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

> Hello, Dolly. Clones your Active Directory users and groups into OpenLDAP (or any LDAP server), one sheep at a time.

**📖 Documentation: [dirkpetersen.github.io/dolly](https://dirkpetersen.github.io/dolly/)** · [Getting started](https://dirkpetersen.github.io/dolly/getting-started/) · [Configuration](https://dirkpetersen.github.io/dolly/configuration/) · [Releases](https://github.com/dirkpetersen/dolly/releases) · [Contributing](CONTRIBUTING.md)

Dolly is a small, single-binary tool written in Go that replicates users and groups **one way** from Microsoft Active Directory to OpenLDAP or another standards-compliant LDAP directory. It exists for the common case where AD is the source of truth, but your Linux systems, HPC clusters, or legacy applications want a plain POSIX-friendly LDAP tree they can query without learning Microsoft's dialect.

It is deliberately simple. Dolly is not a bidirectional sync engine, an identity management platform, or a password bridge. It reads from AD, maps attributes, and writes to LDAP.

## Quick start

You need no Go and no root.

1. Download the binary for this machine (Linux or macOS, amd64 or arm64) to `~/.local/bin`:

    ```bash
    mkdir -p ~/.local/bin && curl -fsSL "https://github.com/dirkpetersen/dolly/releases/latest/download/dolly_$(uname -s | tr A-Z a-z)_$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/').tar.gz" | tar -xz -C ~/.local/bin dolly && hash -r
    ```

2. Install it (config from the template, systemd --user units):

    ```bash
    ~/.local/bin/dolly install
    ```

3. Set up servers, certificates, bind accounts and OUs interactively:

    ```bash
    ~/.local/bin/dolly config
    ```

    `dolly config` asks seven groups of questions and tests each server and account as you go. Type these answers. Press Enter to accept a default in brackets.

    - **[1/7] AD server URLs** (comma-separated):

        ```text
        ldaps://dc01.example.edu
        ```

    - **[2/7] AD bind name**, then its password:

        ```text
        svc-dolly@example.edu
        ```

    - **[3/7] Groups base OUs** (separate several with `;`). Then press Enter for the groups filter and for the users base:

        ```text
        OU=Linux Groups,DC=example,DC=edu
        ```

    - **[4/7] Target server URL:**

        ```text
        ldaps://ldap.example.org
        ```

    - **[5/7] Target bind DN**, then its password:

        ```text
        cn=admin,dc=example,dc=org
        ```

    - **[6/7] Target bases:** press Enter three times for `ou=people`, `ou=group` and `ou=dolly`, or type your own.
    - **[7/7] Group schema and uid source:** press Enter twice. Dolly reads the schema from the server.
    - **Write the config?** Type `y`. Dolly writes the config and the password files, then runs `dolly check`.

4. See what Dolly would do with one or two test groups (their AD sAMAccountNames). This writes nothing:

    ```bash
    ~/.local/bin/dolly sync --dry-run --only-groups hpc-users,hpc-admins
    ```

- Run these steps as a regular user, never as root.
- If `~/.local/bin` is on your `PATH`, you can type `dolly` instead of the full path.
- `dolly config` decides the certificate trust by itself and shows the decision. It asks before it writes any file.
- Read the plan. Then run `dolly sync --only-groups hpc-users,hpc-admins` for a real test with these groups only. When the result is correct, run `dolly sync` for all groups, and enable the timer with `systemctl --user enable --now dolly.timer`. `dolly install` does not enable it.
- To check the download, compare its SHA-256 with `checksums.txt` in the same release.
- Full documentation: [dirkpetersen.github.io/dolly](https://dirkpetersen.github.io/dolly/).

## Simple setup

This is the smallest config that syncs the AD groups of one OU, with the users that are members of these groups, to an OpenLDAP server with the default layout (`ou=people`, `ou=group`) and the default `nis` schema (RFC 2307: `posixGroup` only, members as `memberUid`). `dolly config` writes the same settings for you. Use this section if you prefer to write the file yourself.

1. Put the two passwords in files that only you can read:

    ```bash
    cd ~/.config/dolly && umask 077
    read -rsp 'AD password: ' pw && printf '%s' "$pw" > ad.secret; echo
    read -rsp 'LDAP password: ' pw && printf '%s' "$pw" > ldap.secret; echo; unset pw
    ```

2. Replace `~/.config/dolly/dolly.yaml` with this, and change the server names, the bind accounts, the AD groups OU and the target suffix (`dc=example,dc=org`):

    ```yaml
    source:
      urls:
        - ldaps://dc01.example.edu:636
      bind_dn: svc-dolly@example.edu
      bind_password_file: ad.secret
      groups_base:
        - OU=Linux Groups,DC=example,DC=edu
      groups_filter: (objectClass=group)
      users_filter: (&(objectClass=user)(objectCategory=person))
    target:
      url: ldaps://ldap.example.org:636
      bind_dn: cn=admin,dc=example,dc=org
      bind_password_file: ldap.secret
      users_base: ou=people,dc=example,dc=org
      groups_base: ou=group,dc=example,dc=org
      state_base: ou=dolly,dc=example,dc=org
    mapping:
      groups:
        rdn: cn
        object_classes: [posixGroup]
        required: [name, gidNumber]
        attributes:
          cn: name
          gidNumber: gidNumber
        membership:
          - attribute: memberUid
        flatten_nested: true
    ```

3. Check the connections, then test with one or two groups first. Replace `hpc-users,hpc-admins` with the sAMAccountNames of your test groups:

    ```bash
    dolly check
    dolly sync --dry-run --only-groups hpc-users,hpc-admins
    dolly sync --only-groups hpc-users,hpc-admins
    ```

    `--only-groups` changes only the listed groups and their members. When the result is correct, run `dolly sync` without it to sync all groups.

What this config does:

- Every AD group under `groups_base` that has a `gidNumber` becomes a group under `ou=group`.
- Every member of these groups (also through nested groups) that has `uidNumber` and `gidNumber` in AD becomes a user under `ou=people`. Users that are in none of the groups are not synced.
- Dolly creates `ou=people`, `ou=group` and `ou=dolly` if they are missing. `ou=dolly` holds Dolly's own records and the run lock.
- The users mapping, the `sync` settings and the safety limits take the defaults from the template.
- The server certificates must verify against the system CAs, or you set up trust once. For a private CA, run `dolly fetch-cert --source URL --target URL` or use `dolly config`: they write a `ca_file` from the CA the server sends, or a pin as a last resort. A pinned certificate that later verifies against the system CAs is updated automatically.

**Changes in v0.0.5:** a config without a `mapping.users` section now takes the uid (and `cn`) from `sAMAccountName`, not from AD's `uid` attribute. To keep `uid`, set `mapping.users` explicitly (`uid: uid`, `cn: uid`, `required: [uid, uidNumber, gidNumber]`, and `.uid` in `homeDirectory`).

---

## Background and design requirements

Dolly is a new, simplified reimplementation of [ad2openldap](https://github.com/dirkpetersen/ad2openldap), a 15-year-old project that still runs reliably in production.

- **Learn from the old code's corner cases, not its issues.** ad2openldap has known problems, so don't copy its design wholesale. It does handle many real-world edge cases, though, and Dolly should handle them too.
- **No rebuilds.** Every run makes small, targeted changes to a live server. Normal operation never wipes the target and starts from scratch.
- **Native LDAP only.** Dolly talks to both servers over the LDAP protocol. It never shells out to `ldapmodify` or `slapadd`, writes no LDIF files, never restarts slapd, and needs no root.
- **Only touch what Dolly manages.** Target groups may contain extra members that were added directly on the LDAP server and don't exist in AD. Dolly only changes the members it previously replicated from AD:
  - A user added to the group in AD is added to the target group.
  - A user removed from the group in AD, or deleted from AD, is removed from the target group.
  - A member added directly on the LDAP server stays untouched.
- **Users and groups are independent.** Dolly can sync users only, groups only, or both, and each can run on its own.
- **Users and groups only.** No other object types are in scope.

---

## Features

- **One-way replication** of users and groups from AD to a target LDAP server
- **Non-destructive group membership.** Only members Dolly added are ever removed. Members added directly on the LDAP server are left alone.
- **Ownership records stored in the target LDAP**, so what Dolly manages survives host rebuilds and doesn't depend on a local file
- **Full comparison every run.** Dolly reads all in-scope groups (and, when it syncs users, all in-scope users) each time, so deletions and nested-group changes are never missed. About 10,000 groups is a few seconds of reading.
- **Groups-only deployments.** `dolly sync --groups` works with a read-only, arbitrarily large `users_base` and with AD users that have no Unix numbers: it reads neither users base in full, only the members it needs
- **Group members only, by default.** User entries are made only for the members of the synced groups, found by DN, and no AD users base is read. `source.sync_non_members: true` (or `dolly sync --sync-non-members`) reads `source.users_base` and gives every valid user an entry
- **Nested groups are flattened** into direct user members, with loop protection
- **Rename handling** by tracking AD's `objectGUID`, so a renamed user or group is renamed in place rather than deleted and re-created
- **Mass-deletion guard** that refuses runs removing more than a set share of managed memberships or users, and any run based on an incomplete read
- **Run lock stored in LDAP**, so two hosts never sync at once. Stale locks expire, and `dolly unlock` clears one by hand
- **Email notifications** without the flood: one mail on the first failure, a reminder at most every `remind_every`, and one on recovery
- **Local overrides survive.** Attributes listed as `create_only` are set when a user is created and then left to the LDAP admins
- **Several domain controllers** can be listed; each run tries them in random order, which spreads the load, and falls over to the next one on a connection error
- **Users and groups sync separately**, so you can run users only, groups only, or both
- **Configurable attribute mapping** with Go templates for defaults and derived values
- **Dry-run mode** that shows exactly what would change before anything is touched
- **Paged searches and ranged attribute retrieval**, so neither AD's 1000-result limit nor its 1500-value limit on large groups silently truncates data
- **LDAPS and StartTLS** support on both ends
- Single static binary with no runtime dependencies

## What Dolly does *not* do

- **Passwords.** AD doesn't expose password hashes over LDAP, and that's a good thing. Point your target systems at AD or Kerberos for authentication, or use SASL pass-through.
- **Write back to AD.** Changes flow in one direction only.
- **Replicate arbitrary object types.** It handles users and groups only, not computers, GPOs, contacts, NIS netgroups, or automount maps.
- **Delete groups.** A group removed from AD loses its AD-sourced members, but the group itself stays on the target.

---

## All commands in order

You can also build with Go (`go install`) instead of downloading the binary.

```bash
# Install
go install github.com/dirkpetersen/dolly/cmd/dolly@latest

# Self-install for the current (unprivileged) user: binary, config, systemd --user units
dolly install            # groups-only deployment: dolly install --groups
dolly config             # interactive setup (or: $EDITOR ~/.config/dolly/dolly.yaml)
dolly check              # groups-only: dolly check --groups

# Taking over a tree written by ad2openldap? Adopt it once first:
dolly adopt --dry-run -v
dolly adopt

# See what would happen
dolly sync --dry-run

# Do it for real, then let the timer take over
dolly sync
systemctl --user enable --now dolly.timer
```

Dolly runs as a regular user by default and needs no root.

## Configuration

The defaults match the tree that ad2openldap produced, so existing clients keep working.

**One Dolly per target.** Each target LDAP server has its own ownership records and run lock, so independent LDAP servers each get their own Dolly instance and config. To serve several targets from one host, keep one config file per target and pass `--config`.

```yaml
source:
  urls:                               # tried in random order each run
    - ldaps://dc01.example.edu:636
    - ldaps://dc02.example.edu:636
  ca_file: ad-ca.pem                  # optional, see "TLS certificates"
  # tls_fingerprint: ["sha256:AB:CD:..."]   # instead of ca_file: pin each DC's certificate (dolly fetch-cert URL)
  bind_dn: CN=svc-dolly,OU=Service Accounts,DC=example,DC=edu   # or a UPN (svc-dolly@example.edu), or a bare name (svc-dolly: the domain comes from the base's DC= parts; EXAMPLE\svc-dolly stays as it is)
  bind_password: ""                   # inline password, or use bind_password_file (set only one)
  bind_password_file: ad.secret       # relative paths resolve against the config file's directory
  users_base:                         # a list of DNs, one "- DN" line each (one DN alone also works); optional unless sync_non_members is true
    - OU=People,DC=example,DC=edu
  users_filter: (&(objectClass=user)(objectCategory=person))   # one filter for all users_base entries, also used for members found by DN
  groups_base:                        # each base is searched; an entry found under two bases counts once
    - OU=Groups,DC=example,DC=edu
  groups_filter: (objectClass=group)
  sync_non_members: false             # false: user entries only for members of the synced groups (found by DN; users_base is not read); true: every user in users_base
  page_size: 500

target:
  url: ldap://ldap.example.edu:389
  start_tls: true
  ca_file: ldap-ca.pem                # optional, see "TLS certificates"
  # tls_fingerprint: ["sha256:AB:CD:..."]   # instead of ca_file: pin the server's certificate (dolly fetch-cert URL)
  bind_dn: cn=admin,dc=local
  bind_password: ""                   # inline password, or use bind_password_file (set only one)
  bind_password_file: ldap.secret
  users_base: ou=people,dc=local      # users_base and groups_base are created (ou= only) if missing
  groups_base: ou=group,dc=local
  state_base: ou=dolly,dc=local       # Dolly's ownership records and run lock, see "Ownership records"
  # upg_base: ou=upg,dc=local         # with upg.from: where the user private groups go (created if missing, ou= only)
  empty_group_member: cn=empty,dc=local   # placeholder for groupOfNames groups that would otherwise be empty; unused with memberUid only

# mapping and sync: leave a section (or mapping.users / mapping.groups) out to
# use the values below. In a present sync section only lock_ttl, run_timeout, and
# network_timeout default; other missing sync keys are zero (as before).
mapping:
  users:
    rdn: uid
    object_classes: [account, posixAccount]
    required: [sAMAccountName, uidNumber, gidNumber]   # needed for a user entry; a group member needs only uid's source
    create_only: [loginShell, homeDirectory]  # set on creation, then never overwritten (local overrides survive)
    attributes:                       # AD attribute names; for AD's uid attribute set uid, cn, required, and homeDirectory to uid
      uid: sAMAccountName
      cn: sAMAccountName
      uidNumber: uidNumber
      gidNumber: gidNumber
      homeDirectory: '{{ or .unixHomeDirectory (printf "/home/%s" .sAMAccountName) }}'
      loginShell: '{{ or .loginShell "/bin/bash" }}'
      gecos: gecos
  groups:
    rdn: cn
    object_classes: [groupOfNames, posixGroup]   # RFC 2307 servers (structural posixGroup): [posixGroup] only
    required: [name, gidNumber]       # AD groups missing any of these are ignored, also when flattening
    attributes:
      cn: name
      gidNumber: gidNumber
    membership:
      - attribute: member             # full DN of the target user
      - attribute: memberUid          # bare uid; RFC 2307 servers: list only this one
    flatten_nested: true

# upg:                                # optional: user private groups, see "User private groups"
#   group_name: 'u-{{ .uid }}'        # take gidNumber from the AD group of this name (Go template), see "gidNumber from the user private group"
#   when: missing                     # missing: only if the AD user has no valid gidNumber; always: the group wins whenever it exists
#   # rare: a separate group set, replicated to target.upg_base. Without from, group_name matches the groups under groups_base.
#   from: ad                          # ad: AD groups under base that match filter; users: one group per synced user
#   base:                             # from: ad only
#     - OU=UPG,DC=example,DC=edu
#   filter: (&(objectClass=group)(cn=u-*))   # from: ad only
#   gid_number: gidNumber             # from: users only: the mapped user attribute that gives the group's gidNumber

sync:
  prune_users: false                  # delete Dolly-owned users that are gone from AD (groups are never deleted)
  prune_after_days: 30                # how long a user must be gone from AD before the entry is deleted
  disabled_shell: /sbin/nologin       # loginShell for disabled AD accounts; "" leaves the shell alone
  max_delete_percent: 10              # abort if a run would remove more than this share; --force overrides
  max_delete_min: 25                  # ...but never abort for this many removals or fewer
  lock_ttl: 60m                       # a run lock older than this is treated as stale and broken
  run_timeout: 45m                    # a run aborts itself after this long; must be shorter than lock_ttl
  network_timeout: 30s                # connection setup (dial, TLS, bind) and per-operation timeout

notify:
  smtp_host: mx.example.edu
  smtp_port: 25
  start_tls: true
  username: ""                        # optional SMTP auth
  password: ""                        # inline, or use password_file (set only one)
  password_file: ""
  from: "Dolly <dolly-noreply@example.edu>"
  to: [ldap-admins@example.edu]
  subject_prefix: "[dolly]"
  on: failure                         # failure | changes | always
  remind_every: 24h                   # while a failure persists, remind at most this often
```

**Defaults for `mapping` and `sync`.** A config may leave out the whole `sync` section, or the whole `mapping` section, and gets the values shown above (they come from the built-in `dolly.yaml.template`). Inside a present `sync` section, only `lock_ttl`, `run_timeout`, and `network_timeout` get their defaults when missing (they used to be required, so this changes no existing config). Every other missing key in a present section keeps its zero value, as before: `prune_users: false`, `prune_after_days: 0`, `disabled_shell: ""` (the shell is left alone), `max_delete_percent: 0`, `max_delete_min: 0`. For `mapping`, only a whole missing subsection defaults: without `mapping.users`, the default user mapping applies, and without `mapping.groups`, the default group mapping. Keys inside a present `mapping.users` or `mapping.groups` never default, so a mapping is always exactly what is written. The default group mapping lists `member`, so it needs `target.empty_group_member`.

**AD bind name.** `source.bind_dn` can be a DN (`CN=svc-dolly,OU=Service Accounts,DC=example,DC=edu`), a UPN (`svc-dolly@example.edu`), or a bare account name (`svc-dolly`, no `=`, `@`, or `\`). A down-level name such as `EXAMPLE\svc-dolly` is passed to AD unchanged. Dolly turns a bare name into the UPN `<name>@<domain>`, where the domain comes from the `DC=` parts of the first `source.users_base` entry (or of the first `source.groups_base` entry if there is no users base or it has none): with `DC=ad,DC=example,DC=edu`, `svc-dolly` binds as `svc-dolly@ad.example.edu`. `dolly check` and the run's progress lines show the UPN. If neither base has `DC=` parts, the bare name is a config error.

**Passwords.** Each password can be given inline (`bind_password`, `password`) or in a separate file (`bind_password_file`, `password_file`). Setting both to a non-empty value is a config error; an empty value counts as unset. If `dolly.yaml` contains an inline password, Dolly refuses to run unless the file is readable only by its owner (mode `0600` or stricter), the same way `ssh` treats private keys. `dolly.yaml` is git-ignored, so an inline password never ends up in the repository.

**Group schema: rfc2307bis or RFC 2307.** The defaults assume rfc2307bis, where `posixGroup` is auxiliary and can be combined with `groupOfNames`, so members are written as both `member` DNs and `memberUid` values. Many older servers use RFC 2307 (`nis.schema`), where `posixGroup` is structural and can't be combined with `groupOfNames`. For those, configure `memberUid` only:

```yaml
mapping:
  groups:
    object_classes: [posixGroup]
    membership:
      - attribute: memberUid
```

To check which one a server uses, look up `posixGroup` in its schema (`ldapsearch -x -o ldif-wrap=no -b cn=Subschema -s base objectClasses | grep -i posixGroup`). `STRUCTURAL` means RFC 2307, and `AUXILIARY` means rfc2307bis. `dolly config` and `dolly check` read it for you (from the root DSE's `subschemaSubentry`): `dolly config` sets the default from it and warns if you choose the other schema, and `dolly check` warns if `mapping.groups.object_classes` doesn't match. With `memberUid` only, Dolly doesn't need to read or write user entries on the target to manage groups, and `empty_group_member` isn't used.

Attribute values are plain AD attribute names or Go templates. Dolly only writes the attributes listed in the mapping, so other attributes on an entry are left alone. To exclude users or groups, use the search `filter`, for example `(!(memberOf=CN=ExcludedFromLDAPSync,OU=Groups,DC=example,DC=edu))`.

**Groups only.** Dolly can manage groups without ever creating users: run `dolly sync --groups` (for example in the systemd unit). The user entries then come from elsewhere, and `users_base` can be read-only for Dolly and larger than the server's search size limit, because a groups-only run never reads it in full (see "How it works"). In a groups-only deployment, the users that are supposed to be added to a target group must already exist on the target: an AD user is added to a group only if an entry with its uid exists under `users_base` (with `member` in the membership list: an entry at the member DN). If it doesn't exist, Dolly skips that member. Skipped members are not warnings: the run summary shows one count line (`members skipped: N not on the target`), and `--debug` lists each one. A skipped member is checked again on every run and added as soon as its entry appears. Neither side needs `uidNumber`: AD users need only the attribute `uid` is mapped from (`sAMAccountName` by default), and the target entry needs only a `uid`. Only the groups need `gidNumber` (and `name`). `uidNumber` and `gidNumber` on AD users are needed only for user entries Dolly creates.

**Config validation.** Dolly validates `dolly.yaml` before connecting to anything:

- Unknown keys are a config error. The removed key `sync.require_member_on_target` gets an explanation: its rule (group members must exist on the target) is now always on, so delete the line.
- `mapping.users.required` must include the AD attributes that `uid`, `uidNumber`, and `gidNumber` are mapped from, when they're mapped from a plain attribute (with the defaults: `sAMAccountName`, `uidNumber`, `gidNumber`; with `uid: uid`, `uid` instead of `sAMAccountName`). `uidNumber` and `gidNumber` must be mapped. `mapping.groups.required` must include `name` and `gidNumber`.
- `mapping.users.rdn` must map to the same value as `uid`.
- Every `create_only` entry must also be a mapped attribute.
- An empty `notify.smtp_host` disables notifications.
- SMTP without authentication is allowed: with `notify.username`, `password`, and `password_file` all empty, Dolly never sends `AUTH` (plain relay, with or without `start_tls`). A username without a password, or a password without a username, is a config error. A username also requires TLS, since `AUTH` is never sent over an unencrypted connection: `start_tls: true`, or `smtp_port: 465` (implicit TLS, where `start_tls` must be `false`). `notify.from` and each `notify.to` entry must be valid mail addresses.
- `page_size` defaults to `500` if omitted.
- `upg.group_name` must be a Go template, and `upg.when` must be `missing` or `always` (default `missing`); `upg.when` is valid only with `upg.group_name`. With `upg.group_name`, `mapping.users.required` may leave out the source of `gidNumber`.
- `source.bind_dn` as a bare account name needs `DC=` parts in the first `source.users_base` or `source.groups_base` entry (see "AD bind name").
- `source.groups_base` is required and needs at least one DN. `source.users_base` is required only when `source.sync_non_members` is true (in the config, or through `dolly sync --sync-non-members`). `source.users_base` and `source.groups_base` are lists of DNs, one `- DN` line each (block style). A single string also works, as a list of one DN.
- Take care with a YAML flow list such as `[OU=a,DC=b]`: YAML splits it at the commas inside the DN. Config validation rejects a list element that has only one RDN when the list has more than one element (`looks like part of a DN split at its commas`). Quote each DN in a `[ ]` list, or use block style.
- The removed blocks `source.users` and `source.groups`, the key `source.users.only_group_members`, the block `source.upg`, and the key `mapping.users.gid_from_upg` are config errors that say where the setting went, for example `source.users was replaced: write source.users_base (a list of DNs, one "- DN" line each) and source.users_filter` (see "Group members only, by default", "gidNumber from the user private group", and "User private groups").
- Each `tls_fingerprint` entry must be a SHA-256 fingerprint: 64 hex digits, optionally with a `sha256:` prefix and colons, in any case. `ca_file` and `tls_fingerprint` can't both be set on the same side. On the target, `ca_file` or `tls_fingerprint` with a plaintext `ldap://` URL and `start_tls: false` is a config error, because no TLS would be used and the setting would be silently ignored. (The source always uses TLS.)
- Listing `member` in `mapping.groups.membership` requires `empty_group_member` to be set.
- `users_base` and `groups_base` must differ, since Dolly tells users from groups by their container.
- `state_base` may live inside `groups_base` or `users_base` (for example `ou=dolly,ou=group,dc=local`), and Dolly ignores that subtree when it reads users and groups. It must not equal either base, and neither base may live inside `state_base`.
- `upg.from` and `target.upg_base` are set together or not at all. `upg_base` must differ from `users_base`, `groups_base`, and `state_base`, and must not lie inside any of them or contain `users_base` or `groups_base` (`state_base` may still lie inside any of `users_base`, `groups_base`, or `upg_base`). `upg.from` is `ad` or `users`. With `from: ad`, `upg.base` (a list of DNs) and `upg.filter` are required and `upg.gid_number` is not allowed; with `from: users`, `upg.base` and `upg.filter` are not allowed, and `upg.gid_number` (default `gidNumber`) must be a key of `mapping.users.attributes`.

### Group members only, by default

A run that syncs users gives a user entry only to the members of the synced groups. This is the default (`source.sync_non_members: false`). Users are found as members of the groups, by DN lookup, so Dolly never reads an AD users base. This fits when you replicate an OU of groups and the users live elsewhere in a large directory.

To give every valid user under `source.users_base` an entry, set `sync_non_members`:

```yaml
source:
  users_base:
    - OU=People,DC=example,DC=edu
  users_filter: (&(objectClass=user)(objectCategory=person))
  sync_non_members: true
```

`dolly sync --sync-non-members` does the same for one run. `source.users_base` is required only then. The removed flag `--only-group-members` and the removed key `source.users.only_group_members` are errors (`--only-group-members was removed: it is now the default; use --sync-non-members to sync every user in source.users_base`).

- **Which users.** With `sync_non_members: false`, the users plan is the set of users that are members of the synced shared groups (`source.groups_base`, after nested groups are flattened), that match `source.users_filter`, and that have every `mapping.users.required` attribute. A member of a user private group set (`upg.from`) only does not count: a user whose only group is a UPG gets no entry.
- **No read of the users base.** Dolly doesn't search `source.users_base`. It fetches each group member by DN (base-scope lookups, several at a time), the same way as a `--groups` run. Each lookup must still match `source.users_filter` or `source.groups_filter`; a member that matches neither is skipped as filtered. So members outside any users base get entries too. The target's `users_base` is still read in full.
- **With `sync_non_members: true`.** Dolly searches every `source.users_base` entry (paged), merges the results, and gives each valid user an entry, also if it is in no group. A member found by DN counts as in scope if the searches of any listed base found it.
- **Users in no group.** With `sync_non_members: false`, a user that is in no synced group gets no entry. Nothing happens to a user that has no entry and is not a member.
- **Former members.** A Dolly-managed user that is no longer a member is treated like a user gone from AD: it loses its owned memberships at once, and its entry is deleted only by the usual prune rules (`prune_users` and `prune_after_days`). This is the case when you set `sync_non_members: false` on a tree that was synced with `true`.
- **Guard.** The "no users" check counts the users found through the groups. If no member can get a user entry, the guard trips (`no member of the synced groups can get a user entry (sync_non_members is false)`). Zero groups trips it as always.
- **Which runs.** It changes runs that sync users (`dolly sync` and `dolly sync --users`). A `--groups` run reads no users base anyway. `dolly adopt` follows the same setting: it reads the users base only with `sync_non_members: true`. Otherwise it claims the users found as members of the synced groups (by DN lookup), the same users the following sync manages.
- **`dolly check`** reports an empty or failing users base search as a warning (`!`), not a failure, when `sync_non_members` is false. With no `users_base` it prints `users base: none set (source.users_base); users are found as members of the synced groups`.
- **Summary.** The plan header has one more line: `Users: only group members (N found by DN lookup)`, where N is the number of users that get or keep an entry.

### Several search bases

`source.users_base` and `source.groups_base` are lists. Write each DN on its own `- DN` line. `source.users_filter` and `source.groups_filter` are single filters for all bases of their list.

```yaml
source:
  groups_base:
    - OU=Groups,DC=example,DC=edu
    - OU=Groups-Legacy,DC=example,DC=edu
  groups_filter: (objectClass=group)
```

- Every search runs once per base (paged as before), and the results are merged. An entry found under two bases (nested bases) counts once, by `objectGUID`.
- A member is in scope if the searches of any listed base found it. Every DN lookup must match `source.users_filter` or `source.groups_filter`.
- A YAML flow list such as `[OU=a,DC=b]` splits a DN at its commas. Use block style, or quote each DN in a `[ ]` list. Config validation rejects a list element with only one RDN when the list has more than one element (`looks like part of a DN split at its commas`).
- `dolly check` searches each base and names it in its output.

### gidNumber from the user private group

Many sites give every user a *user private group* (UPG): a group of the same or a similar name whose `gidNumber` is the user's primary group. On the target, the user's `gidNumber` must then be the UPG's `gidNumber`. Often an Enterprise IAM team owns the AD user objects and won't fill in `gidNumber` on them (or fills in a placeholder), but it can create the UPG groups, for example a group named `u-<username>` with its own `gidNumber`. `upg.group_name` lets Dolly build a correct target from that source: it takes each user's `gidNumber` from the AD group found by a naming convention.

The usual setup: list the OU that holds the `u-*` groups as one more entry of `source.groups_base`, and add the `upg` section.

```yaml
source:
  groups_base:
    - OU=Groups,DC=example,DC=edu
    - OU=UPG,DC=example,DC=edu        # the OU with the u-* groups
upg:
  group_name: 'u-{{ .uid }}'          # the UPG's AD name for this user
  when: missing                       # or: always
mapping:
  users:
    required: [sAMAccountName, uidNumber]  # gidNumber's source may be left out with upg.group_name
    attributes:
      uid: sAMAccountName
      gidNumber: gidNumber            # keep it mapped: it is the attribute Dolly writes
      # ... (a present mapping.users must list every attribute: cn, homeDirectory, and so on)
```

- **`group_name`** (required for this feature) is a Go template, rendered with the same engine as the mapping: the data are the user's AD attributes (first values), and `.uid` is the user's mapped uid (the target uid, also when `uid` is mapped from `sAMAccountName`). The result is compared case-insensitively with the AD `name` of each group. A plain name without `{{ }}` is a config error.
- **`when`** (default `missing`; valid only with `group_name`):
  - `missing`: the group's `gidNumber` is used only when the AD user has no valid `gidNumber` (none, more than one value, or not an integer from 0 to 4294967294). A valid user value always wins.
  - `always`: the group's `gidNumber` wins whenever the group exists. Users without a group keep their own value.
- **Which groups.** Without `upg.from`, there is no separate set: the lookup matches the groups found under `source.groups_base` that match `source.groups_filter`, and they are also synced as shared target groups like any other group. With `upg.from: ad` (see "User private groups"), the lookup uses that separate set instead. Either way a group must pass the group mapping (every `mapping.groups.required` attribute and a mapped `gidNumber`), and the value used is the group's mapped `gidNumber`, the same value its target group gets. Out-of-scope groups found only as members are not used.
- **Precedence**, per user: with `when: missing`, a valid AD `gidNumber`, else the UPG's; with `when: always`, the UPG's, else a valid AD `gidNumber`. If neither gives a value, the user is missing a required attribute: it gets no user entry, is counted once in the summary, and listed with `-v` under "Warnings" as `ignored` (`has no gidNumber, and no AD group is named "u-jdoe" (upg.group_name)`), and stays a valid group member, exactly like a user without `gidNumber` today.
- **ID range.** A UPG `gidNumber` that Dolly would use must pass the same check as any ID (an integer from 0 to 4294967294). If it doesn't, the user is ignored and listed (`gets its gidNumber from AD group CN=u-jdoe,..., but gidNumber "4294967295" is not a valid ID`); Dolly doesn't fall back to the user's own value, so a broken UPG is visible.
- **Duplicates.** If several AD groups have the name, the first by DN wins, and each other one is listed once as a `duplicate` warning (`another AD group is also named "u-jdoe"; upg.group_name uses the first by DN, CN=u-jdoe,OU=Groups,...`). This matches how duplicate uids are handled.
- **Changes.** If a UPG's `gidNumber` changes, every user who takes it from that group gets the new value on the next run that syncs users; the change is applied and reported as an `id-changed` warning, as any `gidNumber` change is.
- **Which runs.** Only the `gidNumber` that Dolly writes on user entries changes, so this matters only in runs that sync users (`dolly sync` and `dolly sync --users`), which always read the AD groups. A `--groups` run writes no user entries and is unaffected. `dolly adopt` claims users by uid as before.
- **Config validation.** With `upg.group_name`, `mapping.users.required` may leave out the source of `gidNumber` (without it, the source must be listed). It must still list the uid source and `uidNumber`, and `gidNumber` must still be mapped. `upg.when` must be `missing` or `always`.
- **Summary.** A run that syncs users prints, when any user's `gidNumber` came from a UPG, one line: `gidNumber:   12 users take it from their UPG group (upg.group_name)`.
- **`--upg-prefix PREFIX`.** `dolly sync --upg-prefix u-` is a shortcut for the block above with `when: always`, for one run: `upg.group_name: 'u-{{ .uid }}'`, `upg.when: always`, and the source of `gidNumber` left out of `mapping.users.required`. The prefix is plain text. It must not be empty or contain `{{`. The first line of the output says `--upg-prefix u-: gidNumber from the AD group named u-<uid> (upg.group_name, when: always)`, with `; replaces upg.group_name of the config for this run` added when the config sets one. The config keys stay the documented way to set it.
- **Moved settings.** The old key `mapping.users.gid_from_upg` is a config error: `mapping.users.gid_from_upg was moved: write group_name and when in the top-level upg: section (upg.group_name, upg.when)`. The `mapping` section holds nothing about UPGs, so `dolly config` no longer loses anything when it rewrites it.

Example: the AD user `jdoe` has `uidNumber: 51234` and no `gidNumber`, and the AD group `u-jdoe` has `gidNumber: 51234`. With `upg.group_name: 'u-{{ .uid }}'` and `upg.when: missing`, Dolly creates `uid=jdoe,ou=people,dc=local` with `gidNumber: 51234`, and the group `cn=u-jdoe,ou=group,dc=local` as usual. If IAM later sets `gidNumber: 100` (a placeholder) on every user, `when: missing` would switch jdoe to 100; `when: always` keeps 51234 as long as `u-jdoe` exists.

### User private groups

Dolly syncs two fixed group sets: the shared groups (`source.groups_base` to `groups_base`) and, optionally, a set of user private groups (UPGs) in a target container of its own, `upg_base`. The separate set is for the rare case that the UPGs must go to their own container. For the common case, where only the `gidNumber` of the UPGs matters, add the UPG OU to `source.groups_base` and set `upg.group_name` (see "gidNumber from the user private group"). Without `upg.from`, nothing changes. If `upg.from` is removed later, Dolly leaves the existing UPG records and groups alone and lists one warning: "N user private group records exist under ou=upg but upg.from is not set; they are left alone". The UPG set has its own ownership records in `ou=upg,<state_base>`, so a group name may exist in both sets.

```yaml
upg:
  from: ad                            # or: users
  base:                               # from: ad only
    - OU=UPG,DC=example,DC=edu
  filter: (objectClass=group)         # from: ad only
  # gid_number: gidNumber             # from: users only
target:
  upg_base: ou=upg,dc=local
```

The old block `source.upg` is a config error: `source.upg was moved: write from, base, filter, and gid_number in the top-level upg: section (upg.from, upg.base, upg.filter, upg.gid_number)`.

- **`from: ad`.** Dolly reads the AD groups under each `upg.base` entry that match `upg.filter` (paged, with ranged member retrieval, like the groups search) and replicates them to `upg_base` with the group mapping and all the group rules: ownership records, local wins, groups are never deleted, members must exist on the target, nested groups are flattened. A group that both searches return is a UPG. An AD UPG that is a member of a shared group is not flattened into that group: it is skipped and counted with the non-user members in the summary. `upg.group_name` then looks up the user's group in this set instead of the shared groups.
- **`from: users`.** Dolly makes one `posixGroup` per AD user that gets a user entry: the group RDN (`cn`) is the uid, `gidNumber` is the user's mapped `upg.gid_number` attribute (default `gidNumber`, after `upg.group_name`; for example `uidNumber`), and the only member is the user (`memberUid: <uid>`, plus `member: <user DN>` if `member` is in the membership list). The object classes are the group mapping's. Dolly manages only `cn` and `gidNumber` on these groups. The group is keyed by the user's `objectGUID` (its record is `cn=<objectGUID>,ou=upg,<state_base>`). These groups are planned only in runs that sync users; a `--groups` run leaves them alone and never treats them as gone. A user whose `gid_number` value is missing or not a valid ID gets no new UPG, with an `invalid` warning; its user entry is unaffected, and a UPG it already has stays as it is (member included), unless the user is disabled.
  - A uid rename renames the UPG: the user's rename updates `memberUid` and `member` in every group, then the UPG gets a `modrdn` to `cn=<new uid>` and its record follows, with the same crash-safe `renaming-from` note as any rename.
  - A user that is gone from AD, or disabled, loses only its Dolly-owned membership in its UPG (a disabled user always loses it, also when its `gid_number` value is invalid) (with `member`, the `empty_group_member` placeholder keeps the group valid). The group is never deleted. Its record stays while the user's own record does, so a user that comes back gets its membership back. When the user's record goes (the user is pruned), the UPG record goes too and the group entry stays.
- **Adopt.** `dolly adopt` also claims existing UPGs: with `from: ad`, the target groups under `upg_base` that match an AD UPG by `cn`; with `from: users`, the target groups under `upg_base` named after a synced user's uid. Members in the group that are also in the AD group (the user itself, for `from: users`) become Dolly-owned.
- **Moving between sets.** A group whose ownership record is of the other set (an AD group moved into or out of the UPG search) is a conflict and is skipped. `dolly adopt` claims only an entry at the group's DN in its new base, so: delete its record, move the entry to the new base (or delete the old entry), then run `dolly adopt`.
- **Duplicate gidNumbers.** UPGs made from users take part in the duplicate `gidNumber` check, together with both group sets, and each duplicate is a summary warning; so a `--users` run with `from: users` also reports duplicate `gidNumber` values among the shared groups. With the default `gid_number: gidNumber`, users that all share one primary gid (for example 100) give many UPGs with the same `gidNumber`. Then set `upg.gid_number: uidNumber`, or use `upg.group_name`.
- **Guard, summary, check.** UPG membership removals count toward the guard together with the shared group memberships. With `from: ad`, the guard also trips when the UPG search returns no groups (a renamed OU or a wrong filter would otherwise remove every owned UPG member). The dry-run output lists UPG changes in their own section (`User private groups`), with an `AD: N user private groups (upg.from: ad)` line (`(upg.from: users)` for that mode), the UPG entry count on the `Target:` line, and an `upgs:` summary line. `dolly check` searches each `upg.base` entry (with `from: ad`) and checks that `upg_base` exists and can be read in one search.
- **Bases.** A real run creates a missing `upg_base` like the other bases (with an `ou=` RDN, right after it takes the lock), and aborts if it exists but `target.bind_dn` can't see it.

### File locations (XDG)

| What | Default path |
|---|---|
| Binary | `~/.local/bin/dolly` |
| Config | `$XDG_CONFIG_HOME/dolly/dolly.yaml` (`~/.config/dolly/`), created by `dolly install` with mode `0600` |
| Secrets and CA files | next to the config, mode `0600` |
| systemd units | `$XDG_CONFIG_HOME/systemd/user/dolly.{service,timer}` |
| Logs | journald (`journalctl --user -u dolly`) |

Config lookup order: `--config`, then `./dolly.yaml`, then `$XDG_CONFIG_HOME/dolly/dolly.yaml`. Dolly keeps no local state. Ownership records and the run lock live in the target LDAP.

## Commands

```text
dolly sync [--users|--groups] [--dry-run] [--force] [--debug] [-v] [--sync-non-members] [--upg-prefix PREFIX] [--only-groups NAME,...]
dolly adopt [--dry-run] [--debug] [-v]
dolly skill
```

| Command | What it does |
|---|---|
| `dolly sync` | Reads all in-scope users and groups from AD and applies the differences |
| `dolly sync --users` | Syncs users only. AD groups are still read, since Dolly needs them to resolve out-of-scope users; the only group values that change are `member`/`memberUid` fix-ups for a renamed or pruned user. Removing owned memberships happens only in a run that includes groups |
| `dolly sync --groups` | Syncs groups only (the default without either flag is both). Neither the AD users base nor the target's `users_base` is read in full: members are fetched from AD by DN, and only their uids are looked up on the target. A member's target DN comes from the user's ownership record (`seeAlso`), not a fresh AD lookup, so a pending user rename causes no churn. A member is added only if its entry already exists under `users_base` (see "Ownership records"); otherwise it is skipped, counted in the summary, and listed with `--debug`. Neither AD users nor target users need `uidNumber`; only groups need `gidNumber`. |
| `dolly sync --sync-non-members` | Sets `source.sync_non_members: true` for this run: Dolly reads `source.users_base` and gives every valid user an entry, not only the members of the synced groups (the default). See "Group members only, by default". The old flag `--only-group-members` is an error |
| `dolly sync --upg-prefix PREFIX` | Sets `upg.group_name` to `'<PREFIX>{{ .uid }}'` with `upg.when: always` for this run, and leaves the source of `gidNumber` out of `mapping.users.required`. PREFIX is plain text, not empty, without `{{`. It replaces an `upg.group_name` of the config, and the output says so. See "gidNumber from the user private group" |
| `dolly sync --only-groups NAME[,NAME...]` | Test run with only a few groups: AD is read as usual, but only the listed groups (AD `sAMAccountName`, any case) and their members get operations, and nothing else is treated as gone. Writes no `cn=status` and sends no mail. See "Testing with a few groups" |
| `dolly sync --dry-run` | Prints the plan (the same plan a real run applies) without writing; `-v` lists every operation |
| `dolly sync --force` | Applies the run even if it trips the mass-deletion guard |
| `--verbose`, `-v` | Accepted by every command that plans (`sync`, `adopt`). Without `--verbose` (`-v`), the plan lists only base creation (the Containers section), each changed `uidNumber`/`gidNumber` under "ID changes" (always listed, because the change is applied in this run and a later `-v` can't show it), one count line for the other warnings, in the order ignored, conflict, duplicate, duplicate-id, pending, invalid (`Warnings: 57 duplicate, 6 duplicate-id (use -v to list them)`; omitted without such warnings), and the Summary, which counts every kind of operation and has `ignored: N entries missing required attributes` (omitted when zero). A tripped guard always prints. The hint `(use -v to list the N operations)` prints after the plan sections, before Warnings; when base creation is listed it reads `(use -v to list the other N operations)`. `-v` lists every operation and every warning. A real run applies the same plan either way, and its per-entry errors always print. The mail body is the run's output, so a timer run without `-v` mails the counts. `cn=status`, the exit code, and the warnings hash that decides a warnings mail never depend on the printed lines and still cover every warning. |
| `--debug` | Accepted by every command that plans (`sync`, `adopt`). Prints debug details to stderr, one line per group member skipped because it has no entry on the target: `debug: skip <uid> in <group DN>: no entry on the target under <users_base>` (with `member` in the membership list: `no entry on the target at <member DN>`). In a run that syncs users, a member that gets no user entry because the AD user lacks a required attribute adds the cause, for example `; AD user has no uidNumber, so Dolly creates no entry`. Without it, the summary shows only the count |
| `dolly skill` | Installs the Dolly skill for Claude Code (embedded in the binary) to `<claude dir>/skills/dolly-ldap/SKILL.md`. See "Claude Code skill" |
| `dolly adopt` | One-time takeover of an existing tree, such as one written by ad2openldap. See "Adopting an existing tree" |
| `dolly unlock` | Shows the current run lock (holder, and age by the server's `createTimestamp`) and removes it after asking for confirmation. Without `--yes`, stdin must be a terminal: Dolly refuses (exit `1`) rather than guess when it isn't, for example under cron. `--yes` skips the prompt. Use it after a crash, when no run is active |
| `dolly check` | Tests the config, every domain controller, the target's containers and size limit, and SMTP, one `✓`/`✗`/`!` line each; exits `1` if any check fails. Writes nothing. `--groups` for a groups-only deployment; `--send-test-mail` also sends one test message to `notify.to`. See "Checking a config" |
| `dolly install` | Copies the binary to `~/.local/bin`, creates the config from the built-in template if missing, and writes the `systemd --user` units. `--users` or `--groups` and `--config FILE` are baked into the unit's `ExecStart`. See "Running it on a schedule" |
| `dolly config [--config FILE]` | Interactive setup: servers (certificates fetched, and the trust chosen and shown: system CAs, a CA file, or pins), binds (tested at once), bases, and the group schema. Passwords go to `ad.secret` and `ldap.secret` (`0600`). Writes nothing until you confirm, then runs `dolly check`. See "Interactive setup" |
| `dolly uninstall` | Stops and disables the timer, removes the units and the binary, and keeps the config |
| `dolly fetch-cert [--source URL]... [--target URL] [--config FILE] [--yes]` | Fetches each chain like the form below, then writes the given URLs to the config after confirmation (`--source` replaces `source.urls`; `--target` sets `target.url` and `start_tls` by the scheme). Per side it chooses the system CAs (no `ca_file`, no pins), a `source-ca.pem`/`target-ca.pem` from the CA the server sends, or leaf pins. See "TLS certificates" |
| `dolly fetch-cert URL [--out FILE]` | Connects to `ldaps://host[:636]`, or `ldap://host[:389]` with StartTLS, without verifying the server and without sending credentials, and prints each certificate of the chain the server sends (subject, issuer, validity with expired ones flagged, SHA-256 fingerprint), then a ready-to-paste `tls_fingerprint` line for the leaf. `--out FILE` also writes the chain as PEM (mode `0644`, usable as `ca_file`); an existing file is never overwritten. Reads no config. See "TLS certificates" |
| `dolly version` | Prints the version, commit, build date, and the Go version it was built with |

### Claude Code skill

`dolly skill` installs the `dolly-ldap` skill for Claude Code. The skill text is embedded in the binary (its source is `.claude/skills/dolly-ldap/SKILL.md` in the repository). The command takes no config and no flags.

```bash
dolly skill
# dolly: installed the dolly-ldap skill to /home/u/.claude/skills/dolly-ldap/SKILL.md
```

- **Where.** `<claude dir>/skills/dolly-ldap/SKILL.md`, where `<claude dir>` is `$CLAUDE_CONFIG_DIR` if set, else `~/.claude`.
- **How.** Dolly creates the directories (mode `0755`) as needed and writes the file with mode `0644` atomically. It never touches other files.
- **Repeat runs.** If the installed file is the same, Dolly says `dolly: the dolly-ldap skill at PATH is up to date`. If it differs, Dolly replaces it and says `dolly: updated the dolly-ldap skill at PATH`.

### Testing with a few groups

`dolly sync --only-groups hpc,staff` is a test run for a few groups, for example before the first full run on a new target. The value is a comma-separated list of AD group `sAMAccountName` values, matched without regard to case. Duplicate names are fine. There is no config key.

- **Reads.** AD and the target are read as in a full run (all in-scope groups, and the users base only with `sync_non_members`). So nested groups still flatten, and `upg.group_name` still finds a `u-<uid>` group that is not listed.
- **What is planned.** Only the listed groups get group operations. A listed group syncs normally: new AD members are added, and owned members that left the AD group are removed. With a UPG set (`upg.from: ad`), a UPG group gets operations only if it is listed.
- **Which users.** Only the members of the listed groups (after flattening) are managed users in this run, also when the users base is read. Other users get no operations. `from: users` UPGs are planned only for these users.
- **Nothing is gone.** The run treats no group and no user as gone: unlisted groups keep their members and records, a group gone from AD keeps its record, and no user gets `missing-since`, loses memberships for being gone, or is pruned. A full run does that. One exception: a renamed user of the listed groups is renamed, and its `member`/`memberUid` values in every group follow, as in any run.
- **Errors.** A name that matches no synced group (not in scope, filtered out, ignored for a missing or invalid `name` or `gidNumber`, or a duplicate `cn` that lost) is an error after the read and before any change to users or groups (exit `1`), and the message names every unknown name. A missing or empty value, or an empty element (`--only-groups`, `--only-groups=`, `--only-groups ,`), is a flag error before any read.
- **Guard.** Removals count only within the subset; the percent is of everything Dolly owns. With `sync_non_members` false, the "no users" check counts the members of the listed groups.
- **Status and mail.** A real run with `--only-groups` writes no `cn=status` and sends no mail, so a test run can't clear a failure of the full runs, send a false recovery, or reset the warnings hash. It says so on stderr. It still takes the run lock.
- **Output.** The plan header has the line `Groups: only N listed (--only-groups); nothing else is treated as gone`. `--dry-run` shows the plan a real run applies. It works with `--users` (users of the listed groups only) and `--groups` (the listed groups only). `dolly adopt` does not take it.

### Interactive setup

`dolly config [--config FILE]` creates or edits the config interactively, in seven steps: the AD domain controllers, the AD bind account, the AD search bases, the target server, the target bind account, the target bases, and the group schema with the uid source. Enter keeps the value in `[brackets]`. When you edit a config, that is the current value. A new config has defaults only for the group schema and the uid source (from the template) and for the target bases (from the target's `namingContexts`); the URLs, the bind names, and the AD bases have no default. Right after you enter server URLs, Dolly fetches each certificate chain (no credentials) and decides the trust by itself, per side, with no question: the system CAs (`ca_file` and `tls_fingerprint` removed), a `source-ca.pem` or `target-ca.pem` beside the config (from the CA certificates the servers sent), or leaf pins. The summary shows the decision (`source TLS: ...`, `target TLS: ...`). See "TLS certificates". If a fetch fails, you can enter the URLs again or stop. A plaintext target (`ldap://` without StartTLS) can't be set up with `dolly config`: edit `dolly.yaml` by hand. Each bind is tested at once (three tries; each failed AD bind can count toward the account's lockout). The AD bind is tried on every domain controller, with one `✓` or `!` line each, but an invalid-credentials error stops at the first one. Step 3 asks for the groups base OUs first (required; separate several with `;`, since DNs contain commas), then the groups filter, then the users base OUs (optional: leave it empty unless you want to sync non-members, because group members are found by DN without it; `-` clears it). Only if you give a users base does it ask `Sync every user in these bases, not only group members (sync_non_members: true)?` (default no, or yes when the config already has it) and the users filter. It writes `users_base`, `users_filter`, `groups_base`, `groups_filter`, and `sync_non_members`. Each AD base gets a one-entry search, each target base is checked (missing is fine: Dolly creates it). Passwords are read without echo, never printed, and written to `ad.secret` and `ldap.secret` in the config's directory (mode `0600`, `bind_password_file`); the inline `bind_password` is cleared. If `bind_password_file` named another file before, the summary says so, and the old file is left in place. If the schema or the uid source changes, `mapping.users` and `mapping.groups` are rewritten from the template to match, so custom attributes are lost; the summary says so. (UPG settings live in the top-level `upg` section, which the rewrite leaves alone.) If the current uid source is a template (`{{ ... }}`), a schema change makes you choose `sAMAccountName` or `uid`. Nothing is written until you confirm the summary; then the files are written atomically, validated (an invalid result restores every file), and `dolly check` runs. A symlinked config stays a link: the file it points to is written, and the password files go beside the link. A signal during the write is held until the files are complete, and then ends the run (exit `1`, `interrupted after writing; files are complete`). If `dolly check` finds problems, the exit code is `1` (`files written; dolly check found N problems`). Without `--config` it edits the config Dolly finds, or creates `$XDG_CONFIG_HOME/dolly/dolly.yaml`. In step 7 Dolly reads the target's schema: a STRUCTURAL `posixGroup` makes `rfc2307` the default, an AUXILIARY one `rfc2307bis`, and choosing the other one shows a warning and asks again; if the schema can't be read, the default stays and Dolly says so. The uid source defaults to `sAMAccountName` for a new config, and to the current value when you edit one. Prompts are yellow on a terminal; set `NO_COLOR` to turn this off. A config that is byte-identical to the template (as `dolly install` writes it) is treated as a new config. It needs a terminal, and it does not touch `notify` or `sync`, except that a new config gets `notify.smtp_host: ""` (notifications off, since the template's example host would fail every check and run); edit the `notify` section by hand to get mail.

```bash
dolly config                                  # create or edit the default config
dolly config --config ~/targets/ldap-a.yaml
```

### Checking a config

`dolly check` runs every check it can, even after one fails, and never writes to AD or the target:

- **Config:** loads and validates it (including the password rules), and reads every password file: it must exist and not be empty, and a file readable by group or others is a warning.
- **AD:** connects to *each* DC in `source.urls` (LDAPS, or StartTLS for `ldap://`) and binds. A DC that fails while another answers is a warning, since runs fail over; none answering is a failure. After an invalid-credentials error the remaining DCs aren't tried, because every attempt counts toward the account's lockout. On the first DC that answered, it runs a paged search (page size 1, first page only) of each users base entry and each groups base entry (and, with `upg.from: ad`, each UPG base entry) with their filters, and names that DC. With no `source.users_base`, it prints `users base: none set (source.users_base); users are found as members of the synced groups`. A base with no matching entry is a failure (the guard stops every sync when AD returns no users, no groups, or no user private groups), except a users base with `--groups` or with `sync_non_members` false, which those runs never search (a warning then).
- **Target:** TLS and bind (plain `ldap://` without StartTLS is a warning). If `groups_base` exists, a full unpaged read of it (DNs only, no client size limit) must not hit the server's size limit, since every run reads it. If `users_base` exists, it must answer a `(uid=*)` lookup, and the same full read tests its size limit. A truncated `users_base` read is a failure, or with `--groups` a warning, because groups-only runs never read `users_base` in full. Both print the `olcLimits` fix (see "Permissions"). A missing `users_base`, `groups_base`, or `state_base` is a warning (`!`), `does not exist, or target.bind_dn cannot see it; the first real run creates it, or aborts if it is hidden`, if Dolly can create it: an `ou=` RDN (for `state_base` also `cn=`), and a parent that exists (or is itself a base the run creates first). It is a warning, not a pass, because the server gives the same answer (`noSuchObject`) for a base the bind DN isn't allowed to see. Otherwise it is a failure. Write access there isn't tested, since `check` never writes. A run lock held longer than `lock_ttl` (by `createTimestamp`), or one with a timestamp in the future, is a warning suggesting `dolly unlock` if no run is active. It also reads the server's `posixGroup` definition from the subschema: STRUCTURAL (RFC 2307) or AUXILIARY (rfc2307bis), and warns if it doesn't match `mapping.groups.object_classes` (`groupOfNames` + `posixGroup` on a STRUCTURAL server, or `posixGroup` without `groupOfNames` on an AUXILIARY one) or can't be read.
- **SMTP** (if `notify.smtp_host` is set): connects, says `EHLO`, does StartTLS if configured, and authenticates with `AUTH PLAIN` if a username is set, or reports `SMTP: no authentication (username empty)`. No mail is sent unless `--send-test-mail` is given. Connects and operations are bounded by `network_timeout`, the whole check by `run_timeout`.

```text
Config /home/svc-dolly/.config/dolly/dolly.yaml
  ✓ loaded and valid
  ✓ source.bind_password_file /home/svc-dolly/.config/dolly/ad.secret: readable
  ✓ target.bind_password_file /home/svc-dolly/.config/dolly/ldap.secret: readable

AD (source.urls; sync tries them in random order)
  ! ldaps://dc01.example.edu:636: dial tcp: connection refused (runs fail over to ldaps://dc02.example.edu:636)
  ✓ ldaps://dc02.example.edu:636: LDAPS and bind as CN=svc-dolly,OU=Service Accounts,DC=example,DC=edu (41ms)
  ✓ users base OU=People,DC=example,DC=edu: paged search with (&(objectClass=user)(objectCategory=person)) returns entries (answered by ldaps://dc02.example.edu:636)
  ✓ groups base OU=Groups,DC=example,DC=edu: paged search with (objectClass=group) returns entries (answered by ldaps://dc02.example.edu:636)

Target ldap://ldap.example.edu:389
  ✓ StartTLS and bind as cn=admin,dc=local (12ms)
  ✓ groups_base ou=group,dc=local exists; all 9412 entries readable in one search
  ✓ users_base ou=people,dc=local: readable (uid lookup found uid=jdoe,ou=people,dc=local)
  ✗ users_base ou=people,dc=local: the server truncated a full read after 10000 entries (sizeLimitExceeded); runs that sync users read it in full and would abort (for a groups-only deployment, run dolly check --groups)
      bind as the rootdn, or raise the limit for Dolly's DN on the database entry: olcLimits: dn.exact="cn=admin,dc=local" size=unlimited time=unlimited (README "Permissions")
  ✓ state_base ou=dolly,dc=local exists

SMTP mx.example.edu:25
  ✓ connected to mx.example.edu:25
  ✓ EHLO ldap-sync01
  ✓ STARTTLS (certificate verified for mx.example.edu)
  ✓ SMTP: no authentication (username empty)
  - no mail sent (use --send-test-mail to send one to ldap-admins@example.edu)

1 check failed, 14 passed, 1 warning.
```

Exit codes: `0` for success, or when another host holds the lock. `1` for an error, including a single rejected operation (see "Applying the plan") and a run stopped by a signal or `run_timeout`. `2` when the mass-deletion guard stopped (or, for `--dry-run`, would have stopped) the run — `--force` makes that case exit `0` instead. The "AD returned zero users or zero groups" guard (and its user private groups case) applies to every `dolly sync`, dry-run or not, but not to `dolly adopt`.

## How it works

1. **Lock.** Dolly creates `state_base` if it's missing (and first a missing `users_base` or `groups_base` it lies inside), then takes the run lock in the target LDAP, then creates any other missing base (see "Ownership records"). If another host holds it, Dolly exits quietly with code 0. `--dry-run` takes no lock. See "Run lock".
2. **Bleat.** Dolly binds to AD (trying `source.urls` in random order) and runs paged searches for all in-scope groups (and, with `upg.from: ad`, all user private groups) on every run, once per listed base with the results merged, and for all in-scope users under `source.users_base` in every run that syncs users with `sync_non_members: true` (by default, the users are the members of the synced groups, fetched by DN like in a `--groups` run; see "Group members only, by default") — a `--users` run still reads AD groups, because Dolly needs them to know which out-of-scope users are still referenced by a group. A `--groups` run doesn't search the users base at all: it fetches each group member by DN (base-scope lookups, several at a time), following nested groups the same way, so its cost follows the size of the synced groups, not of the users base. Large `member` attributes are fetched with ranged retrieval (`member;range=…`). Group members that the searches didn't return — outside the configured bases, or every member in a `--groups` run — are fetched by DN, and must match `source.users_filter` (users) or `source.groups_filter` (groups), exactly like the searches; a member that matches neither is skipped as filtered, as if it were out of scope. On the target, a run that syncs users reads all of `users_base`; a `--groups` run reads only `groups_base` (and `upg_base`) and `state_base`, and looks up the uids of the members it would add in batches (`(|(uid=a)(uid=b)…)`, 50 per search). If any read from AD or the target fails or comes back truncated (for example `sizeLimitExceeded`), the run aborts. Dolly never plans from partial data. A read phase prints a progress line to stderr about 10 seconds after it starts, once something has been read, then the gap grows by 10 seconds after each line, up to 60 seconds (lines at about 10s, 30s, 60s, 100s, 150s, 210s, and then every 60 seconds) (`dolly: reading AD: 31500 users, 4200 groups so far, 10s elapsed`, `dolly: reading target: …`, `dolly: looking up member uids: N of M, …`); these lines are not part of the mail or `cn=status`.
3. **Shear.** Each entry is mapped through the configured attribute rules. Entries missing a `required` attribute are ignored (a user without `uidNumber` or `gidNumber` only for its own entry; it can still be a group member), and the run summary counts them once rather than warning every run (`-v` lists them). Nested groups are flattened. Members are resolved by DN to the user's `objectGUID` and then to the target DN and uid, never by CN, because CNs aren't unique and can contain escaped commas.
4. **Compare.** Dolly reads the target entries and its ownership records under `state_base`, then plans adds, attribute modifies, renames (`modrdn`), and member additions and removals.
5. **Guard.** Dolly counts removals across the whole run, separately for memberships and for users. If either count is above `max_delete_min` and above `max_delete_percent` of what Dolly owns, or if AD returned no users or no groups at all (or, with `upg.from: ad`, no user private groups; with `sync_non_members` false, no users means no group member can get a user entry), Dolly aborts, sends a notification, and changes nothing. Local memberships removed by a prune are reported in the summary but don't count toward the guard. This applies to every `dolly sync`, including `--dry-run` (which reports what the guard would trip on, exits `2`, and writes nothing regardless). `--force` overrides the guard and makes a would-be trip exit `0`. `dolly adopt` has no guard.
6. **Clone.** Dolly applies the plan in a crash-safe order: it writes the ownership record *before* adding an entry or member, and removes the entry or member *before* removing its record. A crash can then never leave a Dolly-added member looking like a local one. The operations run exactly in plan order (the step numbers `--dry-run -v` prints; the Failed and Skipped lines of a real run show the operation text); Dolly never reorders them. While it applies, a real run prints a progress line to stderr about 10 seconds after the start, once something has been applied (`dolly: done 812 of 194661 operations (0%), 0 failed, 0 skipped, 10s elapsed; next update in 20s`), then the gap grows by 10 seconds after each line, up to 60 seconds (lines at about 10s, 30s, 60s, 100s, 150s, 210s, and then every 60 seconds); these lines are not part of the mail or `cn=status`. Finally it updates the status entry and releases the lock. See "Applying the plan".

### Applying the plan

A rejected operation doesn't stop the run. Dolly logs it to stderr with its step number and DN, carries on, lists it in the result, and exits `1`. What it skips are the later operations that *depend* on the failed one, because running them would break the crash-safe order:

- A failed ownership record skips the entry add it protects, and a user whose creation failed (or was skipped) this run isn't added to any group. A new group whose initial members include such a user waits for the next run.
- Each user's and each group's record update, entry add, rename (`modrdn`), reference fix-ups, and final "rename complete" note form one sequence. The first failure skips the rest of that sequence, exactly as if the run had crashed there: after a failed `modrdn` the `renaming-from` note stays, so the next run finishes the rename. A failed attribute change or a rejected member doesn't stop the group's other members.
- Each membership is its own sequence: a failed `roleOccupant` add skips the member values; a failed member value delete skips the `roleOccupant` delete, so the member stays Dolly-owned and is removed on the next run instead of turning into a local member. A group gone from AD keeps its record until all its owned members are removed; a pruned user keeps its entry and record until every membership is removed.
- If the `empty_group_member` placeholder can't be added, the member deletes on that group are skipped; if a member add fails, the placeholder stays.

Skipped operations are listed with the step that caused them, and are retried by the next run. On a re-run after a crash, an add whose entry already exists with the planned content, a value add that finds the value present, and a value delete that finds it gone count as "already in place". So does a rename fix-up (a `member`, `memberUid`, or `roleOccupant` value changed from the old user DN or uid to the new one) that the server already carried out itself, as OpenLDAP's `refint` overlay does for DN values right after a `modrdn`: when such a fix-up is rejected, Dolly re-reads the attribute and counts it as done if the old value is gone and the new one present, deletes only the old value if both are present, and leaves the value alone if both are gone (it may have been a local member removed in the meantime; an owned one is re-added by the next run). Any other server error is a failure. Each operation is bounded by `network_timeout`. On `SIGTERM`, `SIGINT`, or `run_timeout`, Dolly stops before the next operation, reports the rest as not run, and still writes `cn=status` and releases the lock.

A real run prints the plan (as `--dry-run` does) and then the result:

```text
Result: 41 applied, 2 already in place, 3 skipped because an earlier step failed, 1 failed

Failed (1)
  step 12 cn=hpc-users,ou=group,dc=local: add member uid=jdoe,ou=people,dc=local
    LDAP Result Code 65 "Object Class Violation": ...

Skipped (3)
  step 13 cn=hpc-users,ou=group,dc=local: add memberUid jdoe
    needs step 12, which failed (pair:...)

Created groups (1)
  lab (3 members)

Changed groups (2)
  hpc-users +2 -1: +asmith +bwong -cdavis
  staff +0 -0 (1 renamed)
```

`--debug` also prints one line per applied operation to stderr (`debug: step 7 applied: ...`).

### Ownership records

Dolly records what it manages in the target LDAP under `state_base`, using only the standard core schema, so no schema changes are needed:

```text
ou=dolly,dc=local
├── ou=users
│   └── cn=<objectGUID>   objectClass: organizationalRole
│                         seeAlso: uid=jdoe,ou=people,dc=local
├── ou=groups
│   └── cn=<objectGUID>   objectClass: organizationalRole
│                         seeAlso: cn=hpc-users,ou=group,dc=local
│                         roleOccupant: uid=jdoe,ou=people,dc=local   (one per member Dolly added, always a DN)
├── ou=upg                                                               (only with upg.from, see "User private groups")
│   └── cn=<objectGUID>   like ou=groups, for the groups in upg_base
├── cn=lock                                                              (only while a run is active)
└── cn=status             last successful run, current failure, last notification
```

Dolly creates `state_base` and its children if they're missing (`state_base` needs an `ou=` or `cn=` RDN for that; otherwise create it by hand). A real run also creates a missing `users_base`, `groups_base`, or `upg_base` as an `organizationalUnit`, if its RDN is `ou=`; with any other RDN the run stops with a clear error, and you create it by hand. Dolly never creates parent entries: the parent of each base must exist. A real run creates `state_base` (and any base it lies inside) before it takes the run lock, because the lock and `cn=status` live there; it creates the other missing bases right after it takes the lock, parents first, so a failure to create one is recorded in `cn=status` and mailed like any failed run. Another host creating one at the same moment is fine. A groups-only run creates `users_base` too, so members can be added once their entries appear there. In a dry run a missing base reads as empty, so `--dry-run` works before the first real run and shows the bases a real run would create under "Containers", parents first. A base that exists but that `target.bind_dn` can't see (OpenLDAP answers `noSuchObject` without a `disclose` ACL) also reads as empty; a real run never plans from that. After the read it aborts, before any change, with `base groups_base ... is missing or not readable by target.bind_dn` (recorded in `cn=status` and mailed like any failure), because planning from an empty base would claim every AD member as Dolly-owned and later remove local members. User records also keep small `description` key=value notes: `missing-since`, an RFC 3339 UTC timestamp (for example `2026-09-21T19:00:00Z`) recording when a user went missing from AD; `saved-shell`, the shell to restore after a disabled account is re-enabled; and `renaming-from=<old DN>`, present only while a rename is in progress (see below).

The rules:

- A user in the AD group but not in the target group is added and recorded as Dolly-owned.
- A Dolly-owned member who left the AD group, or was deleted from AD, is removed from the target group and from the record.
- A member who is already in the target group without a record was added locally. Dolly never removes that member, even if the same user is also in the AD group. One race: a member that a local admin adds between Dolly's read and its write can end up Dolly-owned, because Dolly writes the ownership record before the member value. The window is one run.
- A member value removed by hand on the target is re-added on the next run only if Dolly owns that membership (the group's record lists it in `roleOccupant`, because it came from AD) and the AD group still lists the user: for Dolly-owned members, AD wins. A local member removed by hand is never re-added as a repair; that's the admin's business. Known consequence: a local member who is *also* in the AD group, once removed by hand, comes back as a Dolly-owned member, because Dolly can't tell that from a new AD membership without keeping extra state.
- A target user or group with the same `uid` or `cn` as an AD entry but no ownership record is a conflict. Dolly logs an error and leaves it untouched; a conflict user can still be added as a group member by DN, since that doesn't require an owned user entry.
- When two AD users map to the same `uid`, the winner is chosen in order: the current owner (an ownership record already points at this AD user), then any entry with an ownership record, then an in-scope entry, then the lowest DN. The other user is a warning, nothing more.
- A user or group renamed in AD (same `objectGUID`) is renamed in place, and its `member` and `memberUid` values are updated in every group. The record gets a `renaming-from=<old DN>` note first; only then does Dolly perform the `modrdn` and fix up `member`, `memberUid`, `seeAlso`, and `roleOccupant` values; the note is removed last. A crash mid-rename is recoverable from the note alone. Renames happen in place — Dolly never moves an entry to a different parent. An owned entry found somewhere other than directly under its configured base is reported as a conflict, not moved.
- A user who is gone from AD (deleted, moved out of scope, filtered out, or missing the attribute `uid` is mapped from) loses all Dolly-owned memberships right away. The user entry is deleted only when `prune_users` is on and the user has been gone for `prune_after_days`. At that point Dolly also removes the user from groups where they were added locally, so no group points at a user that no longer exists. A user who still has a uid but lost another `required` attribute (for example `uidNumber`) counts as gone for its user entry (the prune clock starts), but keeps its memberships.
- A group deleted from AD loses its Dolly-owned members and its ownership record. The group itself stays. (A UPG made from a user keeps its record while the user's record exists; see "User private groups".)
- Ownership records always name members by DN in `roleOccupant`, built as `<rdn>=<uid>,<users_base>`, even when groups use `memberUid` only. With `memberUid` only, that DN is just an identifier: the user entry must exist somewhere under `users_base` with that uid (see below), but not necessarily at that DN.
- With `member` in the membership list (`groupOfNames`), a new AD group with no resolvable members isn't created until it has one, because `groupOfNames` needs at least one `member`. With `memberUid` only, `posixGroup` may be empty, so the group is created right away.
- With `member` in the membership list, if removing Dolly-owned members would leave a group with no members at all, Dolly adds the `empty_group_member` placeholder instead of breaking the `groupOfNames` schema. It removes the placeholder once the group has a real member again.
- A disabled AD account (`userAccountControl` bit `0x2`) keeps its user entry, but Dolly removes it from every group where it's Dolly-owned and sets `loginShell` to `disabled_shell`, because an SSH key would otherwise still work. Local memberships are untouched. When the account is re-enabled, Dolly restores the saved shell only if `loginShell` is still `disabled_shell`; if an admin changed it in the meantime, the admin's value stays and the `saved-shell` note is dropped. A user who is already disabled the first time Dolly creates them is created with `disabled_shell` directly, and their mapped shell is saved in the record for a later re-enable.
- Attributes in `create_only` are written when Dolly creates the user and never again, so a shell or home directory changed on the LDAP server stays changed. `disabled_shell` is the one exception.
- The AD primary group (`primaryGroupID`, usually Domain Users) is ignored, because AD doesn't list it in the group's `member` attribute.
- To be a group member, an AD user needs only the attribute its `uid` is mapped from. A user entry needs every attribute in `mapping.users.required` (`uid`, `uidNumber`, and `gidNumber` by default): a user missing one gets no entry and is counted once in the run summary and listed with `-v` (only in runs that sync users), but can still be a member. Groups need `name` and `gidNumber`. A group or a user without a uid is ignored everywhere, inside or outside the search bases, and an ignored child group isn't flattened into its parent either.
- A `uidNumber` or `gidNumber` Dolly would write must be an integer from 0 to 4294967294 (`uid_t` and `gid_t` are unsigned 32-bit, and 4294967295 is reserved as -1). An entry with any other value (for example an 11-digit university ID) is ignored, counted once in the summary and listed with `-v`, like one missing a required attribute.
- The users that are supposed to be added to a target group must exist on the target. This is always on; there is no setting for it. An AD user is added to a target group only if an entry with its uid exists under `users_base`, Dolly-owned or local (with `member` in the membership list: an entry at the member DN). A user created earlier in the same run counts; a user pruned in the same run doesn't, so a pruned user's former memberships are never re-added. If the user doesn't exist, Dolly skips that member. This matters most for groups-only replication, where Dolly creates no users: there, neither the AD users nor the target users need `uidNumber` (the lookup matches on `uid` only), and only the groups need `gidNumber`. Skipped members are not warnings and never trigger a notification: the run summary shows a single line, `members skipped: N not on the target (use --debug to list them)`, omitted when zero, and `--debug` prints one line per skipped (group, user) pair to stderr. N counts (group, user) pairs. In a run that syncs users, the line also breaks N down by why Dolly creates no entry for the AD user, most first: `members skipped: 34 not on the target, 30 of them have no uidNumber in AD (use --debug to list them)`. The cause is `no <attribute>` for missing required AD attributes (`no uidNumber and gidNumber` when both are missing) and `no valid uidNumber` or `no valid gidNumber` for an ID out of range (also when `upg.group_name` finds no group). The `--debug` line then ends with `; AD user has no uidNumber, so Dolly creates no entry`. A `--groups` run doesn't check user entries, so it shows no cause. A member whose entry exists on the target, local or made by hand, is still added even when AD lacks such an attribute. A skipped member is re-evaluated every run and added (and recorded as Dolly-owned) once its entry exists. A Dolly-owned member whose entry disappeared is left in place, neither re-added nor removed, until the user leaves the AD group.
- A member outside the configured search bases that matches the search filter and has a uid is followed. An out-of-scope user with every required attribute becomes a normal Dolly-managed user. An out-of-scope child group is only flattened into its parent and isn't created on the target.
- A member that exists in AD but matches neither `source.users_filter` nor `source.groups_filter` is skipped and counted as filtered in the summary, as if it were outside the search bases.
- Members that are neither users nor groups (computers, contacts, foreign security principals) are skipped.
- The spelling of `uid` is kept exactly as it is in AD, including uppercase letters.
- Duplicate `uidNumber` or `gidNumber` values, between AD entries or against local entries, don't block the run. They're listed as warnings in the run summary.
- A changed `uidNumber` or `gidNumber` is applied, and it's always reported, because file ownership depends on it.
- Values for ASCII-only attributes — `gecos`, `homeDirectory`, and `loginShell` — are transliterated to ASCII, because OpenLDAP rejects non-ASCII characters there.
- One bad entry doesn't stop the run. If the server rejects a change, Dolly logs it, carries on with the rest, reports it in the summary, and exits with code 1.

### Run lock

Before reading or writing anything else, Dolly creates `state_base` if it's missing (only `state_base` itself; the record containers come with the plan), then creates `cn=lock,<state_base>` with an LDAP add. The add is atomic, so only one host can hold the lock. The entry (an `organizationalRole`) records the host, PID, start time, and command as `description` values. If another run holds a fresh lock, Dolly prints one line to stderr and exits `0` without mail and without touching `cn=status`. Dolly deletes its lock when the run ends, even after an error or a `SIGTERM`/`SIGINT`, using a fresh short timeout, and only if the lock is still its own. `dolly sync` and `dolly adopt` take the lock; `--dry-run` doesn't. A run also aborts itself after `run_timeout`, which must be shorter than `lock_ttl`, so a live run never has its lock broken. The timeout and a signal also stop a run while it plans: the run records the failure in `cn=status`, sends the notification, and releases the lock, and it changes nothing.

If a run crashes and leaves the lock behind:

- A lock is treated as stale only when *both* its server `createTimestamp` and the holder's `started=` note are at least `lock_ttl` old by the local clock (a lock without a `started=` note is judged by `createTimestamp` alone), so one wrong clock can't break a live run's lock. If `createTimestamp` or the `started=` note is more than 5 minutes in the local future, the clocks disagree: Dolly refuses to judge the lock, leaves it alone, records the error naming the skew in `cn=status` as a failure (so it is mailed), and exits `1`; a future `started=` would otherwise keep the lock fresh forever. Keep the Dolly hosts and the LDAP server NTP-synced.
- The next run breaks a stale lock by first *renaming* it (`modrdn` to `cn=lock-stale-<short host>-<unix time>-<pid>`), which only one host can win, and then deleting the renamed entry and taking the lock (one retry). A host that loses the rename (the lock is gone, or the stale name already exists) treats the lock as held. If the entry it renamed turns out to be fresh (another host broke the stale lock and took a new one in between), it renames it back. Breaking a lock logs a warning and sends a notification.
- `dolly unlock` shows who holds the lock and since when (flagging clock skew), and removes it after confirmation. `dolly check` warns about a lock held longer than `lock_ttl` by its `createTimestamp`, or one with clock skew.

### Adopting an existing tree

A tree written by ad2openldap has no ownership records. Run `dolly adopt` once before the first sync. For every AD user and group that matches a target entry by `uid` or `cn`, it creates an ownership record (for user private groups, see "User private groups"). In each group it marks the members who are also in the AD group as Dolly-owned, and treats every other member as local.

Adopt reads the users base only with `sync_non_members: true`. Otherwise it claims the users found as members of the synced groups (by DN lookup). Adopt claims every AD user that it reads and that has a `uid`, even one missing `uidNumber` or `gidNumber` (or with an invalid one), so the following `dolly sync` can then treat those user entries as gone — pruning them if `prune_users` is enabled — instead of never claiming them at all. Such users stay group members until then, since a member needs only a uid. Groups still need to pass the full required-attribute check (`name` and `gidNumber`) to be adopted. Adopt flattens through every child group, the same way `sync` does, and counts disabled AD accounts as members when deciding which existing target members are Dolly-owned.

One caveat: a user removed from an AD group shortly before the adoption looks local, so Dolly will never remove them. Check `dolly adopt --dry-run -v` for surprises.

A second, intended difference from ad2openldap: users without a `gidNumber` (the old tool gave them 65534) get no user entry from `sync`, per the required-attributes rule, and members that only arrived through a child group without a `gidNumber` aren't members at all. Adopt still claims them, as above, so `dolly adopt --dry-run -v` lists them. On the first sync the members of such child groups lose their memberships (the guard may ask for `--force`), and with `prune_users` on, users without a `gidNumber` are deleted after `prune_after_days`, which removes their memberships too.

## Running it on a schedule

**systemd user timer (default)**

`dolly install` writes these units, so you normally don't create them by hand. This is the default, a full sync of users and groups:

```ini
# ~/.config/systemd/user/dolly.service
[Unit]
Description=Dolly AD to LDAP sync
After=network-online.target

[Service]
Type=oneshot
TimeoutStartSec=1h
ExecStart=%h/.local/bin/dolly sync

# ~/.config/systemd/user/dolly.timer
[Unit]
Description=Run Dolly every 15 minutes

[Timer]
OnCalendar=*:0/15
RandomizedDelaySec=60
Persistent=true

[Install]
WantedBy=timers.target
```

`TimeoutStartSec=1h` keeps a hung run from blocking the timer forever: it is above the default `run_timeout` (45m), and `dolly install` warns if the config's `run_timeout` isn't below it. systemd stops a timed-out service with `SIGTERM` (the default `KillMode`), which Dolly handles like `run_timeout`: it stops between operations, records `cn=status`, and releases the lock.

`dolly install --groups` (or `--users`) bakes the flag into the service, for example for a groups-only deployment, and `--config FILE` adds the config's absolute path (a relative path is made absolute), which also becomes the file `dolly install` creates from the template if it's missing. Without `--config` the service relies on the default lookup (`$XDG_CONFIG_HOME/dolly/dolly.yaml`), because its working directory isn't where you ran `dolly install`:

```bash
dolly install --groups
# dolly.service then has:
# ExecStart=%h/.local/bin/dolly sync --groups
dolly install --groups --config ~/targets/ldap-a.yaml
# ExecStart=%h/.local/bin/dolly sync --groups --config /home/svc-dolly/targets/ldap-a.yaml
```

`dolly install` prints the resulting `ExecStart=` line. Re-running it with different flags rewrites the service. It doesn't enable the timer; it ends with the next steps (edit the config, `dolly check`, `dolly sync --dry-run`, then):

```bash
systemctl --user enable --now dolly.timer
loginctl enable-linger "$USER"   # keep the timer running while you're logged out (may need an admin)
```

`dolly install` is safe to re-run. It never overwrites an existing config (it creates it with mode `0600`, in a `0700` directory), replaces the binary atomically (mode `0755`) only when it differs, and only rewrites the units when their content changed. It runs `systemctl --user daemon-reload` on every install, so a re-run after a failed reload fixes it. `dolly uninstall` stops and disables the timer (a timer that isn't loaded is fine), removes both units and reloads, removes `~/.local/bin/dolly`, and keeps the config and any secrets next to it. It also handles a few common gaps in a service account's environment:

- **`XDG_RUNTIME_DIR` is unset** (typical after `su -` or `sudo -iu`, where `systemctl --user` fails with "Failed to connect to bus"). If `/run/user/<uid>` exists, Dolly points `XDG_RUNTIME_DIR` and `DBUS_SESSION_BUS_ADDRESS` at it for its own `systemctl --user` calls. If it doesn't exist, the user has no session and no linger: Dolly still installs the binary, config, and units, then stops with exit `1` and tells you to run `loginctl enable-linger <user>` and `dolly install` again. Dolly never edits your shell startup files.
- **`~/.local/bin` is missing or not on `PATH`.** Dolly creates the directory and warns if it isn't on `PATH`. The timer doesn't care, because the unit uses the absolute path `%h/.local/bin/dolly`.
- **The login `$HOME` differs from the passwd home** (common on AD/SSSD hosts: the shell has `HOME=/home/<user>`, while the passwd entry and so the `systemd --user` manager use `/home/<DOMAIN>/<user>`). `$HOME` always wins: Dolly reads the manager's `HOME` and `XDG_CONFIG_HOME` with `systemctl --user show-environment`, keeps the binary, config, and units under the shell's `$HOME` as usual, and registers the units with `systemctl --user link`, so systemd puts symlinks in its own unit directory (Dolly writes nothing there itself). Because the manager would expand `%h` to its own home, `ExecStart` then uses the absolute binary path and has `--config` (unless the manager's own default lookup already finds the config) (the default config's absolute path if you gave none), and `dolly install` prints a note explaining this. An existing regular `dolly.service` or `dolly.timer` in the manager's directory is left alone with a warning. `dolly uninstall` removes those links only when they point at Dolly's files. If `show-environment` fails, Dolly assumes the manager uses `$HOME`.
- **Not Linux.** Without systemd (for example macOS), Dolly installs the binary and config, skips the units, and says so.

## Notifications

With `on: changes`, Dolly mails when a run made changes. Failures are always reported, whichever setting you choose. Dolly sends at most **one email per run**, in plain text. It's a summary of everything that happened: a short header (host, command, start and end time, outcome, and why this mail was sent), the failure if any, then the run's output exactly as the journal has it: the plan with its counts, adds, removals, renames, changed ID numbers, and warnings, the result with the created and changed groups and their members, and the errors. A hundred changed users is still one mail. A body longer than 2,000 lines is cut, with a note pointing at `journalctl --user -u dolly`.

Dolly keeps a `cn=status` entry (an `organizationalRole`) under `state_base` with the last successful run, the current failure, and when it last sent mail, as `description` key=value notes: `last-run`, `last-success`, `last-result` (a one-line count summary), `failure-since` and `failure` (only while a failure persists), `last-notified` (the last successful send), `failure-notified` (when the last failure mail was sent, with a short hash of the failure it reported; only while a failure persists), `notify-error` (the last failed send, cleared by a successful one), and `warnings-hash` (see below). Every real run that got the lock writes it (except a `sync --only-groups` test run, see "Testing with a few groups"), whether it succeeded, failed to read, tripped the guard, had per-entry errors, or was stopped.

Each run that got the lock decides from those notes, before writing them, whether to mail:

- **Failures, whatever `on` says.** A read error, a tripped guard, a rejected operation, and a stop by signal or `run_timeout` are failures. Dolly mails when a failure first appears (or when it was never mailed, for example because the send failed), then a reminder at most every `remind_every` (by `failure-notified`) while it persists, and one "recovered" mail when a run succeeds again. So an AD outage overnight is two or three mails, not 96. While a failure persists, a *different* failure (its text differs from the failure last mailed, ignoring counts, timestamps, and durations) is mailed right away as "failure changed" (at most once an hour, or once per `remind_every` if that is shorter, so a failure flapping between two texts can't mail every run), and only failure mails reset the reminder clock, so a changes or warnings mail sent during the failure doesn't postpone the reminder.
- **A broken stale lock** (see "Run lock") is mailed, even if the run then succeeds.
- **A changed pinned certificate** that verifies against the system CAs (Dolly updated `tls_fingerprint`; see "TLS certificates") is mailed too, whatever `on` says: subject `<host> dolly sync: a server certificate changed`. The run is still a success. A pinned side that Dolly switches to a `ca_file` is mailed one time, the same way (subject `<host> dolly sync: TLS trust changed`).
- **`on: changes`** also mails when the run applied at least one operation; **`on: always`** mails every run.
- **Warnings** (ignored entries, conflicts, duplicates, groups waiting for members; not changed ID numbers, which are changes) are mailed only when the list changes, whatever `on` says. Dolly stores a short hash of the list in `warnings-hash`, one note per run scope (`warnings-hash`, `warnings-hash-users`, `warnings-hash-groups`, `warnings-hash-adopt`), so alternating `--users` and `--groups` runs don't flip it. A run that failed before planning leaves the hash alone.
- A run that finds the lock held never mails, and neither does `--dry-run`. A run that can't reach the target at all can't read or write `cn=status`, so it isn't mailed either; it logs the error and exits `1` (watch the unit's result in systemd).

`last-notified`, `failure-notified`, and `warnings-hash` are updated only after a successful send, so a failed send is retried by the next run. A mail failure never changes the run's exit code or stops the run: Dolly logs it to stderr and records `notify-error`. Each SMTP step is bounded by `network_timeout`.

SMTP without authentication (plain relay, the usual campus relay on port 25) needs only `smtp_host`, `smtp_port`, `from`, and `to`: with no username Dolly never sends `AUTH`, with or without StartTLS. With a username it authenticates with `AUTH PLAIN`, only over TLS (StartTLS, or implicit TLS on port 465). StartTLS and implicit TLS verify the server's certificate against the system trust store; there is no way to skip verification. An empty `smtp_host` disables notifications.

## TLS certificates

Dolly verifies every LDAP server's certificate. A connection works in one of three ways:

- **System CAs:** the server's chain verifies against the system roots, with the host name. No setting is needed. This is the best case, and it is what a public CA gives you.
- **`ca_file`:** a PEM bundle of the CA (or chain) that signed the server's certificate, added to the system roots. Use it for a real private CA, such as an internal AD CA. Dolly then checks the chain, the expiry, and the host name as usual.
- **`tls_fingerprint`:** pin the server's own (leaf) certificate. It is a list of SHA-256 fingerprints of the certificate's DER bytes, written `sha256:AB:CD:...` or as plain hex, with or without colons, in any case. A leaf that matches one entry is accepted without CA, expiry, or host name checks, because the pin itself identifies the server. A leaf that matches no entry is accepted only if the chain verifies against the system roots with the host name, and then the pin is updated (see below). For a host name that a public CA can certify, a pin is no longer stronger than the system CAs. `source.tls_fingerprint` is a list because each DC has its own certificate: list one entry per DC (any DC may match any entry). Pinning suits self-signed certificates, or a CA you shouldn't trust, such as the demo certificate of the `osixia/openldap` image, whose CA has expired and whose CA private key is public.

`ca_file` and `tls_fingerprint` can't both be set on the same side.

**Automatic choice.** `dolly config` and `dolly fetch-cert --source/--target` fetch each chain without credentials and choose by themselves, per side (the source with all its DCs together, and the target). They ask no trust question. The choice is shown in the summary or in the change list (`source TLS: ...`, `target TLS: ...`):

1. **Every chain verifies against the system CAs** (full verification with the host name, using the intermediate certificates the server sent): Dolly writes no `ca_file` and no `tls_fingerprint`, and removes existing ones on that side. It prints `the certificates verify against the system CAs: no ca_file and no tls_fingerprint (both removed)`.
2. **Else, every leaf verifies against the system CAs plus the CA (non-leaf) certificates the servers sent:** Dolly writes those CA certificates as PEM to `source-ca.pem` or `target-ca.pem` beside the config file (mode `0644`, atomic; an existing file of that name is replaced), sets `ca_file` to that name, and removes `tls_fingerprint`. With several DCs, their CA certificates are merged into one `source-ca.pem` without duplicates, and every DC must verify against it. A renewed server certificate from the same CA then needs no change. If a server sends only an intermediate CA and not the root, Dolly follows the AIA `caIssuers` URL in the intermediate (`http://` or `https://`, DER or PEM, at most 64 KB) and adds the root it finds there, but only if it is a self-signed root (its own signature verifies) that signed the intermediate. Dolly never fetches an intermediate CA this way, because a signature proves only the key of the signer, not the rest of its certificate. `dolly fetch-cert` prints the subject and SHA-256 fingerprint of a root it found this way. Then a new intermediate CA from the same root also works without a change. If Dolly finds no root (no AIA URL, the URL can't be reached, or an AD `ldap:///` URL, which needs a bind), it says so, and the intermediate becomes the trust anchor for now. Each real run then tries again to add the root, also through AD's `ldap:///` URLs with the bind account, see "Pins switch to a CA file".
3. **Else** (a self-signed leaf, no CA sent, a name the certificate does not list, an expired certificate, and so on): Dolly pins the leaf certificates (`tls_fingerprint`, one entry per URL, in the same order as `source.urls`), removes `ca_file`, and prints why. A new server certificate then needs `dolly fetch-cert --source/--target` again, unless it verifies against the system CAs (see below).

The wizard tests the binds with the fetched leaf pins in cases 2 and 3, because the CA file is not written yet. Dolly never accepts a certificate at run time that does not verify against a trusted CA (system roots or `ca_file`) or match a pin, because the bind password goes over that TLS session. Case 2 trusts the CA the server sent at setup time. That is the same trust on first use as a pin, so compare the printed chain and fingerprints with the server over another channel, as described below.

**Pins update themselves.** In a real `dolly sync`, `adopt`, `unlock`, and `check`, when a server has `tls_fingerprint` and its leaf matches no pin, but the chain verifies against the system CAs (system roots only, with the host name), Dolly accepts the connection and updates the config file. It logs `dolly: <url>: certificate changed; it verifies against the system CAs, so tls_fingerprint was updated (new sha256:...)`. For the source, the pin at the same index as the URL in `source.urls` is replaced (if the two lists differ in length, the new fingerprint is added). For the target, the single pin is replaced. The edit keeps comments, key order, and the file mode, is atomic, and is validated by loading the config (restored on failure). If the write fails, that is only a warning (`dolly: warning: <url>: certificate changed; it verifies against the system CAs, so the run goes on, but updating tls_fingerprint in FILE failed: ...`) and the run goes on. In a real run the line goes to stderr (journald) and into the run's captured output, so it is in `cn=status` and in the mail. A changed pin is mailed whatever `notify.on` says (subject `<host> dolly sync: a server certificate changed`, reason `the TLS settings in the config were updated (a changed pinned certificate, or tls_fingerprint switched to ca_file)`), like a broken stale lock. The run itself is a success (exit `0`). With `--dry-run`, the connection is still accepted (so the dry run can read), but Dolly writes no file and sends no mail. It prints `dolly: warning: <url>: certificate changed; it verifies against the system CAs (new sha256:...). --dry-run writes nothing, so the next real run or dolly check updates tls_fingerprint`. Real `sync`, `adopt`, `unlock`, and `check` update the pin. A changed certificate that does not verify against the system CAs still fails: the error says the certificate matches no `tls_fingerprint` and does not verify against the system CAs, names the new fingerprint, and points to `dolly fetch-cert URL`. `dolly check` prints the same `tls_fingerprint was updated` line among its checks.

**Pins switch to a CA file.** Real `sync`, `adopt`, `unlock`, and `check` do this, a real `sync` or `adopt` only after it succeeded, when a side has `tls_fingerprint`, a leaf matches a pin, and the server also sends CA certificates that the leaf verifies against (with the host name) while the system CAs do not verify it, for example AD domain controllers with an internal AD CA. A real `sync` or `adopt` does it at the end, before it writes `cn=status` (not with `--only-groups`). Dolly trusts only certificates that it can authenticate:

1. It connects again to every URL of that side (no credentials) with a full TLS handshake that the pins must accept, so each server proves that it holds the private key of its pinned leaf. Each leaf must match a pin. If a URL can't be reached or its leaf matches no pin, nothing changes. Dolly logs `dolly: <side>: tls_fingerprint kept, the switch to ca_file failed (the next run tries again): ...`, and the next run tries again.
2. It takes the CA certificates that the servers sent and completes the chain to a self-signed root through the AIA `caIssuers` URLs: `http://` and `https://`, and also the `ldap:///` URLs that AD Certificate Services writes, which Dolly reads with the bind account of that side. Dolly uses a fetched certificate only if it is a self-signed root that signed the certificate below it.
3. Every leaf must verify against the result, with its host name. Then Dolly writes `source-ca.pem` or `target-ca.pem` beside the config (mode `0644`), sets `ca_file`, and removes `tls_fingerprint`. The edit keeps comments, is atomic, and is validated (both files are restored on failure).

Dolly then logs `dolly: warning: source: switched from tls_fingerprint to ca_file source-ca.pem (CA: <names>); renewed server certificates from this CA now work without a change`. If it found no root, the line also says that the file holds only the CA certificates that the servers sent, and the next runs try again (see below). In a real run the line goes into `cn=status` and the mail, which Dolly sends whatever `notify.on` says (subject `<host> dolly sync: TLS trust changed`). This happens one time only, because after the switch the side has no pins. A failed switch never fails the run. With `--dry-run`, Dolly writes nothing and prints `dolly: <url>: the server sent the CA certificates its certificate verifies against; the next real run or dolly check switches this side from tls_fingerprint to ca_file (--dry-run writes nothing)`.

A `source-ca.pem` or `target-ca.pem` that Dolly wrote beside the config (by `dolly fetch-cert`, `dolly config`, or the switch above) and that does not end in a self-signed root is completed the same way. Each real `sync`, `adopt`, `unlock`, and `check` (not `--dry-run`, not `--only-groups`) follows the AIA `caIssuers` URLs with the same rules (a self-signed root, its subject is the issuer, it signed the certificate below it, 64 KB). On success Dolly adds the root to the file (atomic, mode `0644`) and logs `dolly: warning: <side>: added the root CA <name> to ca_file <file> (it signed the CA certificate there); a new intermediate CA from this root now works without a change`. This is mailed one time, as above. After that the file ends in a root, so later runs do nothing and fetch nothing. A failure never fails the run. Because it would repeat on every scheduled run, Dolly shows the reason (`dolly: <side>: the ca_file has no root CA, and finding it failed (the next run tries again): ...`) only in `dolly check`, `dolly unlock`, and `sync`/`adopt --debug`. Dolly never changes a `ca_file` with another name, because you wrote it.

For an AD `ldap:///` URL, Dolly binds with the account of that side, so it connects only to the URLs in the config (never to a host named in a certificate), through the same verified TLS as a run (`ldaps://` or StartTLS, with the `ca_file` or pins of that side). It never sends the password over a target without TLS.

`dolly fetch-cert` shows what a server sends. It connects without verifying, sends no credentials, and prints each certificate's subject, issuer, validity (expired ones flagged), and SHA-256 fingerprint, then a line to paste into `dolly.yaml`:

```bash
dolly fetch-cert ldaps://dc01.example.edu            # port 636
dolly fetch-cert ldap://ldap.example.edu:389         # StartTLS
dolly fetch-cert ldaps://dc01.example.edu --out ~/.config/dolly/ad-ca.pem   # also save the chain as PEM, for ca_file
```

```text
Certificate chain sent by ldap://ldap.example.edu:389 (leaf first, not verified):

  [0] subject: CN=ldap.example.org,O=Example Inc.
      issuer:  CN=docker-light-baseimage
      valid:   2018-01-01T00:00:00Z to 2028-01-01T00:00:00Z
      sha256:  sha256:3A:9F:...:C2

  [1] subject: CN=docker-light-baseimage
      issuer:  CN=docker-light-baseimage
      valid:   2015-06-01T00:00:00Z to 2025-06-01T00:00:00Z EXPIRED
      sha256:  sha256:91:0B:...:7E

To pin the server's own certificate, set in dolly.yaml (instead of ca_file):
  tls_fingerprint: ["sha256:3A:9F:...:C2"]
```

With `--source URL` (once per DC) and `--target URL`, `dolly fetch-cert` writes the config instead: `--source` replaces `source.urls` with exactly the given URLs (in that order), and `--target` sets `target.url` and `target.start_tls` (`true` for `ldap://`, which the fetch used StartTLS on, `false` for `ldaps://`). For each side, it chooses system CAs, `ca_file`, or pins as described above, and sets or removes `ca_file` and `tls_fingerprint` to match. The config is found as usual (`--config`, `./dolly.yaml`, `$XDG_CONFIG_HOME/dolly/dolly.yaml`). Dolly shows the changes (old and new URLs, the TLS decision per side, the new pins or CA file, `start_tls` changes) and asks `Write these changes to <path>? [y/N]`; this is a write confirmation, not a trust question. Without a terminal it needs `--yes`. It edits the YAML in place, so comments and the other keys stay (blank lines are not kept), writes the file atomically with mode `0600` (or the stricter original mode), and validates the result, restoring the original file if it is invalid. If any fetch fails, nothing is written. It never prints passwords.

```bash
dolly fetch-cert --source ldaps://dc01.example.edu --source ldaps://dc02.example.edu --target ldap://ldap.example.edu:389
```

`--out` writes the chain as PEM with mode `0644` and never overwrites an existing file. A fingerprint fetched over the network is only as trustworthy as that network: compare it with the certificate on the server itself (for example `openssl x509 -in /path/to/cert.pem -noout -fingerprint -sha256` there) before you use it.

When a TLS connection fails certificate verification, in `dolly sync` and in `dolly check`, the error names the cause, the server's leaf fingerprint, and the `dolly fetch-cert URL` command to run. A pinned server whose certificate doesn't match says so and prints the fingerprint it sent.

`openssl` works too, if you prefer it:

```bash
openssl s_client -connect dc01.example.edu:636 -showcerts </dev/null 2>/dev/null \
  | awk '/BEGIN CERTIFICATE/,/END CERTIFICATE/' > ~/.config/dolly/ad-ca.pem
# For StartTLS on 389: openssl s_client -connect ldap.example.edu:389 -starttls ldap -showcerts
openssl x509 -in ~/.config/dolly/ad-ca.pem -noout -subject -issuer -fingerprint -sha256
```

Dolly never disables certificate verification: without a pin it verifies the chain against the system roots plus `ca_file`, and with a pin it accepts the pinned leaf, or a chain that verifies against the system roots with the host name.

## Permissions

- **AD:** a regular read-only service account is enough. Dolly never writes to AD.
- **Target LDAP:** the bind DN needs write access to `users_base`, `groups_base`, and `state_base` (and, for Dolly to create a missing base, to add entries under its parent), and ideally nothing else (a groups-only deployment needs only read access to `users_base`, plus add access on its parent if `users_base` is missing, since the first run creates it). It must also be able to read *every* entry under `groups_base` and `state_base`, and under `users_base` in runs that sync users. OpenLDAP's default `olcSizeLimit` (500, or 10000 in the ad2openldap config) truncates searches for any DN except the rootdn, so either bind as the rootdn or raise the limit for Dolly's DN with `olcLimits` on the database entry, for example `olcLimits: dn.exact="cn=dolly,dc=local" size=unlimited time=unlimited`. Dolly aborts on a truncated read, and `dolly check` tests for it. A `--groups` run never reads all of `users_base`, so a large `users_base` behind a hard limit is fine there.

## Building from source

```bash
git clone https://github.com/dirkpetersen/dolly.git
cd dolly
go build -o dolly ./cmd/dolly
go test ./...
```

Requires Go 1.22 or later to build (CI checks that the code still compiles and vets with 1.22). Release binaries are built with the latest stable Go, for its current `crypto/tls` and `crypto/x509` fixes. Built on [go-ldap/ldap](https://github.com/go-ldap/ldap).

## Releasing

CI (`.github/workflows/ci.yml`) runs `gofmt`, `go vet`, `go test -race`, and a GoReleaser config check on every push and pull request that touches Go code. An `integration` job starts an OpenLDAP service container (`osixia/openldap` with rfc2307bis) and runs `go test -tags integration ./...`, which tests the target writer (apply, run lock, `cn=status`) against it. To run those tests locally, point `DOLLY_IT_URL`, `DOLLY_IT_BIND_DN`, `DOLLY_IT_PASSWORD`, and `DOLLY_IT_BASE` at a scratch server (`DOLLY_IT_SCHEMA=rfc2307` for one with `nis.schema`); each test works in its own subtree and deletes it afterwards.

To cut a release, push a semver tag:

```bash
git tag -a v0.1.0 -m "v0.1.0"
git push origin v0.1.0
```

`.github/workflows/release.yml` then runs the tests and [GoReleaser](https://goreleaser.com), which publishes static binaries for Linux and macOS (amd64 and arm64), `checksums.txt`, and a changelog to the GitHub release. Each archive also contains `LICENSE`, `README.md`, and `dolly.yaml.template`. The release workflow uses the latest stable Go (`actions/setup-go` with `go-version: stable`), not the 1.22 minimum from `go.mod`. `dolly version` prints the tag, commit, build date, and Go version.

## Contributing

Issues and pull requests are welcome. Please include a dry-run output or a minimal LDIF example when reporting mapping bugs, with anything sensitive redacted. See [CONTRIBUTING.md](CONTRIBUTING.md) for how to set up a fork and how this project is developed with Claude Code.

## License

MIT. See [LICENSE](LICENSE).

---

*No sheep were harmed in the replication of this directory.*
