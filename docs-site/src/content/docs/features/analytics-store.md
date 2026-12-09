---
title: "Analytics store"
description: "The analytics store is an optional read store for long-window usage analytics and sparse request-log filters: the gateway copies the usage events from Postgr..."
---

The analytics store is an optional read store for long-window usage analytics and sparse request-log filters: the gateway copies the usage events from PostgreSQL into it, and each purpose that reads it is turned on by its own flag. ClickHouse is its only engine today.

- PostgreSQL is the gateway's database and stays the source of truth for usage, money, quotas, receipts, identity and configuration.
- ClickHouse is never inside the gateway image and never written by a request: the copy reads committed PostgreSQL rows in the background.
- Turning it off, or losing it, leaves every write and every PostgreSQL read as they are.

## When PostgreSQL alone is not enough

On large deployments, usage analytics over 30 or 90 days and sparse log filters over long windows outgrow PostgreSQL. See the [measured comparison](/docs/benchmarks/analytics-store/): at 10 million events the 30-day Usage view no longer fits its 5-second deadline.

The parameters are named by their function (`analytics_store`, `analytics_store_usage`), and `engine: clickhouse` selects what serves it, so another engine would change a value, never a name.

## Analytics store flags

| Flag | Default | What it turns on |
| --- | --- | --- |
| `analytics_store_usage` | `false` | The copy, and usage analytics read from it (requires `usage_analytics`) |
| `analytics_store_request_logs` | `false` | The copy, and request log pages read from it (requires `request_logs`) |

Both are operator controls under plan entitlements and can be changed at runtime from **Settings & sources → Feature flags**. The copy runs while at least one of them is on and the `analytics_store` block names an endpoint.

### `analytics_store_usage` flag

| Field | Value |
| --- | --- |
| What it does | Runs the copy and makes usage analytics (view, comparison and status panel) read the analytics store copy |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | `GET /api/v1/admin/analytics` and its export read ClickHouse while the copy is current, with p95 over the whole window, and name the store in `read_store` ([details](#usage-analytics-from-the-analytics-store)); one more PostgreSQL connection per replica for the copy |
| When off | Usage analytics reads PostgreSQL and `read_store` is absent; when both flags are off the copy turns the change log off, and the next enable copies everything again |
| Requires | `usage_analytics` and the `analytics_store` block with an endpoint; operator control under plan entitlements |
| Change it | YAML; at run time from the console (**Settings & sources → Feature flags**) or `PUT /api/v1/admin/features/analytics_store_usage` when `feature_management` is on. The `analytics_store` block is read at start-up |

### `analytics_store_request_logs` flag

| Field | Value |
| --- | --- |
| What it does | Runs the copy and makes request log pages and their CSV export read the analytics store copy |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | `GET /api/v1/admin/logs` and `GET /api/v1/admin/logs/export` read ClickHouse under the same conditions as analytics ([details](#request-logs-from-the-analytics-store)) |
| When off | Request log pages read PostgreSQL; the copy follows the rule above |
| Requires | `request_logs` and the `analytics_store` block with an endpoint; operator control under plan entitlements |
| Change it | YAML; at run time from the console (**Settings & sources → Feature flags**) or `PUT /api/v1/admin/features/analytics_store_request_logs` when `feature_management` is on. The `analytics_store` block is read at start-up |

## Configure

ClickHouse may be self-hosted (the Compose and Helm profiles can run it beside the gateway) or a managed service. The gateway needs the native protocol port and an existing database; it creates its own table, `gateway_usage_events_v1`, at the first copy.

```yaml
features:
  usage_analytics: true
  analytics_store_usage: true
analytics_store:
  engine: clickhouse
  addresses: ["clickhouse.internal:9440"]
  database: gateway
  username_env: ANALYTICS_STORE_USER
  password_env: ANALYTICS_STORE_PASSWORD
  tls:
    mode: verify_full
```

Every field below sits under `analytics_store` in the gateway YAML (boot configuration: there is no environment variable or console editor for them, and the console and `GET /api/v1/admin/analytics-store` show only the safe view; the **Usage** panel lists the four `copy.*` bounds from it, read-only).

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `analytics_store.engine` | none | `clickhouse` | The analytics store engine. Required once `addresses` is set; any other value is refused naming the engines. The fields below are the ones the `clickhouse` engine reads; a future engine would refuse those it does not support (`analytics_store.copy is not supported by the analytics store engine ...`) |
| `analytics_store.addresses` | `[]` | one `host:port` | Native protocol endpoint (9000 plain, 9440 TLS). Empty means the analytics store is not configured. One server: the copied table is a local MergeTree, so a replicated cluster is not supported yet |
| `analytics_store.database` | `gateway` | 1–63 letters, digits, `_` | Database that holds the copied table; it must exist |
| `analytics_store.username_env` | `""` | environment variable name | Variable (or `<NAME>_FILE` with `secret_files`) holding the user; empty uses `default` |
| `analytics_store.password_env` | `""` | environment variable name | Variable (or `<NAME>_FILE`) holding the password |
| `analytics_store.tls.mode` | `verify_full` | `verify_full`, `disable` | `verify_full` checks the server certificate against the system roots or `root_cert_file_env`; `disable` is plain TCP for a private network |
| `analytics_store.tls.root_cert_file_env` | `""` | environment variable name | Variable holding the path of a PEM CA bundle (self-signed or private CA) |
| `analytics_store.tls.server_name` | `""` | host name | Name checked in the certificate when it differs from the address |
| `analytics_store.dial_timeout` | `5s` | 100ms–1m | One connection attempt |
| `analytics_store.query_timeout` | `30s` | 100ms–5m | One copy statement |
| `analytics_store.max_open_connections` | `8` | 1–128 | Connections of one replica |
| `analytics_store.copy.batch_size` | `5000` | 100–100000 | Events one copy pass reads |
| `analytics_store.copy.interval` | `2s` | 200ms–5m | Pause between passes once the copy has caught up; a pass that stopped at its batch bound is followed at once |
| `analytics_store.copy.gap_grace` | `10m` | 1m–24h | Age past which an open gap is reported as stuck (`oldest_gap_seconds`); a gap never closes by age alone (see below) |
| `analytics_store.copy.max_lag` | `5m` | 10s–24h | How far behind PostgreSQL the copy may be for reads to use ClickHouse |

:::caution[Restart to apply]
The block is read at start-up: restart to apply a change. Configure every replica alike.
:::

How replicas that differ behave:

- a replica without the block turns the change log off only after no replica has copied for 10 minutes;
- a replica whose block fails to open leaves the copy to the others;
- a replica that sees both flags off turns it off after one minute without a pass.

Each turn-off makes the next enable copy everything again.

**Managed ClickHouse (for example ClickHouse Cloud):** use the service's native TLS endpoint (port 9440) with `tls.mode: verify_full`; the public CA is in the system roots.

**The ClickHouse user** needs, on its database, `CREATE TABLE`, `SELECT`, `INSERT`, `ALTER DELETE` and `ALTER UPDATE` (lightweight deletes for redactions and retention), `ALTER TTL` (to move the retention of the span copy when `analytics_store.spans_retention_days` changes), `ALTER ADD COLUMN` (to add a column a release adds to an existing span copy table) and `TRUNCATE`; nothing on other databases and no `URL`, `S3`, `FILE`, `REMOTE` or `SYSTEM` grants.

## Run the analytics store beside the gateway

Both profiles can run a ClickHouse server next to the gateway, off by default and never inside the gateway image (`clickhouse/clickhouse-server:25.12.11.4`, pinned by digest, about 1 GB). `scripts/bootstrap-local-secrets.py` writes `GATEWAY_ANALYTICS_STORE_PASSWORD` next to the PostgreSQL password.

Both use the same server files (`deploy/helm/gateway/files/clickhouse/`):

- only the native (9000) and HTTP (8123, used by the image's first-start setup and the health checks) listeners;
- console logs at warning;
- one user, `gateway`, limited to the `gateway` database with the grants above; the image's passwordless `default` user is removed.

The server runs as the image's non-root user with every capability dropped and a read-only root filesystem, and refuses to start when its password is empty.

**Docker Compose** (`deploy/docker/compose.yaml`): the `clickhouse` service runs only with the `analytics-store` profile, with its data in the `gateway_clickhouse` volume; no port is published. The gateway gets `GATEWAY_ANALYTICS_STORE_USER` (default `gateway`, or the value in your environment).

```bash
docker compose -f deploy/docker/compose.yaml --env-file deploy/docker/.env.local --profile analytics-store up -d
```

**Helm** (`deploy/helm/gateway`): `analyticsStore.bundled.enabled: true` adds a one-replica StatefulSet and its Service `gateway-clickhouse`.

| Helm value | Default | Effect |
| --- | --- | --- |
| `analyticsStore.bundled.enabled` | off | Adds the bundled ClickHouse StatefulSet and Service |
| `analyticsStore.bundled` values `image`, `pullPolicy`, `serviceName`, `storageClassName`, `nodeSelector`, `tolerations`, `affinity` | — | Image, pull policy, Service name and scheduling of the bundled server |
| `analyticsStore.bundled.storage` | 20Gi | Data volume size |
| `analyticsStore.bundled.resources` | 250m/1Gi requests and 2/4Gi limits | Server resources |
| `analyticsStore.engine` | `clickhouse` (the only value) | Must match `analytics_store.engine` in `gateway.config` when the YAML sets one |

Its password is `GATEWAY_ANALYTICS_STORE_PASSWORD` in `gateway.existingSecret`, and the chart sets `GATEWAY_ANALYTICS_STORE_USER=gateway` on the gateway Pods.

With `networkPolicy.enabled`, ClickHouse accepts only the gateway Pods on port 9000, and gateway egress to it is allowed when egress rules are on; without it, any Pod that can reach the ClickHouse Pod can try both ports, which still require the password.

In both, point the gateway at it and turn a purpose on:

```yaml
features:
  analytics_store_usage: true
analytics_store:
  engine: clickhouse
  addresses: ["clickhouse:9000"]   # Helm: ["gateway-clickhouse:9000"]
  database: gateway
  username_env: GATEWAY_ANALYTICS_STORE_USER
  password_env: GATEWAY_ANALYTICS_STORE_PASSWORD
  tls:
    mode: disable                  # private network between the two containers
```

Size the server for the volume; [through the gateway](/docs/benchmarks/analytics-store/#through-the-gateway) the store's latency, resource use and copy cost are measured at 1 and 10 million events. In the [engine comparison](/docs/benchmarks/analytics-store/), 50 million events took 3.4 GiB of ClickHouse disk against 27 GiB in PostgreSQL, and ClickHouse is an addition, not a replacement: PostgreSQL keeps every event.

## Retention and deletion

The copy follows PostgreSQL: the metadata retention purge and the end-user deletion job change PostgreSQL first, and their triggers carry each deleted or redacted event to ClickHouse at the next pass. ClickHouse has no retention of its own to configure. Lightweight deletes hide rows at once and remove them from disk at the part's next merge.

## How the copy works

- **One pass at a time.** Every replica runs the copy loop; a pass locks the single state row in PostgreSQL, so only one runs at a time across replicas and a pass that dies leaves the state as it was.
- **Its own connection.** The copy uses one PostgreSQL connection of its own (with the `storage.database` settings, application name `m7gtw-analytics-copy`), opened on first use, so a pass waiting on a slow ClickHouse never holds a connection that requests wait for. Count one more connection per replica in the database's limit.
- **New events** are read after an identifier cursor, in identifier order.
  - An identifier is taken before its transaction commits, so a smaller one can appear after a larger one: every identifier missing between copied events is kept as a gap and looked for again on each pass; an identifier found is copied and taken out of its gap.
  - A gap closes only when every transaction older than the pass that recorded it has ended (PostgreSQL's snapshot horizon passed that pass's transaction ID) and at least 30 seconds have passed; age alone never closes one.
  - A transaction left open (or a long one anywhere in the cluster, which holds the horizon back) keeps its gaps open and shows as `oldest_gap_seconds`; past 50000 open gaps the cursor waits.
- **Changes.** End-user redaction and retention deletes are logged by PostgreSQL triggers while the copy is on; the next pass deletes those events in ClickHouse and writes their current row again.
- **Idempotent and resumable.** A pass asks ClickHouse which of its events are already there and writes only the others, then commits the cursor in PostgreSQL. A pass that crashed after writing to ClickHouse is repeated without duplicates.
- **Off and on again.** When both flags are off, the copy turns the change log off. The next enable empties the ClickHouse table and copies every event again, because changes made meanwhile were not logged. Before it reads anything, an enable waits until every transaction older than itself has ended, so a redaction or delete whose statement ran just before the enable is part of the copy.
- **Money columns.** With `budget_charge_reports`, each copied event also carries `quota_reservation_id`, `valuation_state`, `estimated_usd` (the known estimate, as exact decimal text) and its budget side, `budget_charge_state` and `budget_charge_units` (1e-12 USD).
  - The values are as they stand when the event is copied: a later reconciliation of its reservation shows in the PostgreSQL reports, not in the copy.
  - The table gains these columns (`ALTER TABLE ... ADD COLUMN IF NOT EXISTS`) at the first pass with the flag on.
  - With the flag off the copy neither alters the table nor writes the columns, so the table keeps working with a user without `ALTER` rights. Rows copied with the flag off keep them empty.
- **While ClickHouse is unreachable**, passes fail and nothing is lost: the cursor waits and retention deletes and redactions accumulate in the change log (`pending_changes`) until it answers again.

## Usage analytics from the analytics store

With `analytics_store_usage` on, `GET /api/v1/admin/analytics` (the Usage page) decides per request where to read:

| Condition | Store | `read_store.fallback_reason` |
| --- | --- | --- |
| The copy is current (lag within `copy.max_lag`) | ClickHouse | — |
| No `analytics_store` addresses, or the store failed to open | PostgreSQL | `not_configured` |
| The copy is filling after an enable | PostgreSQL | `copying` |
| Lag over `copy.max_lag`, or a redaction or delete not yet applied to the copy | PostgreSQL | `behind` |
| ClickHouse failed or timed out on any statement (it gets at most half of the read's deadline, so PostgreSQL still has time to answer), and for 30 seconds after such a failure, or after a copy pass failed on ClickHouse, on that replica | PostgreSQL | `unavailable` |

The whole view comes from one store: summary, timeline, the six rankings, the end-user and tag rankings, the 50 most recent events, the comparison summary (`analytics_comparison`) and the status panel (`analytics_status_breakdown`). From ClickHouse, p95 is computed over the whole window, so `analytics_rollup_reads` is not used and `p95_unavailable` never appears; rollup reads still apply when PostgreSQL answers. A ClickHouse failure is logged as `analytics_store_read_failed` with its class and the view is answered again from PostgreSQL within its own 5-second deadline.

The report names the store:

```json
"read_store": {"source": "clickhouse", "lag_seconds": 1.8}
```

```json
"read_store": {"source": "postgresql", "fallback_reason": "behind", "lag_seconds": 912.4}
```

`read_store` is absent while the flag is off. The Usage page shows the store under the time window. `GET /api/v1/admin/analytics/export` follows the same store and names it in the `X-Analytics-Read-Store` response header.

**Same answers, same authorization.** ClickHouse statements return the rows PostgreSQL returns for the same filter: equal counts, sums, names, order and times, with averages and p95 equal within a relative 1e-9 (p95 is `quantileExactInclusive`, PostgreSQL's `percentile_cont`).

The team a session may see, a named team or an organization is part of the `WHERE` clause in both stores, so it applies before any aggregation. Each copied row carries the organization its request ran in, so a team that moved is split between its former and its new organization exactly as in PostgreSQL ([when a team moves](/docs/features/organizations/#when-a-team-moves)); the team's current organization, or an organization's current teams, is read from PostgreSQL first.

Data is only as recent as the copy: events committed in the last `lag_seconds` are not in a ClickHouse answer.

**Limits.**
- Ties in a ranking (equal request counts) are ordered by bytes in ClickHouse and by the database collation in PostgreSQL. They agree for lower-case ASCII names; with mixed case or accents a tie at the 20th place may name a different entry.
- A completed end-user deletion is in PostgreSQL at once and in ClickHouse at the next pass (normally seconds); while that redaction waits, reads stay on PostgreSQL. ClickHouse keeps deleted rows on disk until its next merge of that part.
- If a copy pass loses its PostgreSQL session while its ClickHouse write is still in flight, another replica may write the same events again; the table is a `ReplacingMergeTree`, so such duplicates disappear at the next merge, but until then a ClickHouse answer may count them twice.

## Request logs from the analytics store

With `analytics_store_request_logs` on, these read the copy under the same conditions as analytics (copy current, ClickHouse answering, otherwise PostgreSQL with the reason):

| Endpoint | From ClickHouse | Still from PostgreSQL |
| --- | --- | --- |
| `GET /api/v1/admin/logs` | Every filter (window, principal, team or organization, key, model, provider, operation, request and trace ID, status, exact status code, owner, end user, session, tags), the three orderings and offsets up to 10000; attempts and timing columns | The client address filter (`client_ip`), whose table is not copied: `fallback_reason: unsupported_filter` |
| `GET /api/v1/admin/logs/export` | The same rows as the page; the store is in the `X-Read-Store` header | As the page |
| `GET /api/v1/admin/requests/{id}`, request journeys, session summaries, agent graphs | — | Always: a reused request ID's newest event may be newer than the copy, exact lookups are faster in PostgreSQL, and the others join tables that are not copied |

A page carries `read_store` like the analytics report; the Logs page shows it under the table. Pages hold the same rows in the same order as PostgreSQL for the events the copy holds; a duplicate a lost copy session may leave is never shown twice (`LIMIT 1 BY id`).

Two consequences of the lag:

- a ClickHouse page lacks the events of the last `lag_seconds` (on the default newest-first page, the most recent seconds);
- because each page decides its store on its own, paging by offset while the store changes between pages (a fallback starting or ending) can skip or repeat up to that many rows.

**When to turn it on.** Turn this purpose on only when such pages are slow. As the [measured comparison](/docs/benchmarks/analytics-store/) showed:

| Read | PostgreSQL | ClickHouse |
| --- | --- | --- |
| Index-friendly pages and exact lookups | Under 3 ms | A floor of about 3 ms per statement |
| A 90-day page filtered by status, provider and operation, at 50 million events | 12.5 s | 30 ms |

## Spans written straight to the analytics store

With `spans.engine: analytics_store` ([span store](/docs/features/traces/#where-spans-are-stored)), the span writer inserts each batch into this database instead of PostgreSQL, and every span read answers from here: no copy, no lag behind the database.

The writer creates three tables, with a table TTL equal to `spans.retention_days`:

- `gateway_spans_v1` (shared with the span copy; its own rows have `copy_id` 0);
- `gateway_trace_summaries_v1`;
- `gateway_spans_retained_v2`.

It needs no grant beyond the list above (`ALTER TTL` when the retention changes, `ALTER DELETE` for erasure). A copy reset (turning `analytics_store_spans` on after moving back to `engine: database`) deletes only copied rows and keeps the engine's own.

:::caution[While ClickHouse is unreachable]
Span batches are dropped and counted, requests are unaffected, and span reads answer `503 analytics_store_unavailable`.
:::

The measured trade-off is in [Span store engines](/docs/benchmarks/span-store-engines/). Request logs and evaluation results still live in PostgreSQL and reach ClickHouse through the copy.

## Lag and status

`GET /api/v1/admin/analytics-store` (console permission `analytics:read`) reports the engine, where reads go and how far behind the copy is. The **Usage** page shows the same panel, titled **Analytics store · clickhouse** (the engine is a value; an answer without it shows only **Analytics store**), when either flag is on.

```json
{
  "configured": true,
  "engine": "clickhouse",
  "state": "current",
  "purposes": {"analytics": true, "request_logs": false},
  "max_lag_seconds": 300,
  "lag_seconds": 1.8,
  "reachable": true,
  "copy": {"enabled": true, "cursor": 912045, "pending_rows": 0, "pending_rows_capped": false, "open_gaps": 0, "pending_changes": 0, "copied_total": 912040, "resets": 1, "last_pass_at": "2026-11-15T21:00:02Z"},
  "settings": {"configured": true, "engine": "clickhouse", "database": "gateway", "tls_mode": "verify_full", "copy": {"batch_size": 5000, "interval": "2s", "gap_grace": "10m0s", "max_lag": "5m0s"}, "restart_required": true}
}
```

- `lag_seconds` is the time since the start of the latest pass that found nothing more to copy: every event committed before it is in ClickHouse. It is absent until the first complete pass.
- `engine` is the `analytics_store.engine` value, absent while the block names none.
- `state` is `not_configured`, `off`, `copying` (filling after an enable), `unreachable`, `behind` (lag over `copy.max_lag`) or `current`.
- `pending_rows` counts events after the cursor and stops at 100000 (`pending_rows_capped`); `oldest_gap_seconds` is the age of the oldest open gap.
- A team-scoped session gets only `state`, `purposes` and the lag; the counts and settings describe the whole deployment. No address, environment variable name or file path is ever returned.
- A failed pass records a class such as `clickhouse_unreachable`, `clickhouse_authentication_failed`, `clickhouse_unknown_database`, `clickhouse_access_denied` (a grant is missing; the ClickHouse server log names it) or `postgres_error`, and logs `analytics_copy_failed` once per class.
