---
title: "HTTP input budgets"
description: "The gateway bounds request headers, request-body reading and idle keepalive connections separately from generating an answer, and asks the operating system f..."
---

The gateway bounds request headers, request-body reading and idle keepalive connections separately from generating an answer, and asks the operating system for an accept queue of a set length. These listener settings apply at startup; changing the desired policy never changes a running listener. Restart each replica to adopt it.

- **Defaults:** `read_timeout` `30s`, `read_header_timeout` `5s`, `idle_timeout` `60s`, `listen_backlog` `4096`.
- **Request bodies** are limited to 1 MiB for Chat Completions and 8 MiB for other inference routes by default ([request body limits](#request-body-limits)).
- With `boot_settings_management`, the console can [save changes for the next startup](#save-changes-for-the-next-startup).

## How to configure it

```yaml
server:
  read_timeout: 30s
  read_header_timeout: 5s
  idle_timeout: 60s
  listen_backlog: 4096
features:
  ui: true
  boot_settings_view: true
```

This is a partial configuration example. The three durations are consumed by the native HTTP server in every deployment mode; the backlog is consumed by the listener before it is handed to that server.

| Parameter | Default | Allowed values | Effect | Where it is set |
| --- | --- | --- | --- | --- |
| `server.read_timeout` | `30s` | `5s` to `5m` | Budget for reading one whole request, headers and body | YAML; environment `GATEWAY_HTTP_READ_TIMEOUT`; Helm `gateway.httpReadTimeoutSeconds`; console restart-required settings |
| `server.read_header_timeout` | `5s` | `1s` to `1m` | Deadline while the request headers arrive | YAML; console restart-required settings |
| `server.idle_timeout` | `60s` | `1s` to `30m` | How long a keepalive connection may stay idle between requests. Behind a load balancer or CDN, set it **longer than the balancer's idle timeout** ([below](#behind-a-load-balancer)) | YAML; environment `GATEWAY_HTTP_IDLE_TIMEOUT`; console restart-required settings |
| `server.listen_backlog` | `4096` | `200` to `65535`; raw `0` selects the default | Length of the operating system's accept queue (honored on Windows only, [below](#listen-backlog-accept-queue)) | YAML; console restart-required settings |

All four take effect at the next start of each replica.

Omission or an empty duration uses its default; an explicit zero, negative, malformed or out-of-range duration is rejected, including when the view flag is off.

Nonempty `GATEWAY_HTTP_READ_TIMEOUT` overrides the YAML read budget, and nonempty `GATEWAY_HTTP_IDLE_TIMEOUT` the YAML idle timeout, both also over a console policy; an empty variable leaves the YAML/default in effect. The settings view shows `environment` as the source of a value a variable set. `gateway validate` checks YAML and captured environment inputs offline without starting a listener or checking persisted console policy. Errors do not echo the invalid value.

A backlog outside `200` to `65535` (or negative) is rejected the same way; it is not clamped.

### Behind a load balancer

The side in front must close an idle connection first. When the gateway closes a pooled connection at the moment the load balancer reuses it for a new request, the balancer answers `502` and the gateway never sees the request. Set `server.idle_timeout` longer than the idle timeout of everything in front of it:

| In front of the gateway | Its idle timeout | `server.idle_timeout` |
| --- | --- | --- |
| AWS Application Load Balancer | `idle_timeout`, 60 s by default (300 s in the [AWS template](/docs/operate/hosted-platforms/#aws-with-ecs-on-fargate)) | At least 30 s longer, for example `330s` for 300 s |
| Amazon CloudFront origin | `origin_keepalive_timeout`, 5 s by default, at most 60 s without a quota increase | Longer than it, for example `90s` |
| Google Cloud external Application Load Balancer | 600 s, fixed | Longer, for example `620s` |
| NGINX `upstream` keepalive | `keepalive_timeout`, 60 s by default | Longer, for example `90s` |

The AWS template already sets `GATEWAY_HTTP_IDLE_TIMEOUT` to its load balancer's idle timeout plus 30 seconds, and at least 90 seconds. Cloud Run and Azure Container Apps manage the connection to the container themselves; their templates set nothing.

**If validation fails,** `gateway validate` and the startup print a message that names the key and its range, for example:

```text
server.read_timeout must be a duration between 5s and 5m0s
server.listen_backlog must be 0 (default) or an integer between 200 and 65535
```

Correct the value to the range in the table and run `gateway validate` again.

### Listen backlog (accept queue)

`server.listen_backlog` is the number of connections the operating system may hold completed but not yet accepted. A burst of simultaneous connects larger than the queue is refused by the kernel before the gateway sees it.

- **Windows** honors it. Go asks Windows for `SOMAXCONN`, which Windows turns into a fixed queue of about 200 pending connections with no system setting to raise it; the gateway therefore listens with `SOMAXCONN_HINT(listen_backlog)`. Measured on Windows Server 2025, a burst of 512 simultaneous connects had 311 refused with the old queue and none with `SOMAXCONN_HINT(4096)`. The accepted range is the one Windows accepts for the hint.
- **Linux and macOS** do not use it. Go already asks for the maximum and the kernel applies its own limit, `net.core.somaxconn` (Linux) or `kern.ipc.somaxconn` (macOS); raise that sysctl instead. The value is still validated and reported, so the same YAML works on every system, but the reported row is the requested length, not the kernel's.

There is no environment override. The default `4096` matches the Linux default of `net.core.somaxconn`.

### Where each value's source comes from

- The shipped YAML states these defaults, so its source is **YAML**.
- An omitted setting has source **Default**.
- An explicit YAML value equal to the default remains **YAML**, and an equal-valued override remains **Environment**.

Applied values and sources are captured once; administrative refreshes and later process-environment changes do not reconfigure the listener or rewrite its reported source.

### Deployment overrides

Compose passes the read-timeout override only when supplied. Base Kubernetes uses the behavior YAML. In Helm, `gateway.httpReadTimeoutSeconds` defaults to `null`: the YAML decides.

An explicit integer from 5 to 300 sets the environment override. This prevents chart defaults from masking a custom YAML read budget. It does not change shutdown/grace-period settings.

The independent `server.healthcheck_url` selects the standalone readiness probe and has an empty default. It is not an HTTP listener row or a listener timeout. Its safe startup source is shown separately; see [CLI selection and diagnostics](/docs/reference/cli/#healthcheck).

## Inspect the applied settings

With `ui` and `boot_settings_view`, the administrative configuration API includes three allowlisted rows under `infrastructure.settings`, the three durations.

A request that selects `parameter_catalog_version=25` or later (the current console does) also receives a fourth row, `server.listen_backlog`, whose value is decimal text such as `"4096"`. Every lower selector, including the default, receives exactly three rows. A raw YAML `0` reports the default value with source **YAML**.

### What the inspector shows

The **Settings & sources** page shows their applied value, built-in default, source and rollout requirement. That inspector is read-only; it does not write the YAML, change a listener or grant access.

- Console-sourced rows have paired unavailable value/source in this projection because its source schema cannot represent console ownership. Use the dedicated restart-state panel below for their actual values and sources.
- Existing API permissions and page availability apply.
- A programmatic gateway factory that did not capture HTTP options reports unavailable applied values/source, rather than claiming defaults were installed in an unknown listener.

### The view flag

#### `boot_settings_view` flag

| Field | Value |
| --- | --- |
| What it does | Shows read-only captured startup settings and their provenance (applied value, default, source, rollout requirement); visibility only |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Settings & sources** shows the startup-settings cards, and `GET /api/v1/admin/config` adds their rows (here `infrastructure.settings`; other pages add `network_settings`, `pool_settings`, `cache_settings` and more); reading them grants no access and changes no listener |
| When off | The rows are omitted and the cards hidden; every limit they describe is still enforced |
| Requires | `ui`, else validation fails with `boot_settings_view requires ui`; readers also need the configuration-read permission |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/boot_settings_view` when `feature_management` is on |

```yaml
features:
  ui: true
  boot_settings_view: true
```

The view flag is enabled in the shipped configuration; omission disables it. It can be changed through the existing YAML/API/console flag controls when their management requirements are met.

Turning it off omits the new rows and hides the card; HTTP protection still applies. It adds no endpoint/host, environment-variable name or secret to the administrative rows. An Info `config_applied` record uses the owned actual HTTP observation at boot, including console provenance when applicable, subject to the configured log level. No flag toggle causes a new capture or a listener reload.

The page clears its configuration-derived panels after an authentication/permission refusal and restores them only after a successful authorized refresh. Existing operator API access is preserved; the Settings page does not gain new roles.

## Request body limits

Every inference route reads the whole request body before it routes it, so the body has a size limit. Base64 images, PDFs and long contexts need more than the built-in limits:

- **1 MiB** for Chat Completions;
- **8 MiB** for every other inference route (Messages, Responses, Gemini `generateContent`, embeddings, images, audio, video, rerank, moderations, decisions, OCR and token counting).

You can raise or lower them for the whole gateway and for one alias:

```yaml
network:
  max_request_body_mib: 4 # every inference route; 0 or omitted keeps 1 MiB chat / 8 MiB other routes
models:
  - id: vision
    max_request_body_mib: 32 # this alias only, on every route
    targets: [{provider: openai, model: gpt-4o}]
```

| Parameter | Default | Allowed values | Effect | Where it is set | When it applies |
| --- | --- | --- | --- | --- | --- |
| `network.max_request_body_mib` | `0`: 1 MiB chat, 8 MiB other routes | `0`, or `1` to `64` | Body limit, in MiB, of every inference route | YAML | At startup; restart each replica |
| `models[].max_request_body_mib` | omitted: inherits the line above | `1` to `64` | Body limit, in MiB, of this alias on every route | YAML, model API (`PUT /api/v1/admin/models/{id}`), console model editor (**Request body limit (MiB)**) | Next request after the alias is saved |

**If validation fails,** the message names the range: `network.max_request_body_mib must be 1-64, or 0 for the route defaults`, `model "<id>": max_request_body_mib must be 1-64`, or, for a buffer smaller than a limit, `network.max_buffered_request_mib must be at least the largest request body limit (network.max_request_body_mib or a models[].max_request_body_mib)`.

**Which limit applies.**

- When `network.max_request_body_mib` is set it replaces **both** built-in limits.
- An alias value replaces it for that alias, larger or smaller.
- An `alias_of` entry uses the value of its canonical model and cannot set its own.
- For an auto-routed alias, the limit of the auto-route alias applies first and then the limit of the alias it chooses.

That second check comes after the routing decision, which may itself call the auto route's embedding or classifier model, so give the auto-route alias the smallest limit of its candidates to refuse a body before that call.

**How a body is checked.** Chat Completions, the operations and token counting find the model inside the body, so they read up to the largest limit any alias may have (the route limit or the largest `models[].max_request_body_mib`), decode the body, and then apply the limit of the named model. Gemini names the alias in the URL and reads no more than that alias's limit. Either way, a larger body is refused before any guardrail, quota reservation or provider call:

```http
HTTP/1.1 413 Request Entity Too Large
Content-Type: application/json

{"error":{"code":"request_too_large","message":"Request body exceeds the 1 MiB limit of this model"}}
```

A body larger than everything the route reads gets `Chat requests are limited to N MiB` (chat) or `Request exceeds N MiB` (other routes) instead, with the same status and code. The `Content-Length` a client declares does not change the limit.

**Memory.** A request reserves its declared `Content-Length` in the request buffer (`network.max_buffered_request_mib`) while it runs; a chunked body without a length reserves the most the route reads.

One alias with a large value therefore makes every chunked request on that route reserve that much, which lowers how many such requests run at once; clients that send `Content-Length` (the official SDKs do) reserve only what they send. An explicit `network.max_buffered_request_mib` must be at least the largest limit, or the configuration is refused. With automatic buffer sizing, a body larger than the whole buffer is still admitted alone, holding the entire buffer.

**Inspect it.** **Settings & sources → Infrastructure → Inference HTTP** and `GET /api/v1/admin/config` (`infrastructure.inference_http.request_body`) show the applied chat and other-route limits with their source (`Default` or `YAML`). An alias's value is in its model entry.

**Choosing a value.** Providers have their own request limits, usually tens of MiB; raising the gateway limit above the provider's only moves the refusal to the provider. Keep proxies and ingresses in front of the gateway (their own body-size limits) at or above the value, and keep `server.read_timeout` long enough for the largest upload.

## How the budgets interact

Header and request-read durations are independent. While headers arrive, the header deadline applies; the remaining body read uses the original request-read budget. For example, `read_header_timeout: 60s` with `read_timeout: 5s` is valid and is not silently clamped, but does not promise a 5 s header ceiling.

Prefer a header budget no larger than the request-read budget. The keepalive idle budget applies between requests, not to an active answer. These follow the native [Go HTTP server semantics](https://pkg.go.dev/net/http#Server).

There is no global write deadline: after input is read, SSE generation follows its operation/stream clocks. WebSocket sessions retain their own limits. Body size limits, authorization, quotas and admission still apply; see [routes and capabilities](/docs/features/capabilities/#routes-and-capabilities) and [stream clocks](/docs/features/stream-timeouts/). A read budget is not a minimum upload rate or per-IP throttle.

## Chat JSON and optional byte preservation

Chat Completions has a 1 MiB body limit by default; see [request body limits](#request-body-limits) to change it. A declared body that ends with a transport read error is refused before the provider is called; a complete bounded body is decoded before routing. Authentication, model authorization, guardrails, quota admission and the provider's own validation still apply.

By default, the gateway encodes the decoded request again, including the authorized upstream model. An optional operational flag can preserve the original bytes of an eligible same-format Chat request:

```yaml
features:
  chat_completions: true
  preserve_chat_body: true
```

`preserve_chat_body` defaults to `false` and requires `chat_completions`. With `feature_management`, use **Settings & sources** or the existing versioned `/api/v1/admin/features/{id}` API. It is runtime mutable, audited and synchronized across replicas. Turning it off keeps Chat available and restores ordinary encoding; it grants no model, route or administrative permission. The flag's default, requirements and controls are in the [`preserve_chat_body` flag](/docs/reference/inference-flags/#preserve_chat_body-flag) block.

Original bytes are used only when the model is already encoded exactly as the configured upstream target and the decoded body still matches its original snapshot. The check includes content fingerprints, so a same-length in-place change cannot silently forward old content.

A rewrite, consumed cache directive, translation, ambiguous top-level case-folded names, repeated top-level member or invalid UTF-8 falls back to ordinary encoding. The UTF-8 fallback does not promise to repair arbitrary nested `RawMessage` values.

When input guardrails inspect an alias, or budget/TPM flags are enabled, repeated members in any object are refused before dispatch, including case-folded and escaped equivalents. The structural check preserves large valid uninterpreted JSON numbers rather than converting them to `float64`; quota fields still follow their own strict numeric validation. Outside those protected readers, ordinary normalization applies.

:::tip[Recommendation]
Keep byte preservation off unless the workload needs eligible original JSON formatting or benefits from lower encoding allocations. Its snapshot/content checks consume additional CPU, especially for larger bodies; profile the complete workload before enabling it. There is no universal throughput improvement or payload-signature guarantee. See the [measurement method](/docs/performance/method/).
:::

## Limits

- Ingresses and proxies in front of the gateway need deadlines consistent with this one.
- Before lowering the deadline, check how long your clients take to send their largest uploads.
- HTTP/2 directly on the listener has not been certified: the profile is HTTP behind a TLS ingress.

## See also

- [Operations](/docs/operate/operations/).
- [Deployment modes](/docs/operate/deployment-modes/).

## Save changes for the next startup

The optional `boot_settings_management` flag defaults to `false` and requires `ui` and PostgreSQL. It enables **Settings & sources → Restart-required settings** and the session-based `/api/v1/admin/boot-settings` API. It is independent of the `boot_settings_view` inspector. Global admin can save/revert; global viewer can read. No flag grants permission, and no action restarts the gateway.

### `boot_settings_management` flag

| Field | Value |
| --- | --- |
| What it does | Saves a versioned policy for the three HTTP durations and the listen backlog, adopted at the next process restart |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | **Settings & sources → Restart-required settings** and `GET`/`PUT`/`DELETE /api/v1/admin/boot-settings` work; a save is stored in PostgreSQL with actor/request-ID audit; nothing restarts and the running listener is unchanged |
| When off | `/api/v1/admin/boot-settings` answers `404 feature_disabled` (`Restart settings management is disabled`); a saved override stays stored, dormant, and the next startup uses YAML/defaults |
| Requires | `ui` and a database (`storage.database_url_env`), else validation fails with `boot_settings_management requires ui and storage`; global admin to save or revert, global viewer to read |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/boot_settings_management` when `feature_management` is on; see [turning management off](#turning-management-off) for when a persisted value is read at boot |

```yaml
features:
  ui: true
  boot_settings_management: true
```

### What can be saved

The allowlist is exactly the three durations and the listen backlog above. Endpoints, listen addresses, readiness URLs, database connections, secrets, trust, pools and GC are not writable through this API. YAML remains the baseline.

- A console override replaces all four fields.
- An empty string selects that duration's compiled default; `0s` is invalid.
- A backlog of `0`, an omitted `listen_backlog` or an explicit `4096` all select `4096`, not YAML inheritance.

The backlog is optional on the wire and the default is never stored: the gateway stores `4096` as an omitted field, and the console leaves the field empty and out of the request unless you choose another value.

When the YAML sets a non-default backlog and no override exists yet, the console's editor starts from the applied values, so the first save, even one that changes only a timeout, stores that backlog with it.

`GET /boot-settings` returns `listen_backlog` in `desired`, `applied` and both source objects only when the request selects `parameter_catalog_version=25` or later, as the current console does; without it the response keeps the three-duration members. The `override` is returned as stored, so it names the backlog only when a non-default one was saved.

| Operation | Request | Result |
| --- | --- | --- |
| GET `/api/v1/admin/boot-settings` | Authorized session | Shared version, process instance ID, raw override, normalized desired/applied values and their per-field sources, pending state and `restart_required: true` |
| PUT same path | `{version, server: {read_timeout, read_header_timeout, idle_timeout, listen_backlog?}}` | Validates the complete candidate, commits with optimistic version and actor/request-ID audit |
| DELETE same path | `{version}` | Removes the override; a missing override is 404; restored YAML/default values still need restart when they differ from the running observation |

### Save a policy through the API, step by step

The API uses the console's same-origin session/CSRF protocol: a session cookie (`$COOKIE_FILE`) and, for writes, its `X-CSRF-Token` (`$CSRF`). `$BASE_URL` is the gateway's address.

1. **Read the current version.**

   ```sh
   curl -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/boot-settings?parameter_catalog_version=25"
   ```

   You should see: a JSON object with `version`, `process_instance_id`, `override`, `desired`, `desired_sources`, `applied`, `applied_sources`, `pending_restart` and `restart_required: true`. Note `version`.

   If it fails: `404 feature_disabled` (`Restart settings management is disabled`) means the flag is off; `503 storage_unavailable` means no configuration storage; `400 invalid_request` means an unsupported or repeated `parameter_catalog_version`.

2. **Save the complete policy.** Replace `4` with the version you just read:

   ```sh
   curl -sS -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
     -X PUT "$BASE_URL/api/v1/admin/boot-settings" \
     -d '{"version": 4, "server": {"read_timeout": "45s", "read_header_timeout": "5s", "idle_timeout": "90s", "listen_backlog": 8192}}'
   ```

   You should see: `204 No Content`.

   If it fails:
   - `409 version_conflict` (`Configuration changed; reload before saving`): read the version again, review and save. In the console a conflict preserves the draft; reload, review and explicitly rebase before saving.
   - `400`: omitted durations, unknown, duplicate or case-folded field names, nulls and incorrect types (a backlog must be a JSON integer, not a string or fraction) are refused, with `invalid_boot_settings` or `invalid_request`; a policy outside the ranges above answers `invalid_boot_settings` (`Restart policy is not valid within the configuration`).
   - `503 configuration_sync_pending` (`Update committed; reload before retrying`): the save is stored; read the current version before retrying.

3. **Check the pending state.** Repeat the request of step 1. You should see: `override` holding your values, `desired_sources` with `console` for them, and `pending_restart: true` where they differ from `applied` (an environment value still masks `read_timeout`, see [precedence](#precedence-and-pending-state)).

4. **Restart each replica** with your deployment system, then repeat step 1 on it. You should see: `applied` equal to `desired` and `pending_restart: false`.

To revert, send `DELETE` to the same path with `{"version": <current>}`; a missing override answers `404 not_found` (`No restart policy override exists`).

### Precedence and pending state

The precedence for this allowlist is **captured nonempty environment > console override > YAML > compiled default**. Only `read_timeout` has an environment override; the backlog source is never `environment`. The raw override stays visible when environment masks it; restart alone cannot remove that mask. Main captures the inputs once and, after a consistent database-backed control snapshot, chooses one owned startup observation before listening. Runtime refresh never changes the installed server fields.

`desired` means the next startup using this process's YAML and captured environment; `applied` means this process's actual immutable startup observation. Sources are `default`, `yaml`, `console` or `environment`. Only the stored override is shared: replica YAML/environment and applied state can differ.

Pending compares normalized values **and source ownership**, not the global configuration version. Adopting an equal-valued console override can therefore require a restart. Unknown factory captures return null for desired/applied values, sources and pending state; writes fail with 503 rather than inventing a listener configuration.

### Turning management off

Turning management off leaves the dormant override stored and makes the next startup use its baseline; it does not change the running listener. Re-enabling can adopt the saved override on a later restart. A persisted management flag is discovered at boot only when an existing storage-backed YAML profile already opens PostgreSQL, such as `feature_management`. A DSN alone with every storage-backed feature disabled does not add an always-connect dependency.

### Invalid policies

Invalid persisted startup policy fails before listen with a safe structured error; a later read/validation failure preserves the last valid desired and applied observation. Configuration revert does not undo schema migrations. No process restart, cluster rollout, infrastructure provisioning or automatic data migration is performed by this feature.
