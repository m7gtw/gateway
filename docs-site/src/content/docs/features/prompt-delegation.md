---
title: "Delegate prompt authoring and publication"
description: "Give an existing team's named members explicit rights to author drafts, publish reviewed revisions or revert/delete prompts."
---

Give an existing team's named members explicit rights to author drafts, publish reviewed revisions or revert/delete prompts.

- Delegation does not create users, add team membership, change ownership or authorize inference.
- An optional custom role can narrow the delegated rights; it cannot supply a missing grant.
- Three flags, all `false` by default, open the boundary; a `prompt_delegations` list names the teams and their actions.

## Enable the boundary

The three new flags default to false:

| Flag | Purpose |
| --- | --- |
| [`prompt_scoped_write`](#prompt_scoped_write-flag) | Parent boundary for explicitly delegated scoped mutations |
| [`prompt_scoped_publish`](#prompt_scoped_publish-flag) | Additional switch for publication and publication-affecting withdrawal |
| [`prompt_delegation_management`](#prompt_delegation_management-flag) | Global-administrator policy management and staging |

What the flags rely on:

- The existing `prompt_registry`, `prompt_management`, `prompt_scoped_read` and named-user/granular/team-console foundations remain required.
- Publication requires the parent operational switch even for a publisher who has no authoring right.
- Management may stage policy while scoped mutation is off.
- No flag supplies a role or team permission.

```yaml
features:
  prompt_registry: true
  prompt_management: true
  prompt_scoped_read: true
  console_users: true
  granular_rbac: true
  prompt_scoped_write: true
  prompt_scoped_publish: true
  prompt_delegation_management: true
```

### `prompt_scoped_write` flag

| Field | Value |
| --- | --- |
| What it does | Opens the parent boundary for explicitly delegated scoped mutations: owner-team draft authoring and destructive prompt actions |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | A named `user` or `team_admin` of the owning team whose team holds the grant saves drafts (`prompts:write`) and reverts or deletes (`prompts:delete`). It never publishes implicitly |
| When off | A prompt write by a session that is not a global administrator answers `404 feature_disabled`. Global administrator workflows are not affected. Policy can still be staged with `prompt_delegation_management` |
| Requires | `prompt_management`, `prompt_scoped_read`, `console_users` and `granular_rbac`; an explicit team grant in `prompt_delegations`; with feature plans, the relevant rights of the team and applicable organization |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_scoped_write` when `feature_management` is on |

### `prompt_scoped_publish` flag

| Field | Value |
| --- | --- |
| What it does | Adds the switch for owner-team publication of existing revisions, and for publication-affecting withdrawal |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | A team member whose team holds `prompts:publish` selects an existing owned revision, numbered 1 or higher, as the publication |
| When off | The `prompts:publish` action is removed from every delegated team: members may still author and delete with their grants, but not publish or withdraw a publication |
| Requires | `prompt_scoped_write`; the `prompts:publish` grant; with feature plans, the publication right of the team and applicable organization |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_scoped_publish` when `feature_management` is on |

### `prompt_delegation_management` flag

| Field | Value |
| --- | --- |
| What it does | Lets global administrators manage and stage the prompt team delegation policy: override, version/base CAS, base adoption and revert |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | **Prompt authoring delegations** in the console and the write routes of `/api/v1/admin/prompt-delegations` accept changes, each audited |
| When off | `PUT`, `DELETE` and `adopt-base` on `/api/v1/admin/prompt-delegations` answer `404 feature_disabled`; `GET` still shows the policy to a global administrator. The admitted policy keeps applying |
| Requires | `prompt_management`, `console_users` and `granular_rbac`; the global administrator role |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_delegation_management` when `feature_management` is on |

## Declare the delegations

```yaml
prompt_delegations:
  - team: existing-generated-team-id
    actions: [prompts:write]
```

- Replace the example team ID with a real active team's generated ID.
- Omission is the empty list; empty actions grant nothing.
- At most 500 distinct teams and three unique known actions per row are supported.
- Unknown actions, duplicate rows/actions, malformed types and invalid references are refused.
- Selecting an endpoint does not provision a team or transfer ownership.

| Field | Default and supported bounds |
| --- | --- |
| `prompt_delegations` | Empty list; at most 500 distinct team rows, bounded to 256 KiB JSON |
| `team` | Required existing generated ID, 2–64 lowercase ASCII characters matching `[a-z][a-z0-9_-]{1,63}` |
| `actions` | Required array; empty grants nothing; at most 3 unique known actions, no wildcard or arbitrary route |

## Separate the actions

| Action | What it permits |
| --- | --- |
| `prompts:write` | Create an active owned draft or append a draft; leaves the existing publication unchanged |
| `prompts:publish` | Select an existing owned revision, numbered 1 or higher |
| `prompts:delete` | Explicit owned revert/delete; withdrawal of a publication additionally requires publish authority |

### What an author and a publisher cannot do

- An author cannot disable, resurrect or unpublish a template, reconcile operator YAML drift or turn a draft save into a deployment.
- Even an author who also has publication rights must use the separate publish operation.
- A publisher cannot edit content or create revision 0 implicitly.
- Deleted IDs retain history and ownership.

### Who can be a scoped writer

Supported scoped writer identities are existing user and team_admin named users in the active owner team.

- Every writer, including a team administrator, needs the explicit team grant.
- Team viewers and global viewers/operators do not inherit a writer.
- Organization membership alone grants none.
- Global administrator workflows remain available for recovery and deliberate operator changes.

### Plans, typed prompts and other limits

- When feature plans are active, team and applicable organization ceilings also need the relevant mutation/publication rights.
- Typed prompts retain the separate `prompt_json_schema` profile flag/right.
- A grant never bypasses a license, model policy or existing identity restriction.

## Console workflow

### For global administrators

In **Prompt registry**, global administrators use **Prompt authoring delegations**:

1. Choose **Add prompt team delegation**.
2. Enter the actual **Owner team ID** and select the individual action checkboxes.
3. Press **Save prompt delegations**, which replaces the complete override.

The declared and effective rows are shown separately. Two more operations exist, each separate and confirmed:

- **Revert prompt delegations** removes the override.
- **Adopt reviewed prompt YAML** reviews and admits a changed base.

### For scoped authors

Scoped authors choose only currently admitted owner-team IDs. Saving a draft, publishing a reviewed revision and deleting/reverting remain separate controls.

- Each entry returns optional `actions: {write, publish, delete}`; absent or malformed capability metadata is read only.
- Safe `prompt_author_teams` IDs do not grant a team inventory or content read.
- The console uses explicitly authorized prompt reads for content editing/history; action rights never silently grant content or inventory reads.
- Current per-owner permissions must enable each operation separately.
- Losing a right discards stale editing authority; a late response cannot restore it.

## YAML and overrides

The admitted declared policy is shared through an adopted base.

- Administrative changes require current version and base-fingerprint assertions, are audited and show their source.
- A console override, removing an override and adopting a reviewed YAML change are distinct operations.
- Drift or damaged authority denies scoped mutations until repaired; it never falls back to a more permissive policy.

### Adopt a changed YAML base

The first admitted base is persisted. After changing YAML:

1. Review the declared/effective policy and current fingerprints before adoption. A mismatch denies scoped writes.
2. Adopt the reviewed base.

If a proposed base cannot be adopted because its references are invalid:

1. Restore the last valid base.
2. Repair the affected references under ordinary administration.
3. Reapply/adopt the reviewed change.

There is no force-adoption bypass.

## Administrative API

| Endpoint | Operation |
| --- | --- |
| `GET /api/v1/admin/prompt-delegations` | Inspect declared/effective/override rows, source, current version/base, action catalog, limits, flags and separate write/publication/adoption capabilities |
| `PUT /api/v1/admin/prompt-delegations` | Replace the complete override |
| `DELETE /api/v1/admin/prompt-delegations` | Remove the override and restore the admitted declared policy |
| `POST /api/v1/admin/prompt-delegations/adopt-base` | Admit the reviewed declared base |

### How to write

- Every writer supplies current `version` and `expected_base_fingerprint` from GET.
- PUT additionally supplies `prompt_delegations`, the complete array of `{team, actions}` rows.
- Successful writers return 204; fetch a fresh catalog before another mutation.
- Never reuse an old global version after a publication or another configuration change.

**API access** provides runnable session/CSRF and curl examples that obtain live guards; the contract is in [OpenAPI](/docs/api/).

### Status codes

| Status | When |
| --- | --- |
| 400 | Malformed/unknown fields |
| 401/403 | Unauthorized callers |
| 404 | Disabled writers or missing overrides |
| 409 | Stale versions/base or unsafe publication transitions |
| 422 | Invalid references |
| 503 | Storage/synchronization failures |

A synchronization error after commit explicitly reports that the change was stored: reload before retrying. No response includes a credential or prompt content in this policy catalog.

### The catalog's access fields

| Field | Controls |
| --- | --- |
| `access.write` | Management/parent authoring |
| `access.publish` | Additionally, editing publication grants |
| `access.adopt` | Adoption; computed against the actual stored transition, including a base hidden by an override |

- A publication grant that is read only cannot be toggled, moved to another team or removed through the console.
- Unchanged publication grants can be preserved during a permitted author-only edit.
- The browser does not guess the `access.adopt` rights from visible rows.
- Every mutation is revalidated server-side.

## Protected operator bindings and concurrency

:::caution[Deployment prerequisite]
Replicas sharing this control/delegation database use the same boot `models` YAML and operator system-prompt bindings. Stop delegated mutations while rolling out a changed model base, finish the rollout on every replica, then resume them.
:::

Managed model changes use the shared transaction/version fence below. That fence does not attest another replica's different boot YAML; heterogeneous per-replica model catalogs are outside this validated profile.

### Pinned operator system prompts

- Draft-only append can coexist with a pinned operator system prompt because it leaves the publication unchanged.
- Scoped publication/revert/delete cannot invalidate an effective operator `system_prompt` reference, including a staged or disabled alias.
- Exact pinned revisions are never silently retargeted.
- Global administrators retain deliberate recovery/configuration workflows.

### Authority is checked under locks

Role, custom ceiling, membership, delegation, owner activity, plan and license are checked with current SQL authority under mutation locks.

- A writer waiting behind a revocation cannot commit an old grant.
- Foreign prompt identifiers remain404 before version/fingerprint diagnostics.
- Ordinary same-owner conflicts are409 and require review/reload.

### The shared version fence

Scoped availability changes also atomically advance the shared configuration version. A model writer admitted against the older publication receives its existing version conflict after waiting, rather than installing an obsolete pin. An unchanged-revision republish does not create that transition.

Audit records contain action, actor, requestID and version, never prompt text, variables or rendered content.

## Scope

Delegation implies no preview permission, provider execution, external registry synchronization or automatic injection. The published-prompt bearer and local-render contracts are the same with or without it.

## See also

See [prompt registry](/docs/features/prompt-registry/) for template/revision semantics, [custom permission ceilings](/docs/features/custom-roles/) for the additional named-user restriction, and [enforced system prompts](/docs/features/enforced-system-prompt/) for the operator policy boundary.
