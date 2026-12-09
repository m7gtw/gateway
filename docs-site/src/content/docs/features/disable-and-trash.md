---
title: "Disable and trash"
description: "Disabling is the everyday, reversible action for managed keys, teams and console users: the object stops working at once and comes back unchanged when you en..."
---

Disabling is the everyday, reversible action for managed keys, teams and console users: the object stops working at once and comes back unchanged when you enable it.

- **Deleting stays a separate action:** it revokes at once and keeps a tombstone for audit in the [recycle bin](/docs/features/access-control/).
- **Restore:** with `trash_restore`, an administrator can restore a tombstone within a retention window. A restored key always gets a **new** secret, so the old one never works again.

## How to turn it on

```yaml
features:
  identity_management: true
  reversible_disable: true   # off by default; disable/enable keys, teams and users
  recycle_bin: true          # the read-only tombstone list
  trash_restore: true        # off by default; requires recycle_bin and reversible_disable
trash:
  retention_days: 30         # 1 to 365; how long a tombstone can be restored
```

The three are operator flags and can be switched in the console. They need PostgreSQL.

### `reversible_disable` flag

| Field | Value |
| --- | --- |
| What it does | Disable and enable as the reversible action for managed keys, teams and console users: a disabled key, or every key of a disabled team, stops authenticating at once and works again with the same secret when enabled; delete stays the separate tombstone action |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | The [disable and enable routes](#disable-and-enable) and the console's **Disable** / **Enable** actions work |
| When off | The disable and enable routes answer `404 feature_disabled`; a key or team that is already disabled stays refused at authentication until it is enabled again |
| Requires | `identity_management` (startup stops with `reversible_disable requires identity_management`) and PostgreSQL |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/reversible_disable` when `feature_management` is on |

```yaml
features:
  identity_management: true
  reversible_disable: true
```

### `recycle_bin` flag

| Field | Value |
| --- | --- |
| What it does | Browses the read-only tombstones of deleted keys, teams and workloads, with who deleted them |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | **Settings → Recycle bin** and `GET /api/v1/admin/recycle-bin` list the tombstones |
| When off | `GET /api/v1/admin/recycle-bin` and restore answer `404 feature_disabled`; tombstones stay stored for audit |
| Requires | `identity_management` and `ui` (startup stops with `recycle_bin requires identity_management and ui`) and PostgreSQL |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/recycle_bin` when `feature_management` is on |

```yaml
features:
  recycle_bin: true
```

### `trash_restore` flag

| Field | Value |
| --- | --- |
| What it does | Restores a deleted key or team, or a disabled user, from the recycle bin within `trash.retention_days`, for global admins and organization admins inside their organization; audited, and a restored key always gets a new secret |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | The recycle bin answers `"restore": true` and offers [Restore](#restore) |
| When off | The list answers `"restore": false` with no `restorable_until`, and `POST /api/v1/admin/recycle-bin/{kind}/{id}/restore` answers `404 feature_disabled` |
| Requires | `recycle_bin` and `reversible_disable` (startup stops with `trash_restore requires recycle_bin and reversible_disable`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/trash_restore` when `feature_management` is on |

```yaml
features:
  recycle_bin: true
  reversible_disable: true
  trash_restore: true
```

### Restore window

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `trash.retention_days` | `30` | 1 to 365 | How long after a delete or disable a tombstone can be restored; it stays for audit afterwards. Checked even with the flags off (`trash.retention_days must be 1 to 365`) |

## Disable and enable

| Object | Disable | Enable | While disabled |
| --- | --- | --- | --- |
| Managed key | `POST /api/v1/admin/keys/{id}/disable` | `POST .../keys/{id}/enable` | The key answers `401`; the same secret works again after enable |
| Team (console) | `POST /api/v1/admin/teams/{id}/disable` | `POST .../teams/{id}/enable` | None of its keys authenticate; nothing else changes |
| Console user | `DELETE /api/v1/admin/users/{id}` | `POST .../users/{id}/enable` | No token or session works; sessions issued before the disable stay invalid after enable |

- **In the console:** **Disable** / **Enable** in Virtual keys, **Disable team** / **Enable team** in Teams and **Enable** on a disabled console user.
- **Also refused elsewhere:** a disabled key or team is also refused for JWT inference and customer portal credentials.
- **Caches:** the replica that handles the change drops its cached key lookups at once; with the [managed key cache](/docs/features/managed-key-cache/) another replica may keep a verified entry until its window ends, as for any revocation.
- **Who:** key actions need `keys:manage` (team administrators for their teams, with membership delegation); teams need `teams:manage`; users need `users:manage`. An organization admin acts only inside its organization.
- **Audit:** `key.disable`, `key.enable`, `team.disable`, `team.enable` and `console_user.enable`, with the actor and the request ID.

### What cannot be enabled

| Case | Answer | What to do instead |
| --- | --- | --- |
| A revoked key | `409 key_state` | Nothing: revoke stays final |
| A YAML team | `409 yaml_owned` | Change it in YAML |
| A SCIM-managed user | `409 scim_managed` | It follows its identity provider |
| A user awaiting a JIT decision | `409 jit_pending` | Approve or reject it instead |

`POST /users/{id}/enable` itself has no window: disabling a user is the reversible action.

### Enable needs the disabling scope

A disable records the scope of its actor (`disabled_scope` on keys and teams):

| Scope | Recorded when the disable came from |
| --- | --- |
| `global` | A global administrator, an operator or the shared bearer |
| `organization` | An organization admin |
| `team` | A team administrator or a member with the delegated key action |

Enable needs an actor of at least that scope (`403 disabled_by_wider_scope` otherwise):

- A team administrator cannot enable a key that an organization or global administrator disabled.
- An organization admin cannot enable a key or team that a global administrator disabled.
- Each scope can undo its own disables and narrower ones.

Delete and restore do not undo it either: a key disabled by a wider scope than the restoring administrator is restored with its new secret but still disabled.

## Delete and the recycle bin

Delete is the tombstone action:

- a key is revoked and tombstoned;
- a team is tombstoned and its keys revoked;
- a user is disabled.

**Settings → Recycle bin** (`GET /api/v1/admin/recycle-bin`) lists the tombstones with who deleted them and the request ID. An organization admin sees only its organization's tombstones.

## Restore

With `trash_restore`, the list answers:

- `"restore": true`;
- `"trash": {"retention_days": 30}` (the effective `trash.retention_days`, also shown on the page);
- a `restorable_until` on each key, team or user still inside the window.

**Restore** (`POST /api/v1/admin/recycle-bin/{kind}/{id}/restore`) brings a tombstone back, with a result that depends on its kind:

| Kind | Result | Conditions |
| --- | --- | --- |
| `key` | The key is live again with a **new secret**, shown once (`no-store`). Every earlier credential is revoked, so the old secret never authenticates again; pending rotation schedules are cancelled and JWT bindings that named the key are disabled until bound again | The key's team must be live (`409 parent_deleted`). A key revoked before it was deleted stays revoked (`409 key_revoked`) |
| `team` | The team is live again. The keys revoked when it was deleted stay revoked and its workloads stay deleted: issue new keys | The organization must be live; the name must be free (`409 name_taken`) |
| `user` | The same as enable: sessions from before stay invalid | Only inside the window |

```json
POST /api/v1/admin/recycle-bin/key/vk_3f1c.../restore
200 {"key": {"id": "vk_3f1c...", "team": "team_7a...", ...}, "secret": "gw_..."}
```

- **Who:** a global admin, or an organization admin for its own organization (`recycle_bin:restore`). Team administrators, viewers and operators cannot restore. Another organization's tombstone answers `404`.
- **Outside the window** the answer is `409 restore_window_passed`; the tombstone stays for audit. Workloads cannot be restored.
- **Audit:** `key.restore`, `team.restore` and `console_user.enable`.

## Other objects

Aliases, providers, MCP servers and guardrails have a reversible off switch (`enabled: false` or `disabled`) and a delete; they are not part of the recycle bin.

## See also

- [Keys, teams and roles](/docs/features/access-control/) · [Key lifecycle](/docs/features/key-policy/) · [Organizations](/docs/features/organizations/)
