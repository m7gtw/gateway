---
title: "Key owners and workloads"
description: "Every key can have an owner: a console user or a workload (agent, job, service) on the same team. That way, when a cost spike shows up or a key leaks:"
---

Every key can have an **owner**: a console user or a **workload** (agent, job, service) on the same team. That way, when a cost spike shows up or a key leaks:

- you know who is accountable for it;
- you can filter the logs by owner;
- if needed, you can revoke all of a workload's keys at once.

Flag: [`identity_ownership`](#identity_ownership-flag).

:::note[The owner does not change what the key can do]
Models, routes, team policy, RPM and cache still come from the key and team. [User and membership quotas](/docs/features/quota-governance/) use the key’s recorded user owner. The only access rule tied to the owner only takes away: a key whose owner is a deactivated user is refused.
:::

## How to turn it on

```yaml
features:
  identity_ownership: true   # requires identity_management, team_management, console_users, and PostgreSQL
workloads:
  - id: billing-batch        # declared IDs cannot start with wl_
    team: finance
    name: Billing batch
    responsible: usr_0123456789abcdef0123456789abcdef
keys:
  - id: billing-yaml
    team: finance
    owner: {kind: workload, id: billing-batch}
```

At most 1,000 workloads can be declared. Each key requires `keys[].team`. A project, when selected, must belong to that team. The project catalog allows up to 500 active projects. Disable a project to free a slot.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `workloads[].id` | required | Unique identifier of 2–64 characters: a lowercase letter, then lowercase letters, digits, `_` or `-`; declared IDs cannot start with `wl_`, which marks console-created workloads | The ID a key's `owner` names |
| `workloads[].team` | required | An existing team ID | The team that owns the workload; a declared workload cannot move to another team |
| `workloads[].name` | required | 2–128 bytes of UTF-8 on one line, without leading or trailing spaces | Display name |
| `workloads[].description` | empty | Up to 512 bytes | Shown with the workload |
| `workloads[].responsible` | empty | Optional `usr_…` ID of an existing console user | The console user answerable for the workload |
| `workloads[].disabled` | `false` | `true`, `false` | A deactivated workload keeps its keys working and accepts no new links. The workload objects of the API carry the same `disabled` beside `status` |
| `keys[].owner` | none | `{kind: user, id: usr_…}` or `{kind: workload, id: <workload>}` | The key's owner, recorded on every request |

You can turn the flag on without restarting, in **Settings & sources**. The gateway does not start if the YAML points to a user that does not exist or moves a declared workload to another team.

**If the gateway does not start.** The messages it stops with include:

- `identity_ownership requires identity_management, team_management and console_users`;
- `workloads exceed 1000 entries`;
- `invalid or duplicate workload "<id>"`;
- `workload "<id>" has invalid team`, `workload "<id>" has invalid name or description` or `workload "<id>" has invalid responsible user reference`;
- `key "<id>" has invalid owner`.

### `identity_ownership` flag

| Field | Value |
| --- | --- |
| What it does | Team workloads and explicit human or workload key owners, captured on each request |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Keys can have an owner, the **Workloads** screens and routes work, every usage event and durable receipt records the owner, and the logs and analytics filter and group by owner |
| When off | Owners stop being recorded and the screens are hidden, without deleting the links; the workload routes answer `404 feature_disabled`, and an `owner` on key creation answers `400 ownership_disabled` |
| Requires | `identity_management`, `team_management`, `console_users` and PostgreSQL |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/identity_ownership` when `feature_management` is on |

```yaml
features:
  identity_management: true
  team_management: true
  console_users: true
  identity_ownership: true
```

## How to use it

| What | API (`/api/v1/admin`) | Console |
| --- | --- | --- |
| List workloads, with their responsible user and owned key count | `GET /api/v1/admin/workloads` | **Workloads** |
| Read one workload with its recent keys and the YAML keys that reference it | `GET /api/v1/admin/workloads/{id}` | Workload detail |
| Create or edit a workload | `POST /api/v1/admin/workloads`, `PUT /api/v1/admin/workloads/{id}` with `version` | **Workloads** → Create / Edit |
| Delete a workload | `DELETE /api/v1/admin/workloads/{id}` (no active keys) | Delete |
| Revoke all of the workload's keys | `POST /api/v1/admin/workloads/{id}/revoke-keys` | Revoke keys |
| Owner of a new key | `owner` in `POST /keys` | key creation → Owner |
| Change the owner | `PUT /keys/{id}/owner` with `owner_version` | Owner action |
| Investigate usage | `GET /logs?owner=user:<id>` or `workload:<id>` (also as CSV); `GET /users/{id}/detail` | Request logs → Owner filter and column; user detail |

Workloads from the YAML show up in the console read-only; to change them, edit the YAML.

## Rules

- The workload must belong to the key's team and be active at the time it is linked. An owning user must be active and, if they have a team role, be a member of the key's team.
- Only the global admin assigns owners and manages workloads; the global viewer can read. `team_admin` issues keys without an owner.
- A **deactivated workload** keeps its keys working and accepts no new links. To cut off access, use **Revoke keys**.
- A **deactivated owning user** (from the console or through [SCIM](/docs/features/scim/)): their keys are refused for as long as it lasts. Reactivating the user does not undo a key revocation.
- The owner is recorded in every usage event and in the durable receipt. Changing the owner later does not rewrite the past.

## Limits

- Turning the flag off stops recording owners and hides the screens, without deleting the links.
- Saved views do not offer an owner grouping.
- Tag filters do not apply to the **Usage by owner** panel, which shows only the top 50 groups by requests.
- Video jobs use the owner of the request that queries the job, unless `video_job_owner` is on.

The sections below give the details.

### Usage by owner in analytics

The analytics query API groups by owner (`GET /api/v1/admin/analytics/query?group_by=owner`, also used by m7 ai) and by `owner_kind` (`user`, `workload`, or empty for no owner), and filters by both (`owner=workload:batch-jobs`, `owner_kind=user`).

**Usage → Consumers → Usage by owner** shows that breakdown on the Analytics screen:

- **Group** by owner, owner and model, or owner and team.
- **Narrow** to people, workloads or requests with no owner.
- **Filter** one exact owner (`user:usr_…` or `workload:…`, or **Filter** on a row).
- **Logs** opens the request logs of that owner for the same window.

It follows the screen's window and filters (team, model, provider, key, principal, operation, end user; tag filters do not apply to it, and the panel says so) and shows the top 50 groups by requests.

It reads the analytics query API, so the same rules apply:

- `analytics:read`, `usage_analytics` and `identity_ownership` are needed (the panel is hidden without it).
- Team-scoped roles and organization admins see only their teams.
- With plan entitlements, only teams whose plan includes `identity_ownership`.

Saved views do not offer an owner grouping.

### Owner of a video job

Video jobs use the owner of the request that queries the job, unless `video_job_owner` is on (off by default; requires `identity_ownership` and `quota_video`). With it on, a job:

- keeps the owner its key had when the job was created;
- shows it as `owner_kind`/`owner_id` (console: **Owner at creation**; hidden again when either flag is off);
- has its status reads and refreshes attributed to that owner, even if the key's owner changes before the job ends.

Jobs created without the flag keep the polling key's current owner.

#### `video_job_owner` flag

| Field | Value |
| --- | --- |
| What it does | Keeps the key owner of a video job from its creation and attributes the job's polls to it, even if the key's owner changes before the job ends |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | New jobs record `owner_kind`/`owner_id` at creation (console: **Owner at creation**), and their status reads and refreshes are attributed to that owner |
| When off | Video jobs use the owner of the request that queries the job, and the recorded owner is hidden |
| Requires | `identity_ownership` and [`quota_video`](/docs/features/quota-video/); without them startup stops with `video_job_owner requires identity_ownership and quota_video` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/video_job_owner` when `feature_management` is on |

```yaml
features:
  identity_ownership: true
  quota_video: true
  video_job_owner: true
```

## See also

- [Access control](/docs/features/access-control/).
- [Key rotation](/docs/features/key-rotation/).

## Owner schema and attribution

- An absent owner remains absent.
- When an owner object is supplied, its kind must be `user` or `workload` and its ID must satisfy the corresponding typed shape.
- Shared [parameter definitions](/docs/reference/parameter-registry/) publish only those compiled choices, with no invented owner default.
- Shape validation does not establish existence, team membership, active state or permission: existing authoritative transactional checks still decide those.
- Clearing an owner in the console represents outer absence, not another kind or an access grant.
