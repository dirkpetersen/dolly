# Group members only (the default)

By default, a run that syncs users gives an entry on the target only to the members of the groups you replicate. Dolly finds these users by DN, as members of the groups, and doesn't read an AD users base. This fits when you replicate one OU of groups, and the users live somewhere else in a large directory.

To give every valid user under a users base an entry, set `sync_non_members: true`. See [Syncing non-members](#syncing-non-members).

## Configuration

The default needs no users base:

```yaml
source:
  groups_base:
    - OU=Groups,DC=example,DC=edu
  groups_filter: (objectClass=group)
  users_filter: (&(objectClass=user)(objectCategory=person))
  sync_non_members: false
```

`source.users_base` is optional in this mode. Write it as a list of DNs, one `- DN` line each. It gives a bare `bind_dn` its domain. If it is empty, the domain comes from the first `groups_base` entry.

## Which users get an entry

A user gets an entry when all of these are true:

- It is a member of a synced shared group (`source.groups_base`). Nested groups are flattened first, so members of child groups count.
- It matches `source.users_filter`.
- It has every attribute in `mapping.users.required`.

These users do **not** get an entry:

- A user that is in no synced group.
- A user whose only group is a user private group of a separate UPG set (`upg.from`). UPG members do not count.

Nothing happens to a user that has no entry and is not a member.

## How Dolly finds the users

Dolly doesn't search any users base. It fetches each group member by DN, with base-scope lookups, several at a time. This is the same path that a `--groups` run uses. Each lookup must still match `source.users_filter` or `source.groups_filter`. A member that matches neither is skipped and counted as filtered. Because of this, members outside any users base get entries too.

On the target, a run that syncs users still reads all of `users_base`.

## Syncing non-members

Set `sync_non_members: true`, or run `dolly sync --sync-non-members` for one run:

```yaml
source:
  users_base:
    - OU=People,DC=example,DC=edu
  users_filter: (&(objectClass=user)(objectCategory=person))
  sync_non_members: true
```

Then Dolly reads every `users_base` entry (a paged search per base, results merged, an entry found under two bases counted once) and gives every valid user an entry, also if the user is in no group. `source.users_base` is required in this mode.

The old flag `--only-group-members` and the old key `source.users.only_group_members` were removed. Using them is an error, because this mode is now the default.

## Users that leave their groups

A Dolly-managed user that is no longer a member of a synced group is treated like a user that is gone from AD:

- It loses its Dolly-owned memberships at once.
- Its entry is deleted only by the usual prune rules: `sync.prune_users` and `sync.prune_after_days`.

This also applies when you change `sync_non_members` from `true` to `false`: users that are in no group lose their memberships, and their entries follow the prune rules.

## Guard

The [mass-deletion guard](../how-it-works/index.md#guard) checks that AD returned users. With `sync_non_members: false` it counts the users found through the groups. If no group member can get a user entry, the guard trips:

```text
no member of the synced groups can get a user entry (sync_non_members is false)
```

A run with zero groups trips the guard as always.

## Which runs it affects

- `dolly sync` and `dolly sync --users`: yes.
- `dolly sync --groups`: no. A groups-only run reads no users base anyway.
- `dolly adopt`: claims the users found as members of the synced groups (by DN lookup), the same users the following sync manages. It reads the users base only with `sync_non_members: true`.
- `dolly check`: with `sync_non_members: false`, an empty or failing search of the users base is a warning (`!`), not a failure. With no `users_base`, it prints `users base: none set (source.users_base); users are found as members of the synced groups`.

## Summary line

The plan header has one more line, where N is the number of users that get or keep an entry:

```text
Users: only group members (N found by DN lookup)
```
