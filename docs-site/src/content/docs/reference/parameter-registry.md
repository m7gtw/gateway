---
title: "Parameter definitions and captured values"
description: "This page lists the typed parameter definitions that the gateway shares between Go validation, defaults, captured startup metadata and console constraints, w..."
---

This page lists the typed parameter definitions that the gateway shares between Go validation, defaults, captured startup metadata and console constraints, with their defaults, ranges and catalog versions. The current console selection is metadata V27 with quota status V5.

The shared definitions cover these families:

- five HTTP/shutdown parameters, nine network parameters and three HTTP/PostgreSQL pool limits;
- nine PostgreSQL durations, six admission inputs and three Go runtime policies;
- nineteen existing managed routing/resilience fields and eleven cache policy definitions;
- sixteen application/integration scalar policies and one bounded key-map schema;
- four bootstrap/provider schema definitions, ten routing/guardrail/financial policies and four required entity schemas;
- the provider credential pool, the model request window, calendar and lifetime budget periods, temporary budget increases and global/provider money subjects;
- conditional targets, the enforced system prompt reference, the provider network profile and native passthrough actions;
- target health checks and active resilience, bootstrap key expiry, the key policy and the key lifecycle;
- the listen backlog, the database admission timeout and the model attempt timeout.

The current catalog, V27, holds 118 definitions. The sections below describe each family and the catalog version that added it.

## HTTP and shutdown parameters

The catalog describes the settings that Go validation, the startup capture and the console share. Most of the YAML is not in it: entities such as keys, teams, providers and models are checked by their own typed schemas, and identities, content, grants and secret references keep their own contracts.

| YAML parameter | Default | Allowed range | Environment override |
| --- | --- | --- | --- |
| `server.read_timeout` | `30s` | `5s`–`5m` | `GATEWAY_HTTP_READ_TIMEOUT` |
| `server.read_header_timeout` | `5s` | `1s`–`1m` | None |
| `server.idle_timeout` | `1m` | `1s`–`30m` | `GATEWAY_HTTP_IDLE_TIMEOUT` (the catalog's `sources` keep `default` and `yaml`; the settings row says `environment`) |
| `server.listen_backlog` | `4096` | `200`–`65535`; raw YAML `0` selects the default | None |
| `lifecycle.drain_delay` | `2s` (`10s` in a Kubernetes Pod) | `0s`–`30s` | `GATEWAY_DRAIN_DELAY` |
| `lifecycle.shutdown_timeout` | `2m10s` | `1s`–`5m` | `GATEWAY_SHUTDOWN_TIMEOUT` |

Ranges include both endpoints.

- **Listen backlog.** It is the accept-queue length requested from the operating system: Windows applies it (`SOMAXCONN_HINT`), Linux and macOS keep their kernel limit (`net.core.somaxconn` / `kern.ipc.somaxconn`) and only report it; see [listen backlog](/docs/operate/http-input-limits/#listen-backlog-accept-queue).
- **Separate budgets.** HTTP headers may have a longer configured budget than the request read timeout. The registry does not clamp one to the other or add a response write timeout.
- **Shutdown.** It preserves its existing drain and admitted-work sequence; its timeout is not a promise that every process cleanup stage completes within that interval.

See [HTTP limits](/docs/operate/http-input-limits/) and [availability](/docs/operate/kubernetes-availability/).

## Existing network parameters

| YAML parameter | Default | Normalized/applied range |
| --- | --- | --- |
| `network.request_timeout` | `2m` | `100ms`–`30m` |
| `network.response_header_timeout` | `30s` | `10ms`–`5m` |
| `network.connect_timeout` | `10s` | `10ms`–`1m` |
| `network.tls_handshake_timeout` | `10s` | `10ms`–`1m` |
| `network.idle_connection_timeout` | `1m30s` | `1s`–`30m` |
| `network.max_idle_connections` | `1024` | `1`–`10000`; raw YAML `0` selects the default |
| `network.max_idle_connections_per_host` | `256` | `1`–`10000`, no greater than the normalized total; raw YAML `0` selects the default |
| `network.force_ipv4` | `false` | Boolean |
| `network.inflight_wait` | `2s` | `0s`–`30s` |

These nine parameters have no scalar environment overrides. Explicit zero idle counts normalize to their defaults while retaining the YAML source. Explicit `false` also retains the YAML source. A zero admission wait is a real fail-fast wait, not a default sentinel. For example:

```yaml
network:
  request_timeout: 2m
  max_idle_connections: 0
  max_idle_connections_per_host: 0
  force_ipv4: false
  inflight_wait: 0s
```

The operation timeout is the global fallback for an operation; a model can have its own deadline. Admission wait belongs to the inference gate. The remaining seven values describe the successfully constructed normal and forced-HTTP/1 transport/dial options. They are not `http.Client.Timeout`, active socket counts, model overrides or an existing stream's captured clocks. Idle pool bounds do not limit all active requests. IPv4 controls the TCP first hop, including a configured proxy connection, not the eventual provider's address family. See [network controls](/docs/operate/network-configuration/).

## Configure and inspect

```yaml
server:
  read_timeout: 30s
  read_header_timeout: 5s
  idle_timeout: 1m
lifecycle:
  drain_delay: "0s"
  shutdown_timeout: "2m10s"
```

Omitted, null or empty duration strings use the default. Lifecycle duration scalars must be strings; write `"0s"` or `"0"` for an immediate drain, not an unquoted numeric zero. Shutdown cannot be zero. Explicit nonempty values equal to a default keep their YAML source. The existing nonempty environment overrides take precedence, but invalid YAML is still rejected before startup even when an override is present.

Under `boot_settings_view`, an authorized global configuration reader receives `infrastructure.parameter_catalog` in `GET /api/v1/admin/config`. The default remains `version: 1` with exactly five HTTP/lifecycle definitions. Explicit `parameter_catalog_version=1` is identical. The available metadata catalogs are:

| Selector | Definitions | Families |
| --- | --- | --- |
| Omitted or `1` | 5 | HTTP/lifecycle |
| `2` | 14 | V1 plus nine network settings |
| `3` | 17 | V2 plus three HTTP/PostgreSQL pool limits |
| `4` | 26 | V3 plus nine PostgreSQL duration policies |
| `5` | 35 | V4 plus six admission inputs and three Go runtime policies |
| `6` | 54 | V5 plus nineteen existing managed routing/resilience fields |
| `7` | 65 | V6 plus eleven existing cache policy definitions |
| `8` | 82 | V7 plus sixteen application/integration scalars and one key-map schema |
| `9` | 86 | V8 plus four existing bootstrap/provider schemas |
| `10` | 96 | V9 plus six quota settings and four routing/guardrail schemas |
| `11` | 100 | V10 plus four required entity schemas |
| `12` | 100 | V11 with the extended typed prompt profile choices |
| `13` | 101 | V12 plus the provider credential-pool descriptor |
| `14` | 102 | V13 plus the model request-window descriptor |
| `15` | 103 | V14 plus the calendar budget-period descriptor |
| `16` | 104 | V15 plus a nonresetting lifetime policy profile |
| `17` | 105 | V16 plus the temporary budget increase |
| `18` | 106 | V17 plus the global and provider money subjects |
| `19` | 107 | V18 plus the conditional target profile |
| `20` | 108 | V19 plus the enforced system prompt reference |
| `21` | 109 | V20 plus the provider network profile |
| `22` | 110 | V21 plus native passthrough actions |
| `23` | 112 | V22 plus the target health check and active resilience |
| `24` | 115 | V23 plus bootstrap key expiry, the key policy and the key lifecycle |
| `25` | 116 | V24 plus the listen backlog |
| `26` | 117 | V25 plus the database admission timeout |
| `27` | 118 | V26 plus the model attempt timeout |

The console makes one `GET /api/v1/admin/config?parameter_catalog_version=27` request per configuration refresh and uses the trusted generated constraints for the implemented families. A client that selects an earlier catalog gets that catalog, and a request without a selector gets V1. The administrative HTTP API is v1; this query selects metadata only.

### Descriptor shapes

| Descriptor | Properties and rules |
| --- | --- |
| Duration | `key`, `group`, `kind`, `default`, `minimum`, `maximum`, `sources` and `restart_required`. Only the two PostgreSQL session timeout descriptors add `zero_is_unlimited: true`, accepting exactly zero separately from their positive range |
| Integer | Exact decimal strings for default/minimum/maximum and a literal `zero_is_default` boolean: `true` declares a raw-zero default sentinel; `false` preserves zero's declared policy meaning |
| Boolean | A literal boolean default `false` and null minimum/maximum |
| `admission_integer` (V5) | A raw-zero default, positive input range, separate fallback and zero behavior |
| `runtime_integer` (V5) | Exact signed decimal bounds and ordered sentinel objects |
| `fraction` (V5) | A finite exclusive-zero lower bound and inclusive maximum |

The three V5 closed policy kinds have source kinds that describe configured policy, not observed environment state. All of these are typed constraints and possible source kinds, never environment variable names, private configuration or observed values.

### Selector validation

Only one decoded `parameter_catalog_version` selector with an exact value from `1` to `27` is accepted. Empty, duplicate or malformed known selectors return a value-free HTTP 400 after authentication. Unrelated query parameters retain their existing behavior. A flag or permission denial does not reveal a catalog merely because a version was requested.

### Captured values

The separate `infrastructure.settings`, `lifecycle_settings`, `network_settings`, `pool_settings` and configured `database_settings` rows report values captured by this replica at startup. A factory without a capture reports paired null value/source, displayed as **Unavailable**. A definition is not evidence that a policy was applied.

- The first thirty-five consumed policies remain read-only in the API and console and require a restart after boot configuration changes.
- The PostgreSQL inspector also retains its separate TLS row and selected client-session fields; these are not additional registry definitions.
- Disabling visibility hides the optional captured-row/catalog presentation and does not disable enforcement.
- The pre-existing admission summary remains visible independently of `boot_settings_view`; missing optional metadata uses trusted local constraints.

### How the console reads the catalog

The console uses the generated trusted definitions for displayed ranges, defaults and applied-row validation. A present malformed or mismatched API catalog makes the affected rows unavailable; it cannot expand accepted limits or display unknown metadata. A response without this optional catalog uses the trusted definitions.

Earlier catalogs keep their profile-specific readers; the current V27 catalog keeps every earlier definition and is consumed without extra fetches or retries. A request without a selector gets the default V1 response. A present malformed catalog never becomes a compatibility fallback. Existing permissions, access-loss cleanup and CSRF rules are unchanged.

## Maintain the definitions

`internal/config/parameter_registry.go` (V1–V5) and the registry file of each later family own these typed definitions: `resilience_registry.go`, `cache_registry.go`, `application_registry.go`, `bootstrap_registry.go`, `policy_registry.go`, `entity_registry.go`, `provider_credentials_registry.go`, `rate_policy_registry.go`, `quota_calendar.go`, `quota_lifetime.go`, `quota_temporary.go`, `quota_scopes.go`, `target_when.go`, `system_prompt.go`, `provider_network_registry.go`, `passthrough_registry.go`, `active_resilience_registry.go`, `key_policy_registry.go`, `server.go`, `postgres_settings.go` and `network.go`, all in `internal/config`. After a deliberate contract change, regenerate the committed console snapshot:

```sh
go run ./cmd/parameters -write
go run ./cmd/parameters -check
```

The generator emits the trusted V27 contract, which the console requests once per refresh; the default V1 API projection and the earlier catalog selectors stay available.

- The gate runs the check and rejects a stale or missing `web/src/parameterCatalog.generated.json`.
- Generation does not load operator configuration or environment overrides.
- Independent boundary tests retain fixed expected numbers, so changing a definition does not silently rewrite the value the test expects.
- OpenAPI parity checks keep the public descriptor constraints aligned.
- Adding another family requires its real consumer, provenance and validation contract; a descriptive row alone does not implement a parameter.

The generated snapshot uses the pinned formatter's `json-stringify` style, selected only for that generated file. The Go generator byte check and the normal formatting gate both remain mandatory; the file is not ignored by formatting.


## Database parameter names

The database descriptors are named by function: keys `storage.database.*` in group `database`, in every catalog version a client can select (V1 through the current one).

`storage.database.engine` (`postgres`, the only engine today) is a typed YAML key reported by `infrastructure.database.engine`, not a catalog descriptor ([database configuration](/docs/operate/managed-postgres/#declarative-boot-contract)).

## Consumed pool limits

The registry also owns the three existing pool constraints, their actual normalization/validation and the safe captured defaults used by the console:

| YAML parameter | Default | Applied range | Meaning of explicit YAML zero |
| --- | --- | --- | --- |
| `network.max_connections_per_host` | `0` | `0`–`10000` | No additional HTTP per-host connection ceiling |
| `storage.database.max_connections` | `10` | `1`–`1000` | Select default `10`, retaining YAML provenance |
| `storage.database.min_connections` | `1` | `0`–`1000`, at most the normalized maximum | Actual minimum `0` |

An omitted or null PostgreSQL minimum selects `1`. The shipped base YAML explicitly chooses HTTP `512`; an absent HTTP setting stays `0`. Typed PostgreSQL counts continue to override DSN pool counts. These are per-process pool policies, not observed occupancy, an HTTP/2 stream limit or a server-wide database ceiling. Minimum connections are maintained asynchronously by the driver. See [consumed pool limits](/docs/operate/network-configuration/#inspect-the-consumed-pool-limits).

An authorized reader may explicitly request `GET /api/v1/admin/config?parameter_catalog_version=3` for `version: 3` with exactly seventeen descriptors: the released V2 fourteen followed by these three. Default/V1 and explicit V2 descriptors retain their exact contracts. Pool integer descriptors use the same nine properties as the earlier integer family, with exact decimal-string default/bounds and a literal `zero_is_default` boolean: `false` for HTTP maximum and PostgreSQL minimum, `true` only for PostgreSQL maximum. The joint PostgreSQL minimum/maximum relation remains enforced by the typed consumer and the safe applied-row reader.

The console validates any known catalog when present and uses its generated trusted pool constraints when the optional catalog is absent.

A malformed present catalog makes the pool rows unavailable; it cannot change the accepted limits or become a fallback. The existing nine-row network inspector remains nine rows even though the HTTP pool descriptor also belongs to the network group.

`infrastructure.pool_settings` continues to expose only three captured value/source pairs. An unopened or unknown factory remains unavailable, regardless of the existence of a definition. Values are read-only under `boot_settings_view` and existing global configuration-read authorization; disabling visibility does not disable limits. YAML changes require restart. No pool writer, new flag, derived sizing formula, endpoint or secret selector is introduced.


## PostgreSQL duration policies

Nine PostgreSQL policies share their actual defaults, validation, captured rows and trusted console constraints through the registry. They accept positive Go durations from `1ms` through `24h`, including fractional milliseconds such as `1.5ms`:

| YAML parameter under `storage.database` | Default text | Separate zero value allowed |
| --- | --- | --- |
| `max_connection_lifetime` | `30m` | No |
| `max_connection_idle_time` | `5m` | No |
| `health_check_period` | `1m` | No |
| `connect_timeout` | `5s` | No |
| `acquire_timeout` | `2s` | No |
| `startup_timeout` | `10s` | No |
| `migration_timeout` | `1m` | No |
| `statement_timeout` | `60s` | Yes, disables the fallback statement timeout |
| `idle_in_transaction_timeout` | `60s` | Yes, disables the fallback idle-transaction timeout |

Omission, null and an empty string select the default. An explicit value equal to the default keeps YAML provenance. Existing plain-string YAML decoding is preserved: unquoted numeric `0` becomes the duration string `0`, accepted for the two session fallbacks. Zero is a separate allowed value for those two policies; positive values below `1ms` remain invalid. TLS mode remains its own existing allowlisted policy and is not a duration registry entry.

An authorized reader may request `GET /api/v1/admin/config?parameter_catalog_version=4` for exactly twenty-six definitions: the unchanged V3 seventeen followed by these nine. The positive minimum is the exact string `1ms` and the maximum is `24h0m`, using the existing formatter for the semantic `24h` bound. Only the two session fallback descriptors add the required literal `zero_is_unlimited: true`. The other seven retain the closed eight-property duration shape; they cannot acquire a zero exception. Definitions contain no DSN, environment selector, endpoint or certificate path.

Default text and applied values have different jobs:

- **Defaults and display.** The two session defaults remain `60s` in definitions and configured-row defaults, while a captured minute is displayed as `1m`.
- **Fallback and connection parameters.** The typed fallback policy stays separate from client startup parameters already selected by the connection configuration. Existing connection selections keep precedence and their source even when numerically equal to a fallback.
- **Precision.** A `1.5ms` policy retains its precision; the existing constructor selects whole milliseconds, so its fallback startup value is `1ms`.
- **Observations.** Selected client parameters are bounded safe observations, not current server-session values; opaque valid connection syntax stays unavailable in the metadata without being rewritten.

See [PostgreSQL startup settings](/docs/operate/managed-postgres/).

The console's generated trusted definitions validate any known catalog version or an absent optional catalog; malformed present metadata makes the PostgreSQL inspector unavailable without echoing it or weakening limits.

The inspector keeps nine duration rows, the separate TLS row, an eleventh row and two separate selected startup parameters. The eleventh row is `storage.database.auto_migrate`: `true`/`false`, default `true`, source default, YAML or environment from `GATEWAY_DATABASE_AUTO_MIGRATE`. `auto_migrate` is a boolean boot setting, not a catalog descriptor: no parameter catalog version was added for it. The `migration_timeout` row can also have the source environment, from `GATEWAY_DATABASE_MIGRATION_TIMEOUT`; its catalog descriptor is unchanged, so no catalog version was added for that either.

Pool and network inspectors keep their own exact families. The existing boot view flag and global configuration-read rights apply; these policies remain read-only and require a restart. No hot writer, new parameter or feature flag is added.


## Admission and Go runtime policy

V5 appends these existing inputs; it changes no admission derivation or runtime behavior. Admission descriptors describe raw YAML policy, not calculated applied limits:

All six inputs have raw default `0`. Positive inputs and their separate fallbacks are:

| Network input | Positive range; fallback |
| --- | --- |
| `max_inflight_requests` | `1`–`100000`; fallback `512` |
| `max_buffered_request_mib` | `8`–`65536`; fallback `256` MiB |
| `max_relay_streams` | `1`–`100000`; fallback `2048` |
| `max_relay_buffer_mib` | `16`–`65536`; fallback `256` MiB |
| `admission_memory_percent` | `1`–`100`; fallback `50` |
| `stream_reservation_kib` | `80`–`65536`; fallback `80` KiB |

Raw zero selects the fixed fallback for request concurrency, memory percentage and stream reservation. The request-body buffer uses automatic memory derivation when stream admission is enabled and the legacy fallback otherwise. Relay count and relay buffer select automatic sizing or their fallbacks; the relay count also respects the existing connection headroom.

Each `admission_integer` has exactly ten properties: key/group/kind/default/minimum_positive/maximum/fallback/zero_behavior/sources/restart_required. The default is the raw string `0`, never an asserted applied zero. Existing memory-share equations, body/relay floors, caps, explicit-setting precedence, overflow guards and connection headroom stay unchanged. Applied sources retain their current default/YAML/derived meanings; a raw zero does not import the explicit-zero provenance rules of the pool family. In particular, zero applied relay capacity can result from derived zero headroom and is valid only with derived provenance. See [network sizing](/docs/operate/network-configuration/).

| Runtime input | Default; accepted policy |
| --- | --- |
| `gc_percent` | Default `200`; integer `-1`–`2147483647` |
| `memory_limit_share` | Default `0.9`; finite float64 in `(0,1]` |
| `memory_limit_mib` | Default `0`; integer `-1`–`8796093022207` |

GC `-1` disables percentage-triggered collection; explicit `0` remains a real GC policy. For memory MiB, `-1` disables the soft cap, `0` selects automatic behavior and positive values select a fixed limit. The share has no zero sentinel and accepts even the smallest positive finite float64 value.

A `runtime_integer` has the existing eight common definition properties plus ordered `sentinels`, each a closed object with canonical decimal-string `value` and `behavior`. A `fraction` has nine properties, adding `minimum_exclusive: true` to express `(0,1]`; its bounds/default are strings and it does not introduce a rounded positive floor. Sentinel arrays and their objects are independently owned in responses and trusted console copies.

Configured runtime rows have default/YAML sources. Actual pre-main `GOGC`/`GOMEMLIMIT` effects remain separately observed from Go, with environment/runtime/derived sources as appropriate; they are never inferred by parsing metadata or relabeled as configured policy. Observed memory stays an exact decimal byte count up to the existing int64 limit, distinct from configured MiB. Share is retained but inactive when a fixed limit, disabled limit or environment override determines the applied limit. GC and memory controls remain boot-only; a soft Go cap is not an RSS/OOM guarantee. See [runtime configuration](/docs/operate/runtime-configuration/).

The trusted local snapshot keeps the V5 family definitions and validates every known earlier catalog or an absent optional catalog. A malformed present catalog clears only the affected admission values/sources and optional runtime view; unrelated transport/stream-clock summaries retain their existing contracts. The admission summary keeps its previous visibility when the boot view is disabled. No writer, tuning input, new feature flag, formula or automatic infrastructure provisioning is added.

## Existing managed policies

V6 adds `managed_duration` (fourteen properties) and `managed_integer` (eleven properties). Both distinguish an actual `default` from a `creation_preset`: retry, latency and target concurrency require their members whenever their optional policy block is present. Their console presets are draft suggestions, never gateway fallbacks. Inherited values have a null default and name their `inherit_from` policy; the descriptor does not claim to observe the resolved value.

These nineteen fields use existing managed API/console workflows (`restart_required: false`). YAML edits still need rollout (`yaml_requires_restart: true`). Operational flags, permissions, optimistic versions and operation snapshots remain authoritative. The metadata adds no writer or tuning behavior. A malformed present catalog clears managed editor data/drafts and prevents stale replies from restoring them; optional absent/known old catalogs retain trusted local constraints.

### Global stream clocks (`network`)

| Field | Policy |
| --- | --- |
| `stream_first_byte_timeout` | Default `1m`; `100ms`–`30m` |
| `stream_idle_timeout` | Default `2m`; `0s`–`30m`; zero turns idle detection off |
| `stream_max_duration` | Default `30m`; `1s`–`24h0m` |
| `client_write_stall_timeout` | Default `1m`; `100ms`–`30m` |

Model `stream_timeouts.first_byte`, `idle`, `max_duration` and `write_stall` inherit those respective clocks when empty, with the same ranges. Only these eight global/model clock strings have a sixteen **UTF-8 byte** limit. Other managed duration fields have no added text-length limit. Duration strings retain Go duration grammar, including fractional units; metadata does not round raw policy to milliseconds.

### Model routing (`models[]`)

| Field | Policy |
| --- | --- |
| `request_timeout` | Empty inherits actual `network.request_timeout`; `100ms`–`30m` |
| `retry.max_attempts` | Required `2`–`3`; creation preset `2` |
| `retry.initial_backoff` | Required `10ms`–`1s`; creation preset `100ms` |
| `retry.max_backoff` | Required `10ms`–`10s`, at least `initial_backoff`; creation preset `2s` |
| `latency_routing.max_age` | Required `1s`–`15m`; creation preset `1m` |
| `latency_routing.probe_every` | Required `2`–`1000`; creation preset `10` |

Retry eligibility, single-target restrictions, latency target/capability restrictions, weight incompatibility and owner limits remain unchanged. An absent policy block does not enable the policy.

### Destination admission (`models[].targets[].admission`)

| Field | Policy |
| --- | --- |
| `max_concurrency` | Required `1`–`1024`; creation preset `1` |
| `queue_capacity` | Default `0`; `0`–`1024`; creation preset `0`; zero means no queue |
| `queue_timeout` | Empty uses `1s`; `1ms`–`30s`; creation preset `1s` |

### Circuit policy (`resiliency.circuit_breaker`)

| Field | Policy |
| --- | --- |
| `failure_threshold` | Omitted pointer uses `3`; `1`–`100`; explicit zero is invalid |
| `open_duration` | Empty uses `30s`; `1s`–`10m` |

Circuit editor drafts start from the current effective policy, not creation presets. Captured origin metadata and the API's whole-millisecond effective projection stay separate from the raw duration. Unknown captured origins remain unavailable. These definitions describe policy, never provider health.

## Cache connections and model policies

V7 adds eleven consumed definitions. The cache adapters and existing versioned model/backend writers are unchanged. Local memory remains the default; an endpoint does not provision Redis or Memcached. YAML changes require rollout; the supported managed workflows apply after validation and refresh. A definition is neither installed-manager proof nor service health. See [cache backends](/docs/operate/cache-backends/), [exact cache](/docs/features/exact-cache/) and [semantic cache](/docs/features/semantic-cache/).

### Backend policy (`cache_backend`)

| Field | Policy |
| --- | --- |
| `backend` | Empty uses `memory`; choices `memory`, `redis`, `memcached` |
| `timeout` | Empty uses `250ms`; `10ms`–`2s` |
| `max_entries` | Raw `0` uses `256`; effective `1`–`256` |
| `max_bytes` | Raw `0` uses `33554432`; effective `2048`–`33554432` |
| `max_response_bytes` | Raw `0` uses `65536`; effective `256`–`65536` |
| `max_concurrency` | Raw `0` uses `16`; effective `1`–`64` |

The four count definitions use the closed `defaulted_integer` kind: the raw-zero default sentinel is separate from the positive effective range. `managed_enum` owns its fixed choices; it exposes no configured identity. Configured and installed-manager rows preserve their existing distinct sources and applicability. Memory does not use operation timeout or remote concurrency; those installed rows remain unavailable/not applicable. The remote byte budget must hold at least one bounded slot, including the existing 1024-byte overhead; these ceilings do not report occupancy.

### Model policies (`models[]`)

| Field | Policy |
| --- | --- |
| `cache.ttl` | Required when block exists; `1s`–`5m`; creation preset `30s` |
| `semantic_cache.ttl` | Required when block exists; `1s`–`24h0m`; creation preset `1h` |
| `semantic_cache.max_input_chars` | Raw zero or omission uses `2000`; positive `1`–`8000` Unicode runes; inactive without an embedding model |
| `semantic_cache.threshold` | With an embedding alias, required finite continuous `0.5`–`1`; without one, only inactive zero/omission. Creation preset `0.95` is not a runtime default |
| `semantic_cache.scope` | Empty uses `key`; choices `key`, `team` |

The two TTLs reuse `managed_duration` with a null default and explicit creation preset. No new raw-duration text cap is imposed. The conditional threshold has the closed `conditional_fraction` kind with a null active default, `required_when`, `inactive_value` and separate `creation_preset`. Values such as `0.955` are valid; NaN and infinities are invalid even in YAML or disabled latent policies. Form values preserve raw zero/omission rather than silently saving the displayed fallback.

The remaining thirteen assigned fields are native booleans, private references or connection/reference-domain schema, not generic catalog entries:

- Cache enable booleans default false in a present block; a form's explicit true creation seed does not enable an omitted policy.
- The optional embedding reference keeps its existing alias/capability restrictions.
- Backend-specific namespace/address rules, TLS/plaintext consent, environment/file references and managed-secret exclusivity remain authoritative.
- The content key must resolve to 32 bytes; managed CA material is bounded at 64 KiB, separately from the unchanged 1 MiB unmanaged certificate/key file loader.

No configured namespace, address, file path, ENV selector, URL, key or certificate is published by this catalog.

Malformed present catalog data makes cache policy rows unavailable and clears private editor data/drafts, including stale replies. Optional absent or exact older catalogs use trusted generated constraints. Disabling the optional boot metadata view does not disable the separately authorized existing cache backend writer.

## Application and integration policies

V8 adds sixteen existing scalar policies and one typed Realtime map schema. Definitions drive actual defaults, validation, safe captured rows and console constraints. No integration, transport, permission, feature flag or generic writer is added. Boot policies require rollout; only the pre-existing retention workflow remains managed at runtime. See [observability](/docs/features/observability/), [retention](/docs/features/metadata-retention/), [Realtime](/docs/features/realtime/) and [vector stores](/docs/features/vector-stores/).

### Logging and metadata retention

| Policy | Meaning |
| --- | --- |
| `logging.level` | Default `info`; `info`, `warn`, `error`. Captures the owned main JSON logger threshold; unknown factories stay unavailable |
| `metadata_retention.retain_days` | Default and real zero preserve data; otherwise `7`–`3650` days |
| `metadata_retention.batch_size` | Raw zero uses `250`; positive `1`–`1000` |
| `metadata_retention.interval` | Empty uses `10m`; `1m`–`24h0m`; no raw duration text cap |

Retention's `preserving_integer` distinguishes zero from an active deletion policy. Its existing preview, explicit irreversible-deletion confirmation, policy version, YAML revision and fingerprint checks still apply; positive YAML retention requires a positive revision. Raw default selectors are accepted by the console without silently substituting their displayed defaults. Nonempty Go duration spelling remains part of the policy fingerprint. Log level capture does not add another OTLP filter or change event/ID encoding.

### Realtime boot policies

| Policy | Meaning |
| --- | --- |
| `realtime.max_session` | Empty uses `30m`; `1m`–`24h0m` |
| `realtime.max_sessions_per_key` | Raw zero uses `100`; positive `1`–`100000` |
| `realtime.default_max_output_tokens` | Raw zero uses `4096`; positive `1`–`100000` |
| `realtime.key_session_limits` | Typed map, at most `1024` nonempty key IDs, each at most `256` UTF-8 bytes; values `1`–`100000` |

The map's `bounded_map` descriptor has a null default and fixed schema bounds, never actual IDs or values. The separate safe row reports an applied **count**, whose default is zero; it is not another configurable scalar. Session snapshots, cross-replica admission and quota interpretation are unchanged. Existing invalid-getter fallbacks remain separate from validation, which rejects invalid declarations.

### Vector boot limits

| Policy | Raw zero default; positive range |
| --- | --- |
| `vector_stores.max_stores_per_team` | `20`; `1`–`1000` |
| `vector_stores.max_documents` | `1000`; `1`–`100000` |
| `vector_stores.max_bytes` | `52428800`; `1`–`1073741824` bytes |
| `vector_stores.max_chunks` | `5000`; `1`–`50000` |
| `vector_stores.chunk_chars` | `1000`; `200`–`8000` |
| `vector_stores.chunk_overlap` | `150`; positive values also must be below integer `floor(chunk_chars / 2)` |

The `vector_integer` kind records the existing feature-gated validation and joint relation. A raw overlap of zero selects 150; it does not disable overlap. With 201 chunk characters, overlap 100 is invalid because the bound uses integer floor. Disabled-vector scalar validation retains its existing behavior; declaration/reference checks keep their own rules. Safe summaries remain unavailable for invalid scalar combinations even when the feature is disabled. No new chunking formula or stored-content query is introduced.

### External integration boot controls

| Policy | Meaning |
| --- | --- |
| `secret_manager.refresh_seconds` | Raw zero uses `300`; positive `10`–`86400`; validated when the existing secret-manager feature is enabled |
| `log_destinations[].flush_seconds` | Raw zero uses `10`; positive `1`–`300` |
| `log_destinations[].max_batch` | Raw zero uses `500`; positive `1`–`5000` |

Secret-manager and destination types, identity/auth/reference fields, per-kind credentials and network schemas remain dedicated typed domain contracts. Safe summaries expose only existing kind/count/source facts, never addresses, secret names, ENV selectors, private paths, channel URLs or credential values. A dedicated privileged manager status keeps its separate existing boundary. OTLP selects active endpoints once, with environment overrides above YAML and loopback defaults; a definition or capture is not Collector health. Endpoint schemas stay distinct: OTLP rejects queries, while secret-bearing alert URLs retain their existing provider-specific query rules.

The other 56 assigned fields and 11 container nodes retain their actual domain/private schemas. Alert channel names accept 1–80 Unicode code points (runes), not UTF-16 units or grapheme clusters; IDs keep their separate ASCII rule. Shared channel validation serves YAML and existing API/UI choices. The name input does not truncate otherwise valid astral characters; the server remains authoritative for trim, control-character and rune limits. Invalid private secret-manager name references produce value-free schema errors. No vendor integration certification or new protocol is implied by this consolidation.

Malformed present catalog data clears affected safe views and retention drafts/previews, including stale replies. Absent optional or exact known older catalogs retain trusted local constraints, and hiding boot metadata does not disable the separately authorized existing retention writer. `application_registry.go` owns these consumed definitions.

## Bootstrap, authentication and provider schemas

V9 adds four consumed definitions. It does not publish trust values, add an editor, capture an IdP state or change authorization. Existing provider forms and the PostgreSQL inspector consume these trusted constraints. The console recognizes exact earlier metadata or optional absence.

| Existing field | Meaning |
| --- | --- |
| `storage.database.tls.mode` | Empty uses `dsn`; choices `dsn`, `verify_full`, `disable`; boot-only |
| `providers[].protocol` | Required effective protocol; no universal default. An explicit provider preset can supply it |
| `providers[].auth.type` | Nil or empty uses `bearer`; contextual authentication schema |
| `providers[].http_version` | Empty uses `auto`; `auto`, `http1`, `http2`. Automatic policy keeps the existing Google HTTP/1.1 exception |

| Descriptor kind | Contents |
| --- | --- |
| `schema_enum` (closed) | Key, group, kind, nullable default, ordered values, presence, sources, restart requirement and YAML rollout requirement |
| `provider_auth` | Adds one ordered `contexts` array. Each context contains type, protocols, options, credentials, scopes, nullable default service, protocol service overrides and static-secret policy |

Required does not invent a fallback or override preset inheritance. These are compiled constraints, never configured credentials or cloud identity state. Intrinsic option validation stays separate from full endpoint/protocol trust. In particular, sharing this matrix does not authorize an Azure, Google, AWS or OCI token to another destination.

TLS definitions describe configured policy, not negotiated TLS. Client certificate/key references remain paired and allowed only with `verify_full`; DSN precedence, private file selectors, unavailable captures and selected session metadata are unchanged. No TLS mode is inferred from a live server query. Provider headers retain their dedicated reserved-header rules and do not become a credential channel. Explicit `auto` remains representable in the existing provider form, separately from the omitted default selector.

The remaining 58 terminal fields and 12 container nodes retain their domain-specific schemas. JWT TTL remains required at `60`–`3600` seconds whenever the trust block exists, including with the inference flag off. Clock skew has a real zero default and range `0`–`60`. OIDC group matching requires `any` or `all` when its policy block exists; it has no default. These three constraints share typed Go policies but have no trust editor, applied-value row or newly exposed identity data. JWT bindings retain their separate existing managed workflow.

Private domains do not share a fabricated generic environment-name rule: storage and provider API references use their existing strict name validation; admin references and OIDC secrets use their existing resolved-material checks; license selectors retain their length/exclusivity rules. OIDC issuer spelling, UTF-8 byte limits, explicit subject mappings, SCIM exception, group restrictions and logout origin checks remain unchanged. License tokens keep their verification/capture boundary, no default activation and no configured token export. Listener/version requirements and healthcheck defaults remain distinct between the normal loader, bundled base and standalone probe.

A malformed present catalog cannot supply new choices. Existing provider drafts and private input are cleared on observed loss of trusted schema or authorization, and stale replies cannot restore them. Older exact catalogs and an absent optional catalog use trusted local constraints without extra fetches. `bootstrap_registry.go` owns these consumed definitions; this consolidation adds no provider, IdP, cloud client, engine, writer, feature flag or licensing behavior.


## Routing, guardrail and financial policies

V10 adds ten consumed policies. The six quota settings share their existing Go defaults and validation with the existing quota API/editor. Routing and guardrail forms use the same generated enum definitions. These are constraints, not new money formulas, observed values, permissions or writers. Managed edits retain their existing version/audit/CSRF checks; file changes still require rollout. Required guardrail mode has no backend fallback: the creation form's `mask` choice is a draft preset.

| Parameter | Existing policy |
| --- | --- |
| `quotas.settings.max_input_tokens` | Raw `0` or omission selects `2000000`; positive `1`–`100000000` |
| `quotas.settings.max_output_tokens` | Raw `0` or omission selects `1000000`; positive `1`–`10000000` |
| `quotas.settings.max_items` | Raw `0` or omission selects `1024`; positive `1`–`100000` |
| `quotas.settings.max_tools` | Raw `0` or omission selects `128`; positive `1`–`4096` |
| `quotas.settings.max_content_parts` | Raw `0` or omission selects `128`; positive `1`–`4096` |
| `quotas.settings.overrun_alert_tolerance_percent` | Real `0`–`1000`, default `0`; does not alter ledger settlement |
| `quotas.settings.overrun_alert_dedupe_seconds` | Real `0`–`86400`, default `0`; zero raises one alert per reservation |
| `models[].routing_strategy` | `ordered` (default), `cost`, `least_busy`; existing multi-target/weight/latency eligibility still applies |
| `models[].auto_route.strategy` | `semantic` (default) or `complexity`; helper aliases retain their authorization and capability requirements. The `trajectory` value (`tool_aware_routing`) is validated by its own typed block and is not part of this catalog entry |
| `guardrails[].mode` | Required `mask` or `block` in the catalog entry; no universal default. `monitor` is validated by the gateway and offered by the console beyond the catalog |
| `guardrails[].provider.on_error` | Empty selects `block`; explicit `block` or `allow` |

The six quota descriptors preserve exact decimal-text bounds. Four request limits use `defaulted_integer` with an explicit raw-zero default marker; the two alert controls use `managed_integer` with real zero, `presence: default` and no creation preset. The four `schema_enum` records preserve nullable defaults, closed choices and source kinds. Defaulted values admit `default`, `yaml` and `console`; required mode admits only `yaml` and `console`. These definitions do not publish private provider or policy values.

Auto-routing keeps its typed contextual schema:

| Auto-routing input | Rule |
| --- | --- |
| Input characters | Count Unicode code points; raw zero selects `2000`; positive values stop at `20000` |
| Semantic thresholds | Finite `[0,1]`; zero selects `0.5` |
| Explicit complexity boundaries | Must increase strictly inside `(0,1]`; omission retains `0.15/0.35/0.60` |
| Near-boundary classifier margin | Finite `[0,0.5]`; raw zero selects `0.05` |
| Timeout | Zero selects `3000ms`; otherwise only integer `100`–`30000ms` is accepted |
| Stall window | Zero selects `6`; positive values are `2`–`50` |
| Stall repeat | Zero selects `3`; positive values are `2`–`50`, no greater than the effective window |

Console numeric controls preserve continuous fractions and these zero selectors; no rounding grid is introduced.

Guardrail thresholds remain contextual and finite: Presidio zero selects `0.5`; moderation zero uses provider flags/categories rather than a numeric cutoff. Azure severity zero selects `4`. Provider stages, endpoints, secrets, references, regular-expression limits and fail-open choice keep their dedicated validation. Names accept up to `80` Unicode code points (Go runes), independently of the ASCII ID contract.

Quota prices and budgets remain exact decimal strings; discounts and margins keep their finite, contextual bounds and replacement rules. Settings do not change the approval fingerprint, rate revision, immutable reservation snapshot or settlement calculation. On conflict, the settings editor retains its draft and originally reviewed version/fingerprint; metadata or authorization loss clears that draft. A malformed present catalog cannot widen constraints or restore a stale guardrail simulation. Exact V1–V14 catalogs or optional absence remain compatible with one console V14 fetch.

See [auto-routing](/docs/features/auto-routing/), [guardrails](/docs/features/guardrails/), [quotas](/docs/features/budgets-and-tpm/), [estimated valuation](/docs/features/usage-valuation/) for the existing domain workflows.


## Entity, feature and presentation schemas

V11 adds four closed `schema_enum` definitions. Each has a null default and `presence: required`, with source kinds `yaml` and `console`. Requiredness applies within a supplied entity; an omitted owner block remains valid. These definitions do not create entities, select an owner, expose private content or grant permissions. Existing creation presets remain draft choices. The console keeps one catalog fetch, recognizes every known catalog or its optional absence and rejects a malformed present catalog for affected existing writes.

| Field | Existing choices and context |
| --- | --- |
| `keys[].kind` | Required `virtual` or `service_account`; the form's initial virtual choice is a creation preset |
| `keys[].owner.kind` | Required `user` or `workload` only when the optional owner exists; IDs, membership, team and active state remain authoritative directory checks |
| `mcp_servers[].transport` | Required `streamable_http` for registry entries; advisory discovery records and boot execution trust retain separate contracts |
| `prompts[].schema_profile` | Required `flat_strings_v1`; template contents, message roles and variables retain their typed private schemas |

The remaining 94 terminal fields and 23 container nodes reuse their existing entity/domain validators and applicable API/console consumers. IDs, secret references, trust networks, grants, prompt text and skill files are domain data rather than global parameters with invented defaults. Feature availability still comes from the existing feature catalog, edition defaults and authorization; the authorized configuration response still exposes its existing feature states and provenance. Plans retain exactly four explicit rights (`mcp_execution`, `exact_cache`, `prompt_scoped_read`, `skill_registry`), as an additional ceiling, without granting every feature automatically.

Prompt and skill content stays outside global configuration/catalog projections. Prompt variable lengths count Unicode code points while names and content budgets retain their documented UTF-8 byte limits; revision/publication, ownership, hashes and explicit grant checks remain unchanged. MCP execution keeps its pinned protocol, exact-origin network trust and explicit tool/identity grants, separately from editable registry metadata. Agent credentials remain private references and empty agent team lists grant nothing.

Branding product names accept 1–48 Unicode code points; organization names accept 1–80. Their existing forms preserve valid supplementary characters without truncating them at a UTF-16 limit, while the server still rejects the next code point and invalid text. Their other URL, image, contrast, ID, model-ceiling and permission rules are unchanged. The optional `docs_site.dir` remains a private path selector: a nonempty path serves the operator-provided static site at `/docs/`; empty serves none, because the documentation is published separately at `docs_site.url`. It does not provision files or introduce a writer.

`entity_registry.go` owns the four consumed definitions. No identity, grant, license rule, new flag, protocol adapter, engine or generic editor is added. See [ownership](/docs/features/identity-ownership/), [organizations](/docs/features/organizations/), [prompts](/docs/features/prompt-registry/), [skills](/docs/features/skill-registry/), [MCP execution](/docs/features/mcp-execution/) and [deployment modes](/docs/operate/deployment-modes/).

## Organization binding schema extension

`plan_entitlements.organization_bindings` is a typed list with `organization_id`, `plan_id` and `disabled`. It is not a catalog descriptor, and no catalog version changes for it: entity bindings use the dedicated versioned entitlement API/editor, not a generic scalar writer. The new operational flag defaults false. See [organization ceilings](/docs/features/entitlements/#optional-organization-ceiling).

The expanded feature-plan mode adds no YAML field topology: it reuses the typed plans/bindings and introduces a catalog flag. Public applicability and safe `feature_access` are separate projections, not scalar configuration definitions.

## Public model publication metadata

`models[].hub` is optional, with the fields `published`, `title`, `description` and `tags`. It is not a catalog descriptor: this is a typed model entity, edited through the existing model API/editor, not a generic runtime scalar patch.

| Field | Default and limits |
| --- | --- |
| `published` | False; explicit consent to anonymous safe metadata disclosure when `public_model_hub` is enabled |
| `title` | Empty falls back to alias ID; up to 128 Unicode code points, no control characters; a longer published ID requires an explicit bounded title |
| `description` | Empty; up to 1024 code points; line feed/tab allowed, other controls rejected |
| `tags` | Empty; up to 16 unique nonblank strings, each up to 64 code points and without controls |

No field has an environment-only input. Omission/null of the outer object clears it on a full API model replacement; inner typed nulls/unknown/duplicate fields are rejected. Published IDs must be plain UTF-8 text; wildcard aliases cannot be published. Saved dormant metadata survives unrelated console edits. See [model registry](/docs/features/model-registry/).

## Advisory quote input contract

`advisory_cost_calculator` is a runtime flag, not a new scalar Config topology. The stateless quote request accepts:

| Quote input | Limit |
| --- | --- |
| Canonical string counts | 18 integer digits |
| Supported media decimal quantities | Up to 9 fraction digits |
| Optional daily count | Default 1 |
| Exact source/target IDs | Bounded to 4096 UTF-8 bytes |
| Request body | 16 KiB of JSON |

These are request-protocol validation limits, not mutable infrastructure sizing. Source units/provenance, decimal results and quote-basis drift are described in the [calculator contract](/docs/features/cost-calculator/).

## External rankings fetch policy

`model_rankings` is one typed root with `fetch_timeout` and `cache_ttl`. It is not a catalog descriptor.

| Field | Default | Inclusive bounds |
| --- | --- | --- |
| `model_rankings.fetch_timeout` | 30s | 1s–2m |
| `model_rankings.cache_ttl` | 15m | 1m–24h |

The dedicated [rankings settings API/editor](/docs/features/model-rankings/#configure-fetch-policy) publishes effective duration strings, per-field default/YAML/console sources and version. Writes/revert are audited CAS operations; they apply after refresh to new fetches/cache lookups, never retroactively to an in-flight operation. Source format/ZIP/CSV/row caps are protocol safety bounds, not an arbitrary upload or URL interface.

## Public research source policy

`model_registry` is one typed root with two durations, a source object and two source selections. It is not a catalog descriptor. Defaults: fetch 30s, cache 15m, required original cost map on, exact metadata enrichment off. The dedicated versioned policy API/editor exposes effective values, default/YAML/console sources, save/revert and new-operation application. Fixed source identities and parser safety bounds are protocol constraints, not arbitrary egress configuration. See [public research policy](/docs/features/public-model-research/).

## Prompt profile metadata V12

Explicit `parameter_catalog_version=12` retains the same 100 definitions and changes only `prompts[].schema_profile` to `[flat_strings_v1, json_schema_v1]`. V1 through V11, including V11's one-choice prompt row, remain byte-compatible. The console recognizes exact earlier catalogs or optional absence. Metadata advertises a supported choice, never activation, content or a plan grant. The typed profile requires default-off `prompt_json_schema` and the private `input_schema` contract in [Prompt registry](/docs/features/prompt-registry/#typed-json-variables). Existing new-draft presets keep the flat profile first. No new metadata reveals templates, schemas or rendered values.

## Provider credential metadata V13

Explicit `parameter_catalog_version=13` appends exactly one `provider_credential_pool` definition at `providers[].credentials` to V12, giving 101 definitions. V1–V12 keep their exact rows and bounds, and later catalogs keep this V13 descriptor; a request without a selector gets V1.

The typed descriptor contains the ID grammar, sixteen-entry bound, required primary/static-auth rules, weight/cooldown/default/body/status limits and write-only secret byte policy. It contains no provider ID, private reference, credential value or observed health. Effective provider views separately expose current policy values/sources and credential presence. The pool editor accepts the identical descriptor in strictly validated V13 or V14 metadata; missing or malformed metadata disables only that new edit path, without changing primary dispatch or widening other permissions. See [credential pools](/docs/features/provider-credentials/) for exact defaults, supported routing and failure behavior.

## Rate-policy metadata (V14)

The rate-policy editor opts into the append-only V14 descriptor for subjects, request-window limits, defaults and creation presets. Earlier metadata selectors remain unchanged; a creation preset does not create an operational ceiling. New controls require valid descriptor/capability data. See [request rate limits](/docs/features/rate-limits/) for the implemented profiles and status V2 boundary.

## Calendar budget periods (V15)

`quotas.policies[].budget_period` has a typed `calendar_budget_period` descriptor. Values are exactly `day`, `week`, `month`, `quarter`, `year`; the creation preset is `day`, while the operational default is null because no USD budget is created by metadata. UTC, Monday week start, Jan/Apr/Jul/Oct quarters and January year start are fixed calendar semantics, not additional operator knobs. YAML changes need a rollout/base adoption; authorized console edits use the existing managed quota workflow.

The `calendar_budget_periods` operator flag defaults off and requires USD protection. V15 metadata does not turn that flag on, approve prices or grant a writer. The console also requires `quota_policy_access.calendar_write`; base adoption receives its own safe `quota_base_access.adopt_write`, bound to quota/catalog and global authority versions. The versioned quota status is a separate endpoint/profile, not this descriptor or an invoice. See [calendar budgets](/docs/features/budgets-and-tpm/#calendar-budgets).

## Lifetime policy profile (V16)

V16 appends one descriptor at the real container `quotas.policies[]`: `kind: lifetime_budget_policy`, `period: lifetime`, `reset: never`, and null default. It does not create a policy or redefine V15’s five calendar values. The editor combines the two typed profiles only when the current metadata and independent writer capabilities permit it.

For explicit metadata 16, `quota_policy_access` has both `calendar_write` and `lifetime_write`. Selectors 1–15 keep the exact one-boolean calendar projection. These capabilities reflect current authorization/classification and never replace transactional mutation checks. The quota endpoint separately negotiates status V3; the request-rate endpoint remains 1/2. Lifetime/no-USD dates are explicit null, not an internal counter anchor or a manufactured reset. See [lifetime budgets](/docs/features/budgets-and-tpm/#lifetime-budgets).

## Temporary budget profile (V17)

Explicit `parameter_catalog_version=17` appends one descriptor at `quotas.policies[].temporary_budget_increase`, giving 105 definitions. It describes exact six-place USD, the 1000000 USD base-plus-allowance ceiling and an absolute RFC3339 UTC expiry; its default is null. V1–16 and omitted selector 1 remain unchanged.

Metadata 17 returns `calendar_write`, `lifetime_write` and `temporary_write`; 16 retains its two booleans and 1–15 retain calendar only. The quota status endpoint separately negotiates V4 with DB-observed effective ceilings; the request-rate endpoint remains V1/V2. Flags, commercial classification and live transactional authorization remain independent. See [temporary increases](/docs/features/budgets-and-tpm/#temporary-budget-increases).

## Global and provider money subjects (V18)

Explicit `parameter_catalog_version=18` appends one descriptor at `quotas.policies[].subject`, giving 106 rows. `kind: money_budget_subject` declares the two values `global`/`provider`, the fixed global ID `gateway`, exact configured-provider references and `money_only:true`. Null default means no new policy. Existing selectors 1–17, omitted 1 and the helper default 12 remain unchanged.

Metadata 18 appends `global_write` and `provider_write` to V17's three capabilities. V17 retains calendar/lifetime/temporary, 16 calendar/lifetime and 1–15 calendar only. Status V5 is a separate observed-counter contract, with both operational flags; earlier statuses omit the global and provider subject rows. No metadata grants a right, charges an unmeasured call or proves a provider invoice. See [global/provider budgets](/docs/features/budgets-and-tpm/#global-and-provider-budgets).

## Conditional target profile (V19)

Explicit catalog 19 appends one `target_when` definition at `models[].targets[].when`, giving 107 rows. It describes exact identity lists, admitted tag/value lists, bounded canonical JSON and AND/OR semantics; default null means absent. Earlier selectors/default 1/helper 12 retain their exact profiles. Global V19 and later readers receive `target_condition_access.write`, derived from existing model-management permission and feature classification. Metadata grants no route, model or identity rights. See [all limits and behavior](/docs/features/conditional-routing/).

## System prompt reference (V20)

Explicit V20 appends one finite `models[].system_prompt` definition (108 total), with static publication/owner/revision and position constraints. It supplies no prompt content or authority. Earlier selectors and default V1 remain unchanged. See [enforced system prompts](/docs/features/enforced-system-prompt/).

## Provider network metadata (V21)

V21 appends one finite `providers[].network` definition (109 total). It declares whole-profile inheritance, reference bounds/boot authority, file limits and bounded no-DNS bypass grammar. Metadata contains no actual reference inventory, material, health or negotiated TLS. Older selectors 1–20/default V1 are unchanged. Writer-only capability and admitted-name projection remain separate; see [provider network policy](/docs/features/provider-network/).

## Native action metadata (V22)

V22 appends one typed `models[].passthrough` definition (110 total), including safe alias, method, path, optional suffix/query and finite measurement profiles. Versions 1–21 and default V1 remain unchanged. Live `passthrough_access` separates parent action writes from usage writes; metadata supplies no destination, credential or financial qualification. See [all fields and defaults](/docs/features/passthrough/).

## Destination-health metadata (V23)

V23 appends `models[].targets[].health_check` and `resiliency` descriptors (112 total), including fixed GET/HEAD path/status bounds and active-check/shared-state defaults. Versions 1–22 and default V1 retain their exact definitions. These definitions contain no provider secrets, actual endpoint or observed health. Live `resilience_access` and `target_health_access` capabilities describe authorized edits; they grant no permission. See [health and circuits](/docs/features/resilience/) for typed bounds, defaults, freshness and runtime behavior.

## Key expiry, policy and lifecycle (V24)

V24 appends three definitions (115 total). Versions 1–23 and default V1 keep their exact definitions.

| Definition | Kind | What it describes |
| --- | --- | --- |
| `keys[].expires_at` | `bootstrap_key_expiry` | An RFC3339 expiry for a YAML bootstrap key; no default, YAML only, restart required |
| `security.key_policy` | `managed_key_policy` | The managed key policy: `expires_at` or `expires_in` (exclusive; omitted or null means never; a duration such as `30d`), the maximum lifetime, and at most 16 tags of up to 64 bytes per name and value; sources default, YAML and console |
| `security.key_lifecycle` | `key_lifecycle` | The lifecycle worker: `interval` `30s` (1s–1h), `state_timeout` `5s` (100ms–1m), `batch_size` `100` (1–1000) and `warning_before` `[168h, 24h, 0s]` (at most 8 thresholds); sources default, YAML and console |

See [key expiry, tags and lifecycle policy](/docs/features/key-policy/) for every field and its effect.

## Listen backlog metadata (V25)

V25 appends one `integer` definition, `server.listen_backlog` (116 total). Versions 1–24 and default V1 keep their exact definitions. The definition is the one the configuration validator, the startup capture and the console share.

| Property of `server.listen_backlog` | Value |
| --- | --- |
| Default | `4096` |
| Normalized range | `200`–`65535` |
| `zero_is_default` | `true` |
| Sources | `default`/`yaml` |
| Restart | Required |

- **HTTP row view.** `infrastructure.settings` gains a fourth row only for a request that selects V25 or later; earlier selectors keep three rows.
- **Boot settings.** The restart-required `/boot-settings` policy gains an optional `listen_backlog`, reported in its desired/applied members only with `parameter_catalog_version=25` or later.
- **Where it applies.** The value takes effect on Windows only; see [listen backlog](/docs/operate/http-input-limits/#listen-backlog-accept-queue).
## Database admission metadata (V26)

V26 appends one `duration` definition, `storage.database.admission_timeout` (117 total): default `2s`, range `250ms`–`30s`, sources `default`/`yaml`, restart required. It bounds each database step of one inference request's admission and quota settlement; see [a database far from the gateway](/docs/operate/managed-postgres/#a-database-far-from-the-gateway-admission_timeout). Versions 1–25 and default V1 keep their exact definitions. The database row view (`infrastructure.database_settings.configured`) gains a twelfth row, after `auto_migrate`, only for a request that selects V26 or later; earlier selectors keep eleven rows. `infrastructure.database` also reports `admission_timeout`.

## Model attempt timeout metadata (V27)

V27 appends one `managed_duration` definition, `models[].attempt_timeout` (118 total). V1–V26 keep their exact rows.

| Property of `models[].attempt_timeout` | Value |
| --- | --- |
| Range | `100ms`–`30m` |
| Sources | `yaml`/`console` |
| Presence | `optional` |
| Default | None; nothing inherited |
| Restart | None for a console save |

`optional` is a presence value introduced here: an empty value means the bound is off, where `inherit` would mean another setting's value and `required` would refuse it. The value must also stay below the model's effective `request_timeout`, which a range cannot express; the server checks it on load and on save. See [attempt timeout](/docs/operate/network-configuration/#attempt-timeout).
## Custom role domain schema

The [custom role catalog](/docs/features/custom-roles/) owns the typed definitions/bindings, finite permission vocabulary, structural limits and source/base assertions. It does not add a generic scalar writer or alter metadata V1–V27. Restricted console configuration exposes the requested compiled `parameter_catalog` separately from denied applied infrastructure; the shared UI accessor supports this safe top-level form and the existing nested global form. Present invalid metadata is denied, never replaced by an unrelated fallback.
