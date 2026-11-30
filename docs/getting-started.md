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
