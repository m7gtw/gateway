# Architecture

[Home](../README.md) · [HTTP contract](../api/openapi.yaml) · [Console](console.md) · [Capabilities](capabilities.md) · [Telemetry](observability.md) · [Operations](operations.md) · [Deployment](deployment-modes.md) · [Pricing](pricing.md) · [Security](security.md)

## Signed assurance and durable MFA authority

[Federated MFA](federated-mfa.md) uses a separate typed YAML/API/console policy so existing OIDC/SAML writers keep their contracts. Proof is checked after cryptographic verification and before JIT or session issuance. A provider/epoch wrapper surrounds the existing federated identity marker; each federated read observes current SQL authority even when its replica has no local requirement. Policy and relevant flag transitions fence matching sessions and flows. Authentication freshness is a callback condition, not local-session TTL. Quiesce all replicas for the protocol-marker upgrade; no mixed-version assurance is claimed.

```mermaid
flowchart LR
  IdP[IdP authentication with required factors] --> Signed[Signed identity and assurance proof]
  Signed --> Verify[Signature issuer audience and nonce checks]
  Verify --> MFA[Exact context methods and auth-time policy]
  MFA --> Authority[Current provider policy and durable epoch]
  Authority --> Local[Existing local identity or approved JIT]
  Local --> Issue[Atomic session issuance with bound epoch]
  Issue --> Read[Every federated read checks current SQL epoch]
  Edit[Authorized versioned policy or flag change] --> Authority
```

## Named OIDC trust and live authority

[Named OIDC providers](oidc-providers.md) keep up to eight boot-admitted trust slots separate from the legacy singleton. Provider-specific callbacks, cookies and token verifiers resolve only explicit provider-scoped links to existing local users. A versioned PostgreSQL policy overlay and monotonic security generations fence late flows and revoked sessions across replicas. Boot trust is read-only/restart-required; mutable policy has YAML/API/console parity. Anonymous metadata contains only safe labels and exact start paths. [Google/Microsoft admission](oidc-vendors.md) reuses this boundary with exact official issuer/tenant checks and vendor-isolated generation changes; it adds no identity store, schema or protocol framework. Native cloud-provider qualification remains separate from the local dual-Keycloak profile.

```mermaid
flowchart LR
  Trust[Boot issuer and client trust] --> Profile[Named provider ID]
  Vendor[Named vendor admission switches] --> Profile
  Policy[Versioned policy and durable generation] --> Profile
  Profile --> Flow[Provider-bound PKCE state and nonce]
  Flow --> Verify[Issuer audience signature and generation checks]
  Verify --> Link[Explicit subject to existing local user]
  Link --> Session[Live local RBAC session]
  Policy --> Revoke[Security changes fence flows and sessions]
```

## Federated identity creation and correlation

SAML and OIDC verify the external identity before the optional JIT boundary. Static mappings and SCIM links take precedence; an allowlisted first login creates a local user pending approval by default, never an IdP-granted role or team. Migration 115 aligns JIT issuer storage with the admitted 2048-byte SAML boundary without rewriting migration 108. OIDC with JIT enforces the same byte ceiling at configuration time; static-only OIDC is unchanged.

```mermaid
flowchart LR
  Callback[Verified SAML or OIDC callback] --> Local[Static mapping or SCIM link]
  Callback --> Allowlist[JIT domain or group allowlist]
  Allowlist --> Identity[(Unique protocol, issuer, subject)]
  Identity --> Pending[Local user pending approval]
  Pending --> Approval[Administrator approval and team assignment]
  Local --> Session[Local session with live RBAC]
  Approval --> Session
  Callback --> HTTP[HTTP request ID and trace context]
  HTTP --> Audit[Creation audit and structured logs]
```

The HTTP request ID remains the creation audit/log correlation key. SAML AuthnRequest IDs use `saml_request_id` and link the browser flow; they never substitute for `request_id`. Wire verification, replay cache, generation revocation and role enforcement remain unchanged. See [SAML](saml.md) and [JIT provisioning](jit-provisioning.md).

## Console handoff ownership

Captured conversations move from authorized Evals views to Playground through a single-use, tab-memory queue bound to the committed session/access generation. Source cancellation and immediate logout revocation reject late responses; browser storage is not a transport. This is client privacy/lifecycle control, not an authorization grant or a new backend API. See the [handoff contract](playground.md#open-a-captured-conversation).

## Model registry and explicit publication

The private advisory registry and configured route inventory are separate from the public Hub. A default-off operator flag selects a safe projection from the same immutable model snapshot; only explicitly published active non-wildcard aliases enter it. The existing versioned model writer owns publication/revocation and correlated audit. No public read fetches provider catalogs or gains inference authority. Public skill metadata uses a bounded per-replica cache whose typed policy shares the publication writer. Waiters retain independent cancellation/deadlines; local invalidation fences old fills, and other-replica changes have explicit TTL visibility. Public previews apply the same disclosure flags and cached projection as public endpoints. An anonymous browser loads only this projection, while real model requests retain their normal identity, plan, scope and budget admission.

```mermaid
flowchart LR
  Feeds[Public source metadata] --> Private[Privileged advisory registry]
  Feeds --> Research[Flagged safe original-source research]
  History[Original catalog revisions and first parents] --> Research
  Runs[Original benchmark run summaries] --> Capture[Coherent revision and method validation]
  Capture --> Research
  Research --> PublicRegistry[Public model and benchmark pages]
  Operator[Authorized operator] --> Writer[Versioned model publication]
  Writer --> Snapshot[Validated model snapshot]
  Snapshot --> Filter[Flag and publication allowlist]
  Filter --> Hub[Public safe cards]
  Snapshot --> Inference[Normal authenticated inference]
  Key[Identity scopes plans and budgets] --> Inference
```

See [model registry and Hub](model-registry.md); discovery never implies publication or permission.

## Complete public general capability

The independent public general-research flag reuses the accepted original ECI parser/cache under the public registry operation policy, with bounded admission before source clone/fetch/projection. Safe public rows retain full-source ranks, point scores (including negative values), intervals and source dates; no private catalog, account, alias or usage join occurs. Public navigation projects only publication availability, including Hub and documentation. Private rankings/selected comparison remain separate authorized consumers. See [general research](general-quality.md).

## Original coding and reported-value research

Independent operator flags authorize public coding and source-reported same-run value, with no private catalog/session/price queries. A bounded original-source refresh resolves an immutable repository revision, verifies the expected dataset/license and captures every submission coherently before atomically replacing its cache. The existing registry policy bounds the whole operation. Exact server ratios preserve run identity, agent/settings, source decimals and unknown cost/time completeness; unknown or zero cost cannot create infinite/free value. General ECI remains a separate scale. This is read-only research, not evaluation execution, routing or ledger accounting. See [coding/value contracts](coding-value-benchmarks.md).

## Source lifecycle and revision history

Independent read-only publication flags separate current source-declared lifecycle metadata from original repository history and its dependent RSS. History resolves immutable commits and each actual first parent, normalizes both with the same safe parser and retains bounded page-keyed projected events, never raw arbitrary source JSON or private audit. Exact listing identity and canonical native values avoid fabricated additions/price edits. Atomic refresh and cancellation/stale rules reuse the registry policy; RSS has fixed original absolute links and trusted XML content. No runtime Git executable, store, notification worker or financial mutation is introduced. See [history contracts](model-history.md).

## Stateless advisory quotes

The cost calculator reads approved fixed catalog origins or the existing resolved exact target rate and applies pure rational USD arithmetic. Selection/quantity JSON cannot supply a price or URL. A content-derived basis identifies rate/provenance independently of quantities and planning periods; it is not a signed budget/payment authorization. Unknown/conflicting/partial coverage is retained. The route uses existing global catalog sessions, no new store, provider inference or background worker. Public Hub projection stays price-free; [quote contract](cost-calculator.md).

## Build-time feature defaults

The dedicated [edition manifest](edition-defaults.md) selects validated flag defaults before compilation and matching distribution profiles. Explicit operator configuration and versioned overrides keep precedence. This does not define licensing, plan rights or infrastructure provisioning.

## Offline signed activation

The optional license verifier uses the compiled public trust catalog and makes no network call. A private boot block holds YAML activation; managed overrides use the existing encrypted, versioned control snapshot and canonical migration96. Only safe status is projected. Vendor private signing material stays outside the gateway. Existing traffic/authentication/quota behavior is independent of expiry status; trial activation adds a durable PostgreSQL ledger and terminal expiry/clock state; plan ceilings are applied at their separate authorization/admission boundary. See [license activation](licensing.md).

## Organization plan intersection

An opt-in organization plan adds a ceiling above the current team plan without modifying the operational feature snapshot or RBAC. Inference admissions and scoped prompt/skill reads resolve current team/organization authority plus both effective plans in one bounded SQL snapshot, with no grant cache between requests. Versioned management uses actor authorization, organization-row locking, catalog serialization and atomic audit. Missing organization assignment preserves the team-only contract; dormant assignments still protect plan references. Migration103 is additive. [Plan contract](entitlements.md#optional-organization-ceiling).

## Feature plan admission and new-grant licensing

`feature_plan_entitlements` is default off. A complete applicability catalog separates tenant ingress/resources, alias policies and scoped views from operator safety/infrastructure. A public admission loads one coherent rights snapshot; internal HTTP calls replace inherited decisions and Realtime responses refresh independently, including the busy branch. Model policies deny before helper/cache/provider effects; the canonical Chat boundary also protects translated consumers. Scoped console projections never rewrite operational flags; database queries filter eligible memberships before aggregation. Prompts/skills retain their stronger transactional read filtering.

License status is confined to new-grant/control-plane admission. Entitlement serialization plus shared control/trial locks protect plan, assignment, revert and YAML/feature activation; migration104 preserves approved bases and classified activation across expired restarts. No license arrow enters existing inference. [Contract](entitlements.md).

## Console presentation

The pricing and resilience snapshots use `InsightPanel`, a shared presentation component for the header, the refresh action and the description. Each panel keeps its own query state, errors and authorization/flag state. The component does not call the API or change contracts: the `.panel` surface does not control the global flow; dimensions and spacing live in the component. See [frontend criteria](frontend-quality.md).

## Persistence operation ownership

The current concrete PostgreSQL store serves authority/configuration, financial quotas and events/analytics through distinct typed operations. Durable receipt/event/valuation finalization is one transaction; quota measurement/settlement and that finalization are separate commits. Revocation denies subsequent authorization while an admitted operation keeps its captured ownership and history. Ordinary post-response recording is best effort; configuration can retain a valid published snapshot through a database outage. See [persistence contracts](persistence-contracts.md). This introduces no adapter selection or split-store protocol.

## PostgreSQL recovery boundaries

The existing pool can replace a lost backend; it does not acknowledge a transaction whose final write failed. Previously committed authority, financial settlement and history remain independent of that failed transaction. A process restart retains committed PostgreSQL state and pending uncertainty; receipt lease recovery does not replay a provider request or release an unproven reservation. The standalone recovery profile uses a stable endpoint and persistent volume and is separate from external TLS or managed-cloud certification. See [PostgreSQL recovery](managed-postgres.md#current-standalone-recovery-profile).

## Persistence migration sequence

The startup runner owns a dedicated session and the existing advisory-lock identifier across one transaction per migration. It rejects unknown/newer history before mutations, preserves completed prefixes after a later failure and resumes at the first pending step. Schema-only adoption after v91 is ordered v92 (quota metadata), v93 (cost adjustments), v94 (timeout classification), v95 (stream-clock overrides). Legacy development markers v193/v194 are retained and validated against their corresponding schema before recording canonical v94/v95. This prepares storage without activating the later feature slices or changing the public API, YAML or console. [Upgrade behavior and precautions](operations.md#how-a-schema-upgrade-runs).

## Failure ownership and local export diagnostics

Contextual gateway failure helpers own one safe cause, response code/status and correlation fields; protocol serializers preserve their established envelope. Provider HTTP failure events describe attempts, joined to final request outcomes by trusted IDs. The source gate checks recognized response writers and reviewed exceptions; deterministic fault injection and code review cover actual behavior. Store errors propagate to their owning request/worker boundary. Exporter/shutdown diagnostics use the base JSON sink while bypassing failed export, so failures cannot recursively enqueue themselves. No new data-plane dependency or logging pipeline is introduced.

## Request telemetry and stop ownership

The request path uses typed log attributes and bounded context-ID working storage while retaining the same JSON/OTLP schema and explicit attempt IDs. The existing emergency stop contributes a cancellation cause to the request context; parent cancellation/deadlines propagate normally and completed handlers detach from the stop without falsely cancelling receipt work. Response headers may share storage only with independent append capacity. These are internal implementation choices, not new API/configuration or worker boundaries; the Mermaid data flow below remains the same. See [telemetry](observability.md), [operations](operations.md#emergency-stop-panic).

OTLP destinations are resolved once at boot from per-signal environment overrides, typed YAML or loopback defaults. The private applied snapshot survives configuration cloning/refresh; the administrative projection contains only enabled/configured/source/restart metadata. Export remains bounded and asynchronous, and an unavailable Collector does not gate the data path. Endpoint changes require a rollout; this is not the generic runtime settings registry. See [destinations and startup](observability.md#destinations-and-startup).

Provider edits retain typed authentication options through API/UI roundtrips. The existing global version lock serializes metadata, encrypted-key state and audit: static blank edits can retain material, while an explicit nonstatic switch clears it and a return requires a fresh key. YAML reversion remains an explicit base restoration. Historical unused ciphertext is ignored on read, preserved at boot and cleared only by an explicit validated nonstatic Save with version/audit. There is no schema change or startup sweep; provider edits are frozen during mixed-version rollout. The protocol catalog is shared validation data, not a new adapter/registry; cloud-origin trust and existing flags remain. See [provider edits](providers.md#editing-a-connection).

## Shared consumed parameter definitions

The immutable typed registry drives validation, defaults, safe projections and generated console constraints for the implemented HTTP/lifecycle, network, pool, PostgreSQL, admission/runtime, stream/routing/resilience, cache, application and bootstrap/provider schema families. Safe versioned definitions are separate from applied values/origins; an unknown construction stays unavailable. Existing view permissions and restart semantics are unchanged, and the generator never loads operator secrets. Default API metadata preserves exact V1five; explicit V2 preserves fourteen definitions and explicit V3 adds the three pool definitions. Explicit V4 adds nine PostgreSQL duration definitions for twenty-six in total, preserving each prior version. Explicit V5 adds six admission and three runtime policy definitions for thirty-five in total. Explicit V6 adds nineteen existing managed policy fields for fifty-four definitions. Explicit V7 adds eleven cache policy definitions for sixty-five; private connection/TLS references retain their typed domain schema. Explicit V8 appends seventeen application policy/schema definitions for eighty-two, including a bounded map rather than an invented count parameter. Explicit V10 appends ten consumed routing/guardrail/quota policies for ninety-six. Explicit V11 appends four required entity schema choices for one hundred. Explicit V9 appends four consumed TLS/provider schema definitions for eighty-six; context-specific authentication choices remain separate from endpoint trust and private operator values. Their required members, inheritance and creation presets retain distinct meanings; existing managed writers remain separate from YAML rollout. The current console requests metadataV23 and validates consumed rows against the trusted generated catalog; older V2 fetches and the historical generic helper default12 remain compatible. Exact known V1/V2/V3/V4/V5/V6/V7/V8/V9/V10/V11/V12 catalogs are accepted; a malformed present catalog is unavailable. Integer raw-zero default sentinels are explicit: HTTP pool zero has no added ceiling, PostgreSQL max zero selects ten, and PostgreSQL min zero is real. The two session timeout policies allow exactly zero or a duration from 1ms to 24h, with an explicit unlimited-zero marker; their default text `60s` is distinct from the equivalent captured `1m`. Selected connection startup values retain their own precedence and whole-millisecond contract. Boolean null bounds remain typed; the catalog never changes startup values. Other configuration families remain separate until migrated through their real consumers. See [parameter registry](parameter-registry.md).

Nine more consumed definitions cover six admission inputs and three Go-runtime policies. Their shared constraints preserve raw default/automatic/off selectors, positive input ranges and the separate applied/observed contracts. Existing cgroup arithmetic, memory floors, pool headroom, pre-main Go environment selection and exact-byte observation are unchanged. The registry is not a live sizing engine or a new configuration writer; existing Infrastructure/Runtime consumers use the trusted generated definitions without widening view/role boundaries. See [network policy](network-configuration.md) and [runtime policy](runtime-configuration.md). This changes no service or Mermaid data-flow boundary.

## Captured HTTP boot settings

The startup HTTP resolver applies three validated duration settings once and stores a private value-only snapshot before constructing the gateway. The listener, safe startup log and administrative read-only rows share that capture; later flags/configuration refreshes preserve it. A narrowly typed visibility flag gates the new API/card without controlling HTTP protection. Programmatic factories without this capture report unavailable applied values. This extends the existing snapshot/configuration flow without a new service or generic settings registry; [HTTP budget contract](http-input-limits.md).

The same private server block captures readiness-target selection at startup, but exposes only source/selection under the existing visibility flag. It never adds the URL to public configuration JSON or changes the three HTTP duration rows. The standalone CLI uses a pure strict structural decoder without provider-secret resolution, then a bounded no-redirect HTTP request with correlated IDs. Its per-invocation selection is separate from the process's startup metadata. Existing listener acceptance remains authoritative when automatic target derivation is unavailable. This adds no service, database schema, hot writer or data-plane dependency; see [CLI contract](cli.md#healthcheck).

## Private configuration snapshots

Control-plane edits copy the validated snapshot and restore its JSON-excluded boot blocks before publishing it. Realtime settings survive the initial database refresh and later mutations; per-key maps and MCP OAuth/scopes/schema approvals are independently owned. Captured OTLP provenance, stream clocks and durable receipt ownership are preserved. Configuration JSON stays private through omission, rather than exposing boot trust to make copying work. This is an internal ownership repair under existing feature flags; it adds no route, hot editor, schema or deployment component. See [configuration ownership](configuration-parity.md#private-snapshot-ownership) and [Realtime settings](realtime.md#how-to-turn-it-on).

## Generation and relay ownership

The boot opt-in `stream_admission` separates generation slots from detached relay room while retaining the input-body reservation until completion. Full relay room falls back to the existing held generation slot, without rejecting or replaying the admitted stream. Applied boot limits/source are a single snapshot exposed read-only through the existing API/console; no live resizing or global configuration registry is introduced. Logical buffer budgets and nominal overhead remain distinct from physical RSS. See [network controls](network-configuration.md#stream-relay-admission).

Independent [stream clocks](stream-timeouts.md) are a separate runtime opt-in. Each operation owns one configuration snapshot and maximum-duration budget, plus per-attempt first-byte/provider-read idle and downstream write-stall clocks. The global versioned editor stores only four network clock overrides through canonical schema95; timeout metadata uses canonical94. It neither resizes boot admission nor changes durable receipt ownership. A typed clock cause is distinct from client cancellation, administrative stop and provider transport errors.

## Goals and boundaries

Validation infrastructure has its own [owned-run boundary](validation-isolation.md): local per-run PostgreSQL/cache projects and per-checkout artifact serialization, separate from production component selection. This changes development/CI orchestration, not the runtime data flow below.

The gateway is a **modular monolith** with the data plane and the console in a single Go process. Every inference call goes through authentication, authorization, alias resolution, target selection, dispatch and observability. The base configuration is declarative, versioned and validated YAML; model overrides are persisted and validated before activation. Helm values configure only the deployment and do not change the application's precedence. The static frontend, OpenAPI, public reader assets and edition-selected default YAML are embedded in the binary. Unset GATEWAY_CONFIG selects this profile independently of the working directory; an explicit file stays strict. The frontend uses the same-origin administrative API. Credentials and required services remain operator inputs.

```mermaid
flowchart LR
  Client[Client / SDK] --> API[Public API /v1]
  API --> Auth[Identity and team policy]
  Auth --> PlanAdmission[Team / organization feature admission]
  PlanAdmission --> InstanceAdmission[Instance slot and input-body reservation]
  PlanAdmission <--> PG
  Control --> GrantApproval[Atomic new-grant and classified activation approval]
  SignedLicense[Offline signed license] --> GrantApproval
  GrantApproval --> PG
  InstanceAdmission --> Alias[Validated alias and capability]
  Alias --> Quota[Shared budget reservation and opt-in TPM]
  Quota --> Tags[Finite taxonomy and defaults from the authenticated team]
  Quota <--> PG
  Approved[Approved rates per connection and model] --> Quota
  Upstream --> Relay[Optional detached relay room]
  Relay --> Proof[Immutable terminal metering per protocol and unit]
  Proof --> Settle[Idempotent settlement or held reservation]
  Proof --> PG
  Control --> Accounts[Explicit assignments and durable alerts]
  Accounts --> PG
  Billing[Native exports and attested costs] --> Finance[Reconciliation and financial coverage]
  Finance --> PG
  Control --> Finance
  Archive[Transactional archive of the terminal ledger] --> PG
  Alias --> Jobs[Durable video intent without replay]
  Jobs --> Quota
  Jobs --> PG
  Settle --> PG
  Alias --> Guard[Input and output guardrails by policy]
  Guard --> Quota
  Tags --> CacheGate[Authorized, opt-in exact and semantic cache]
  CacheGate --> Router[Target selection]
  JWT[JWT access token and explicit binding] --> Auth
  Groups[Verified OIDC claim and login restriction] --> Sessions
  IdP[IdP logout assertion] --> Sessions[Federated sessions and replay]
  Sessions --> PG
  Router --> Latency[Opt-in local passive preference]
  Latency --> TargetAdmission[Per-target queue and cap in the process]
  TargetAdmission --> Adapter[Per-protocol adapters: Anthropic, Gemini, Bedrock, Cohere, SageMaker, OCI and media]
  Adapter --> Upstream[Upstream provider / model]
  API --> MCP[MCP registry and execution]
  MCP --> Trust[Boot trust and per-tool grants]
  Trust --> MCPRemote[Authorized MCP server]
  Operator[Operator] --> UI[Console /ui]
  UI --> Control[Administrative API /api/v1/admin]
  Control --> Validate[Validation and optimistic versioning]
  YAML[YAML and Secrets] --> Validate
  Validate --> Snapshot[Atomic snapshot]
  Snapshot --> Auth
  Snapshot --> Router
  Control --> PromptAccess[Admin or opt-in per-team read]
  PlanGate[Opt-in additional plan cap] --> PromptAccess
  PG --> PlanGate
  PromptAccess --> Prompts[Prompt revisions and explicit publishing]
  Prompts --> PromptValidation[Published profile: flat strings or bounded JSON Schema]
  PromptValidation --> LocalRender[Local one-pass render; no network or code]
  Prompts <--> PG
  PG --> AlertOutbox[Individual alert outbox]
  PG --> Digests[Opt-in additive owner-isolated digest snapshots]
  Digests --> AlertOutbox
  AlertOutbox --> AlertChannels[Approved external notification channels]
  Retention[Opt-in, bounded retention worker] --> PG
  Control <--> PG[(PostgreSQL)]
  Auth <--> PG
  API --> Events[Usage metadata]
  Events --> PG
  API --> OTel[OTLP logs and traces]
  OTel --> Collector[Optional collector]
  API --> SpanQueue[Opt-in bounded span queue, non-blocking]
  SpanQueue --> SpanWriter[Span writer: sampling, ledger costs, batch COPY]
  SpanWriter --> PG
  API --> Metrics[Prometheus metrics]
  YAML --> Price[Manual rates + revisions]
  Feeds[Public feeds and community map] --> Worker[Bounded pricing worker]
  Worker --> Rates[Cache of fetched rates]
  Price --> Rates
  Rates --> Events
  Events --> Estimate[Per-event estimate and coverage]
  Events --> Evals[Eval captures, rules and judges]
  Evals --> PG
  Events --> LogSinks[Log destinations: S3, GCS, Azure Blob, Langfuse, Datadog and HTTP]
  Vaults[Vaults: Vault, Conjur, AWS, Google and Azure] --> Snapshot
  Estimate --> PG
```

The admin or viewer token creates a signed session; a viewer reads all global console data and the backend blocks its mutations. With `console_users`, migration v10 stores named users, a token hash and state; the signed session carries the ID and looks up role/state in the database on every request. PostgreSQL v11 records `team_viewer` memberships; v12 versions transactional editing of roles/memberships. The session reads both in one SQL snapshot per request. PostgreSQL v13 versions the display name of console teams; the ID stays stable in key and usage references. Reads of usage, request IDs, keys and teams are filtered on the server, and the other administrative routes stay denied. An administrative mutation passes the authenticated actor to the transactional audit. The control plane manages model overrides, OpenAI-compatible, Anthropic Messages, Gemini GenerateContent, TypeSafe System One or Cloudflare Workers AI providers, the MCP registry and operational flags, plus teams and managed credentials. YAML keys and boot flags remain declarative; runtime-safe flags use a YAML base with a PostgreSQL v8 override. Replicas sync overrides every five seconds; optimistic versioning prevents two writes over the same state. Valid managed credentials are looked up in the database on every request by default. The explicit default-off [managed credential cache](managed-key-cache.md) permits bounded process-local verified plain-bearer snapshots, with hard expiry/retirement proof, local invalidation and documented replica revocation windows; sensitive financial/attribution, JWT, ephemeral and session paths stay live. If the database fails after startup, the data plane keeps the last valid snapshot; live managed-key authentication, applicable RPM and active team policy fail closed with503; the optional eligible cached-auth profile never bypasses downstream policy/financial storage requirements. YAML keys stay independent of the database only when no applicable policy queries it. Edits and analytics fail until recovery. PostgreSQL is mandatory at startup for every installation profile, independent of these flags; the optional authentication cache does not remove that requirement. The RPM admission path evaluates effective key/team policies before reading the body and before dispatching upstream; PostgreSQL v9 serializes the window counters in one transaction. An applicable policy fails closed if the database is unavailable.

## Contracts that must stay stable

1. A **public model** is an alias; one or more targets implement it. Targets belong to a protocol family and declare capabilities. The alias keeps clients from depending on provider names and credentials.
2. **Capability** is declared per alias; the data plane forwards native protocols and converts formats only through explicit adapters: Decisions/System One under a profile and a flag, and Chat Completions or media through the connection's protocol ([adapters](capabilities.md#what-is-translated)). The native handlers and the decisions bridge have their own contracts; future extractions must start from the existing real cases. Semantic differences get their own profile or adapter; parameters that cannot be represented in a conversion are explicitly rejected.
3. An **identity** represents a user, an application or a service account. A credential authenticates an identity; route scopes and allowed models authorize each operation. A managed key's team takes part in inference policy; console user memberships restrict reading and administration separately. Key type and commercial plan are distinct dimensions.
4. A **feature flag** controls operational availability; an **entitlement** controls the rights of the team's plan ([plans](entitlements.md)). A global flag does not grant access on its own. Evaluation will be centralized once there are persistent tenants.
5. The **MCP registry** is a catalog of servers and metadata with visibility by scope and team; YAML is the base and the console/API can create, edit, disable and revert entries. Execution is a separate REST facade under boot trust/flag on the 2025-11-25 profile; the registry alone neither authorizes a tool nor proves health. Its identifier and authorization model are already separate from the LLM aliases.
6. **Correlation** accepts or generates `X-Request-Id`, creates a server span and one child span per attempt, propagates W3C `traceparent` and repeats the ID as `correlation_id` in the logs. Aggregated metrics do not use IDs as labels. The [observable journey](observability.md) exists in D0; exact replay does not.
7. **Usage and cost**: D0 events record identity, operation, model/provider, status, duration and correlation IDs. Tokens are included when JSON or a validated SSE profile reports usage. The [price book](price-book-management.md) has its own revisions, and [valuation](usage-valuation.md) attaches an immutable rate to an event with explicit coverage. Without `durable_usage`, usage stays best effort. The durable receipts profile is described below; imported costs have their own reconciliation trail and explicit coverage; budget/TPM reservations have a [separate ledger](budgets-and-tpm.md).

## Failure flow

- A request gets a total deadline and a size limit. Local concurrency is bounded; the excess returns 503.
- In operations that allow fallback, a target with a transport error, 429 or 5xx lets the request move on to the next configured target **before** the response starts, and a target that cannot express the request in its protocol is skipped without a call. Stateful Responses (`previous_response_id`, `conversation`, background, containers, hosted tools) get neither retry nor fallback; stateless ones behave like chat. With an explicit [retry policy](inference-retries.md) each target gets bounded sends before the next target, only before the first byte reaches the client.
- After the first SSE byte, the stream belongs to the chosen target. There is no transparent recovery across providers at that point. The client sees the interruption and can decide to repeat the operation.
- The request context cancels the provider call when the client disconnects or the deadline expires. Process shutdown waits for in-flight requests for a bounded time.
- OTLP logs and spans use bounded queues off the data path. A collector failure loses telemetry and increments an internal counter; it must not hold up LLM calls.
- A failure to write usage produces a `usage_record_failed` log, without changing the provider's response. Administrative queries and edits return 503 while the database is unavailable.

## Concurrency and memory in Go

Per-team access policy lives in the control plane as a YAML base with a PostgreSQL v15 override, with an individual version per team. The data plane reads the override on every call from a key bound to a team and intersects scopes/models; no policy means deny, and a database outage means 503. This favors immediate revocation and adds one query to the critical path. Database capacity and p95 latency need to be measured before promising scale.

The HTTP server and the transport reuse connections. Each request has an explicit concurrency limit and timeout. Long-lived goroutines are owned by the process and stopped at shutdown; we do not create one goroutine per SSE event. The stream copies small chunks and flushes, without holding the whole response in memory. Input size is bounded. Non-chat routes buffer up to 8 MiB; that decision needs review before large files and high load. Future asynchronous queues will have defined capacity and overflow policy; durable work will need its own storage/worker.

Review rules: all new shared state needs an explicit owner and synchronization; `go test -race` is part of the full gate; memory, goroutine and latency metrics are measured under load before any GC tuning. `GOGC` or `GOMEMLIMIT` are not tuned by intuition.

**GC pacing (existing profile).** The gateway retains GC percentage 200 and automatic soft memory selection at 90% of a recognized cgroup limit when the corresponding Go environment override is absent. These defaults came from earlier local profiling; this configuration reconciliation adds no new performance measurement. Policy, actual observations and restart provenance are documented in [Go runtime settings](runtime-configuration.md); the historical method remains in [performance methodology](performance/method.md).

The Go limit includes runtime-managed memory such as stacks, excludes other memory, and is soft. It can be exceeded and does not guarantee container/RSS safety or absence of OOM. Admission memory accounting and OS resource limits remain independent. The private runtime block copies all three policy pointers and the value-only startup capture; the JSON-excluded inventory is now 25 blocks.

## Evolving without premature abstractions

The current code has `config`, `gateway`, `store`, `telemetry` and `web` as concrete boundaries. The native protocols and the decisions bridge already provide concrete cases; any interface extraction must reduce demonstrated duplication among them while preserving their contracts. For policies, the first mechanism is internal and typed; external plugins run in the sandboxed WebAssembly [extension runtime](extensions.md), with signed modules, no ambient capability and a fresh instance per call. The architecture reduces the reach of future changes, but **does not promise that no refactoring will ever be needed**.

## Specification-driven development

For each capability: update the [OpenAPI](../api/openapi.yaml) and the schema/configuration, declare error semantics and compatibility, add contract tests, implement, and document the capability matrix. Relevant design changes get a short architectural decision record. The roadmap lists the acceptance conditions per phase.

## Additional implemented boundaries

- [RBAC](access-control.md): central authorization by resource/action and denial of unknown routes. The session snapshot belongs to the request; a failed re-query cannot turn a team read into a global one. The next request revalidates role, state and memberships in PostgreSQL.
- [OIDC](oidc.md): Code + PKCE, state/nonce and signature verified in the backend; an immutable subject points to an existing local user, with no privileges derived from email or claims. The trust configuration is declarative and requires a rollout.
- [Automatic pricing](automatic-pricing.md): targets resolved by official connection + upstream ID; public sources in a bounded cache, with an unknown state when they are missing. There is no billing ledger.
- [Decisions](decisions.md): conversion between formats is explicit and limited; the other protocols stay native. A new route/flag does not prove fidelity for every model.
- [Destination health and circuits](resilience.md): bounded process-local passive state by default, optional PostgreSQL shared circuit admission and active endpoint observations with database-clock leases. Captured account/network/policy generations fence late results; private read-only probes never certify inference or produce financial usage.

```mermaid
flowchart LR
  Browser[Console] --> Session[Session and RBAC]
  Browser --> OIDC[Code and PKCE]
  OIDC <--> IdP[Google or Keycloak]
  OIDC --> User[(Local user and memberships)]
  Session --> User
  Client[Inference client] --> Flags[Flag, key and team policy]
  Flags --> Adapter[Protocol or Decisions adapter]
  Adapter --> Breaker[Per-target circuit breaker]
  Breaker --> Provider[Provider]
  Feeds[Official catalogs and community map] --> Cache[Bounded cache and source]
  Cache --> Pricing[Automatic advisory pricing]
  Manual[Explicit manual YAML] --> Pricing
  Pricing --> Session
```

## New execution boundaries

A managed key's credentials have generations independent of the global configuration version. Price book overrides use the global version; the editor draft keeps the version it captured. Weighted routing and admission are owned per process; the Responses choice stays in the declared order. The admission slot follows the upstream body until EOF/Close. See [rotation](key-rotation.md), [pricing](price-book-management.md) and [routing](routing-and-admission.md).

The pricing worker refreshes the cache off the inference path; each eligible event captures its rate, with no synchronous network call. Usage and valuation are inserted in the same transaction with an idempotent internal ID, but the write is best effort when `durable_usage` is off. Unknown/partial/unvalued amounts do not enter the known subtotal as zero. [Valuation](usage-valuation.md).

MCP execution is a protocol client with the server's own credential, immutable trust and per-tool grants, separate from the administrative session and from the editable registry. The Playground also requires its own inference key. [MCP](mcp-execution.md) · [Playground](playground.md).

At shutdown, readiness switches to 503, new operations are denied and HTTP drains before closing synchronizers, PostgreSQL and exporters. The console HTML includes its JS/CSS with exact CSP hashes, avoiding a dependency on a second request to a different replica version. This does not certify arbitrary schema/API compatibility across releases. [Availability](kubernetes-availability.md) · [Bundle](frontend-bundling.md).

## JWT access, logout and explicit cache

[Inference JWT](jwt-inference.md) authenticates a subject under boot trust and binds it to an existing managed identity, whose authorization stays in PostgreSQL per request. The profile requires an access token explicitly typed `at+jwt` and does not imply compatibility with any JWT/IdP. The token does not create a user, team, role or scope. [OIDC logout](oidc-logout.md) is a different flow: an IdP assertion revokes a persisted federated session, with shared replay/tombstone records; local sessions stay independent. The epoch follows an operational rollout/rollback discipline; its format is validated, but there is no monotonic record of old epochs.

The [exact cache](exact-cache.md) sits after authentication, team/RPM policy and alias validation; only the bounded opt-in profile is eligible. Content stays in bounded per-process memory, and a hit does not mean a new provider charge or new provider tokens. [Managed resilience](resilience-management.md) shares versioned configuration; circuit observations stay local by default and optionally use fenced PostgreSQL state. The snapshot uses one named return per domain and a deep copy of the private trusts; public serialization keeps omitting them. [Per-field parity](configuration-parity.md) lists the boot and lifecycle exceptions.

## Summary and investigation in the console

```mermaid
flowchart LR
  UsagePage[Usage: summary, applied selection and tabs] --> Read[Authorized metadata query]
  Read --> SQL[Aggregations by time and identity]
  SQL --> Events[(Persisted events)]
  UsagePage --> Estimates[Decimal estimates and coverage]
  Estimates --> Snapshot[SQL snapshot before paging]
  UsagePage --> Logs[Logs: same IDs and window]
```

The screens have independent state and cancelable queries. Aggregates and top-20 lists are neither complete facets nor a source of authorization. [Experience and limits](analytics-experience.md).

## Durable usage, plans and retries

See [durable receipts](durable-usage.md), [plans and entitlements](entitlements.md), [bounded retries](inference-retries.md) and [login transport](console-login-transport.md). `durable_usage` changes acceptance before the provider to fail closed; later finalization does not change the bytes already sent. Without that flag, the usage write stays best effort. Plans cap MCP/cache and, with their own flags, prompt reading and private per-team skill distribution; they do not grant permission. Retries require an explicit policy and can cause additional charges; they do not cover Responses/streams/tools.

```mermaid
flowchart LR
  Auth[Identity, scopes and team policy] --> Rights[Plan as an additional cap]
  Rights --> Receipt[Receipt confirmed before sending]
  Receipt --> Admission[Admission and circuit per attempt]
  Admission --> Provider[Provider]
  Provider --> Observe[Final observation without payload]
  Observe --> Finalize[Usage, valuation and receipt transaction]
  Receipt --> Owner[Live handler or realtime response]
  Owner --> Renew[Pending-only heartbeat]
  Renew --> Lease[Receipt lease]
  Receipt --> Lease
  Owner --> Release[Finish or cancel releases local ownership]
  Lease --> Recovery[Bounded worker without replay]
  Recovery --> Unknown[Indeterminate after abandoned lease]
```

Receipt ownership follows the effective request context and each Realtime response, rather than an independent ordinary-request timer. A replica renews only its locally held pending receipts; operation cleanup releases ownership even when persistence fails. Recovery and late idempotent finalization keep their existing conservative contract; see [receipt lifecycle](durable-usage.md#recovery). The Go synchronization follows [context cancellation and AfterFunc](https://pkg.go.dev/context#AfterFunc); the database update changes only rows matching the pending-state predicate ([PostgreSQL UPDATE](https://www.postgresql.org/docs/16/sql-update.html)).

## Bounded HTTP input

The listener has an [input read deadline](http-input-limits.md) configured at boot, separate from the generation deadline and with no global write timeout. Chat requires a single bounded JSON object before forwarding. Login/MCP keep their own admission and deadlines. Shutdown cancels and waits for the pricing, receipt and retention workers before closing PostgreSQL.

The ordinary Chat JSON path reads within its existing body bound and uses a complete-object decode before routing. Optional `preserve_chat_body` is off by default: when enabled, unchanged member identity and SHA-256 content bindings protect byte preservation, while target/model changes, reader ambiguity or transformations retain legacy encoding. This is separate from native billing proof and does not change its format or accepted categories. Ordinary JSON usage reads its counters and raw usage member together while keeping legacy null/duplicate/error behavior; see [HTTP input and encoding](http-input-limits.md#chat-json-and-optional-byte-preservation).

### New control plane boundaries

[Prompts](prompt-registry.md) store revisions and explicit publishing without calling providers; [retention](metadata-retention.md) runs outside inference, with the scheduler/locks in PostgreSQL and without removing pending items, rates or audit records. [Latency preference](latency-routing.md) keeps bounded local samples per snapshot, capability and target. None of these modules widens authorization. The [HTTP input budget](http-input-limits.md) ends when the request has been read and does not create a write deadline for SSE.

### Metadata and runtime distribution

[Tags](usage-tags.md) belong to the request snapshot and to the same event/durable receipt; queries compose filters and team scope before aggregation. [Group restriction](oidc-groups.md) takes part only in SSO admission and session trust, keeping authorization local. The [offline bundle](offline-bundle.md) carries the runtime and selected artifacts without creating another data plane or embedding Secrets; PostgreSQL and internal services remain explicit operational dependencies.

Opt-in per-team prompt reading revalidates identity/memberships and an active owner within a transaction, filters before limits, and only combines YAML/state/revisions whose ownership and fingerprint are consistent. Rendering and publishing remain separate administrative actions. The UI remounts the reader when the access context changes and discards stale responses; see [prompts](prompt-registry.md).

The [Playground SSE chat](playground.md) experience is a client of the public API, with no additional proxy role. [Tag defaults](usage-tags.md) are resolved from the authenticated team in the snapshot before the receipt, and are not propagated to the provider. [Prompt plans](entitlements.md) filter the set of teams in one transaction before query/merge/paging; admin and rendering remain separate boundaries.

## Budget and TPM admission

Native usage proof classifies billing metadata separately from payload forwarding. Anthropic standard speed and the documented legacy unset-geo marker are recognized without changing the approved rate or measurement format; premium/unknown dimensions still retain the reservation. The [bounded live verifier](quota-protocols.md#validate-selected-profiles-against-a-real-provider) exercises the production binary with owned services outside gates; deterministic recorded-shape regressions keep the same acceptance strict in native and translated paths.

[Quotas](budgets-and-tpm.md) use PostgreSQL v29, separate from the best-effort events, with a reservation confirmed before dispatch/cache and independent settlement by internal ID. Effective policies are read from the database on each admission, with an adopted YAML fingerprint and locks ordered by subject/window; an edit does not reset consumption. Quota rates are an explicit, immutable approval per connection/model/revision, separate from the advisory feeds. Uncertainty keeps the reservation; the typed JSON/SSE/media profiles and the limits do not certify an invoice or scale. Enforcement flags are boot flags, so enabling them requires draining the replicas that run without the policy.


The adapter proves the provider's terminal native usage before translating its response. Budget settlement consumes that proof; incomplete or unpriced usage keeps the reservation. Approved rates can distinguish cache reads/writes, long-context tiers and bounded image input; advisory feeds remain separate estimates. Request bounds and overrun-alert controls have a YAML base and a versioned PostgreSQL v92 override, with the effective settings captured by each reservation. An overrun and its alert metadata are committed together. Optional alert folding is scoped to the model and billing owner, and enqueueing for delivery forms the boundary after which a later overrun needs a new event. [Protected profiles](quota-protocols.md) · [Quota settings](budgets-and-tpm.md#quota-settings) · [Alerts](alerting.md).

Governance v30 aggregates key/team/model/user/project/organization and separates the financial link from authorization. Finance v31 records immutable imports, attested costs, evidence and archives. Metering v32 is confirmed before settlement and kept independently of analytics. Jobs v33 have an idempotent intent before dispatch, ownership by key/team and lease-based polling, with no replay after a crash. [Governance](quota-governance.md) · [Protocols](quota-protocols.md) · [Reconciliation](quota-finance.md) · [Native billing](native-billing-imports.md) · [Video](quota-video.md).

## Evolution driven by product capabilities

The audit of the reference tool proposed batches B1–B8: ownership/membership/tenancy, inventories and journeys, delegated MCP and a skills/tools catalog. Most of it was delivered later; what remains is tracked by the maintainers. These are requirements for evolving the modular monolith, not components already present in the current diagram. Reuse domain/validation/contract across YAML/API/UI where management is allowed; create an abstraction only for real cases. Each new boundary gets its own RBAC actions, operational flag and plan cap, versioning/audit and execution limits. A tenancy proposal does not automatically change the current financial accounts or move boot trust into a console editor.

## Local or hosted infrastructure

The design keeps the monolith and separates PostgreSQL authority from the response cache. [Pool/TLS](managed-postgres.md), [Redis/Memcached cache](cache-backends.md) and [network/deadlines](network-configuration.md) are typed and set at boot; an alias can override its deadline through versioned control. Global UI/API receive an allowlisted summary with no endpoints/credentials. There is no automatic cloud provisioning and no transparent engine swap.

```mermaid
flowchart LR
  YAML[Typed configuration and external Secrets] --> Boot[Validation and bounded startup]
  Boot --> PG[Local PostgreSQL or managed endpoint]
  Boot --> Net[Upstream TLS transport and deadlines]
  Boot --> Cache[Memory or Redis or Memcached]
  Client[Client] --> Auth[Identity and live policies]
  Auth --> PG
  Auth --> CacheGate[Opt-in cache and entitlement]
  CacheGate --> Cache
  CacheGate --> Net
  Net --> Provider[Authorized provider]
  PG --> Ledger[Transactional ledger and audit]
  Cache --> Generation[Shared generation and encrypted values]
```

The cache holds no authorization authority and does not replace the ledger; a failure allows a bypass only after the access checks. Remote slots are bounded, with no promise of a distributed LRU. Shutdown closes clients after draining requests; mounted certs do not block on a FIFO. Managed/HA/IAM certification requires the target environment and does not follow from a local wire-protocol test.

## Identity inventories

The design keeps handlers → store with typed filters: live session → authorized scope → repeatable-read transaction for the count and the page → DTO without secrets. Queries are bounded and have a 3-second deadline; no new table or service. The array API stays compatible. The frontend does not filter a window of 500 as if it were the whole inventory; the YAML bootstrap is a separate, explicitly delimited source.

## Component selection by the operator

The standalone installation default keeps self-hosted PostgreSQL and an in-memory cache. The YAML chooses behavior and a supported implementation; environment/Secret references provide endpoints and credentials. Redis/Memcached or managed PostgreSQL are explicit alternatives, with no mandatory dependency in the default flow. The same domain protocol applies to both profiles; a hosted connection does not create another engine. Installation and sizing are the responsibility of Compose/Helm/Kubernetes or of the chosen infrastructure, as described in [run modes](deployment-modes.md). Reading YAML does not provision cloud resources.

A Cloud SQL rehearsal proved that the PostgreSQL endpoint can be replaced through configuration, with no new engine and no change to the data plane. The rehearsal was isolated, passed the persistence, correlation, revocation and fail-closed checks, and its resources were destroyed. Standalone and the in-memory cache remain the defaults. This does not imply universal cloud certification.

## Authorized identity details

The design gathers metadata, the configured cap and bounded history into one read-only PostgreSQL snapshot. RPM/TPM/budget limits are separate current observations, projected only to authorized global readers. A console user does not get inference ownership because a name happens to match. Each section's actions and flags stay independent; an error is not turned into empty data. The UI keeps context, invalidates snapshots after a failure and discards stale responses.

```mermaid
flowchart LR
  Detail["Detail in the UI / API"] --> Auth["Live session, action and scope"]
  Auth --> Snapshot["Snapshot: identity, policy, usage and history"]
  Auth --> Counters["Authorized observation of current limits"]
  Snapshot --> DTO["DTO without secrets and with per-section states"]
  Counters --> DTO
  DTO --> Detail
```

The log explorer applies authorized filters → closed SQL order → paging. JSON and CSV share the parser and the query; columns are an in-memory presentation preference. There is no new storage, worker or additional inference.

## Skills distribution catalog

The design adds dedicated modules for private configuration, a versioned store and administrative handlers. PostgreSQL v34 keeps state/revisions/grants; the listing reads metadata without loading every bundle. Authorized content is served only on detail/revision/download, with a validated hash and no execution. The UI uses the same API; publishing and grants are atomic and separate from drafts. It is not a plugin runtime, a native provider API or a public marketplace.

## Skills distribution with an opt-in commercial cap

```mermaid
flowchart LR
  Session["Active session and skills:read"] --> Member["Active membership"]
  Member --> Entitlement["skill_registry entitlement on the same team when required"]
  Entitlement --> Grant["Grant for the current publication"]
  Grant --> Query["Authorized SQL and YAML merge before count/page"]
  Query --> Bundle["Metadata or private text/JSON"]
  PG[(PostgreSQL)] --> Entitlement
  PG --> Grant
```

The design uses the same snapshot for identity, plan and publication. The scoped diagram does not change global administrative reading or grant execution. The entitlement catalog is shared with the other resources, with no commercial policy duplicated in the frontend.

## Developer security input boundary

The [explicit intelligence capture](secure-development.md#capture-current-security-intelligence) is developer release tooling outside the gateway data/control planes. It reads anonymous public advisory sources through pinned tools, copies exact manifests/locks into private neutral working directories, verifies complete source identities and commits one immutable bundle with a native exclusive rename. It supplies data and provenance, not a clean ship verdict. The offline execution/replay/publication integration is still tracked separately; the existing release scanners remain mandatory. No gateway flag, API, console page, runtime provider credential or deployment service is added by this boundary.

## Captured lifecycle settings

A separate private LifecycleConfig captures the two consumed shutdown durations before gateway construction. API/console/log projections retain the same source through clones and refreshes, under the existing visibility-only flag. Early validation includes latent YAML and existing ENV overrides. The drain→HTTP→Realtime/background→cache/exporter/database mechanism and durable receipt ownership remain unchanged; there is no new service, schema, hot writer or cancellation/replay permission. [Shutdown contract](shutdown.md).

## Consumed pool provenance

Transport and PostgreSQL consumers retain their existing limits and startup ownership. Typed presence metadata distinguishes explicit YAML zero/default choices, while private value-only captures record successfully consumed counts before the first control refresh. Unknown transports/unopened pools remain unavailable. The API exposes only three allowlisted rows under the existing boot visibility flag, integrated into existing console rows; no additional service, CPU formula, live pool writer or schema is added. The three existing controls now share consumed parameter definitions; their applied rows retain this boundary. Preserve HTTP zero and separate normal/forced-HTTP/1 transports, PostgreSQL typed-over-DSN count precedence, clone ownership and relay headroom. [Pool contract](network-configuration.md#inspect-the-consumed-pool-limits).

## Network startup observation

The owned client constructor returns safe scalar facts alongside the client while its existing wrappers retain their call contract. The server combines equal normal/forced-HTTP/1 transport facts with the actual admission wait and global operation default; main captures the observation before control refresh. A private value-only Network block retains typed YAML provenance and immutable startup values through existing clones, without another top-level private configuration domain. The allowlisted optional API rows and native read-only dialog share the existing visibility flag and permissions. Model/stream clocks, legacy summaries and all network behavior remain unchanged. Unknown factories stay unavailable; configured policy is separate from live/negotiated state. [Contract](network-configuration.md#inspect-startup-network-settings).

The [PostgreSQL startup view](managed-postgres.md#inspect-postgresql-startup-policy-and-selected-session-defaults) carries fixed scalar construction facts inside the existing private storage configuration. A successful opened/migrated pool supplies the safe capture; administrative clones preserve it without exporting connection references. Typed boot policy and selected client startup parameters are separate from current server session state and negotiated TLS. No storage boundary, engine, worker, migration or hot writer is added, so the architecture diagram is unchanged.

The [minimum log-level view](observability.md#inspect-the-startup-minimum-log-level) retains scalar provenance in the existing private logging block after owned handler construction. It describes the shipped logger filter without adding another handler, exporter, mutable registry or service. Context enrichment, the stdout/OTLP pipeline and the architecture diagram remain unchanged.

Cache metadata keeps desired configuration separate from the installed per-process manager. A failed replacement can leave a valid earlier manager; the safe reader inspects only bounded primitive policy under the apply lock and does no connection, environment, secret or fingerprint work. Cache and resilience metadata use independent runtime state and existing writers; source presence survives their private snapshot copies. This adds no datastore, transport, queue or architecture boundary, so the Mermaid topology is unchanged.

The same safe boot projection includes bounded [Realtime](realtime.md), [vector](vector-stores.md) and integration declaration policies. Per-key configuration is represented only by its count; integration destinations and secret references stay private. Origins are captured from typed YAML presence and retained through snapshots. The read-only inspector adds no outbound calls, datastore, worker or topology boundary; declarations do not certify a running integration or modify connected sessions.

## External PostgreSQL TLS validation

Existing typed `verify_full` policy owns chain/name verification and removes plaintext fallback even when the DSN requests a weaker mode. Its proxy-endpoint SQL conformance test is separate from the native direct PostgreSQL SSL profile. The console still reports startup policy rather than negotiated TLS; direct-session evidence uses `pg_stat_ssl`. See [the external profile](managed-postgres.md#current-external-tls-endpoint-profile), independently of managed-cloud certification.

## Explicit PostgreSQL data movement

Changing the configured endpoint does not copy persistent state. The supported [operator transfer procedure](business-continuity.md#explicit-postgresql-transfer-procedure) quiesces writers, exports a consistent archive and restores into a new empty PostgreSQL database. External secrets/configuration travel through their existing operator mechanisms. Verify logical integrity before native startup; destination writes require a fresh reverse transfer for rollback. This introduces no gateway import API, automatic provisioning or cross-engine adapter.

The [stream and resilience parameter definitions](parameter-registry.md) share existing policy defaults and constraints with actual Go consumers and generated console constraints. Required retry/latency members, inherited model clocks/deadlines, real zero queues and fallback values remain distinct. Managed policy edits still pass through the existing versioned model/stream/breaker transactions and replica refresh; admitted operations retain their snapshots. YAML changes still require rollout. This consolidation adds no service, runtime writer, retry permission, migration or data-flow boundary, so the architecture diagram is unchanged.

Cache policy consolidation shares existing capacity/default normalization, required TTL, scope and conditional finite-threshold constraints with the actual cache/model validators and existing console forms. The in-memory default and optional remote adapters remain separate deployment choices. Safe policy descriptors do not carry connection references or certify installed-service health. The existing cache/model mutation paths and private trust boundary are unchanged; no new service or data-flow boundary is added to the diagram. See [cache backends](cache-backends.md) and [parameter definitions](parameter-registry.md).

Application policy definitions share actual logging, retention, Realtime, vector and integration defaults/bounds with their existing consumers and safe views. Private domain schemas retain endpoint, trust, identity and credential validation; the per-key map publishes schema limits and an observed count without exposing entries. Boot captures and operation snapshots stay distinct from existing managed retention edits. This consolidation changes no service or data-flow boundary in the Mermaid diagram. See [parameter definitions](parameter-registry.md).


Routing, guardrails and financial policy schemas preserve their domain boundaries when sharing consumed defaults and constraints. Required references and prices do not acquire global defaults; quota enforcement uses approved decimal rates and immutable native usage proof, separately from advisory price-book valuation. Generated console constraints remain subject to existing flags, authorization and versioned writers. Consolidation adds no ledger, trust boundary or generic mutation workflow. See [parameter definitions](parameter-registry.md).


Entity schema consolidation retains the existing boundaries between credentials, owner attribution, roles, model/team/organization ceilings and plan rights. Required key/owner kind, MCP transport and prompt-profile choices have typed consumers; templates, skill files, actual grants and credential references remain private domains. Presentation text keeps its own Unicode/byte units and cannot change authorization. An empty documentation-directory selector continues using the packaged reader assets; no data-flow boundary or component is added. See [parameter definitions](parameter-registry.md).

The finite Config registry baseline covers439 terminal paths and 81 structural nodes across 43 roots. Its100 public definitions drive existing validation/defaults and trusted console constraints; the other paths retain accepted typed domain/private schemas. Structural nodes express ownership and collection shape, not additional settings. This reconciliation changes no component or data-flow boundary in the Mermaid diagram. It does not introduce new formulas, runtime writers, infrastructure adapters or permissions.

## Resource observations and sizing ownership

A single value-only startup memory observation locates the process in the visible Linux cgroup hierarchy, takes its tightest usable hard limit and supplies both GC policy and logical admission. Mount metadata is decoded separately from literal membership; unsupported namespace mappings remain unknown. Runtime fraction arithmetic uses bounded integer results from the canonical decimal policy. Existing applied summaries retain values/source and reveal no kernel paths or private topology. Go owns CPU-aware scheduler adaptation; fixed/operator admission and pool settings retain precedence. No new Config field, flag, live writer, database migration or system boundary is added. See [resource selection](runtime-configuration.md#automatic-resource-selection).

## Runtime logging minimum

A per-process owned `slog.LevelVar` connects the actual main JSON handler and existing context/OTLP/stdlog wrappers. A singleton override joins the repeatable-read control snapshot and global CAS/audit transaction. After whole-candidate validation, each replica applies the minimum under its control lock and publishes the snapshot; unchanged-version refresh reasserts the same policy. Failed refresh leaves the previous valid configuration/threshold. Cross-replica convergence is asynchronous, and post-commit refresh failure is explicitly reported. Immutable boot capture and runtime applied state remain separate. The management flag controls use of the persisted override, not permission. No new service or Config topology is introduced; migration97 stores a nonsecret severity enum. Realtime, destinations and pending-restart writers remain separate changes. [Runtime contract](observability.md#change-the-minimum-severity-without-restarting).

```mermaid
flowchart LR
  Admin[Authorized admin + CSRF + version] --> DB[(PostgreSQL override + audit)]
  DB --> Refresh[Replica snapshot refresh]
  YAML[YAML logging baseline] --> Refresh
  Refresh --> Validate[Validate whole configuration]
  Validate --> Level[Owned LevelVar]
  Validate --> Snapshot[Published configuration]
  Level --> JSON[JSON and bound/context/stdlog]
  Level --> OTLP[OTLP log enabled check]
  Boot[Immutable startup capture] --> View[Read-only startup inspector]
```

## Runtime Realtime policy ownership

A private immutable override selector in the existing Realtime block joins the versioned control snapshot via migration98. Each replica validates before publishing; no connected session's captured Config is mutated. Duration, key lease limit and reservation fallback are selected when a new upgrade request starts, while existing lease renewal/restoration and response accounting keep their owners. The dedicated API exposes raw override, normalized values and per-field source; immutable startup metadata remains count-only. This adds a control-plane table/API boundary, no external service or provider protocol. [Contract](realtime.md#manage-policy-without-reconnecting-existing-sessions).

## Managed destination generations

A private policy joins the shared configuration snapshot through migration99 and maps safe instance rows to immutable bootstrap connection templates. Strict validation and global CAS/audit precede publication. Worker reconciliation runs outside the global control lock; with management enabled, bounded current/retired generations own their queues and cancellable delivery. Managed completion intake follows the newest generation without waiting for replacement/network, with explicit process-local loss accounting. Flag-off retains historical lock/drain delivery semantics. Old accepted batches retain their original target/credential; unchanged declarations retain counters. Boot inspection remains immutable. [Contract](observability.md#manage-approved-destination-instances).

```mermaid
flowchart LR
  Templates[Operator YAML connection trust] --> Validate[Validate complete instance policy]
  Policy[Versioned PostgreSQL rows] --> Validate
  Validate --> Snapshot[Publish immutable replica snapshot]
  Snapshot --> Workers[Reconcile outside control lock]
  Completion[Request completion with IDs] --> Intake[Nonblocking newest-generation intake]
  Workers --> Intake
  Intake --> Current[Current bounded queues]
  Workers --> Retired[One retiring generation]
  Current --> Sink[Approved destinations]
  Retired --> Old[Captured old destinations or bounded cancellation]
```

## Desired boot policy and actual listener

The [three-field HTTP policy](http-input-limits.md#save-changes-for-the-next-startup) keeps the shared persisted override separate from process-owned applied state. Migration100 stores a nonsecret singleton. Complete snapshot validation precedes publication; startup clones its base/current configuration and selects the actual server options once before background sync and listen. Runtime changes update only next-startup state. No generic Config mutation or orchestrator is added.

```mermaid
flowchart LR
  Y[Per-instance YAML and captured ENV] --> S[Consistent validated startup snapshot]
  P[(Versioned desired override)] --> S
  S --> C[Owned immutable HTTP observation]
  C --> H[Native HTTP server]
  P --> D[Per-instance next-startup projection]
  Y --> D
  C --> Q[Compare normalized values and sources]
  D --> Q
  Q --> U[API and console pending restart]
```

A save never replaces the observation behind the running server. Operators restart replicas explicitly; mixed processes may report different applied values/pending states while sharing the same override. Legacy catalogs retain their released shape and source enums.

## Native financial repository boundary

The financial repository shares typed quota/RPM records and error identities while keeping each engine's transaction private. An internal pre-serve binding selects one financial component; it does not publish an incomplete engine mode. Request admission, provider receipt/measurement and settlement use that same selected component. General usage events and durable receipts remain separate responsibilities until integrated explicitly.

```mermaid
flowchart LR
  R[Request IDs and policy snapshot] --> Q[Selected typed financial repository]
  Q --> A[Atomic ordered multi-subject reservation]
  A --> P[Provider dispatch]
  P --> M[Measured outcome or retained unknown]
  M --> S[Exact settlement and durable alert]
  S --> F[Attested reconciliation and immutable archive]
  Q -. unavailable .-> D[Fail closed before dispatch]
```

PostgreSQL migration101 separately corrects its existing reservation cardinality limit to the proven28-charge profile. Shared DTOs and pure arithmetic do not translate SQL or imply equivalent infrastructure durability.

## Usage write ownership

The six named operations in `usagerepo.Repository` own ordinary events, valued events and durable receipt acceptance/finalization/renewal/recovery. Shared records and valuation arithmetic preserve the existing PostgreSQL contract. An internal pre-serve binding chooses one writer; selected failure cannot fall through to another store or turn a failed durable finalization into a second ordinary event. Filtered history and session leases remain separate responsibilities.

```mermaid
flowchart LR
  R[Authorized request and correlation IDs] --> A[Commit durable acceptance]
  A --> P[Provider call]
  P --> C[Complete client response]
  C --> F[Atomic event, optional valuation and final receipt]
  F -. failed or unproven .-> U[Retained pending receipt]
  U --> E[Expired lease becomes indeterminate]
  E -. original observation only .-> F
```

Response completion retains its established order before post-response persistence. Acceptance failure prevents dispatch; a later storage failure does not rewrite the provider answer or authorize replay. Price/time normalization occurs after hashing original DTO values, preserving proof identity. Valuation amounts are finite exact decimals; SQL storage precision must not narrow accepted producer values. General regression uses PostgreSQL only; optional support evidence is reused under the quality policy.

## Planned optional JDBC boundary

The chosen direction keeps the default executable/container/deployment Go-only. An optional isolated Java bridge would expose a bounded authenticated internal protocol and own its pinned approved drivers, pools, transaction/session affinity and lifecycle. It is neither present nor started in a native profile by default. Existing repository contracts still require engine-specific SQL/schema/authority/financial proof; a JDBC connection alone is not a primary-store adapter. [Responsibility boundary](persistence-contracts.md#planned-optional-jdbc-bridge).

```mermaid
flowchart LR
  G[Go gateway] --> N[Native database adapters]
  G -. explicit optional selection only .-> B[Planned isolated JDBC bridge]
  B -. approved pinned driver .-> D[Certified engine and responsibility profile]
```

Trace/request IDs, credentials, queue/backpressure limits, cancellation, unknown commit and recovery behavior belong to the bridge contract. No JVM dependency, bridge worker, public flag/endpoint/configuration or driver upload capability is introduced by documenting this future direction.

## Trial activation and commercial write boundary

The boot-opt-in trial verifier binds the signed token to a durable PostgreSQL activation row. Managed key/CAS/audit/activation are atomic; YAML boot and same-version refresh preserve the original period. A separate empty-by-default vendor build catalog selects administrative mutation actions. Classified writes revalidate availability; reads, renewal, security recovery and existing inference keep their established boundaries. Time rollback and expiry become durable terminal states, with explicit full-backup/host-control limitations. See [licensing](licensing.md).

```mermaid
flowchart LR
  Vendor[Vendor private signing tool] --> Signed[Signed trial token]
  Trust[Compiled public trust] --> Verify[Offline verifier]
  Signed --> Verify
  YAML[YAML activation] --> Verify
  Console[Console / versioned API] --> Verify
  Verify --> Ledger[(PostgreSQL activation / expiry / audit)]
  Catalog[Compiled commercial catalog] --> Writes[Classified administrative writes]
  Ledger --> Writes
  Writes --> Decision[Allow valid activation or read only]
  Client[Existing authorized inference] --> Data[Existing auth / quota / provider path]
```

## External benchmark rankings boundary

```mermaid
flowchart LR
  C[Authorized Model catalog console] --> A[Read-only rankings API]
  A --> F[Fixed original public feed]
  F --> P[Bounded ZIP and CSV parser]
  P --> S[Immutable attributed snapshot]
  S --> C
  E[Global policy editor] --> V[Versioned CAS and audit]
  V --> D[(PostgreSQL override)]
  D --> N[New-operation fetch and cache policy]
  N --> A
```

The external general ECI profile preserves creator/license, exact source identity/score/interval/date, content hash and original successful capture. Source failure serves only a marked stale snapshot or503; private usage and aliases never enter the feed request. Public Hub, estimator, local analytics and actual routing/billing retain separate authorities. The narrow policy writer reuses transactional control version/audit and safe new-operation refresh; it does not add a generic configuration executor. See [rankings](model-rankings.md).

## Anonymous original-source research boundary

```mermaid
flowchart LR
  Visitor[Public registry browser] --> Read[Anonymous safe read API]
  Read --> Cache[Bounded immutable source snapshots]
  Feeds[Fixed original public feeds] --> Parser[Strict allowlisted parser]
  Parser --> Cache
  Admin[Global console policy editor] --> CAS[Version and audit]
  CAS --> PG[(PostgreSQL override)]
  PG --> Policy[New fetch and cache policy]
  Policy --> Read
  Local[Explicit local alias publication] --> Hub[Separate public Hub]
```

The source research portal shares the Go binary but no private inventory/session boundary. Exact source identity, per-offer facts, native price units, licenses and successful capture provenance survive normalization. Label grouping never certifies model equivalence; stale/unknown/enrichment failures remain explicit. Policy management reuses global authorization, safe candidate validation, transactional version/audit and replica refresh; it cannot rebind source URLs or execute programs. Inference, approved prices, local usage, private discovery and explicit alias publication keep separate authorities. See [research contracts](public-model-research.md).

The optional advanced research stage applies typed predicates to one original offer, summarizes only matching offers with per-column source attribution, sorts exact base USD/token values with unknowns last, and paginates afterward. It publishes only safe availability/facets metadata; it reuses the established source cache/policy without changing private administration, persistence or inference. A row's independent column extrema are not one combined provider offer. See [filter contracts](public-model-research.md#filter-and-sort-research-offers).

Provider research extends the same immutable public source projection with original endpoint paths and optional exact provider metadata. The served source identity and provider facts are captured together; a newer mutable cache is never substituted after the response snapshot. Coverage aggregates each distinct provider once per exact known-mode label group and comparable base rate, preserving explicit denominators/ties and unknown coverage. It introduces no private connection projection, source URL, policy writer or persistence boundary. [Method and API](provider-research.md).

Selected-source comparison captures one coherent public model/provider snapshot and preserves ordered exact IDs. Optional original general ECI is independently opt-in publication under the comparison switch, with literal eligible ID matching and shared licensed metadata. Required/optional lookups share one operation budget, preserve original caller cancellation and retain only explicitly stale accepted source state after internal expiry. It reuses existing typed policy/parser boundaries and performs no inference, private-catalog query, financial mutation or cross-offer deployment synthesis. [Comparison contract](model-comparison.md).

Public workload planning reuses exact rational quote arithmetic against one original offer at a time, with typed source/unit/scope fingerprints and explicit complete/partial/unknown/profile-bound qualification. Existing heavy-operation admission precedes snapshot cloning/math, one registry budget bounds source/CPU work, and every exit releases ownership. Server ordering never treats missing cost as zero or combines different provider rates. This is stateless original-source planning, separate from configured/manual pricing, inference, ledger and budget authority. [Contract](workload-comparison.md).


## Published prompt client boundary

A server-side client calls the versioned read/render API with a gateway key scoped to its active team. The existing prompt registry and transactional publication/fingerprint checks select one immutable revision; render expands the existing bounded text profile locally. No provider or inference adapter is involved. Console management remains a separate session/CSRF boundary. Both catalog flags are default-off and tenant-plan ceilings remain cumulative; metadata-only correlation and private/no-store responses apply.

```mermaid
flowchart LR
  Client[Server-side prompt client] -->|Scoped bearer and request IDs| API[Published prompt API]
  Console[Console management] -->|Session and CSRF| Management[Existing publication workflow]
  Management --> Registry[(PostgreSQL prompt registry)]
  API -->|Active team, plan, publication and fingerprint| Registry
  Registry -->|Immutable revision and hash| API
  API --> Render[Bounded local text render]
  Render --> Client
```

### Typed prompt schema boundary

The explicit `json_schema_v1` profile uses pinned JSON Schema2020-12 validation after a closed-keyword, bounded-tree and safe-number preflight. Schema resolution is denied; there is no remote/file loading, regex/format execution or coercion. Existing `flat_strings_v1` canonical fingerprints stay unchanged. Public key reads/render, private previews and eval rendering select the published revision before profile/flag/plan validation, so a newer draft cannot change the effective contract. Typed content remains outside safe global parameter metadata. V12 expands only the prompt profile enum while earlier catalogs stay immutable. See [Prompt registry](prompt-registry.md#typed-json-variables) for limits, recovery and all-replica upgrade requirements.

### Additive alert digests

Optional channel digest policies feed the existing delivery outbox without modifying individual alerts. PostgreSQL serializes each channel's captured window and atomically stores immutable owner-isolated snapshots, unique source membership and delivery rows. Overflow and late commits remain eligible until drained; pause/resume never resets membership. Source IDs and stored digest request/trace context preserve correlation across retries. There are no financial totals or provider calls. Existing destination trust, encryption, at-least-once delivery, bounded worker shutdown and administrative rights remain authoritative. [Operational policy and recovery](alerting.md#periodic-additive-digests).

### Managed credential snapshots

A process-local positive cache sits only in eligible plain managed-bearer authentication, before the unchanged live policy/quota layers. Credential SQL returns private deadline/observed-time proof; dual elapsed/wall deadlines, immutable clones, bounded state and generation fences prevent deadline renewal or authority aliasing. The security policy has a dedicated reviewed-base override and global CAS/audit publication; semantic base drift disables cache behavior. No plaintext token, disk snapshot or distributed cache is introduced. [Contract and recovery](managed-key-cache.md).

```mermaid
flowchart LR
  Bearer[Managed bearer digest] --> Eligible[Flag and profile eligibility]
  Eligible --> Local[Bounded verified snapshot]
  Eligible --> Live[Live credential SQL]
  Live --> Proof[Credential expiry and database observed time]
  Proof --> Local
  Local --> Deadline[Elapsed and wall deadline checks]
  Deadline --> Policy[Unchanged live policy and quota checks]
  Live --> Policy
  Mutation[Local authentication mutation or policy publication] --> Fence[Invalidate and fence older fills]
  Fence --> Local
```

### Operator keyrings and explicit maintenance

Provider current/previous material is captured as immutable private boot trust; control clones retain it without consulting a changed file or vault. Versioned authenticated envelopes retain legacy AAD compatibility. Session-derived consumers keep their domain labels, current-only minting and existing live authority checks, with previous verification ending at an absolute cutoff. A dedicated offline command authenticates the closed encrypted-column inventory and commits ciphertext-only changes plus aggregate audit atomically under writer locks. Its result is snapshot proof; matching keys and a final quiesced backup remain separate recovery prerequisites. The safe API/console projection inspects boot policy without exposing material or mutating host secrets. See [keyring rotation](keyring-rotation.md).

```mermaid
flowchart LR
  Current[Captured current provider key] --> Write[Current-key envelope writes]
  Current --> Read[Authenticated stored-value reads]
  Previous[Captured optional previous key] --> Read
  Quiesce[Stop all writers and verify backup] --> Check[Read-only authenticated scan]
  Check --> Apply[Explicit locked atomic apply]
  Apply --> Database[(Ciphertext columns and aggregate audit)]
  Session[Current or cutoff-eligible previous session verification] --> Authority[Unchanged live authorization and revocation]
```

## Proven request source and network ceilings

A default-off boot policy resolves source identity once from the transport peer and a bounded, explicitly trusted XFF chain. Private server ownership prevents synthetic internal requests or foreign contexts from becoming network grants. Administrative admission precedes session lookup; per-key source admission follows authoritative identity proof and precedes team, rate and budget admission. Source-enabled managed authentication bypasses the positive cache. Managed policy has its own transaction, optimistic version and audit; startup trust remains operator-owned.

```mermaid
flowchart LR
  Peer[Transport peer] --> Trust[Explicit proxy trust and bounded XFF]
  Trust --> Source[Private captured source]
  Source --> Admin[Administrative source ceiling]
  Source --> Key[Key source ceiling after identity]
  Key --> Admission[Existing team rate and budget controls]
  Source --> Consent[Separate recording opt-in]
  Consent --> Telemetry[Structured stdout and OTLP only]
```

Request/trace IDs correlate the optional telemetry with IP-free SQL and financial records. No raw chain, request IP in ledger, or IP metric label is introduced. See [source-IP controls](source-ip-controls.md) for exact header semantics, managed API/UI and lockout/rollout recovery.

## Provider credentials and account stability

A typed optional pool separates an explicit primary from eligible weighted credentials. Only privately marked Chat execution with a strictly qualified final text body enters weighted selection; every other path captures primary. Generation-fenced process-local state records only qualified HTTP cooldown signals and cannot create a retry or a paid attempt. Account-bound objects never change credentials automatically.

```mermaid
flowchart LR
  Snapshot[Validated provider snapshot] --> Classifier[Private Chat proof and final text classifier]
  Classifier -->|Qualified and enabled| Weighted[Bounded weighted selection]
  Classifier -->|Other or weighting off| Primary[Explicit stable primary]
  Weighted --> Handle[Immutable credential handle]
  Primary --> Handle
  Handle --> Dispatch[Existing attempt and retry boundaries]
  Dispatch -->|Qualified HTTP signal| State[Generation fenced local cooldown]
  State --> Weighted
  Store[(Metadata and per entry ciphertext)] --> Snapshot
```

Provider CAS/audit owns metadata and per-entry ciphertext atomically; offline reencryption includes the new family. Effective policy/source and write-only secret drafts share the pool descriptor introduced in V13 and preserved in current V14 without changing historical catalogs. Pool identities remain private in cache namespaces; semantic cache is bypassed for pooled answer/embedding connections. See [credential pools](provider-credentials.md).

## Canonical model request admission

The existing legacy RPM transaction remains at caller admission. Optional model/key×model fixed UTC windows form a later, separate atomic group after canonical model authorization, before model work. A private bounded request-owned set prevents a retry from charging the same alias again; internal HTTP operations and each realtime response own fresh admission state. Auto-routing admits its public alias before classification and its chosen canonical destination before destination work. A late refusal can follow earlier legacy/router/classifier work; no cross-phase atomicity is claimed.

```mermaid
flowchart LR
  Client[Authenticated caller] --> Legacy[Legacy RPM admission]
  Legacy --> Model[Authorize canonical alias]
  Model --> ModelRate[Atomic matching model windows]
  ModelRate --> Auto[Optional auto routing and classifier]
  Auto --> Destination[Admit chosen canonical destination once]
  Destination --> Work[Guardrails cache quota and provider work]
  ModelRate --> Work
  ModelRate --> DB[(Shared PostgreSQL UTC buckets)]
  Destination --> DB
```

Flags, typed configuration, statusV2, immutable metadata history, units and recovery are documented in [request rate limits](rate-limits.md). Process-local concurrency, token budgets and provider execution are distinct boundaries.

## Calendar and lifetime budget capture

Protected money uses one reservation with six subject views (day, week, month, quarter, year and permanent lifetime), in the same PostgreSQL transaction as applicable token windows. Lifetime has no reset or pruning. The selected policy period enforces its ceiling; the other views preserve consumption for period changes and never multiply a provider charge. Migration120 adopts current-calendar protected history;121 adopts the permanent lifetime view from all retained protected history and every open money hold. Both require a coordinated upgrade with older writers stopped. Immutable proof and unknown-hold rules remain authoritative. See [budgets and TPM](budgets-and-tpm.md#calendar-budgets).

## Captured temporary budget decisions

An optional per-policy temporary amount extends an existing USD ceiling until an exclusive absolute expiry. Matching counter locks are acquired in stable order before one database decision clock determines the effective minimum. The immutable reservation policy capture retains that ceiling for settlement, reconciliation and threshold alerts; expiry/edit/flag changes never rewrite consumption or unresolved obligations. The no-temporary fast path remains unchanged.

The existing quota CAS transaction also writes the narrow append-only temporary-change journal and, on YAML adoption, its bounded declared-profile snapshot. Recovery reads expose history with its source and explicit unknown context. V17 metadata and V4 status are negotiated profiles; older clients retain token-only projections for temporary policies. Migration122 requires quiesced older financial writers. See [budgets and TPM](budgets-and-tpm.md#temporary-budget-increases).

## Global and provider financial views

Protected inference reserves global/gateway and actual selected-provider monetary windows in the same transaction as its existing cumulative subjects. There is one underlying financial obligation; its six windows per subject do not multiply cost. Provider candidates may detect an unsupported protected routing profile before dispatch, but never assign a target or cost. Shared global rows deliberately serialize the financial boundary across replicas.

Migration123 seeds retained protected obligations exactly once, preserves immutable terminal/archive proof and appends fully backed new views to old open/unknown reservations, including ended calendar buckets. Seeded attested reconciliation amounts remain the later settlement baseline. Provider policy references are checked with the effective control/quota version fence before publication/deletion. Public metadata/status negotiateV18/V5; old profiles omit unfamiliar rows. See [global/provider budgets](budgets-and-tpm.md#global-and-provider-budgets).

## Conditional destination boundary

Target eligibility is resolved from accepted server identity and admitted tags before cache, selection and financial pricing. Existing strategy/fallback runs only within that pool; conditions grant no access. Exact-cache keys bind the eligible set; semantic answer/embedding conditions bypass semantic hits, and auto-router vector indexes use a private contextual namespace. Existing signed-object recovery remains provider/owner-bound while new inference respects eligible pins.

```mermaid
flowchart LR
  A[Authorized model request] --> B[Accepted identity and admitted tags]
  B --> C[Typed target eligibility]
  C --> D[Context-bound cache and quota admission]
  D --> E[Eligible strategy and provider]
  C --> F[No match or inactive policy: no send]
```

Model mutations use a captured-version full candidate and before/after conditional-feature guards, preserving live admin/operator model permissions and read-only recovery. Predicates remain private administrative data. See [conditional routing](conditional-routing.md).

## Enforced prompt boundary

Optional [system-prompt bindings](enforced-system-prompt.md) reuse the registry and scoped PostgreSQL publication read. A private accepted team/ref resolves before Chat guardrails, reservation and dispatch; it is not a public content read grant. Effective message bytes replace the original fast path, semantic answer caching is bypassed, and compatible semantic fallback reinjects from private pristine messages exactly once.

## Provider network generations

[Per-provider network profiles](provider-network.md) use boot-scoped reference authority and immutable material capture. Accepted configuration and the current eager transport bundle are published as one atomic operation snapshot; requests do not wait for control-database refresh. Retired generations are retained only by admitted work and close idle connections on retirement/late completion, without a permanent fingerprint cache.

```mermaid
flowchart LR
  A[Boot-admitted references] --> B[Validate and capture material]
  C[Versioned provider candidate] --> B
  B --> D[CAS and atomic config / bundle publication]
  D --> E[Admitted operation snapshot]
  E --> F[Selected provider TLS / proxy]
  F --> G[Response or WebSocket close]
```

## Authorized native actions

[Passthrough aliases](passthrough.md) reuse identity, team/model access, rate/concurrency admission and the captured provider connection. Their typed method/path policy cannot introduce another destination or credential. Unsupported mandatory controls refuse before a send; optional native measurement never creates financial proof.

```mermaid
sequenceDiagram
  participant Client
  participant Gateway
  participant Policy as Alias and policy checks
  participant Provider as Fixed provider connection
  Client->>Gateway: Native action and unchanged body
  Gateway->>Policy: Key, team, alias, flags and admission
  alt Unsupported mandatory control or financial profile
    Policy-->>Client: Refuse before dispatch
  else Authorized action
    Gateway->>Provider: Captured credential, transport and trace
    Provider-->>Gateway: Native bytes
    Gateway-->>Client: Bounded relay without translation
    Gateway->>Gateway: Optional reported usage metadata
  end
```

## Active destination checks and shared circuits

Active destination checks reuse mandatory PostgreSQL for optional health/probe leases and shared circuit admission. New alias work is filtered by explicit check freshness/policy, while owned object recovery remains pinned. The native console selects V2 policy/observation views and V23 additive parameter metadata; default/V1 views retain their historical shape. Metadata reachability is separate from inference certification and the passive circuit.

```mermaid
flowchart LR
  Config[Captured provider and policy] --> Worker[Bounded read-only probe workers]
  Worker --> Lease[PostgreSQL probe lease and observation]
  Worker --> Origin[Primary credential and captured provider transport]
  New[Authorized new alias work] --> Health[Freshness and health eligibility]
  Lease --> Health
  Health --> Circuit[Optional shared circuit admission]
  Circuit --> Origin
  Circuit <--> DB[PostgreSQL circuit epoch and half-open lease]
  Existing[Owned object recovery] --> Pinned[Original provider, no reroute]
```

## Optional key lifecycle

```mermaid
flowchart LR
  Operator["YAML / admin API / console"] --> Policy["Versioned prospective key policy"]
  Policy --> Issue["Create / rotate: Never or explicit expiry"]
  Operator --> Prepare["Prepare: hashes only, inactive credential"]
  Prepare --> Confirm["Explicit possession confirmation"]
  Confirm --> Worker["Bounded lifecycle worker"]
  Worker --> Guards["Live actor, team, policy, plan and license"]
  Guards --> Activate["Atomic database-clock activation and overlap"]
  Activate --> Auth["Credential authentication and cache fencing"]
  Worker --> Notice["Finite expiry thresholds / transactional dedup"]
  Notice --> Outbox["Existing secret-free alert outbox"]
```

[Key policy](key-policy.md) is global and prospective; it never retroactively expires traffic or injects a deadline. Static administrative key tags are a separate versioned map and do not enter routing, usage tags or telemetry. Prepared/armed metadata belongs to the schedule endpoint; the older credential-history projection shows staged generations as inactive retired rows. Worker actions carry origin request/trace lineage and create bounded child work, not a span held open until the desired date. Relative scheduled expiry starts at actual activation. See [rotation](key-rotation.md) for confirmation, CAS, retry versus business-blocked recovery and cancellation.

## Restrictive named-user roles

```mermaid
flowchart LR
  Declared["Declared role base"] --> Adopt["Validated persisted base / explicit adoption"]
  Admin["Builtin administrator API / console"] --> CAS["Versioned definitions and binding overrides"]
  Adopt --> Live["Live SQL identity + binding + role snapshot"]
  CAS --> Live
  Live --> Builtin["Existing builtin role and team boundary"]
  Builtin --> Ceiling["Explicit custom permission ceiling"]
  Ceiling --> Read["Authorized route and positive config projection"]
  Ceiling --> Lock["User / control / team / key write guard"]
  Lock --> Key["Qualified key action"]
  Live --> Worker["Scheduled actor revalidation"]
```

[Custom roles](custom-roles.md) are restrictions on named identities, not a new authority cache or an inference permission. Unknown/malformed/off bindings never restore builtin rights. The adopted base protects removals across rollout; exact route/action lookup and live SQL locks preserve existing team/delegation/plan/license boundaries. Compiled metadata can be returned without a fabricated applied-infrastructure snapshot.

## Delegated prompt mutation boundary

```mermaid
flowchart LR
    YAML[Declared team delegation] --> Base[Adopted PostgreSQL base and optional override]
    Named[Live named user and membership] --> Guard[Actor then control then owner then prompt locks]
    Base --> Guard
    Ceiling[Custom ceiling and plan/license] --> Guard
    Guard --> Draft[Append-only owned draft]
    Guard --> Publish[Explicit existing revision publication]
    Pins[Operator system-prompt references] --> Publish
    Publish --> Fence[Atomic prompt audit and shared control version]
    Fence --> Model[Previously admitted model writer gets conflict]
```

[Prompt delegation](prompt-delegation.md) keeps authorship separate from publication and destructive recovery. Foreign identifiers are checked before resource diagnostics; stopped/revoked authority cannot commit behind a lock wait. The supported replica profile shares identical boot model/system-prompt YAML and quiesces delegated mutation during its rollout; the SQL version fence coordinates managed model changes. It is not remote attestation of heterogeneous boot catalogs.
