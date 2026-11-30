# gidNumber from the user private group

`upg.group_name` tells Dolly to take a user's `gidNumber` from the user's *user private group* (UPG) in AD, instead of from the AD user object.

## Why this exists

Many sites give every user a private group. The group has the same name as the user, or a name that follows a rule (for example `u-jdoe`). The `gidNumber` of that group is the user's primary group on Unix hosts. On the target, the user's `gidNumber` must be the `gidNumber` of the UPG.

A common problem: an Enterprise IAM team owns the AD user objects. They do not fill in `gidNumber` on the users, or they set a placeholder. But the same team (or you) can create the UPG groups, for example `u-<username>`, each with its own `gidNumber`.

With `upg.group_name`, Dolly builds a correct target from this AD data. It finds the UPG by a naming rule and uses the group's `gidNumber` for the user.

## Configuration

The recommended setup: list the OU that holds the `u-*` groups as one more entry of `source.groups_base`, and add the `upg` section.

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

The settings `mapping.users.gid_from_upg.group_name` and `.when` moved to `upg.group_name` and `upg.when`. The old key is a config error that says so.

| Key | Meaning |
|---|---|
| `group_name` | Required. A Go template. The data are the user's AD attributes (first values). `.uid` is the user's mapped uid, which is the target uid (also when `uid` is mapped from `sAMAccountName`). The result is compared with the AD `name` of each group. A plain name without `{{ }}` is a config error. |
| `when` | `missing` (default) or `always`. Valid only with `group_name`. See below. |

The `mapping` section holds nothing about UPGs, so `dolly config` no longer loses these settings when it rewrites the mapping.

Keep `gidNumber` in `mapping.users.attributes`. It is the attribute Dolly writes on the target user entry. The UPG only supplies the value.

## `when`: missing or always

- **`missing`**: Dolly uses the group's `gidNumber` only when the AD user has no valid `gidNumber`. A valid `gidNumber` on the user always wins. "Not valid" means: no value, more than one value, or a value that is not an integer from 0 to 4294967294.
- **`always`**: the group's `gidNumber` wins whenever the group exists. A user without a group keeps its own value.

Precedence, for each user:

| `when` | First choice | Second choice |
|---|---|---|
| `missing` | valid `gidNumber` of the AD user | `gidNumber` of the UPG |
| `always` | `gidNumber` of the UPG | valid `gidNumber` of the AD user |

If neither gives a value, the user has no usable `gidNumber`. See [No group exists](#no-group-exists).

## Which groups are searched

Without `upg.from`, there is no separate set. The lookup uses the AD groups that Dolly already reads:

- they are in scope: under a `source.groups_base` entry and matching `source.groups_filter`
- the group mapping accepts them: they have every attribute in `mapping.groups.required`, and a mapped `gidNumber`

With `upg.from: ad` (see [User private groups](user-private-groups.md)), the lookup uses the groups of that separate set, and the shared groups are not used.

The value used is the group's mapped `gidNumber`, the same value its target group gets. So the UPG groups must be inside the groups search (add their OU to `source.groups_base`). They are also synced as target groups like any other group. Out-of-scope groups that Dolly finds only as members are not used.

## Matching is case-insensitive

Dolly renders `group_name` for the user and compares the result with the AD group `name` without regard to case. `U-JDoe` matches a template result of `u-jdoe`.

## Duplicates

If several AD groups have the same name, the first one by DN wins. Dolly lists each other group once as a `duplicate` warning:

```text
another AD group is also named "u-jdoe"; upg.group_name uses the first by DN, CN=u-jdoe,OU=Groups,...
```

This is the same rule as for duplicate uids.

## Out-of-range values

A UPG `gidNumber` that Dolly would use must be an integer from 0 to 4294967294, like any ID. If it is not, the user is ignored. It is counted once in the summary, and listed with `-v`:

```text
gets its gidNumber from AD group CN=u-jdoe,..., but gidNumber "4294967295" is not a valid ID
```

Dolly does not fall back to the user's own value in this case. A broken UPG stays visible.

## No group exists

- `when: missing`, user has no valid `gidNumber`, no group found: the user is ignored.
- `when: always`, user has a valid `gidNumber`, no group found: the user keeps its own value.
- `when: always`, user has no valid `gidNumber`, no group found: the user is ignored.

An ignored user is a user that lacks a required attribute. It gets no user entry. It is counted once in the summary, and with `-v` it is listed under "Warnings" as `ignored`, for example:

```text
has no gidNumber, and no AD group is named "u-jdoe" (upg.group_name)
```

The user stays a valid group member, as for any user without `gidNumber`.

## Which runs it affects

Only the `gidNumber` that Dolly writes on user entries changes. So `upg.group_name` matters only in runs that sync users: `dolly sync` and `dolly sync --users`. These runs always read the AD groups.

- A `--groups` run writes no user entries and is not affected.
- `dolly adopt` claims users by uid as before.

If a UPG's `gidNumber` changes, every user who takes it from that group gets the new value in the next run that syncs users. Dolly applies the change and reports it as an `id-changed` warning, as for any `gidNumber` change.

## The `--upg-prefix` flag

`dolly sync --upg-prefix u-` is a shortcut for one run. It equals the [configuration](#configuration) block above with `when: always`: `upg.group_name: 'u-{{ .uid }}'`, `upg.when: always`, and the source of `gidNumber` left out of `mapping.users.required`. The prefix is plain text: it must not be empty, and it must not contain `{{`. The first line of the output says `--upg-prefix u-: gidNumber from the AD group named u-<uid> (upg.group_name, when: always)`, with `; replaces upg.group_name of the config for this run` added if the config sets one. The config keys stay the documented way to set this up; use the flag to try a prefix with `--dry-run`, or for a one-off run.

## Config validation

- `upg.group_name` must be a Go template.
- `upg.when` must be `missing` or `always`, and is valid only with `upg.group_name`.
- With `upg.group_name`, `mapping.users.required` may leave out the source of `gidNumber`. Without it, the source must be listed.
- `mapping.users.required` must still list the source of `uid` and `uidNumber`.
- `gidNumber` must still be mapped.

## Summary line

A run that syncs users prints one line when the `gidNumber` of any user came from a UPG:

```text
gidNumber:   12 users take it from their UPG group (upg.group_name)
```

## Worked example

The AD data:

| AD object | Attributes |
|---|---|
| user `jdoe` | `uid: jdoe`, `uidNumber: 51234`, no `gidNumber` |
| user `asmith` | `uid: asmith`, `uidNumber: 51235`, `gidNumber: 100` (a placeholder from IAM) |
| user `nobody1` | `uid: nobody1`, `uidNumber: 51236`, no `gidNumber` |
| group `u-jdoe` | `gidNumber: 51234` |
| group `u-asmith` | `gidNumber: 51235` |

The config uses `upg.group_name: 'u-{{ .uid }}'` and `upg.when: missing`. The target entries after a sync:

- `uid=jdoe,ou=people,dc=local` with `uidNumber: 51234` and `gidNumber: 51234`. The user has no `gidNumber`, so Dolly takes it from `u-jdoe`.
- `uid=asmith,ou=people,dc=local` with `uidNumber: 51235` and `gidNumber: 100`. The user has a valid value, and `missing` lets it win.
- `nobody1` gets no entry. It is listed under "Warnings": `has no gidNumber, and no AD group is named "u-nobody1" (upg.group_name)`.
- `cn=u-jdoe,ou=group,dc=local` and `cn=u-asmith,ou=group,dc=local` are created as normal groups.
- The summary shows `gidNumber:   1 users take it from their UPG group (upg.group_name)`.

Now change to `upg.when: always`. In the next run, `asmith` gets `gidNumber: 51235` from `u-asmith`. Dolly reports the change as `id-changed`. If IAM later sets a placeholder `gidNumber` on every user, `when: always` keeps the UPG values for all users whose group exists. With `when: missing`, a user with a valid placeholder keeps the placeholder.

## Troubleshooting

- **A user has no entry, and the warning says "no AD group is named ...".** Check the rendered name in the message against the real group name in AD. Check that the group is under a `source.groups_base` entry, matches `source.groups_filter`, and has `name` and `gidNumber` set. A group that the group mapping ignores is not a UPG candidate.
- **The user has the wrong `gidNumber` with `when: missing`.** The user has a valid value of its own, and it wins. Use `when: always` if the group must win.
- **`gets its gidNumber from AD group ..., but ... is not a valid ID`.** Fix the `gidNumber` of the group in AD. It must be an integer from 0 to 4294967294.
- **A `duplicate` warning for a UPG name.** Two AD groups have the same name. Dolly uses the first by DN. Rename or remove the extra group.
- **Config error about `required`.** The source of `uid` and `uidNumber` must stay in `mapping.users.required`. Only the source of `gidNumber` may be left out.
- **No change in a `--groups` run.** This is correct. Only runs that sync users write `gidNumber`.
