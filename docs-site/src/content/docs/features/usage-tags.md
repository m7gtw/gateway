---
title: "Usage tags"
description: "Tag each request with an environment, application, or cost center, and then filter and group usage and cost by those tags. The client sends the tags in a hea..."
---

Tag each request with an environment, application, or cost center, and then filter and group usage and cost by those tags. The client sends the tags in a header; you define the accepted values, and each team can have default tags. Flag: [`usage_tags`](#usage_tags-flag).

:::note[Tags are labels, not controls]
Tags are for attribution and reporting. They do not change authorization, price, or limits, and they do not prove origin: they are declared by the key. (To reserve targets by tag, see [tag-based routing](/docs/features/routing-strategies/#by-tags).)
:::

## How to turn it on

```yaml
features:
  usage_analytics: true
  usage_tags: true             # requires usage_analytics and a database
  usage_tag_defaults: true     # optional: default tags per team
  usage_tag_scoped_defaults: true # optional: also per model alias and per key; requires usage_tag_defaults
  usage_tag_management: true   # optional: edit in the console; requires ui and PostgreSQL
usage_tags:
  allowed_values:
    environment: [production, staging]
    application: [support, batch]
  defaults_by_team:
    team_example_id:           # the team ID, not its name
      environment: production
      application: support
  defaults_by_model:           # with usage_tag_scoped_defaults
    embeddings-default:        # the alias ID
      application: batch
  defaults_by_key:             # with usage_tag_scoped_defaults
    key_example_id:            # the key ID (YAML or managed)
      environment: staging
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `usage_tags.allowed_values` | `{}` (the shipped `config/gateway.yaml` also sets `{}`): no tag is accepted | Up to 16 names, each with 1 to 32 unique values (limits below) | The taxonomy: each tag name with its closed list of allowed values; any other name or value is refused |
| `usage_tags.defaults_by_team` | none | Up to 128 team IDs, each with 1 to 8 allowed name/value pairs | Map of a team ID to the tags its keys' requests get when the client does not send them (`usage_tag_defaults`) |
| `usage_tags.defaults_by_model` | none | Up to 128 alias IDs, each with 1 to 8 pairs | The same, per canonical model alias (`usage_tag_scoped_defaults`) |
| `usage_tags.defaults_by_key` | none | Up to 256 key IDs, each with 1 to 8 pairs | The same, per key ID (`usage_tag_scoped_defaults`); precedence, lowest first: team, model, key, then the client header |

| Rule | Limit |
| --- | --- |
| Tag names | up to 16 |
| Values per name | 1 to 32, unique |
| Name and value format | `[A-Za-z0-9][A-Za-z0-9_.-]{0,63}`, case-sensitive |
| Teams with defaults | up to 128, each with 1 to 8 pairs |
| Model aliases with defaults | up to 128, each with 1 to 8 pairs |
| Keys with defaults | up to 256, each with 1 to 8 pairs |
| Alias and key IDs | `[A-Za-z0-9][A-Za-z0-9_.:/@-]{0,127}` |
| Whole policy | 16 KiB |

The closed list of values is deliberate: it keeps free text (and personal data or secrets) from becoming a tag by mistake.

**If the policy is refused.** A YAML or API policy outside the limits stops with one of these messages:

- `usage tag policy permits at most 16 names`;
- `usage tag names must be ASCII slugs of 1–64 bytes with 1–32 values`;
- `usage tag values must be unique ASCII slugs of 1–64 bytes`;
- `usage tag defaults permit at most 128 teams`, or `usage tag defaults require valid team IDs and 1–8 permitted name/value pairs`;
- `usage tag defaults permit at most 128 models` (or `256 keys`), or `usage tag defaults by model require valid IDs and 1–8 permitted name/value pairs` (or `by key`);
- `usage tag policy exceeds 16 KiB`.

### `usage_tags` flag

| Field | Value |
| --- | --- |
| What it does | Bounded declared usage metadata with finite allowed values |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Inference requests accept `X-Gateway-Tags` with allowed names and values (`400` otherwise); each request records its tags; analytics, logs, CSVs, valuation and receipts filter and group by tag |
| When off | A request that sends `X-Gateway-Tags` answers `404 feature_disabled`, and so do the tag filters; recorded tags are kept but hidden |
| Requires | `usage_analytics` (startup stops with `usage_tags requires usage_analytics`) and a database |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/usage_tags` when `feature_management` is on |

```yaml
features:
  usage_analytics: true
  usage_tags: true
```

### `usage_tag_defaults` flag

| Field | Value |
| --- | --- |
| What it does | Finite default usage tags from the authenticated team (`usage_tags.defaults_by_team`) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | The default tags of the key's team are applied; the client can swap a default value for another allowed one, but cannot remove it |
| When off | No default is applied: a request records only the tags its header sends |
| Requires | `usage_tags` (startup stops with `usage_tag_defaults requires usage_tags`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/usage_tag_defaults` when `feature_management` is on |

```yaml
features:
  usage_tags: true
  usage_tag_defaults: true
```

### `usage_tag_scoped_defaults` flag

| Field | Value |
| --- | --- |
| What it does | Default usage tags per model alias and per key on top of the team defaults (`usage_tags.defaults_by_model`, `defaults_by_key`; precedence team, model, key, client header) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | Two more layers of defaults apply ([model and key defaults](#model-and-key-defaults)) |
| When off | `defaults_by_model` and `defaults_by_key` from YAML stay validated but unused, and the API refuses to save them (`403 feature_disabled`) |
| Requires | `usage_tag_defaults` (startup stops with `usage_tag_scoped_defaults requires usage_tag_defaults`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/usage_tag_scoped_defaults` when `feature_management` is on |

```yaml
features:
  usage_tags: true
  usage_tag_defaults: true
  usage_tag_scoped_defaults: true
```

## How to use it

```bash
curl http://localhost:8080/v1/embeddings \
  -H "Authorization: Bearer $GATEWAY_API_KEY" \
  -H 'Content-Type: application/json' \
  -H 'X-Gateway-Tags: {"environment":"production","application":"batch"}' \
  -d '{"model": "embeddings-default", "input": "test text"}'
```

- A single `X-Gateway-Tags`, up to 2 KiB and eight pairs, as a flat JSON object of strings.
- The name and value must be on the allowed list. Outside it, `400`; with the flag off, `404`.
- **Team defaults:** with `usage_tag_defaults`, the gateway applies the default tags of the key's team. The client can swap a default value for another allowed one, but cannot remove it. The total is still limited to eight pairs.
- **Model and key defaults:** with `usage_tag_scoped_defaults` as well, two more layers of defaults are applied on top of the team's ([details below](#model-and-key-defaults)).
- The team, key and alias always come from authentication and admission, never from the header or the body.

| Where tags apply | Routes |
| --- | --- |
| Applies | Chat, the other inference routes, and native Gemini |
| Does not apply | MCP, `/v1/models`, and administrative routes |

The header is not sent to the provider, and tags do not go into structured logs, spans, or Prometheus metrics.

### Model and key defaults

With `usage_tag_scoped_defaults` on as well as `usage_tag_defaults`, two layers are added on top of the team defaults, before any [conditional routing](/docs/features/conditional-routing/) reads the tags:

- the defaults of the alias that serves the request (for an [automatic router](/docs/features/auto-routing/), the alias it chose);
- the defaults of the authenticated key.

Each layer replaces a name an earlier one set, lowest first: **team, model alias, key**, then the header.

In the example above a request with `key_example_id` to `embeddings-default` records `environment: staging` (key) and `application: batch` (alias) unless the header names them.

An alias or key ID that does not exist (yet) stays latent and is not an error, so deleting a key or alias never invalidates the policy.

Two cases behave differently:

- **Flag off.** With `usage_tag_scoped_defaults` off, `defaults_by_model` and `defaults_by_key` from YAML stay validated but unused, and the API refuses to save them (`403 feature_disabled`).
- **Batches.** The batch check of [required attribution](/docs/features/budgets-and-tpm/#require-the-end-user-and-tags) counts team and key defaults only, because a batch is checked before its lines name their models. Each line is admitted again with its own alias.

## Filtering and grouping

Analytics, Request logs, the CSVs, valuation, and receipts accept `tags`: a JSON object with up to four pairs, combined with AND.

```bash
curl -b "$COOKIE_FILE" --get \
  --data-urlencode 'tags={"environment":"production"}' \
  --data-urlencode 'tag_dimension=application' \
  http://localhost:8080/api/v1/admin/analytics
```

- `tag_dimension` groups by one tag in analytics, CSV, and valuation: up to 20 values, with one group for events without the tag.
- The filter accepts values that have since left the allowed list, so you can investigate the past.
- Team roles still see only their own events.

In the console, Analytics, Request logs, and Durability have the tag filter; the drill-down from Analytics to Request logs preserves the filters.

## Editing the policy

With `usage_tag_management`, **Usage tags** in the console edits the list and the per-team defaults in a JSON editor, for the global admin only. The API is `/api/v1/admin/usage-tags`:

| Method | What it does |
| --- | --- |
| `GET` | `{version, source, effective, base_fingerprint}` |
| `PUT` | Replaces the whole policy: `{version, expected_base_fingerprint, policy}` |
| `DELETE` | Reverts to the YAML |

Writes require a session, same origin, and CSRF, and they go into the audit log (without the policy values). Viewer, operator, and team roles do not see the global policy.

### `usage_tag_management` flag

| Field | Value |
| --- | --- |
| What it does | Versioned management of accepted usage tag values |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A global administrator edits the policy in **Usage tags** or with `PUT` and `DELETE /api/v1/admin/usage-tags` |
| When off | `GET /api/v1/admin/usage-tags` still reads the policy while `usage_tags` is on; `PUT` and `DELETE` answer `404 feature_disabled`, and the policy comes from the YAML: a saved console override stays stored, untouched, and applies again when the flag is turned back on |
| Requires | `usage_tags`, `ui` and PostgreSQL; startup stops with `usage_tag_management requires usage_tags and ui`, and without storage the API answers `503 storage_unavailable` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/usage_tag_management` when `feature_management` is on |

```yaml
features:
  usage_tags: true
  usage_tag_management: true
```

## How tags are stored

- Each request records its tags once, in the usage event and in the durable receipt. Changing the list or the defaults later does not alter the past.
- Requests served by the same [cache](/docs/features/exact-cache/) each keep their own tags.
- Without `durable_usage`, recording is best effort and can be missing if the database fails.
- Turning `usage_tags` off preserves the history, but hides the tags and makes the filters respond `404` instead of ignoring them. Turning it back on shows everything again.

## Limits

- Defaults per key and per alias need `usage_tag_scoped_defaults`.
- No free text and no tags read from the body (`metadata`, `tags`).
- Budgets and TPM are not enforced per tag. To budget an application, harness or repository, use [attribution groups](/docs/features/attribution-groups/), which the server decides from the authenticated key and model.

## Which layer set a tag

With `usage_tag_provenance` (off by default; requires `usage_tags`), each new usage event also records, per tag, the layer whose value won: `team`, `model` or `key` (a default) or `header` (`X-Gateway-Tags`).

### `usage_tag_provenance` flag

| Field | Value |
| --- | --- |
| What it does | Records which layer set each usage tag (team, model or key default, or the `X-Gateway-Tags` header) with the usage event and shows it in the request journey |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | Each new usage event records `team`, `model`, `key` or `header` per tag |
| When off | Nothing is written; sources recorded earlier are hidden |
| Requires | `usage_tags` (startup stops with `usage_tag_provenance requires usage_tags`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/usage_tag_provenance` when `feature_management` is on |

```yaml
features:
  usage_tags: true
  usage_tag_defaults: true
  usage_tag_provenance: true
```

- **Where you see it.** The [request journey](/docs/features/observability/#request-journey) shows it as **Tag sources** (`app=team, env=header`) and in `event.tag_sources`, only while `usage_tags` and the flag are on.
- **Log destinations.** The sources also travel with the event to configured [log destinations](/docs/features/observability/), as layer names only.
- **Records written with the flag off** have no sources; the policy of that time is in the audit log. Nothing is written until the flag is on.

## See also

- [Required attribution](/docs/features/budgets-and-tpm/#require-the-end-user-and-tags): a team or key that refuses requests without given tag names (`attribution_requirements`).
- [Analytics experience](/docs/features/analytics-experience/).
- [Valuation](/docs/features/usage-valuation/).

## Typed policy constraints

Tag allowlists and defaults remain typed, bounded domain maps:

- Names and values use the existing ASCII slug grammar.
- Team defaults refer to authenticated team identity and explicitly allowed values.
- Shared [parameter definitions](/docs/reference/parameter-registry/) cannot expose configured tag names/team IDs in a safe scalar catalog or grant permission.
- Existing parser, merged-map bounds, versioned management and team-scoped analytics remain authoritative.
