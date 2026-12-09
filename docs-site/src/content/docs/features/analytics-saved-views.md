---
title: "Saved analytics views and dashboards"
description: "A saved view keeps a set of analytics filters, a time range and up to eight dashboard widgets under your own console identity, so you can reopen the same sli..."
---

A saved view keeps a set of [analytics](/docs/features/analytics-experience/) filters, a time range and up to eight dashboard widgets under your own console identity, so you can reopen the same slice later or share it read-only with one team. Flag: `analytics_saved_views` (default `false`).

:::note[A view stores the question, not the answer]
A view holds no usage data. Whoever opens it, owner or team member, the console asks the ordinary analytics report again with that reader's own session, role, team scope and plan. Sharing a view therefore never shows anyone data they could not already see in **Usage**.
:::

## Enable it

```yaml
features:
  usage_analytics: true          # required
  analytics_saved_views: true    # saved views and dashboards
```

### `analytics_saved_views` flag

| Field | Value |
| --- | --- |
| What it does | Per-user saved analytics views and dashboards (filters, time range, up to eight widgets), optionally shared read-only with one team |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | **Observability → Usage** shows the **Saved views / Dashboards** panel and the `/api/v1/admin/analytics/views` routes answer; readers still see only their own authorized data |
| When off | The panel is hidden and the API answers `404 feature_disabled`; stored views are kept and show again when the flag is turned back on |
| Requires | `usage_analytics` and PostgreSQL (table `gateway_analytics_views`); without storage the API answers `503`. Operator control, not part of a team plan |
| Change it | YAML; at run time from the console (**Configuration → Features**) or `PUT /api/v1/admin/features/analytics_saved_views` when `feature_management` is on; applies on the next request |

There is no other setting. The bounds below are compiled; views are user data, not operator configuration, so they have no YAML form. The flag itself has the usual YAML, API and console parity.

## Use it in the console

**Observability → Usage** shows a **Saved views / Dashboards** panel under the filters.

1. Choose filters and a time range, then click **Apply analytics filters**. A view saves the *applied* filters, not the draft. For a team role, the team the console selects by default is not saved: each reader of the view gets its own default team, so a view shared with team B does not stay pinned to your first team. Choose a team explicitly to save it.
2. Click **Save as new view**. Give it a name (1–120 characters), an optional description (up to 500), and pick the sharing:
   - **Private (only you)**, the default.
   - **Read-only for team …**: team roles choose one of their own teams; global admins and viewers type a team ID.
3. Edit the widgets (1–8). Each has a title, a measure, a grouping and a chart:

| Field | Values |
| --- | --- |
| Measure | `requests`, `tokens` (reported input + output), `error_rate`, `latency` (P95) |
| Group by | `time`, `model`, `provider`, `team`, `principal`, `key`, `operation` |
| Chart | `line` for `time`; `bar` or `table` for any other grouping |
| Groups | 1–20, dimension widgets only (default 10) |

4. **Open view** applies the view's filters and draws its widgets above the usual tabs. A group's name in a bar widget focuses the filters on it; **Inspect requests** in a table widget opens Request logs with the same slice (requires `request_logs` and `logs:read`).
5. **Edit view** saves changes to your own view; **Delete** removes it after a confirmation.

What the panel tells you:

- *Yours · shared read-only with team t* — the team sees it now.
- *Yours · not visible to team t: you can no longer act for it* — see [When a share stops working](#when-a-share-stops-working).
- *Shared by u with team t* — a teammate's view; you can open it but not change it.

If someone else saved the view since you opened it, saving answers a conflict: **Reload view** loads the current version, then you edit again. If it was deleted meanwhile, the panel closes it and refreshes the list. Editing a view shared with a team you have left starts with **Private** selected and says so.

## How the numbers behave

The widgets use exactly the same report as the Usage tabs, so every rule of [reading the numbers](/docs/features/analytics-experience/#how-to-read-the-numbers) applies:

- Dimension widgets rank the **top 20 groups the report returns** for the selection; a note says when more groups exist. They do not rank the full inventory.
- A value that was not measured shows as *Not reported* and sorts last; it is never drawn as zero (tokens without token reports, P95 from rollup days, error rate without requests).
- A team role opening a view with no team filter queries its own default team; a view whose team filter is outside the reader's membership answers `403 team_forbidden` from the analytics report, exactly as typing that filter would.
- The time range is relative (`24h`, `7d`…) unless the view was saved with a custom range, which keeps its exact dates.

## Who can do what

| Action | Roles | Rule |
| --- | --- | --- |
| List and open | admin, viewer, user, team_admin, team_viewer (`analytics:read`) | Your own views, plus effective shares: every team for admin and viewer, your live teams for team roles |
| Save, edit, delete your own | the same roles (`analytics_views:save`) | Owner only edits |
| Share | the same roles | Global roles: any existing team. Team roles: one of their live teams |
| Delete someone else's | global admin | Only a view the admin can read (moderation) |

The operator role has neither permission. A user bound to a [custom role](/docs/features/custom-roles/) keeps `analytics:read` when the role grants it, but never `analytics_views:save` (it is not part of the custom role catalog): such users can open views but not save them.

With [team feature plans](/docs/features/entitlements/) on, a team role reads and writes views only for teams whose plan includes `usage_analytics`, the same ceiling as the report.

Every create, update and delete is written to the control audit as `analytics_view.create`, `analytics_view.update` or `analytics_view.delete` with the target `analytics_view:<id>`, the actor, the request ID and the version.

The bootstrap administrator token owns its own views (`bootstrap_admin`). The shared viewer token reads every effective share like a global viewer but cannot save, edit or delete views (`403`): it names no person, so nothing it would publish could be attributed.

### When a share stops working

A team share is **effective** only while the team is not deleted and its owner can still act for that team, as one of:

- the bootstrap administrator;
- a live global admin or viewer;
- a live user, team admin or team viewer who is a member of the team.

The team stops seeing the view immediately when the owner leaves the team, is disabled or moves to a role without analytics (operator), or when the team is deleted.

Nothing is rewritten: the owner still sees it, marked as not visible, and can make it private, share it with another of their teams, or delete it. A save cannot share again with a team the owner left (`403`). Making a view private (saving without a team) revokes the share at once.

## Limits

- 50 views per owner and 10,000 in total (`409 view_capacity`). Creates are serialized, so concurrent saves cannot exceed either bound.
- 1–8 widgets per view; definition JSON up to 16,384 bytes.
- The list returns at most 200 views (own first, then most recently updated) and says when it was shortened; it has no pagination yet, so in a deployment with more shares a global admin moderates the others by ID through the API.
- Names and widget titles refuse control and format characters (bidirectional overrides, zero-width), which could disguise a name shown to a team.
- Filters follow the analytics bounds: exact values up to 256 bytes without control characters, end user up to 128 characters, usage tag text up to 1,024 bytes, custom ranges of at most 90 days.

## API

All routes are under `/api/v1/admin`, take the console session (or the admin bearer token) and answer `Cache-Control: private, no-store`. Writes need same-origin and the `X-CSRF-Token` header. The full schema is in the [OpenAPI contract](/docs/api/).

| Method and path | Purpose |
| --- | --- |
| `GET /analytics/views` | Your views and effective shares (no query parameters) |
| `POST /analytics/views` | Create (201) |
| `GET /analytics/views/{id}` | One view you can read; anything else is 404 |
| `PUT /analytics/views/{id}` | Replace your view at `version` (compare-and-set) |
| `DELETE /analytics/views/{id}?version=N` | Delete at version (204) |

Create a view shared with a team:

```bash
curl -sS -X POST "$GATEWAY/api/v1/admin/analytics/views" \
  -H "Cookie: $SESSION" -H "X-CSRF-Token: $CSRF" -H "Content-Type: application/json" \
  -d '{
    "name": "Weekly traffic",
    "description": "Requests and top models",
    "team": "platform",
    "definition": {
      "schema": 1,
      "filters": {"range": "7d", "provider": "openai"},
      "widgets": [
        {"title": "Requests over time", "measure": "requests", "group_by": "time", "chart": "line"},
        {"title": "Top models by tokens", "measure": "tokens", "group_by": "model", "chart": "bar", "limit": 10}
      ]
    }
  }'
```

Response (`201`):

```json
{
  "id": "av_3f9c0d2e4b6a8c1e5f7a9b0c",
  "name": "Weekly traffic",
  "description": "Requests and top models",
  "owner": "usr_…",
  "own": true,
  "team": "platform",
  "share_effective": true,
  "definition": {"schema": 1, "filters": {"range": "7d", "provider": "openai"}, "widgets": ["…"]},
  "version": 1,
  "created_at": "2026-11-14T06:35:00Z",
  "updated_at": "2026-11-14T06:35:00Z",
  "can_edit": true,
  "can_delete": true
}
```

`PUT` takes the same body plus `"version"` and replaces the view as a whole: leaving `team` out (or sending `null`) makes it private. The definition schema refuses unknown fields; `filters.range` is one of `15m`, `1h`, `24h`, `7d`, `30d`, `90d` or `custom` (then `from` and `to` in RFC 3339 are required).

| Status | Code | Meaning |
| --- | --- | --- |
| 400 | `invalid_request`, `invalid_id` | Unknown field, `version` on create, missing or extra query parameter |
| 403 | `role_forbidden`, `entitlement_forbidden` | Not the owner, share team not allowed, neither owner nor global admin on delete, the shared viewer token writing, or no team plan with usage analytics |
| 413 | `request_too_large` | Body over 32 KiB |
| 404 | `feature_disabled`, `view_not_found` | Flag off, or the view does not exist for you |
| 409 | `version_conflict`, `view_capacity` | Stale version, or a bound reached |
| 422 | `invalid_view`, `invalid_view_definition` | Name/description/team or definition out of bounds |
| 503 | `storage_unavailable` | PostgreSQL unavailable |

## Deleted teams

Views refer to teams by ID: deleting a team row clears the share target of its views, and a soft-deleted team stops the share without changing the view.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/analytics/views/{id}` | Reads one saved view the caller may see |
| `PUT /api/v1/admin/analytics/views/{id}` | Replaces a saved view the caller owns, at its current version |
| `DELETE /api/v1/admin/analytics/views/{id}` | Deletes a saved view the caller owns |
| `GET /api/v1/admin/analytics/views` | Lists your own views and the team shares you may read |
| `POST /api/v1/admin/analytics/views` | Saves a new view owned by your session identity |

## See also

- [Analytics](/docs/features/analytics-experience/) and its [CSV export](/docs/features/analytics-export/).
- [m7 ai](/docs/features/ask-ai/#the-structured-usage-query) for any other grouping through the structured usage query.
- [Access control](/docs/features/access-control/) and [custom roles](/docs/features/custom-roles/).
