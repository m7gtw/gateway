---
title: "Organizations"
description: "An organization sits above teams: a business unit, a customer, a subsidiary. It defines a model ceiling that applies to every key of every one of its teams,..."
---

An organization sits above teams: a business unit, a customer, a subsidiary. It defines a **model ceiling** that applies to every key of every one of its teams, and it lets you filter usage and cost by organization.

**Every team belongs to exactly one organization.** `org_default` exists from installation, cannot be deleted, and receives the teams that do not yet have another one.

## How to enable it

```yaml
features:
  team_management: true
  organizations: true            # boot
  organization_management: true  # edit through the console and the API
organizations:
  - id: platform-org             # lowercase, no "_"
    name: Platform
    allowed_models: [chat-default]
    teams: [platform]
```

### Organization parameters

At most 200 organizations can be declared in the YAML.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `organizations[].id` | required | Unique lower-case identifier, 2–64 characters of letters, digits and `-` (no `_`), starting with a letter | The ID that teams, plans, quota and rate policies name |
| `organizations[].name` | required | Display name, 1–80 characters without control characters and without leading or trailing spaces | The name shown in the console and reports |
| `organizations[].allowed_models` | omitted: no ceiling | Up to 200 unique aliases or `group:<id>` references; `*` is refused; `[]` blocks all models | The models the organization's keys may ever use ([model ceiling](#model-ceiling)) |
| `organizations[].teams` | empty | Team IDs; a team belongs to one organization only | The teams that belong to the organization; they are reassigned to it at every boot |
| `organizations[].jit_email_domains` | empty | Up to 50 unique lowercase domains; needs `organization_admins` | Routes new JIT users to the organization ([JIT routing](#jit-routing)) |
| `organizations[].model_aliases` | empty | Needs `organization_model_aliases` | Client names only the organization's keys resolve ([organization aliases](/docs/features/organization-admins/#organization_model_aliases-flag)) |

`organization_management` lets global administrators create and rename organizations, set their model ceiling and move teams between them from the console and the API.

Organizations declared in the YAML are read-only in the console and the API (`409 organization_declared`), and the teams listed in them cannot be moved through the console.

**If the gateway does not start.** The YAML is checked at startup, and these are the messages it stops with:

- `organizations declared in YAML require the organizations flag`;
- `organizations requires team_management`;
- `organization_management requires organizations and ui`;
- `at most 200 organizations can be declared`;
- `organization id "<id>" must be unique, lowercase, without underscore`;
- `organization <id> name must be 1-80 printable characters`;
- `organization allowed_models supports at most 200 entries`;
- `organization <id>: jit_email_domains requires organization_admins`;
- `team <team> is declared in organizations <a> and <b>; a team belongs to one`.

### `organizations` flag

| Field | Value |
| --- | --- |
| What it does | Puts organizations above teams: every team belongs to one (`org_default` unless another is set) and an organization model ceiling applies on every request |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Every team belongs to exactly one organization; the [model ceiling](#model-ceiling) applies on every request; each request records the organization its team was in when it was admitted, and usage, logs and cost can be filtered by organization |
| When off | No organization ceiling applies and requests are recorded with no organization; the organization routes answer `404 feature_disabled`; an `organizations` block in the YAML stops startup |
| Requires | `team_management` and PostgreSQL (without storage the organization routes answer `503 storage_unavailable`) |
| Change it | YAML, restart only (startup flag) |

```yaml
features:
  team_management: true
  organizations: true
```

### `organization_management` flag

| Field | Value |
| --- | --- |
| What it does | Lets global administrators create, rename and set the model ceiling of organizations and move teams between them from the API and the console |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | `POST /api/v1/admin/organizations`, `PUT` and `DELETE /api/v1/admin/organizations/{id}` and `PUT /api/v1/admin/teams/{id}/organization` accept writes, and `organization_id` can be named when a team is created |
| When off | Organizations are still listed, but writes answer `404 feature_disabled` and `organization_id` on team creation answers `400 invalid_team`; organizations come from the YAML only |
| Requires | `organizations` and `ui` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/organization_management` when `feature_management` is on |

```yaml
features:
  organizations: true
  organization_management: true
```

## Model ceiling

- `allowed_models` accepts aliases and access groups (`group:<id>`). `*` is not accepted.
- A ceiling entry may be a `prefix/*` alias (a model declared with a `prefix/*` ID, which serves any model under the prefix). A key keeps what both it and the ceiling allow, the narrower of the two. The result is never wider than the ceiling:
  - under a ceiling of `groq/*`, a key that names `groq/llama` keeps `groq/llama`, a key with `*` or `groq/*` keeps `groq/*`, and a key that names only models outside the prefix keeps none;
  - under a ceiling of `groq/llama`, a key with `groq/*` keeps `groq/llama` alone.
- Without `allowed_models`, there is no ceiling. An empty list blocks all models.
- The ceiling applies **on every request**, after the key, the groups and the team policy. Removing a model from the ceiling, or moving the team to another organization, takes effect on the next call.
- A new key that names a model outside its team's organization ceiling is refused with `403 outside_organization_policy`, and the message lists what is outside, for every role. `*` and wildcard entries stay allowed: they mean whatever the organization allows, narrowed on each request.
- Only the global admin defines the ceiling.

## When a team moves

A team keeps its ID, its keys and its configuration when a global administrator moves it to another organization.

What it recorded stays where it was recorded: a request, its spend, its capture and spans, a session, a trace, an evaluation result, a comment and an experiment run belong to the organization they ran in, and nothing is rewritten by the move.

### Spend stays with the former organization

- Every request is recorded with the organization its team was in when the request was admitted. That organization is read from the team on each request, never from a copy kept on the key: the first request after the move is recorded in, and charged to, the new organization.
- Every report counts a request for the organization it ran in: the totals of **Usage** and **Analytics**, the daily rollups, the cost report (`/valuation`), the budget charge comparison, the request log and its export, and the `organization` dimension and filter of the [usage query](/docs/features/analytics-experience/#any-grouping-the-structured-query).
- An organization's totals hold what was spent in it, by the teams it has now and by the teams that left; they never hold what a team spent before it arrived.
- A request recorded with no organization (written with `organizations` off) stays with its team and counts for the organization the team is in now.

| Who reads | `?team=` names the moved team | `?organization=` |
| --- | --- | --- |
| A team role of the team, and the administrators of its new organization | What the team recorded since the move, and its rows that record no organization | Its own organization only: what was recorded there |
| The former organization's administrator | What the team recorded in that organization, and nothing since | Its own organization only: its teams' rows and what the teams that left recorded there |
| The global administrator | The team in its current organization, as its own roles see it | The rows recorded in the organization named |

### Budgets

- An organization's budget, TPM and TPD (the [`tenant` subject](#budget-per-organization)) count what its teams spent while they were in it. The former organization's window keeps what the team spent there and is not freed: a move cannot be used to empty an exceeded budget. The new organization's window is not charged for the past and counts the team from the move on.
- The team's own budget, and those of its keys and users, do not look at the organization: they run across the move. A team at 90% of its monthly budget is still at 90% in its new organization.
- A realtime session is admitted once: one that was open when the team moved keeps recording and charging the organization of its admission until it ends.

### What the former organization's administrators read

With [organization admins](/docs/features/organization-admins/), the administrator of the former organization reads everything the team recorded in that organization, and nothing it records after leaving.

#### What they read

- Totals, rollup days, the cost report, the budget charge comparison and the request log (page and export).
- A request with its journey, trace and spans, and the [trace explorer](/docs/features/trace-explorer/).
- Captures and their content.
- Evaluation results, their revision history and scores, the statistics of one score and the agreement of two, experiment runs, comment threads.
- [Agent runs](/docs/features/agent-recognition/) with their steps.
- The [usage query](/docs/features/analytics-experience/#any-grouping-the-structured-query).
- Durable receipts.
- The team's and its keys' detail and savings.
- The team's alerts, also among the records of a trace.

#### How they read it

Through the organization recorded on each row, never through the team. Lists that are not narrowed to a team include it. To narrow to the team, name it:

| Where | How to name the team |
| --- | --- |
| The usage, log, durable receipt, agent run and detail routes | `?team=<team>` |
| Evaluation results, experiment runs (`/evals/runs`), scores (`/evals/scores`), evaluation captures (`/evals/captures`), score analytics, agreement and comment threads | `team_id` |
| The [trace explorer](/docs/features/trace-explorer/) | A `team:<team>` term |
| The usage query | A `team` filter |

A team that was never in the organization answers with nothing; a team the session may not name is refused (`403` or `404`), not answered empty.

#### Where each row belongs

Every row records the organization it was written in, when it is written:

| Row | Organization it records |
| --- | --- |
| A request log row, a span, a score, an experiment run | The one the request or the run was admitted under |
| A content capture, an evaluation capture, a durable receipt, a quota reservation, an agent step | The one of their request |
| A comment, a review queue item | The team's organization when it was written (or, for a global administrator writing about what the team recorded before it moved, the organization that recorded the target) |
| A mention | Its comment's |

The decision never compares two clocks, so a request ID or a session the client sends again after the move cannot carry a row to the other side.

A row written with `organizations` off records no organization; its readers place it by the request log row nearest in time.

#### With the query language

The request log's `q`, its facets and a [saved view](/docs/features/query-language/) read the same rows as the list they narrow: the team the request names (`?team=<team>`, the form's team in the console) or, with `?organization=`, the whole organization, where `team:<team>` names the team that left.

Evaluation, span and text terms are resolved under that same scope, so a term never matches a row the list could not show. A saved view keeps the query, not the team: it is applied over the team the screen has selected. On the routes that take `?organization=`, the administrator's own organization shows the team in the by-team ranking.

#### Which teams

`GET /api/v1/admin/config` lists them for the administrator as `former_teams` (`id`, the `name` the team had when it left, `left_at`). The console's team selector offers each as "<name> (left on <date>)" on:

- **Usage**, **Logs** and **Durable usage**;
- **Evals** (the "Recorded by team" selector over experiments, scores and captures, and the team of score analytics and agreement);
- **Traces**.

The team's detail answers with `status: left` and `left_at`, the usage it recorded there, and none of its configuration or its keys' (that is another organization's now). A key's detail and savings are read the same way when the key served requests recorded in the organization; a key the team got after it left answers `404`.

#### With which permissions

The ones the administrator already holds, under its [custom role](/docs/features/custom-roles/) ceiling if it has one: `analytics:read`, `logs:read`, `evals:read`, and for captured content the same [content permissions](/docs/features/access-control/) it has over its own teams (structure, sent view, reasoning, media, received view).

No new permission exists for this, and it is a read: the administrator cannot score, comment on, queue or replay what the team recorded, and cannot act on its alerts.

#### With feature plans

Rows belong to the organization they were recorded in, so that organization's own plan, as it is now, governs these reads ([`organization_plan_entitlements`](/docs/features/entitlements/#organization_plan_entitlements-flag)): the route's features must be in it.

- **No usable plan.** Without such a plan, with a disabled one, or with organization plans off, the path is closed and the administrator reads only its teams of now, each under its own plan.
- **Teams of now.** A team that is in the organization now is never opened by the organization's plan: left out by its own plan, it stays out.
- **The whole organization.** The organization is read whole (`?organization=`) only when, in addition, none of its teams of now is left out of the route by the team's plan.
- **Teams that left.** When one is, the plan of a team that stays does not close the path to a team that left: the lists still hold what each team that left recorded there (the teams of `former_teams`, at most 500), and such a team is still read by naming it.
- **A feature inside a route.** The same holds: a team of now without `evaluation_results` keeps its results out of every list, facet and query term, also through the organization, while the results a team that left recorded there stay.

#### What follows the team instead

Its configuration: datasets, evaluators, score configs, rules, queues, prompts, keys and policies move with it and are not the former organization's any more. See [targets after a team moves](/docs/features/evals/#targets-after-a-team-moves) for the team's own side.

### Alerts after a move

- **What a rule scans.** A team's [alert rule](/docs/features/alert-rules/) scans what the team recorded in the organization it is in now; an organization's rule scans what was recorded in that organization.
- **Where an alert belongs.** An alert of a team belongs to the organization the team was in when it last fired. The team's alert list shows the alerts raised in its current organization, and the former organization's administrators keep the ones raised there (to read, not to acknowledge or resolve).
- **Scheduled rule queries.** The query of a scheduled rule counts the rows of the rule's scope, and its evaluation and span terms are resolved under it: an organization's rule counts what a team that left recorded there, a team's rule what the team records in its organization of now.
- **Live evaluation rules.** The counters of a live evaluation rule (pending, done, failed) and its job list count the requests of the team's current organization.

### Audit of a move

A move writes three events with the same request ID, from the console and the API (actor: the administrator) and from a YAML declaration that takes a team from another organization (actor `system:config`):

| Action | Target | Shown to |
| --- | --- | --- |
| `team.organization` | the team | The new organization's administrators and the global audit view |
| `team.organization_leave` | the team | The former organization's administrators and the global audit view |
| `team.organization_move` | `<team>/<former organization>/<new organization>` | The global audit view only, so neither organization learns the other's ID |

## Daily rollups and the analytics store

The organization is part of the daily rollup key, so a day's rollup rows are split by organization. With an [analytics store](/docs/features/analytics-store/), the copied request log carries the organization too.

### A very large day

A day whose rebuild does not finish in one statement within a minute is rebuilt in slices:

- **Staged, never half a day.** Each slice is aggregated in its own transaction into a staging table, progress is kept between runs and across restarts (a cursor into the day), and the day's rollup rows and its marker are replaced together when the last slice is done, so no report ever reads half a day.
- **Slice width.** Slices start one hour wide; a slice that does not aggregate within a minute is halved, down to one second, and the width that worked is remembered for the day.
- **Queued at once.** A day known to need slices is not tried whole at every build: the periodic build and `POST /api/v1/admin/analytics/rollups/rebuild` queue it at once, and the background rebuild, which alternates between today and yesterday and the older days, stages it.
- **Failures.** A day whose build fails is left out for that run and the others go on.

The manual rebuild answers:

| Answer | When |
| --- | --- |
| `202` with `{"queued": true, "from", "to", "days"}` | Days were left to the background rebuild (a range that did not fit its two minutes, or a day built in slices) |
| `204` | The range was built |

A day asked for while its slices are being staged runs once more after that pass, so events written during it are counted. The log line `rollup_organization_rebuild` reports `staged_slices`, and `rollup_build_queued` a periodic build that ran out of its time.

Measured on one machine, a day of 240,000 requests:

| Build | Time |
| --- | --- |
| One statement | 0.5 s |
| 24 hour slices | 1.0 s |
| 96 quarter-hour slices | 3.3 s |

What remains unbounded is one second of requests that does not aggregate within a minute; the rebuild then reports that second and the day stays answered from the request log.

## Console and API

| Action | API | Console |
| --- | --- | --- |
| List | `GET /api/v1/admin/organizations` (admin, viewer) | **Organizations** |
| Create, rename, set the ceiling | `POST`, `PUT /api/v1/admin/organizations/{id}`, with version | Organization form |
| Delete | `DELETE …/{id}`; refused with active teams, for `org_default` and for organizations from the YAML | **Delete** |
| Move a team | `PUT /api/v1/admin/teams/{id}/organization`, with the team's version; refused (`409 team_has_organization_members`) while a member belongs to the current organization | Selector on the team |
| Route JIT users | `jit_email_domains` on create or update (with `organization_admins`), or in YAML | **JIT e-mail domains** in the organization form |
| Create a team in an organization | `POST /api/v1/admin/teams` with `organization_id` | — |
| Filter usage | `?organization=` in logs, log export, analytics and valuation | — |

The `organization` filter selects what was recorded in that organization ([when a team moves](#when-a-team-moves)).

- It does not combine with `team` for a global administrator and does not widen what a team session can see.
- An organization administrator may name its own organization, alone or with `team`.

Every change goes into the audit.

## Budget per organization

A budget, TPM or TPD for every key of an organization's teams uses the `tenant` subject of the [quota policies](/docs/features/quota-governance/#tenant-ceiling) with the organization ID, and a request rate the `tenant` subject of the [rate policies](/docs/features/rate-limits/).

The same `tenant` rate policy can carry `max_concurrent`: a ceiling on the requests all the organization's keys have in flight at once, in each replica ([concurrency caps](/docs/features/access-control/#concurrent-requests-per-key-team-and-organization)). Unset, the default, an organization has no concurrency ceiling.

```yaml
features:
  organizations: true
  concurrency_limits: true
rate_policies:
  - {id: acme-ceiling, subject: tenant, subject_id: acme, rpm: 6000, max_concurrent: 200}
```

Both are ceilings the global administrator sets; an organization admin reads them. The `organization` quota subject uses this organization's ID. All keys belonging to its teams use that organization for quota accounting. Each project belongs to one team and follows it on a move.

## JIT routing

With [`organization_admins`](/docs/features/organization-admins/#organization_admins-flag), an organization may list `jit_email_domains` (up to 50 lowercase domains, YAML or API).

- A new [JIT](/docs/features/jit-provisioning/) user whose verified e-mail has one of those domains joins that organization, so its [organization admin](/docs/features/organization-admins/) approves or rejects it.
- A domain listed by no organization, or by more than one, leaves the user gateway-wide for the global administrator.
- Omitting `jit_email_domains` on update keeps the stored list.

```yaml
organizations:
  - id: acme
    name: Acme
    jit_email_domains: [acme.example]
```

## Limits

- With `organization_admins`, the `org_admin` role administers one organization's teams, team-scoped users, keys and audit view; see [organization admins](/docs/features/organization-admins/). There is no per-organization viewer role, and ceilings stay with the global admin.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `PUT /api/v1/admin/organizations/{id}/model-aliases/{alias}` | Creates or replaces a console model alias of the organization |
| `DELETE /api/v1/admin/organizations/{id}/model-aliases/{alias}` | Deletes a console alias at its current version |
| `POST /api/v1/admin/organizations` | Creates a console organization; omit `allowed_models` for no ceiling |
| `DELETE /api/v1/admin/organizations/{id}` | Deletes an organization with no active teams; YAML organizations and `org_default` are refused |

## See also

- [Access control](/docs/features/access-control/).
- [Plans](/docs/features/entitlements/).


## Organization schema and ceilings

Organization display names follow the existing one-to-eighty Unicode code-point (Go rune) limit. The console preserves valid astral characters; the server remains authoritative for the boundary and reference checks.

Shared [parameter definitions](/docs/reference/parameter-registry/) do not generate an organization identity or grant its models. A missing model ceiling and an explicit empty allowlist retain their distinct semantics; team ownership and every additional authorization ceiling remain in force.


## Concurrent team links and organization deletion

Creating or moving a team locks its active target organization through the transaction, so a concurrent logical deletion cannot leave the team attached after the target disappears. A refused link preserves the prior tenant, version and audit state.

If stored team authority already references an inactive organization, inference fails closed with `organization_unavailable`; it does not become unrestricted. A global administrator can use the existing versioned team-organization selector to move the team to an active organization. An unknown declarative bootstrap team still resolves through `org_default`.

## Plan ceiling

Organizations can optionally receive a feature-plan ceiling under [`organization_plan_entitlements`](/docs/features/entitlements/#organization_plan_entitlements-flag), separate from their model ceiling. It intersects the team plan and never grants scopes, membership or model access; no assignment preserves team-only entitlement behavior. Assignments use the active organization ID and live team ownership. Manage source/version/revert in Plans & entitlements; see [plan enforcement](/docs/features/entitlements/#optional-organization-ceiling).

Removing a restrictive organization assignment restores an unrestricted layer and can grant rights. In a classified edition, that transition is checked for new licensed grants, including YAML removals and runtime boundary deactivation. It is not treated as an empty grant. Existing admitted operations and the instance security controls remain independent.
