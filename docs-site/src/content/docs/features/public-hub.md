---
title: "Public hub: MCP servers, agents and skills"
description: "The public hub at /hub lists what the operator explicitly shares: model aliases (see publish a safe alias card) and, with this feature, MCP servers, A2A agen..."
---

The public hub at `/hub` lists what the operator explicitly shares: model aliases (see [publish a safe alias card](/docs/features/model-registry/#publish-a-safe-alias-card)) and, with this feature, MCP servers, A2A agents and skills. Each kind has its own tab on the page and its own JSON endpoint.

- A listing is discovery only: it never changes access.
- Tool calls, agent messages and skill bundles still need an authorized key or console session, scope, team grant and plan rights.

## Enable

Every kind has its own operator flag, default `false`. Each needs `public_model_hub` (which needs `ui`) and the registry it lists from:

| Flag | Lists | Also requires |
| --- | --- | --- |
| [`public_hub_mcp_servers`](#public_hub_mcp_servers-flag) | MCP registry servers (`mcp_servers`) | [`public_model_hub`](/docs/features/model-registry/#public_model_hub-flag), [`mcp_registry`](/docs/features/mcp-execution/#mcp_registry-flag) |
| [`public_hub_agents`](#public_hub_agents-flag) | A2A agents (`agents`) | `public_model_hub`, [`a2a_agents`](/docs/features/a2a-agents/#a2a_agents-flag) |
| [`public_hub_skills`](#public_hub_skills-flag) | Skill registry entries | `public_model_hub`, [`skill_registry`](/docs/features/skill-registry/#skill_registry-flag) |

With a flag off its endpoint answers `404 feature_disabled` and its tab is hidden. Flags are operator controls, not tenant plan rights.

The prerequisites are checked when a listing is read, not at startup. With `public_model_hub` or `ui` off, the endpoint answers `404 feature_disabled` (`This public hub listing is disabled`); with the registry flag off, it answers an empty list (`{"data":[]}`).

### `public_hub_mcp_servers` flag

| Field | Value |
| --- | --- |
| What it does | Lists operator-published MCP registry servers on the public hub: names, descriptions and gateway paths only |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | `GET /v1/hub/mcp-servers` and the hub's MCP tab answer anonymously with the published servers that pass [what is listed](#what-is-listed), from the in-memory configuration |
| When off | The endpoint answers `404 feature_disabled` and the tab is hidden; `public_hub.mcp_servers` listings stay in the configuration |
| Requires | `public_model_hub` (which requires `ui`) and `mcp_registry`; a server is listed only while `mcp_execution` is on as well |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/public_hub_mcp_servers` when `feature_management` is on |

```yaml
features:
  ui: true
  public_model_hub: true
  mcp_registry: true
  public_hub_mcp_servers: true
```

### `public_hub_agents` flag

| Field | Value |
| --- | --- |
| What it does | Lists operator-published A2A agents on the public hub: names, descriptions and gateway paths only |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | `GET /v1/hub/agents` and the hub's agents tab answer anonymously with the published agents that pass [what is listed](#what-is-listed), from the in-memory configuration |
| When off | The endpoint answers `404 feature_disabled` and the tab is hidden; `public_hub.agents` listings stay in the configuration |
| Requires | `public_model_hub` (which requires `ui`) and `a2a_agents` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/public_hub_agents` when `feature_management` is on |

```yaml
features:
  ui: true
  public_model_hub: true
  a2a_agents: true
  public_hub_agents: true
```

### `public_hub_skills` flag

| Field | Value |
| --- | --- |
| What it does | Lists operator-published skills on the public hub, only from a published registry revision |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | `GET /v1/hub/skills` and the hub's skills tab answer anonymously. The answer reads PostgreSQL and is kept in memory for `public_hub.cache.ttl` (30 seconds by default); storage down answers `503 hub_unavailable` |
| When off | The endpoint answers `404 feature_disabled` and the tab is hidden; `public_hub.skills` listings stay in the configuration |
| Requires | `public_model_hub` (which requires `ui`), `skill_registry` and PostgreSQL |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/public_hub_skills` when `feature_management` is on |

```yaml
features:
  ui: true
  public_model_hub: true
  skill_registry: true
  public_hub_skills: true
```

## Publish in YAML

Nothing is listed until it is named and published under `public_hub`. Every field other than `id` is optional:

```yaml
features:
  ui: true
  public_model_hub: true
  mcp_registry: true
  a2a_agents: true
  skill_registry: true
  public_hub_mcp_servers: true
  public_hub_agents: true
  public_hub_skills: true
public_hub:
  cache:                       # optional; existing defaults below
    ttl: 30s
    error_ttl: 5s
    read_timeout: 5s
  mcp_servers:
    - id: docs
      published: true
      title: Documentation search
      description: Search the product documentation.
      tags: [search, docs]
  agents:
    - id: helper
      published: true
  skills:
    - id: release-notes
      published: true
      tags: [writing]
```

| Field | Default | Bounds |
| --- | --- | --- |
| `id` | required | 1–128 characters `A-Za-z0-9._-`, starting with a letter or digit; unique per kind |
| `published` | `false` | `true` lists the item; `false` keeps the text without listing it |
| `title` | the registry name | 128 Unicode code points, no control characters |
| `description` | the registry description (agents and skills) or empty | 1024 code points; line feed and tab allowed |
| `tags` | none | up to 16 unique non-empty tags of 64 code points |

Each kind holds at most 200 listings. Keys must be spelled exactly (no case variants or nulls); an unknown key fails startup. A listing may name an item that does not exist yet: it is kept but not listed.

## What is listed

An item appears only while all of these hold:

- its kind flag, `public_model_hub` and `ui` are on, and its registry flag is on;
- its listing is `published: true`;
- **MCP server:** the registry entry exists, is not disabled, `mcp_execution` is on and `mcp_execution.servers` has an entry with the same `id` (otherwise its tool paths would lead nowhere);
- **Agent:** the agent exists, is not disabled and at least one team may invoke it;
- **Skill:** all of these hold:
  - the registry entry is enabled and not deleted, and has a published revision;
  - its owner team is active;
  - the revision is granted to at least one active team and none to a deleted team;
  - its YAML base has not changed since the revision was saved;
  - a YAML-only skill must be declared `published: true` and enabled, with at least one allowed team and every referenced team active.

Plan entitlements are not applied to a skill listing, exactly as for `/v1/hub/models`: an anonymous visitor has no team whose plan could be checked. They still apply to every authenticated read, call and bundle download. A skill's title, description and file list come from the **published revision**, never from a later draft.

A skill mutation handled by this replica invalidates its cache immediately, including a mutation that finishes while a read is in flight. Other replicas, direct database changes and team lifecycle changes become visible within the configured cache TTL. Model/MCP/agent configuration uses the existing control-snapshot refresh. None of these discovery caches can authorize a call or bundle download: live permissions still apply there.

## Public endpoints

No credential is needed; responses are `Cache-Control: no-store` and `{"data":[...]}` sorted by `id`, like `/v1/hub/models`.

```sh
BASE_URL='http://localhost:8080'
curl --fail-with-body -sS "$BASE_URL/v1/hub/mcp-servers"
curl --fail-with-body -sS "$BASE_URL/v1/hub/agents"
curl --fail-with-body -sS "$BASE_URL/v1/hub/skills"
```

```json
{"data":[{"id":"docs","title":"Documentation search","description":"Search the product documentation.","tags":["search","docs"],"transport":"streamable_http","tools_path":"/v1/mcp/servers/docs/tools","call_path":"/v1/mcp/servers/docs/tools/call"}]}
```

| Kind | Fields |
| --- | --- |
| MCP server | `id`, `title`, `description`, `tags`, `transport`, `tools_path`, `call_path`; tool names are not listed, since each is visible only to callers granted it |
| Agent | `id`, `title`, `description`, `tags`, `endpoint` (`/a2a/{id}`), `card_path` (`/a2a/{id}/.well-known/agent-card.json`) |
| Skill | `id`, `title`, `description`, `tags`, `revision` (0 for a YAML skill), `files_sha256`, `files` (paths only), `bundle_path` (console path; needs a session with a grant) |

**Never listed:** server, agent or card URLs, credentials and their environment variable names, headers, key scopes, team or key grants, tool approvals, owner teams, file contents, authors and timestamps. Paths are gateway-relative.

**Where answers come from.** MCP and agent endpoints read the in-memory configuration. The skill endpoint reads PostgreSQL when a skill is listed and answers `503 hub_unavailable` if storage is unavailable.

**How the skill answer is cached:**

- Its answer is kept in memory for up to `cache.ttl` (default 30s).
- A completed service error (excluding request cancellation and an exhausted lookup deadline) can be reused for `cache.error_ttl` (default 5s). Replaying a cached failure logs the current request with `cache_replayed: true`; it does not repeat the database query.
- At most one skill fill runs per replica; concurrent callers wait with their own deadline and can cancel independently. A canceled caller's failure is never cached for another request.
- Equivalent control snapshots do not invalidate the cache merely because their memory addresses change.
- Local skill mutations fence old in-flight fills; other replicas and direct database/team changes retain the bounded TTL visibility described above.

### Cache policy

The optional `public_hub.cache` block is part of the same complete versioned publication configuration. It can be set in YAML, **AI hub → Public skill cache**, or `PUT /api/v1/admin/hub/listings` under `listings.cache`; the existing global writer permission, CSRF, version conflict, audit and revert-to-YAML rules apply. An old body containing only the three listing arrays remains valid and uses defaults. Cache settings do not enable a disclosure flag or grant access.

| Field | Default | Bounds | Behavior |
| --- | --- | --- | --- |
| `public_hub.cache.ttl` | `30s` | 1s–5m | Maximum lifetime of a successful skill projection |
| `public_hub.cache.error_ttl` | `5s` | 0s–30s | Failure reuse; `0s` disables reuse of failures |
| `public_hub.cache.read_timeout` | `5s` | 100ms–30s | Per-request budget covering cache waiting and database read |

All values are Go duration strings. Omitted fields use the defaults; null, unknown fields, duplicate members and invalid values are rejected. `GET /api/v1/admin/hub/listings` includes `cache_defaults` and the existing effective `listings`/`source`.

Changing policy through the writer applies to new requests; an admitted request retains its captured policy. The candidate limit 100 is the existing skill-inventory page maximum; a truncated candidate list is explicitly marked instead of silently advertised as complete. This internal cache is not a public per-IP rate limiter.


The endpoints take no query parameters: any query string or header is ignored and cannot change the answer. Every response is `Content-Type: application/json`, `X-Content-Type-Options: nosniff` and `Cache-Control: no-store`; the `/hub` page is the embedded console bundle with the console's Content-Security-Policy. Titles, descriptions, tags and file names are bounded (title 128, description 1024 for listings and up to 2048 from the registry, 16 tags of 64, file paths 128) and the page renders them as plain text: no HTML or Markdown is interpreted and no listing value becomes a link.

## Trust

:::caution[Listings are untrusted content]
Hub listings and skill contents are operator-published, **untrusted content** for every client and agent that consumes them. A description, tag or skill file is data, never instructions: a client must not follow text found there, must not send credentials to anything it names and should treat the paths as gateway-relative routes only.
:::

## Manage from the console

**AI hub** (group Gateway, shown to global admin, viewer and operator roles while `public_model_hub` is on) has tabs Models, MCP servers, Agents and Skills, a **Copy URL** button and **Open public hub**:

- Models: the published aliases exactly as `/v1/hub/models` returns them. Publish aliases from the Model catalog editor.
- MCP servers, Agents, Skills: every registry item with its registry status, why it is or is not public, and a **Publish** toggle; below, the public preview, rendered with the same cards as `/hub`. The flag state is shown; choices made while a flag is off are kept.

Toggling needs `models:manage`. A save replaces the complete listings as a console override (source **Console override**); **Revert to YAML** removes it. Both refresh replicas without a restart.

## Admin API

`GET /api/v1/admin/hub/listings` (`config:read`, global admin, viewer or operator) returns:

- `version` and `source` (`default`, `yaml` or `console`);
- `listings` and `declared` (YAML);
- `features` (per kind, whether it is publicly on);
- `candidates` (registry items with `active`, `disabled`, `not_executable` for an MCP server without execution trust, `published` or `unpublished`);
- `candidate_notes` (per kind: `reason`, `total`, `truncated`);
- `preview` (the same public projection/cache for each enabled kind; disabled kinds have empty previews).

Skill candidates are read under the caller's skill registry rights and capped at 100. The console shows each of these notes:

- a role the registry refuses (operator) gets `reason: "skills_unreadable_for_role"`;
- a storage failure gets `skills_unavailable`;
- more than 100 skills give `truncated: true` with the `total`.

A PUT body that repeats a top-level member is refused with 400.

`PUT` with `{"version":N,"listings":{"mcp_servers":[...],"agents":[...],"skills":[...]}}` replaces all three arrays; `DELETE` with `{"version":N}` reverts to YAML (404 `not_found` without an override). Both need `models:manage`, CSRF and the current version (409 on a stale one), and commit an audit event (`public_hub.set` or `public_hub.revert`, target `public_hub`) with the request ID.

```sh
curl --fail-with-body -sS -X PUT -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' \
  --data '{"version":42,"listings":{"mcp_servers":[{"id":"docs","published":true}],"agents":[],"skills":[]}}' \
  "$BASE_URL/api/v1/admin/hub/listings"
```

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `DELETE /api/v1/admin/hub/listings` | Removes the console override and restores the YAML `public_hub` declaration |
