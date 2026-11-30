# Getting started

This page walks through installing Dolly, configuring it, and running your first sync. The short version is the [Quick start](index.md#quick-start) on the home page. The sections below give the same steps in more detail.

## Install

The quick start downloads a release binary with `curl`. Or install with Go:

```bash
go install github.com/dirkpetersen/dolly/cmd/dolly@latest
```

Or download a static binary by hand from the project's [GitHub Releases](https://github.com/dirkpetersen/dolly/releases). Releases are built for Linux and macOS, on amd64 and arm64, with no runtime dependencies. Each release archive also contains `LICENSE`, `README.md`, and `dolly.yaml.template`.

Dolly runs as a regular user by default and needs no root.

## Self-install

```bash
dolly install
```

This copies the binary to `~/.local/bin`, creates `$XDG_CONFIG_HOME/dolly/dolly.yaml` from the built-in template if one doesn't already exist, and writes the `systemd --user` units. For a groups-only deployment, use `dolly install --groups` instead, which bakes `--groups` into the unit's `ExecStart` (see [Groups-only deployments](configuration.md#groups-only-deployments)). Re-running `dolly install` is always safe: it never overwrites an existing config, replaces the binary only when it differs, and only rewrites the systemd units when their content has changed. It prints the next steps and doesn't enable the timer itself. See [Scheduling](operations/scheduling.md) for what the units look like and how to handle service-account environments.

## Quick start with `dolly config`

```bash
dolly config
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

`dolly config` asks for the AD and target servers, shows each server's certificate and decides the trust (system CAs, a CA file, or a pin), tests each bind right away, checks the bases, and asks for the group schema. The passwords go to `ad.secret` and `ldap.secret` next to the config (mode `0600`). Nothing is written until you confirm the summary, and then it runs `dolly check`. See [Commands](commands.md#dolly-config). Edit `notify` by hand afterwards.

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

## Edit the configuration

```bash
$EDITOR ~/.config/dolly/dolly.yaml
```

At minimum, fill in your AD source (URLs, bind DN, bind password, user and group bases and filters) and your target LDAP server (URL, bind DN, bind password, and the base DNs for users, groups, and Dolly's own state). Each bind password can be set inline (`bind_password`) or in a separate file (`bind_password_file`) — see [Passwords](configuration.md#passwords). If you use an inline password, run `chmod 600 ~/.config/dolly/dolly.yaml` so Dolly will run with it. See [Configuration](configuration.md) for the full annotated file and a reference table for every key.

## Check connectivity

```bash
dolly check
dolly check --groups   # for a groups-only deployment: a truncated users_base is a warning, not a failure
```

`dolly check` runs every check it can, even after one fails, and never writes to AD or the target. It prints a `✓`/`✗`/`!` line per check: the config (including password files), each AD domain controller and its search bases, the target's TLS/bind and containers (with a size-limit check for a truncated read — a sign that `olcSizeLimit` is too low for Dolly's bind DN), and SMTP if `notify` is configured (add `--send-test-mail` to actually send a test message). Fix anything it reports before syncing; see [Commands](commands.md#dolly-check).

## Adopt an existing tree

If you're migrating from [ad2openldap](https://github.com/dirkpetersen/ad2openldap) or otherwise already have a target tree with no Dolly ownership records, adopt it once before your first sync:

```bash
dolly adopt --dry-run -v
dolly adopt
```

See [Adopting an existing tree](operations/adopting.md) for what this does and its caveats. Skip this step if the target is empty or new.

## Dry run

```bash
dolly sync --dry-run -v
```

This prints the full plan (every add, modify, rename, and removal) without writing anything to the target. Without `-v`, it prints the summary, base creation, and one count line for the warnings. Review it before running for real, especially the first time.

## First sync

```bash
dolly sync
```

This syncs both users and groups (the default when neither `--users` nor `--groups` is given): it reads every in-scope user and group from AD, then applies the plan. Per-entry errors are logged and don't abort the run; see [How it works](how-it-works/index.md) for the full algorithm.

## Enable the timer

```bash
systemctl --user enable --now dolly.timer
loginctl enable-linger "$USER"   # keep the timer running while you're logged out
```

The timer runs `dolly sync` on a schedule (every 15 minutes by default). `loginctl enable-linger` keeps your systemd `--user` session alive across logouts, which a service account usually needs. See [Scheduling](operations/scheduling.md) for details, including what happens when `XDG_RUNTIME_DIR` isn't set.
