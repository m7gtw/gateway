---
title: "Exact cache: memory, Redis/Valkey and Memcached"
description: "The same exact cache profile can use local RAM, Redis compatible with the commands in this contract, or Memcached. A local endpoint and a hosted service use..."
---

The same [exact cache](/docs/features/exact-cache/) profile can use local RAM, Redis compatible with the commands in this contract, or Memcached. A local endpoint and a hosted service use the same adapter: there is no dependency on Kubernetes or on a cloud product.

- **Memory is the default;** Redis and Memcached are optional, selected and provided by the operator.
- These are not an authorization cache, a ledger or primary storage.
- A Redis backend can also hold the [chat answer cache](/docs/features/semantic-cache/#shared-across-replicas-on-redis) with `distributed_semantic_cache`; that profile has its own key layout and bounds, summarized in [Chat answer cache on the same Redis](#chat-answer-cache-on-the-same-redis).

:::note[What always applies]
The restrictions on embeddings/moderations, per-request opt-in, uncounted usage and authentication before the lookup remain mandatory.
:::

## Default and replaceable parts

The [YAML shipped with the application](https://github.com/m7gtw/gateway/blob/main/config/gateway.yaml) uses `cache_backend.backend: memory` and `distributed_exact_cache: false`. Compose, Helm, Kustomize and NPX reuse this schema; none of them installs Redis or Memcached as a mandatory dependency.

The [`exact_cache` flag](/docs/features/exact-cache/#exact_cache-flag) enabled in the example does not store responses on its own: an eligible alias policy and cache permission on the request are also required.

To replace memory, the operator:

1. selects `backend: redis` or `backend: memcached`;
2. provides the connection and the Secret references;
3. enables the remote profile.

The same backend can connect to a standalone process, a self-managed container or a compatible hosted endpoint. There is no hosting field, no automatic vendor detection and no cloud service provisioning. Choosing the backend does not change PostgreSQL, the ledger, authentication or permissions. [Deployment modes](/docs/operate/deployment-modes/) separate the application from the dependencies the operator provides.

## Flags of the cache backend

Two flags belong to this page. The cache itself is the [`exact_cache` flag](/docs/features/exact-cache/#exact_cache-flag); the chat answer cache on Redis is the [`distributed_semantic_cache` flag](/docs/features/semantic-cache/#distributed_semantic_cache-flag); the read-only summary is the [`boot_settings_view` flag](/docs/operate/http-input-limits/#boot_settings_view-flag).

### `distributed_exact_cache` flag

| Field | Value |
| --- | --- |
| What it does | Shares the exact response cache through the configured Redis or Memcached backend |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | Eligible responses are stored encrypted under the namespace in the remote backend and shared by every replica with the same configuration; boot checks connectivity, read, write and CAS (`exact cache backend connectivity/read/write/CAS check failed: ...` stops it); a later cache failure bypasses to the provider |
| When off | With `backend: memory` the per-process cache works as before; with a remote backend configured, the exact cache serves and stores nothing |
| Requires | `exact_cache` (`distributed_exact_cache requires exact_cache`) and an effective remote backend from YAML or the console (`distributed_exact_cache requires a remote backend`); it grants no scopes or plan entitlements |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/distributed_exact_cache` when `feature_management` is on |

```yaml
features:
  exact_cache: true
  distributed_exact_cache: true
```

### `cache_backend_management` flag

| Field | Value |
| --- | --- |
| What it does | Lets a global admin configure the response cache backend (memory, Redis or Memcached) from the API and console, with a live connection check |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | **Settings & sources → Response cache backend** and `PUT`/`DELETE /api/v1/admin/cache-backend` work, [as below](#how-a-runtime-change-is-applied), without a rollout; the Redis connection URL is encrypted with the control-plane key and never returned |
| When off | `/api/v1/admin/cache-backend` answers `404 feature_disabled` (`Cache backend management is disabled`); the YAML block is the way to change the backend, and only the YAML applies; a saved console override stays stored, untouched, and applies again when the flag is turned back on; the replicas switch to the YAML backend on their next sync |
| Requires | `ui`, `exact_cache` and a 32-byte control-plane encryption key (`storage.provider_encryption_key_env`), else validation fails with `cache_backend_management requires ui, exact_cache and a 32-byte control-plane encryption key`; PostgreSQL storage (else `503 storage_unavailable`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/cache_backend_management` when `feature_management` is on |

```yaml
features:
  ui: true
  exact_cache: true
  cache_backend_management: true
```

## Declarative configuration

The YAML remains the baseline. With `cache_backend_management`, the global admin can also change the backend from the console (**Settings & sources → Response cache backend**) or with `PUT /api/v1/admin/cache-backend`, without a rollout.

### How a runtime change is applied

1. The replica that receives the change tests connection, read, write and CAS before saving; a failure returns 422 and nothing is saved.
2. Each replica applies the override on its next sync cycle and, if its own test fails, keeps the previous connection and shows the error.
3. `DELETE` goes back to the YAML.

### The connection URL in the request

For the `redis` backend the request carries the connection URL as `url` (write-only; omit it to keep the stored one; the console field is **Connection URL**). It is encrypted with the control plane key and never comes back in the response: the response has `endpoint` (only scheme, host and port) and `url_configured`. The content key is generated on the server.

### Limits of the runtime path

- Mutual TLS (client certificate) remains YAML-only.
- The `distributed_exact_cache` flag is a runtime flag, requires `exact_cache` and an effective remote backend, and grants no scopes or plan entitlements.
- Viewers and operators see only the safe summary.
- Latent configuration is validated too.

## Inspect desired and installed policy

With [`boot_settings_view`](/docs/operate/http-input-limits/#boot_settings_view-flag), **Settings & sources → Response cache backend** shows a safe read-only policy summary. Global readers do not need `infrastructure:manage` and do not load the private connection editor.

The same summary appears as `infrastructure.cache_settings` in `GET /api/v1/admin/config`; privileged backend responses also include it as optional `settings`. Turning off this visibility flag removes both extensions, without changing cache behavior. Existing `exact_cache`, `distributed_exact_cache`, alias policy and client opt-in still control use; metadata grants no access.

The summary contains two layers:

- **Configured policy** is the desired YAML or console block.
- **Installed manager policy** is the manager currently owned by this replica. It can differ while synchronization runs or when applying a new target fails. Its state is `constructed`, `pending_retry`, `invalid` or `unavailable`. These states do not certify service health. `enabled` means current flags permit the viable installed manager, not that every request is cacheable.

| Existing parameter | Default | Supported value | Memory applicability |
| --- | --- | --- | --- |
| `cache_backend.timeout` | `250ms` | `10ms`–`2s` | Remote operations only |
| `cache_backend.max_entries` | `256` | `1`–`256` | Per-process entry ceiling |
| `cache_backend.max_bytes` | `33554432` | `2048`–`33554432` bytes | Per-process accounting budget |
| `cache_backend.max_response_bytes` | `65536` | `256`–`65536` bytes | Maximum candidate response body |
| `cache_backend.max_concurrency` | `16` | `1`–`64` | Remote operations only |

The five scalar limits and the backend selector share [parameter definitions](/docs/reference/parameter-registry/) with the existing Go validators, safe projections and console controls. Namespace, address, credential and TLS relationships retain their private typed profile schema; safe descriptors never contain their configured values. The exact and semantic alias policies use their own required TTL and conditional constraints.

### Defaults and memory

An integer `0` selects the existing default. An omitted or empty timeout selects `250ms`.

Memory retains the two remote-only configuration values for inspection, marked `applicable: false`; its installed timeout and concurrency have null value/source. This does not add a network timeout or concurrency gate to memory.

### Source and change boundary of each row

Every row reports its default, source and change boundary:

- Omitted YAML values use `default`; an explicit YAML default or integer zero remains `yaml`.
- A versioned console override replaces the whole block, so its five normalized policies use `console`, including omitted/default values.
- `restart_required: true` describes a future YAML/default edit; `false` describes the existing runtime console override.
- Reverting an override is a runtime operation even though its resulting rows describe the YAML rollout boundary.
- Unknown factories or invalid fields report unavailable values rather than inferred provenance.

### What the summary leaves out

The summary contains no namespace, endpoint, host, credential, environment variable, certificate reference or raw failure detail. Reading it does not resolve secrets, compute a secret fingerprint, connect to an adapter or probe service health. Desired and installed layers can span an asynchronous refresh; their presence is not an atomic-match guarantee.

### Edit existing capacity controls

The existing privileged editor exposes **Max entries**, **Max bytes** and **Max response bytes** for both memory and remote backends. These use the same versioned API, CSRF check, validation, audit and reversion as the existing timeout and remote concurrency controls. A memory save sends these three common fields and omits stale remote connection, trust and key-rotation data.

Memory may accept a response limit larger than its accounting budget: an item that does not fit is bypassed, not stored beyond the budget. A remote profile must hold at least one bounded slot.

Shared slot capacity is `min(max_entries, max_bytes / (max_response_bytes + 1024))`; the installed entry ceiling is policy rather than observed occupancy or guaranteed slot capacity. The existing cache status panel reports capacity separately.

How the editor reacts to errors:

- An observed management `401` or `403` clears private endpoint/credential drafts and invalidates late replies. After access is restored, **Reload connection access** explicitly reloads the editor.
- An authorized `409` conflict or `422` connection failure keeps the draft for correction; neither response means a successful save.

Read-only global metadata remains separate from management permission.

### Local memory

Omitting `cache_backend` selects memory; `backend: memory` makes that choice explicit. Limits can be lowered:

```yaml
features:
  exact_cache: true
cache_backend:
  backend: memory
  max_entries: 256
  max_bytes: 33554432
  max_response_bytes: 65536
```

Capacity is a per-process LRU, with no network or credential. Restarting drops the entries. The limits are conservative accounting of entries, not a promise about the Go runtime's maximum heap.

#### When replicas share hits

Shared hits require equivalent gateway configuration snapshots as well as the same backend and namespace. A different declared listener or another configuration change produces a different cache identity; host-port mappings outside the gateway configuration do not change its declared listener. Wait for each replica to apply a managed backend override before checking sharing.

Starting a replica (a rollout, a scale-up, a replaced node) keeps the shared entries: its boot check creates the namespace's generation marker only when there is none and never replaces one, so its first lookup joins the generation the running replicas serve under.

Before this fix, a boot with control-plane overrides in the database (a rate policy, a model edit) discarded every replica's entries. Replicas whose configurations differ still invalidate each other's entries, as above.

#### Switching backends

Migrating from memory to Redis/Memcached starts with an empty cache and does not copy old responses. When you switch from one remote backend to another, entries are not transferred automatically: apply the purge/rollout procedure below, preserving the authorization and usage persisted in PostgreSQL.

### Redis or Valkey, local or hosted

```yaml
features:
  exact_cache: true
  distributed_exact_cache: true
cache_backend:
  backend: redis
  namespace: gateway_production
  url_env: GATEWAY_CACHE_URL
  key_env: GATEWAY_CACHE_KEY
  timeout: 250ms
  max_concurrency: 16
  max_entries: 256
  max_bytes: 33554432
  max_response_bytes: 65536
  tls:
    enabled: true
    ca_file: /run/secrets/cache-ca.pem
    # server_name: cache.internal.example
    # cert_file: /run/secrets/cache-client.pem
    # key_file: /run/secrets/cache-client-key.pem
```

#### Connection URL and TLS

`GATEWAY_CACHE_URL` holds the URL `rediss://user:password@host:6380/0`; never put the plaintext value in values files, Git or logged commands.

- URL-escape the credentials. Host and port are explicit; query and fragment are rejected.
- `rediss` also enables TLS without `tls.enabled`. The system CA is used when `ca_file` is omitted.
- No option disables certificate or hostname verification. A client certificate/key pair enables mTLS.
- Files must be regular files limited to 1 MiB, with support for Kubernetes Secret symlinks; a FIFO or device does not block the read. On Windows they must also be protected from untrusted accounts ([mounted files on Windows](/docs/operate/deployment-modes/#mounted-files-on-windows)).

#### Pool, deadlines and retries

The Go Redis client has a pool and dials limited by `max_concurrency`, a per-operation deadline and a single dial attempt, with no command retry. The chat answer cache has a second pool on the same connection settings, with its own frame bounds, opened only when it is used; both share the same `max_concurrency` admission of operations.

A Redis restarted empty (a Pod deleted and recreated without persistence) costs no bypass, over TCP or TLS: the next lookup is a miss that recreates the generation marker, then the entries refill.

Before reusing an idle plain-TCP connection the pool checks that the server has not closed it. A TLS connection cannot be checked that way, so the idempotent commands (the generation read, its SET NX and the entry read) run once more on a newly dialed connection when an open connection fails with EOF, a reset, a broken pipe or a closed connection.

What is never retried:

- a Redis reply, a dial or TLS handshake failure, and a timeout;
- CAS and entry writes.

Only a retry that also fails counts in `gateway_cache_backend_errors_total`. An answer stored right after a restart can still meet a stale pooled connection: it is not kept (`gateway_exact_cache_stores_total{result="failed"}`), and the lookup is unaffected.

#### Commands, ACL and what the adapter supports

The profile uses bounded GETRANGE, SET, SET NX and CAS through GET/EVAL/EVALSHA; the ACL identity needs these permissions only on the chosen prefix. Handshake commands such as HELLO/CLIENT/PING must be accepted by the service. An insufficient ACL fails the boot check.

:::caution[Standalone endpoints only]
This adapter connects to a standalone Redis endpoint or a compatible proxy: it does not advertise Redis Cluster discovery, Sentinel, IAM tokens or automatic credential refresh. Valkey requires qualifying the chosen service with the same tests; protocol compatibility does not certify a hosted offering.
:::

### Memcached, local or hosted

```yaml
features:
  exact_cache: true
  distributed_exact_cache: true
cache_backend:
  backend: memcached
  namespace: gateway_production
  addresses:
    - cache-1.internal.example:11211
    - cache-2.internal.example:11211
  key_env: GATEWAY_CACHE_KEY
  timeout: 250ms
  max_concurrency: 16
  max_entries: 256
  max_bytes: 33554432
  max_response_bytes: 65536
  tls:
    enabled: true
    ca_file: /run/secrets/cache-ca.pem
    # server_name: cache.internal.example
    # cert_file: /run/secrets/cache-client.pem
    # key_file: /run/secrets/cache-client-key.pem
```

Accepts 1–8 static TCP addresses. Replicas use the same list in the same order; changing the list requires a rollout and a purge after it stabilizes.

The mature gomemcache client runs GET/SET/ADD/CAS/VERSION. Each operation keeps its own limited connections, closed on completion or cancellation; no abandoned request goroutine is left waiting on a server. Admission limits concurrent operations; a check of all servers can open up to `addresses × max_concurrency` connections.

TLS/mTLS support direct servers or a trusted TLS terminator. SASL/binary, UDP and autodiscovery of hosted clusters are not implemented. Do not configure a service that requires those protocols as if it were compatible.

### TCP without TLS, for development only

For isolated development, `allow_insecure: true` explicitly allows TCP without TLS on any remote backend. This option does not disable verification when TLS is enabled.

:::danger[Production must use TLS]
Restrict the service to a private network/loopback. Production must use TLS and a network policy.
:::

## Accepted parameters and validation

Keys of the `cache_backend` block:

Every key below is set in the gateway YAML; with `cache_backend_management` the same block can be replaced from the console or `PUT /api/v1/admin/cache-backend` (mutual TLS stays YAML-only).

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `cache_backend.backend` | `memory` | `memory`, `redis`, `memcached` | Implementation |
| `cache_backend.namespace` | none | Required for remote, 1–48 alphanumeric/`_`/`-` characters, starting with a letter; no PII | Prefix exclusive to the environment/application |
| `cache_backend.key_env` | none | Required for remote; the variable holds base64 of exactly 32 random bytes | Shared HMAC/encryption secret |
| `cache_backend.url_env` | none | Redis only | Reference to the URL with authentication |
| `cache_backend.addresses` | none | Memcached only, 1–8 | TCP servers |
| `cache_backend.timeout` | `250ms` | `10ms`–`2s` | Budget for one backend operation |
| `cache_backend.max_concurrency` | `16` | `1`–`64` | Local admission of remote operations |
| `cache_backend.max_entries` | `256` | `1`–`256` | Ceiling on entries/slots |
| `cache_backend.max_bytes` | 32 MiB (`33554432`) | 2 KiB–32 MiB; remote must fit one slot | Ceiling on accounted bytes |
| `cache_backend.max_response_bytes` | 64 KiB (`65536`) | 256 B–64 KiB | Cacheable JSON body |
| `cache_backend.allow_insecure` | `false` | `true`, `false` | TCP without TLS, explicitly authorized by the operator |
| `cache_backend.tls.enabled` | `false` | `true`, `false`; remote only; `rediss` also enables it | TLS with verification |
| `cache_backend.tls.ca_file` | empty: the system trust store | Regular PEM up to 1 MiB | CAs in addition to the system trust store |
| `cache_backend.tls.server_name` | empty | A name; there is no `skip_verify` | Name verified in the certificate |
| `cache_backend.tls.cert_file` / `cache_backend.tls.key_file` | empty | Both required when configured | mTLS client identity |

Fields from another adapter are not silently accepted. Invalid configuration, a missing Secret, invalid TLS or an inability to read/write/CAS fail at boot, before the listener.

**If validation fails,** the message names the rule, for example:

```text
cache_backend.backend must be memory, redis or memcached
cache_backend.timeout must be 10ms..2s
cache_backend limits exceed the supported bounded profile
memory cache does not accept remote connection settings
remote cache requires a bounded namespace and key_env
remote cache byte budget cannot hold one bounded slot
remote cache key_env must resolve to a base64 encoded 32-byte key
cache TLS client certificate and key must be paired
```

Correct the key to the range in the table, run `gateway validate`, then roll out.

The boot check uses only a synthetic probe with a one-second TTL and the shared marker, without purging existing responses. Creating the `Server` does no networking. A later cache failure causes a bypass to the provider, within the deadline, without changing authorization, quota or financial usage decisions.

## Isolation, storage and purge across replicas

### Keys and encryption

Replicas share the namespace and the Secret. The Secret derives different keys for HMAC and AES-256-GCM; no payload, token or authentication header appears in entry names or in status metadata. Contents are authenticated/encrypted before being sent to the cache.

:::caution[TLS is still required]
Encrypting values does not authenticate the transport, commands or server, and does not eliminate improper access to the service.
:::

### What the HMAC covers

The HMAC covers:

- configuration and the effective upstream credential;
- identity/team/key and the credential the client presented;
- alias, operation and query;
- the exact payload bytes.

Live authorization still happens before the lookup on **every** request. A revoked key does not use an existing response, and a failure in the identity database is still a 503. Without the flag/opt-in, nothing is cached.

### Generations and purge

A shared random generation is created with ADD/SET NX and replaced with CAS.

- A change in configuration identity or a purge changes the generation; restoring a previous configuration does not restore an old generation.
- Evicting the marker creates another random generation.
- The lookup checks the generation again after reading/decrypting the entry. A stale callback after a purge can, at worst, occupy a slot that turns into a miss, but it does not return content from an old generation.

A request already admitted can complete before the purge; retroactive revocation of bytes already sent is not promised.

### Fixed slots and capacity

Remote backends use **fixed slots**, with no index or global lock, and without promising a distributed LRU. Effective capacity is `min(max_entries, floor(max_bytes / (max_response_bytes + 1024)))`. The 1 KiB reserve covers the encrypted envelope and bounded metadata.

Each digest picks a slot; a collision replaces the slot and causes a miss for the previous occupant. The envelope validates digest/generation/TTL/protocol, and the gateway validates the body again.

There are at most that many slots plus one marker and one probe per namespace for the exact cache; the chat answer cache's keys, when enabled, are separate and bounded by the server's own `maxmemory`. Multiple namespaces add up their capacities.

### Server memory and wire bounds

The accounting does not include Redis/Memcached internal structures, sockets, in-flight responses or the Go heap. Configure maximum memory and an eviction policy **on the server as well**.

Redis/Memcached are trusted infrastructure, and a connection guard bounds what they can send:

| Bound | Value |
| --- | --- |
| Headers | Limited to 4 KiB; VALUE/RESP bulk sizes above the limit are rejected before handing them to the client decoders |
| RESP3 handshake aggregates | Up to 64 elements, 16 levels and 512 frames per response |
| Cumulative wire budget | `max_response_bytes + 5120` per Redis response or per connection of a Memcached operation, with up to 32 VALUE frames in the latter |
| Each value the gateway writes | Limited to `max_response_bytes + 1024` |
| Alias TTL | Remains 1 s–5 min |

Payloads are streamed to the decoder in chunks; CRLF bytes or header-like bytes inside the body stay intact. The wire budget bounds lists/nesting in hostile responses without interpreting the opaque body bytes. Normal/nested HELLO responses and bodies containing CRLF have reverse controls.

GETRANGE limits the value a legitimate Redis returns even if another client wrote larger content. This eliminates allocation dictated by a giant value header; it does not certify every possible behavior of a malicious server. The deadline limits network waits.

Set the service's item size and memory limits for this profile. Memcached counts expirations on a whole-second clock, so the gateway stores each item for its TTL rounded up to whole seconds plus one: an item lives at least its TTL, and a one-second probe is still there when it is read back. An internal timestamp prevents serving expired content past the TTL. Evictions and downtime are misses, never sources of truth.

### Status and purge through the API

`GET /api/v1/admin/cache` returns `scope: shared`, the backend, effective capacity, `usage_known:false`, `entries:-1` and `accounted_bytes:-1`: there is no reliable global inventory. The UI shows occupancy as unknown.

Counters and `process_instance_id` remain observations of the replica that answered, not distributed analytics. `available` represents a bounded check at that moment.

`DELETE` confirms success only after updating the shared generation; a failure returns 503. It does not use FLUSHALL/flush_all and does not affect another namespace. RBAC, same-origin and CSRF are the same as in the local profile.

### Restarts, Secret rotation and retention

A gateway restart keeps the remote cache if the Secret/configuration/generation remain compatible. Rotating the Secret requires a coordinated rollout and a new namespace/purge according to the runbook; old, now unreachable entries expire within five minutes.

The cache must not be backed up as a primary system. Persistence, physical retention and disk encryption are the hosted service's responsibility; AES-GCM does not promise immediate zeroization. Stopping processes must drain requests before closing cache clients.

## Chat answer cache on the same Redis

With [`distributed_semantic_cache`](/docs/features/semantic-cache/#distributed_semantic_cache-flag) (requires `semantic_cache` and `backend: redis`; Memcached is refused), the [chat answer cache](/docs/features/semantic-cache/#shared-across-replicas-on-redis) lives under `<namespace>:sc:` on this connection instead of PostgreSQL.

### Why Redis only

A lookup by meaning needs:

- an atomic append-and-trim of the bucket list;
- a pipelined read of several candidates;
- bounded range reads of values up to 1 MiB.

The Memcached adapter opens a connection per operation and has none of these, so it was not qualified.

### Bounds and permissions

- Its replies are framed against 1 MiB plus 1 KiB and up to 508 list elements, instead of `max_response_bytes`; each answer is at most 256 KiB plus its vector.
- The content key, TLS, ACL, timeout and admission are this backend's; the ACL also needs `RPUSH`, `LTRIM`, `LRANGE`, `PTTL` and `PEXPIRE` on the prefix.
- Boot and console swaps check those primitives on probe keys of their own when the flag is on.

:::caution[Size `maxmemory` for it]
Size `maxmemory` with an LRU policy for it: the number of chat buckets is not bounded by `max_entries`/`max_bytes`.
:::

## Activation and rollback runbook

1. **Provision** a compatible service, TLS and ACL/private network; determine memory and maximum item size. Generate a random base64 32-byte Secret outside YAML/Git. Mount CA/mTLS through a Secret when needed.
2. **Configure every replica the same.** Use an exclusive namespace and the same connection/Secret/list on all replicas. Configure flags and alias policy in the versioned YAML/base. Roll out atomically using the chosen [deployment mode](/docs/operate/deployment-modes/).
3. **Verify** a healthy boot and the status without exposing the connection. Send two identical, authorized synthetic requests with `X-Gateway-Cache: allow`, aimed at different replicas (`$REPLICA_A` and `$REPLICA_B`), to an alias with a cache policy. Do not use administrator keys for inference.

   ```sh
   for base in "$REPLICA_A" "$REPLICA_B"; do
     curl -sS -D - -o /dev/null "$base/v1/embeddings" \
       -H "Authorization: Bearer $GATEWAY_API_KEY" -H 'Content-Type: application/json' \
       -H 'X-Gateway-Cache: allow' \
       -d '{"model": "embedding-default", "input": "test text"}' | grep -i '^x-gateway-cache'
   done
   ```

   You should see: `X-Gateway-Cache: miss` from the first replica, then `X-Gateway-Cache: hit` from the second. No header at all means the request did not go through the cache ([exact cache](/docs/features/exact-cache/)).

   If it fails: a boot that stops with `exact cache backend connectivity/read/write/CAS check failed` points at the connection, TLS or ACL; `GET /api/v1/admin/cache` (or `POST /api/v1/admin/cache/ping`, with a timed result for each step) shows the backend and `available` on the replica that answered.
4. **Purge and test failures.** Purge through the authorized UI/API and repeat: it must go back to a miss on any replica.

   ```sh
   curl -sS -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF" -X DELETE "$BASE_URL/api/v1/admin/cache"
   ```

   You should see: the cache status JSON (`scope: shared`). If it fails: `503 cache_unavailable` (`Shared cache purge could not be confirmed`) means the shared generation was not updated, so nothing is confirmed; `404 feature_disabled` means `exact_cache` is off.

   Test cache unavailability and revoked authorization separately: the first passes through, the second must deny before the provider.
5. **To roll back,** turn off `exact_cache`, publish a `backend: memory` configuration with no remote connection and without `distributed_exact_cache`, and roll out.
   - With a console override, `DELETE /api/v1/admin/cache-backend` goes back to the YAML without a rollout.
   - Do not change boot flags without a rollout. Authentication, the database and the ledger remain independent of the cache.
   - Wait for the maximum TTL before removing old infrastructure/Secrets; never deliberately reintroduce an old Secret/namespace with unexpired data.

## What was validated

Clients: `github.com/redis/go-redis/v9` and `github.com/bradfitz/gomemcache`, at the versions pinned in `go.mod`.

Test with the real gateway, local Redis 7 and an embeddings alias with caching:

- Repeated requests go miss → hit; a different request is a miss. That was two calls to the upstream instead of three.
- The hit survives a gateway restart, because the content is in Redis and not in the process.
- With Redis paused, the request waits for the `timeout` (250 ms), goes on to the upstream with no cache header and responds 200.

Real Redis 7.4 and Memcached 1.6 passed with two gateway replicas and a TLS/mTLS tunnel, including a private CA, a wrong hostname and a client without a certificate. This validates the protocol; managed services (Memorystore, ElastiCache) have not been qualified.

Official references: [Go Redis client](https://redis.io/docs/latest/develop/clients/go/), [SET/NX/TTL](https://redis.io/docs/latest/commands/set/), [EVAL](https://redis.io/docs/latest/commands/eval/), [Memcached guide and CAS](https://docs.memcached.org/userguide/), [Memcached TLS](https://docs.memcached.org/features/tls/), [gomemcache client](https://github.com/bradfitz/gomemcache).

## Current local certification

The optional adapters were exercised against the digest-pinned Redis 7.4.11 and Memcached 1.6.45 fixtures, including TLS/mTLS tunnels, bounded protocol frames, encrypted slots, generations, purge, concurrency and failure/recovery.

Separate native-gateway checks used two replicas and real PostgreSQL to verify memory/remote selection, denied access and keeping the installed adapter after a failed replacement. These are local protocol profiles, not managed-cloud certification. Memory remains the default; selecting another service never provisions it or moves authorization/ledger state into the cache.

Expiry tests first require a successful write and a positive hit. A Go virtual clock proves the logical cutoff; real services separately report a finite TTL and receive a checked explicit expiry command. This avoids timing-based pass conditions and does not claim a natural five-minute wait. The tests detect both a failed write and a removed logical-expiry guard. See [Redis expiry](https://redis.io/docs/latest/commands/expire/) and [Memcached expiry/meta TTL](https://docs.memcached.org/protocols/meta/).

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `POST /api/v1/admin/cache/ping` | Checks the shared cache now, with a timed result for each step |

## See also

- [Exact cache](/docs/features/exact-cache/) and [chat response cache](/docs/features/semantic-cache/).
- [Operating on Kubernetes](/docs/operate/operations/).
