# 🐑 Dolly

> Hello, Dolly. Clones your Active Directory users and groups into OpenLDAP (or any LDAP server), one sheep at a time.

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

    In this example, what you type is in bold. Press Enter to accept a default in brackets.

    <pre><code>Creating /home/you/.config/dolly/dolly.yaml from the template.
    [1/7] Source servers (AD domain controllers)
    Server URLs, comma-separated (ldaps://host, or ldap://host for StartTLS): <b>ldaps://dc01.example.edu</b>
    Certificate chain sent by ldaps://dc01.example.edu (leaf first, not verified):
      [0] subject: CN=dc01.example.edu
      ...
      ✓ TLS: the certificates verify against the CA certificates the servers sent: ca_file source-ca.pem (1 certificates), tls_fingerprint removed
    [2/7] Source bind account
    Bind name (a DN, a UPN such as svc-dolly@example.edu, or a bare account name): <b>svc-dolly@example.edu</b>
    Password: <b>(type the password)</b>
      ✓ ldaps://dc01.example.edu: bind works
      ✓ bind as svc-dolly@example.edu works
    [3/7] Source search bases
    Groups base OUs (for example OU=Groups,DC=example,DC=edu; separate several with ;): <b>OU=Linux Groups,DC=example,DC=edu</b>
    Groups filter [(objectClass=group)]: <b></b>
      ✓ groups base OU=Linux Groups,DC=example,DC=edu returns entries
    Users base OUs (optional): leave empty unless you want to sync non-members (sync_non_members, --sync-non-members); group members are found by DN without it. Separate several with ;, - for none: <b></b>
    [4/7] Target server (OpenLDAP)
    Server URL (ldaps://host, or ldap://host for StartTLS): <b>ldaps://ldap.example.org</b>
    Certificate chain sent by ldaps://ldap.example.org (leaf first, not verified):
      ...
      ✓ TLS: the certificates verify against the system CAs: no ca_file and no tls_fingerprint (both removed)
    [5/7] Target bind account
    Bind DN (for example cn=admin,dc=example,dc=org): <b>cn=admin,dc=example,dc=org</b>
    Password: <b>(type the password)</b>
      ✓ bind as cn=admin,dc=example,dc=org works
    [6/7] Target bases
    users_base [ou=people,dc=example,dc=org]: <b></b>
      ✓ users_base ou=people,dc=example,dc=org exists
    groups_base [ou=group,dc=example,dc=org]: <b></b>
      ✓ groups_base ou=group,dc=example,dc=org exists
    state_base [ou=dolly,dc=example,dc=org]: <b></b>
      - state_base ou=dolly,dc=example,dc=org does not exist yet; the first real run creates it
    [7/7] Group schema and uid
      rfc2307bis: groupOfNames + posixGroup, members as member and memberUid
      rfc2307:    posixGroup only, members as memberUid
      server schema: posixGroup is STRUCTURAL (RFC 2307), so the default is rfc2307
    Group schema (rfc2307bis or rfc2307) [rfc2307]: <b></b>
    AD attribute the uid comes from (sAMAccountName or uid) [sAMAccountName]: <b></b>
    Summary
      source.urls:         ldaps://dc01.example.edu
      source TLS:          the certificates verify against the CA certificates the servers sent: ca_file source-ca.pem (1 certificates), tls_fingerprint removed
      ...
      target TLS:          the certificates verify against the system CAs: no ca_file and no tls_fingerprint (both removed)
      ...
    Write /home/you/.config/dolly/dolly.yaml? [y/N]: <b>y</b>
    Wrote /home/you/.config/dolly/dolly.yaml, /home/you/.config/dolly/ad.secret, and /home/you/.config/dolly/ldap.secret.
    Wrote /home/you/.config/dolly/source-ca.pem.
    Running dolly check:
    ...</code></pre>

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

## Who it's for

Dolly is for administrators who run Active Directory as the identity source of truth but need a standard LDAP tree — for Linux authentication, HPC clusters, or applications that speak LDAP but not AD's dialect. It's a modern, simplified replacement for [ad2openldap](https://github.com/dirkpetersen/ad2openldap), a 15-year-old Python tool of the same kind.

## Key guarantees

- **Native LDAP only.** Dolly talks to both AD and the target over the LDAP protocol. It never shells out to `ldapmodify` or `slapadd`, and it never writes LDIF files.
- **Local members are never touched.** Target groups can hold members added directly on the LDAP server. Dolly only adds and removes the members it manages itself; everything else is left alone.
- **Ownership lives in LDAP, not in a local file.** What Dolly manages is recorded in the target directory itself, so it survives a host rebuild and doesn't depend on local state.
- **No rebuilds.** Every run reads the full current state from AD and the target, then applies minimal, targeted adds, modifies, renames, and removals. Normal operation never wipes the target and starts over.
- **Users and groups only.** No computers, contacts, NIS netgroups, or automount maps, even though its predecessor exported some of those.

## What Dolly does not do

- **Passwords.** AD doesn't expose password hashes over LDAP, and that's a good thing. Point your target systems at AD or Kerberos for authentication, or use SASL pass-through.
- **Write back to AD.** Changes flow in one direction only.
- **Replicate arbitrary object types.** Users and groups only — not computers, GPOs, contacts, NIS netgroups, or automount maps.
- **Delete groups.** A group removed from AD loses its AD-sourced members, but the group itself stays on the target.

## Where to go next

- [Getting started](getting-started.md) — install Dolly, write a config, and run your first sync.
- [Configuration](configuration.md) — the full annotated config file and a reference for every key.
- [Commands](commands.md) — every subcommand, flag, and exit code.
- [How it works](how-it-works/index.md) — the run algorithm, ownership rules, and the run lock.
- [Operations](operations/adopting.md) — adopting an existing tree, scheduling, notifications, TLS, and permissions.
- [Development](development.md) — building from source and contributing.
