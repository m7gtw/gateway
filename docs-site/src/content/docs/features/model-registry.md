---
title: "Model registry and public Hub"
description: "The registry distinguishes published external facts from your installation's routable aliases. A catalog entry or a public card never grants access to perfor..."
---

The registry distinguishes published external facts from your installation's routable aliases. A catalog entry or a public card never grants access to perform inference.

- [Model catalog](/docs/features/automatic-pricing/#discover-metadata-in-the-console) is privileged advisory discovery.
- **Configured routes** is the operator's actual routing inventory.
- The public Hub is a separate, explicit publication boundary.

## Delivered research workflows

The public external-model research portal at `/registry` has its own safe source projection, model detail pages, original provider offers, typed published facts/rates and source licensing/freshness. Enable it separately from the explicitly published local-alias Hub at `/hub`; neither grants inference. See [public research configuration and contracts](/docs/features/public-model-research/).

The protected console also provides private discovery, an exact single-target estimator and a general ECI snapshot. The public research modules each add one surface:

- Independent [public general quality](/docs/features/general-quality/) exposes the complete original point-scale snapshot without administrative login.
- Advanced same-offer research filters and exact sortable columns have a separate default-off switch.
- [Provider research](/docs/features/provider-research/) adds its own source-backed index/detail and explicit price-coverage methodology.
- [Selected-model comparison](/docs/features/model-comparison/) adds ordered source columns and optional exact general ECI.
- [Same-workload comparison](/docs/features/workload-comparison/) adds exact per-offer base planning and explicit coverage/bounds.
- [Coding and source-reported value](/docs/features/coding-value-benchmarks/) publish original model-agent runs under independent flags.
- [Lifecycle and source history](/docs/features/model-history/) add declared deprecations/replacements, exact original listing revision changes and RSS under separate controls.

The research workflows were tested end to end through their sources, the API and the console. That covers the documented source profiles and boundaries; it does not prove that two providers serve a model the same way.

## Research surfaces and controls

| Function | Public surface | Independent publication control |
| --- | --- | --- |
| Original catalog/details | `/registry` | [`model_registry`](/docs/features/public-model-research/#model_registry-flag) |
| Advanced same-offer filters/sorts | Catalog controls | [`model_registry_filters`](/docs/features/public-model-research/#model_registry_filters-flag) |
| Provider research | `/registry/providers` | [`model_registry_providers`](/docs/features/provider-research/#model_registry_providers-flag) |
| Selected source comparison | `/registry/compare` | [`model_registry_compare`](/docs/features/model-comparison/#model_registry_compare-flag) |
| Exact same-workload base planning | `/registry/calculator` | [`model_registry_cost_comparison`](/docs/features/workload-comparison/#model_registry_cost_comparison-flag) |
| Full original general capability | `/registry/quality` | [`model_registry_general_benchmarks`](/docs/features/general-quality/#model_registry_general_benchmarks-flag) |
| Coding/source-reported value | `/registry/benchmarks` | [`model_registry_coding_benchmarks`](/docs/features/coding-value-benchmarks/#model_registry_coding_benchmarks-flag), [`model_registry_value_benchmarks`](/docs/features/coding-value-benchmarks/#model_registry_value_benchmarks-flag) |
| Original history/new listings | `/registry/updates` | [`model_registry_history`](/docs/features/model-history/#model_registry_history-flag) |
| Declared deprecations/replacements | Updates lifecycle tabs | [`model_registry_lifecycle`](/docs/features/model-history/#model_registry_lifecycle-flag) |
| Filtered RSS | `/v1/registry/history.rss` | [`model_registry_rss`](/docs/features/model-history/#model_registry_rss-flag), requiring history |
| Explicit local alias cards | `/hub` | [`public_model_hub`](#public_model_hub-flag) |
| Published MCP servers, agents and skills | `/hub` tabs | `public_hub_mcp_servers`, `public_hub_agents`, `public_hub_skills` ([public hub](/docs/features/public-hub/)) |

Research controls default off and remain separate from the protected console and inference credentials. The registry modules require its base flag/UI; the safe local Hub is independent. Safe availability fields control navigation, including product documentation. Original source/license/hash/time and coverage remain visible; some source facts can be missing or stale without becoming zero or unsupported.

## Publish a safe alias card

The runtime flag `public_model_hub` defaults to false and requires `ui`. It is an operator control, not a tenant plan right: enabling it makes expressly published metadata readable by any visitor. Model calls still require their credentials, scopes, model allowlist, plan ceilings and all safety/budget policies. No commercial classification is selected by this feature.

### `public_model_hub` flag

| Field | Value |
| --- | --- |
| What it does | Publishes explicitly selected safe alias metadata at the public model hub (`/hub` and `GET /v1/hub/models`) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Any visitor, with no credential, reads the ID, title, description, tags and enabled capabilities of each alias with `hub.published: true`; answers are `no-store`. It grants no inference |
| When off | `/v1/hub/models` and the other hub endpoints answer `404 feature_disabled` (`Public model hub is disabled`) and the whole Hub is hidden; the **Unpublish** route answers `404` too. Publication metadata stays stored on the models |
| Requires | `ui` (otherwise the configuration is refused with `public_model_hub requires ui`); `admin_model_editor` to edit publication in the console |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/public_model_hub` when `feature_management` is on |

### Example: one published alias

```yaml
features:
  ui: true
  public_model_hub: true
models:
  - id: chat-default
    capabilities: [chat]
    targets:
      - {provider: openai, model: gpt-4o-mini}
    hub:
      published: true
      title: General assistant
      description: Approved chat endpoint for application developers.
      tags: [chat, general]
```

This is a fragment; supply the provider connection and all ordinary gateway configuration separately. Open `/hub` for the public page or read its versioned JSON:

```sh
BASE_URL='http://localhost:8080'
curl --fail-with-body -sS "$BASE_URL/v1/hub/models"
```

| Key | Default | What it does |
| --- | --- | --- |
| `models[].hub.published` | `false` | Lists the alias on `/hub` |
| `models[].hub.title` | the alias ID | Card title, up to 128 Unicode code points |
| `models[].hub.description` | empty | Card text, up to 1024 code points; line feed and tab allowed |
| `models[].hub.tags` | `[]` | Up to 16 unique nonempty tags of 64 code points each |

**What is public.** Only ID, title, description, tags and currently enabled declared capabilities are public. Provider IDs/URLs, upstream model names, credentials, private models and prices stay out of this projection. Cards are plain text, not executable HTML or a provider health report.

**What is never listed.** Wildcard aliases cannot be published. Disabled/unpublished aliases and aliases without an active capability are omitted. Both flag-off and UI-off return 404; public responses are no-store.

## Manage publication

In Model catalog, an administrator with `models:manage` and `admin_model_editor` edits the existing alias and reviews its public fields:

- Title is limited to 128 Unicode code points, description 1024, and up to 16 unique nonempty tags of 64 code points.
- Unsafe control characters are rejected; description alone permits line feed and tab.
- Published IDs with more than 128 code points need an explicit bounded title.

Omitted YAML `hub` retains the older model shape; `published:false` unpublishes.

:::caution[Updates replace the whole model]
Model API updates replace the full model: omission or `hub:null` clears its publication metadata, so clients must preserve unrelated saved fields when editing.
:::

The existing PUT `/api/v1/admin/models/{id}` accepts `model.hub` with the current control version. The complete candidate is validated; successful changes persist and audit with the request ID, while stale versions are 409. Readers and team roles cannot publish. Unrelated model edits preserve dormant publication metadata even when the feature is off.

Deleting an override restores its YAML definition, including publication. Review the warning before reverting a public alias. To revoke YAML publication, change the declaration or save an explicit unpublished override. Publication/revocation changes metadata visibility; it never rotates a key, migrates usage, retargets a provider or authorizes a request.

**Unpublish** uses POST `/api/v1/admin/models/{id}/unpublish` with only the current `{version}`. This narrow, audited operation flips publication off without accepting a model patch, and remains available after a classified enterprise license expires.

Ordinary model edits remain protected. Live model permission, CSRF, feature/editor flags and CAS still apply; extra mutation fields are refused. Disabling the public flag also hides the entire Hub. Revocation stops newly served publication; it cannot recall copies visitors already made.

## Registry capabilities

- External discovery keeps source origin, successful timestamp, freshness, partial-source failures, published parameters, modalities and lifecycle; source facts never silently change routing or billing.
- Local route publication uses only reviewed safe alias fields, independent of the private external catalog.
- [Advisory cost calculation](/docs/features/cost-calculator/) has its own default-off flag, exact source/target quotes and per-request/day/30-day coverage; it does not publish private pricing on the anonymous Hub.
- [Attributed rankings](/docs/features/model-rankings/) expose the licensed external Epoch general ECI profile with exact scores, source intervals, snapshot provenance and explicit coverage. They are separate from private gateway analytics, coding/value cohorts and actual inference access.

See [automatic pricing](/docs/features/automatic-pricing/), [access control](/docs/features/access-control/), [feature plans](/docs/features/entitlements/), [console](/docs/features/console/) and [operations](/docs/operate/operations/).
