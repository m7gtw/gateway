---
title: "Local, external and managed PostgreSQL"
description: "The gateway uses PostgreSQL through the native pgx protocol, and the same schema, migrations, transactions and authorization contract serve a local server, a..."
---

The gateway uses PostgreSQL through the native pgx protocol, and the same schema, migrations, transactions and authorization contract serve a local server, a compatible RDS/Aurora PostgreSQL endpoint or Cloud SQL, directly or through a proxy. The hosting type does not change the semantics of budgets, TPM, keys and audit.

- **PostgreSQL is mandatory:** the gateway does not start without it.
- **The DSN chooses the endpoint;** the YAML block `storage.database` defines the pool, timeouts and TLS.
- There is no MySQL/SQLite adapter and no failover between independent databases.

## Standalone default and choosing the connection

### Who runs the database in each mode

The packaged profiles are self-managed by default. Each of these runs a PostgreSQL in its own container, separate from the gateway:

- [Compose](https://github.com/m7gtw/gateway/blob/main/deploy/docker/compose.yaml);
- the Helm chart (`database.bundled.enabled`);
- the root Kustomization ([`deploy/datastore`](https://github.com/m7gtw/gateway/blob/main/deploy/datastore/kustomization.yaml));
- the offline bundle.

Pointing `GATEWAY_DATABASE_URL` at a managed database replaces it. The binary and NPX do not install a database server; the operator provides the local or remote PostgreSQL. None of these modes requires RDS, Cloud SQL or Redis.

In the Helm chart, `database.external` builds that URL from a host, port and database name, and takes the username and password from an existing Secret as `PGUSER` and `PGPASSWORD`. The driver reads them when the URL carries no credentials: the password then needs no URL escaping and never appears in the rendered manifest ([external database](/docs/operate/operations/#external-database-from-a-username-and-password-secret)).

### How the connection is chosen

PostgreSQL is mandatory: the gateway does not start without it. In the [base YAML](https://github.com/m7gtw/gateway/blob/main/config/gateway.yaml), `storage.database_url_env: GATEWAY_DATABASE_URL` (also the default when the key is left out) chooses the connection reference, and `storage.database` defines the pool, timeouts and TLS.

The implemented adapter is PostgreSQL; the DSN in the environment/Secret chooses the endpoint. Changing hosting does not change the engine and does not require a `managed: true` field or choosing a cloud brand.

### The development bootstrap

The [development bootstrap](https://github.com/m7gtw/gateway/blob/main/scripts/bootstrap-local-secrets.py) generates a standalone DSN only when there is no `GATEWAY_DATABASE_URL` in the ignored local file:

| Target | Generated host |
| --- | --- |
| Compose | `db:5432` |
| Kubernetes | `gateway-postgres:5432` |
| Local process | `127.0.0.1:5432` |

It keeps the value already present in that file; it does not automatically import a DSN exported in the shell. For existing infrastructure, prepare the environment/Secret with the reviewed DSN before starting the process. Generating credentials does not start the database, create a cloud instance or transfer data.

### Connect to your own PostgreSQL, step by step

These steps start the binary against a database you provide; in Kubernetes the URL goes in the Secret instead ([external database](/docs/operate/operations/#external-database-from-a-username-and-password-secret)).

1. **Put the URL in the variable `storage.database_url_env` names** (`GATEWAY_DATABASE_URL` by default), never in the YAML.

   ```sh
   export GATEWAY_DATABASE_URL='postgres://gateway:<password>@db.internal.example:5432/gateway?sslmode=verify-full'
   ```

2. **Validate the configuration.**

   ```sh
   gateway validate
   ```

   You should see `configuration valid`. This checks the `storage.database` block and the environment overrides; it does not open a connection.

3. **Start the gateway and read its first lines.**

   ```sh
   gateway
   ```

   You should see a `database_ready` record (with `connect_ms`, `schema_from`, `schema_to` and `migrations_applied`), then `gateway starting`, as in [startup and migrations in the log](#startup-and-migrations-in-the-log).

4. **Verify readiness.**

   ```sh
   curl -s -o /dev/null -w "%{http_code}\n" http://localhost:8080/health/ready
   ```

   You should see `200`. **Settings & sources → Infrastructure** shows the database row as **Configured**.

If it fails, the gateway exits with one `startup_failed` record whose `stage` and `error` name the cause, never the URL or a certificate path:

| `stage` | `error` (examples) | What to do |
| --- | --- | --- |
| `PostgreSQL is required` | `set GATEWAY_DATABASE_URL (storage.database_url_env), or GATEWAY_DATABASE_URL_FILE with secret_files, to the database URL` | Export the variable in the process environment, or mount it in the Secret |
| `database unavailable` | `postgres startup failed; check connectivity, TLS and credentials` | Check the network path, DNS, firewall and TLS settings |
| `database unavailable` | `postgres startup failed (SQLSTATE 28P01)` | Wrong password; fix the credentials |
| `database unavailable` | `postgres startup: context deadline exceeded` | The database did not answer within `startup_timeout`; check that it runs and is reachable |
| `database unavailable` | `postgres database URL or referenced DSN file is invalid` | Fix the URL syntax |
| `database unavailable` | `typed postgres TLS requires a single endpoint` | A URL with several hosts needs `tls.mode: dsn` |
| `database unavailable` | `verify_full TLS requires a TCP hostname; a Unix socket must use proxy/local mode` | Use `tls.mode: disable` for a trusted local proxy socket |
| `database unavailable` | `postgres CA certificate is invalid` or `postgres certificate file must be readable, regular and at most 1 MiB` | Fix the mounted CA file |
| `database schema newer than this binary` | `database schema has migration <n>, newer than this binary supports (<m>) ...` | Run the newer release, or restore a backup taken before the upgrade |

## Declarative boot contract

```yaml
storage:
  database_url_env: DATABASE_URL
  provider_encryption_key_env: PROVIDER_ENCRYPTION_KEY
  database:
    engine: postgres
    max_connections: 20
    min_connections: 1
    max_connection_lifetime: 30m
    max_connection_idle_time: 5m
    health_check_period: 1m
    connect_timeout: 5s
    acquire_timeout: 2s
    admission_timeout: 2s
    # admin_timeout: 5s   # left out: 5s, or admission_timeout when larger
    background_timeout: 5s
    startup_timeout: 60s
    migration_timeout: 1m # env GATEWAY_DATABASE_MIGRATION_TIMEOUT overrides it
    migration_lock_timeout: 2s
    migration_lock_attempts: 5
    auto_migrate: true
    statement_timeout: 60s
    idle_in_transaction_timeout: 60s
    tls:
      mode: verify_full
      root_cert_file_env: POSTGRES_CA_FILE
```

`DATABASE_URL` holds the DSN; `POSTGRES_CA_FILE` holds the path to a PEM file mounted into the process, for example `/run/secrets/postgres-ca.pem`. YAML/values contain no password, private certificate or token. The name of each environment reference is validated.

Certificate files must be regular files of up to 1 MiB; a read or parse failure prevents boot without printing the path or the DSN. On Windows they must also be protected from untrusted accounts ([mounted files on Windows](/docs/operate/deployment-modes/#mounted-files-on-windows)).

Every key below sits under `storage.database` in the YAML (a boot setting: change it with a rollout); only `auto_migrate` also has an environment override, and only the three step bounds (`admission_timeout`, `admin_timeout`, `background_timeout`) can also be saved from the console or the API for the next restart ([step bounds and the connection pool](#step-bounds-and-the-connection-pool)).

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `engine` | `postgres` | `postgres`; omitted or empty means `postgres` | The database engine. `postgres` is the only one today; any other value (`postgresql`, `mysql`) stops validation and boot naming the accepted engines. The block is named by its function, so a future engine would change this value, not the keys. Each engine lists the keys it supports: `statement_timeout`, `idle_in_transaction_timeout` and `tls.mode: dsn` are PostgreSQL settings, and an engine without them would refuse them by name |
| `max_connections` | `10` | `0` (selects the default) or `1`–`1000` | Client pool maximum per process; must fit in the server connection budget |
| `min_connections` | `1` | `0` up to `max_connections` | Client pool minimum; an explicit zero is preserved |
| `max_connection_lifetime` | `30m` | Duration, `1ms`–`24h` | Maximum lifetime, with additional jitter of up to 10% to spread out recycling |
| `max_connection_idle_time` | `5m` | Duration, `1ms`–`24h` | Maximum idle time; checked by the pool |
| `health_check_period` | `1m` | Duration, `1ms`–`24h` | How often the pool runs maintenance |
| `connect_timeout` | `5s` | Duration, `1ms`–`24h` | Bounds establishing the connection, per host. With several hosts in the URL, set it below the request bound (the smaller of `acquire_timeout` and `admission_timeout`), for example `1s`; otherwise the gateway warns at boot and in the console ([several hosts](#several-hosts-a-primary-and-its-failover-replica)) |
| `acquire_timeout` | `2s` | Duration, `1ms`–`24h` | Bounds waiting for/acquiring a slot during traffic, including opening a new connection when none is free; does not shorten the query after acquisition. The boot connectivity check is bounded by `startup_timeout` instead, and the schema check and migrations by `migration_timeout` |
| `admission_timeout` | `2s` | Duration, `250ms`–`30s` | Bounds each database step that admits one inference request (managed key or JWT identity lookup, team and organization ceilings, plan entitlements, request rate limits, the [customer](/docs/features/customer-portal/) named in the request's headers, budget precheck and reservation, the [durable receipt](/docs/features/durable-usage/) written before the provider is called, realtime and video admission) and each write that settles its quota. It fails closed: a step that does not finish in time refuses the request with 503 and the provider is not called. The administrative reads and writes of the customer portal and of organizations, organization model aliases, teams, console users and managed keys (listing, revoking, deleting), the console's session lookups, the data-plane steps that had a bound of their own (attribution, MCP sessions and discovery, the vector store API, A2A ownership, a video job's receipt and zero measurement) keep their own bound or take this one when it is larger. The usage record written after each request gets at least this bound. Raise it only for a far-away database ([a database far from the gateway](#a-database-far-from-the-gateway-admission_timeout)) |
| `admin_timeout` | derived: `5s`, or `admission_timeout` when that is larger | Duration, `250ms`–`30s` | The least time each database step of a console or admin API request gets: a step keeps its own bound when that is larger. Left out (in the YAML and in a value saved from the console), it follows a raised `admission_timeout`, and the settings view shows it as derived from `admission_timeout`; an explicit value wins, even a smaller one (the startup check `admin_timeout_below_admission_timeout` then warns). A step that runs out answers `503 storage_unavailable` (or `configuration_unavailable`), never `401` or `403` |
| `background_timeout` | `5s` | Duration, `250ms`–`30s` | The least time each database step of a background job gets (workers, sweeps, retention and erasure batches, alert evaluation, flushes). `admission_timeout` and `admin_timeout` never raise it: when the database is slow, background work gives way first and tries again on its next tick |
| `lock_timeout` | derived: twice the largest value a step bound may take (`1m`, the same as `statement_timeout`) | `0` (off) or a duration, `1ms`–`24h` | The application pool's `lock_timeout`, sent in the startup packet like `statement_timeout`: the database ends a lock wait whose client is gone. It does not follow the step bounds in effect, so a step whose own budget is above them (a rollup, a 30 s console step) never loses a lock wait before its statements would, and a value saved from the console needs no other one. A `lock_timeout` set in the connection URL wins. Migrations and the boot's rename of retired flag ids never inherit it |
| `admission_reserved_connections` | derived: `max_connections`/5, at least `1` (`2` with 10 connections; `0` with 1) | `0` up to `max_connections`−1 | Pool connections only the admission class may take, so console and background steps can never hold the last connection inference needs. The admission class is a request's admission and the steps it takes before its provider, the usage write after it, the configuration sync and the emergency stop |
| `admin_max_connections` | derived: half of the unreserved connections, at least `1` (`4` with 10) | `1` up to `max_connections`−`admission_reserved_connections` | The most connections console and admin API steps hold at once |
| `background_max_connections` | derived: a quarter of the unreserved connections, at least `1`, and `2` when that still leaves the other steps a connection (`2` with 6 to 10) | `1` up to `max_connections`−`admission_reserved_connections` | The most connections background steps hold at once |
| `startup_timeout` | `10s`; the shipped profile sets `60s` | Duration, `1ms`–`24h` | Creation and first connectivity check; then, once more after the schema step, the boot's database steps (the declared teams, organizations, vector stores, workloads and role and delegation bases, the first read of the stored configuration and the OIDC epoch record), which share it. Within it, a database that refuses connections, is still starting (SQLSTATE 57P03), drops the connection or is too slow for an attempt is retried with backoff while the replica is not ready; a definite answer such as a wrong password (28P01), a missing database or an invalid declaration fails at once. At its end the process exits non-zero: the gateway does not serve without its database. A full read of a changed configuration by the [configuration sync](#the-configuration-sync-between-replicas) gets the same budget. The shipped `60s` covers a first Kubernetes install, where the database initializes its volume and passes its readiness probe after the gateway starts; with 10 s, measured on 2026-11-07, the gateway restarted once |
| `migration_timeout` | `1m` | Duration, `1ms`–`24h` | Complete migration sequence, including the wait for another replica's migration and the individual per-step transactions. Separate from `startup_timeout`; the migration connection never takes `statement_timeout`, and its wait for another replica is bounded by this setting alone, whatever `lock_timeout` the connection carries. Environment `GATEWAY_DATABASE_MIGRATION_TIMEOUT` (a duration in the same range) overrides it; anything else fails startup |
| `migration_lock_timeout` | `2s` | Duration, `10ms`–`1m` | How long one schema step waits for a table lock another session holds (a long query, an open transaction, a backup) before that attempt is rolled back. While a step waits, writes that arrive after it queue behind its pending lock; this bounds that queue ([bounded lock waits](#bounded-lock-waits)) |
| `migration_lock_attempts` | `5` | `1`–`100` | How many times one step is tried when its lock is taken, with a pause of 250 ms more after each attempt (up to 2 s). After the last one the start fails naming the setting; nothing of that step was applied |
| `auto_migrate` | `true` | `true`, `false`; environment `GATEWAY_DATABASE_AUTO_MIGRATE=true` or `false` overrides it, anything else fails startup | Whether this process applies pending migrations at boot. With `false` it only verifies the schema: a current one starts normally, one behind the binary refuses to start naming `gateway migrate` and both versions. Use it when a separate step owns schema changes ([migrations as a separate step](/docs/operate/operations/#migrations-as-a-separate-step)) |
| `statement_timeout` | `60s` | `0` (off) or a duration, `1ms`–`24h` | Fallback startup `statement_timeout` for pooled connections, unless connection parameters already set it: the server cancels any single statement that runs longer (SQLSTATE 57014), even when the caller set no deadline. The default is twice the largest step bound allowed (`30s`), so it never ends a step before its own bound |
| `idle_in_transaction_timeout` | `60s` | `0` (off) or a duration, `1ms`–`24h` | Fallback startup `idle_in_transaction_session_timeout`, unless connection parameters already set it: a transaction left open without a statement for longer loses its connection, and with it its locks |
| `tls.mode` | `dsn` | `dsn`, `verify_full`, `disable` | How the connection is secured ([TLS and connection profiles](#tls-and-connection-profiles)) |

A minimal block for a managed database on one private address:

```yaml
storage:
  database_url_env: GATEWAY_DATABASE_URL
  database:
    max_connections: 5
    startup_timeout: 60s
    tls:
      mode: dsn   # the URL's sslmode=verify-ca or verify-full applies
```

Out-of-range values stop validation and boot with one of these messages:

| Message | Cause |
| --- | --- |
| `storage.database.engine "<value>" is not supported: the database engines are ...` | An engine other than `postgres` |
| `storage.database requires 1..1000 max_connections and 0..max min_connections` | A pool bound outside its range, or a minimum above the maximum |
| `storage.database.<key> must be a duration from 1ms to 24h` | A lifetime, period or timeout outside its range |
| `storage.database.admission_timeout must be a duration from 250ms to 30s` | `admission_timeout` outside its range; `admin_timeout` and `background_timeout` have the same message with their own name |
| `storage.database.lock_timeout must be 0 or a duration from 1ms to 24h` | `lock_timeout` outside its range |
| `storage.database.admission_reserved_connections must be 0 to <n> (one less than max_connections), ...` | A reservation that would leave the other steps no connection |
| `storage.database.admin_max_connections must be 1 to <n> (max_connections minus admission_reserved_connections)` | A cap outside the unreserved share; `background_max_connections` the same |
| `storage.database.<key> must be 0 or a duration from 1ms to 24h` | A session fallback outside its range |
| `storage.database.tls.mode must be dsn, verify_full or disable` | An unknown TLS mode |
| `storage.database client certificate and key references must be paired` | Only one of the client certificate and key references set |
| `storage certificate references require verify_full TLS` | A CA or client certificate reference without `verify_full` |
| `storage secret references must be environment variable names` | A `*_env` value that is not a variable name (letters, digits and `_`, at most 128 characters, not starting with a digit) |

### How the durations apply

All durations accept Go format (`250ms`, `5s`, `30m`) between 1 ms and 24 h. The caller's deadline is still a ceiling. The process grants startup + migration at boot; no step gets an unlimited deadline.

Queries/transactions keep their own contexts, and the three session timeouts above (`statement_timeout`, `idle_in_transaction_timeout`, `lock_timeout`) provide fallback startup settings; preexisting connection parameters and later session/transaction changes can differ. They are sent in the connection startup packet; a `statement_timeout`, `idle_in_transaction_session_timeout` or `lock_timeout` parameter set in the DSN itself wins.

Migrations, the analytics rollup rebuild and the audit chain verification lift all three for their own transaction (`SET LOCAL`), since they are bounded by `migration_timeout` and their request deadline instead; a schema step then sets its own `migration_lock_timeout`. Index builds run `CONCURRENTLY` lift `statement_timeout` and `lock_timeout` for their session. Exhaustion or connection failure does not change the deny-on-unavailability contract for identities and limits.

### Boot settings, not runtime settings

These are boot infrastructure settings, applied with a rollout. The API/UI cannot change the database, CA, pool or trust at runtime; the three step bounds can be saved from the console for the next restart. Flags enable features on top of storage and permissions authorize actions; none of these decisions is inferred from the database endpoint.

## Step bounds and the connection pool

Every database step the gateway takes has a named bound, and the pool is shared so that slow console or background work cannot starve inference. Without the database the gateway does not serve: a step that runs out of time answers 503, never a guess.

| Kind of step | Bound | What happens when it runs out |
| --- | --- | --- |
| A request's admission and quota settlement | `admission_timeout` (`2s`), exactly | `503`, and the provider is not called |
| A console or admin API request | its own bound or `admin_timeout` (`5s`, or `admission_timeout` when larger and `admin_timeout` is left out), whichever is larger | `503 storage_unavailable` |
| A background job | its own bound or `background_timeout` (`5s`), whichever is larger | the job yields and tries again on its next tick |
| The boot, before the gateway serves | `startup_timeout` | the replica is not ready |

Each bound includes the wait for a pool connection. A store method never shortens or stretches the bound its caller gave: a preview, a dry run or an analytics query runs as long as the caller's bound allows.

### How the pool is shared

With `max_connections: 10`, two connections are reserved for the admission class (`admission_reserved_connections`); every other step shares the other eight, and inside them console steps hold at most four (`admin_max_connections`) and background steps at most two (`background_max_connections`) at once. A step that cannot get its share in time fails within its own bound.

| Steps | Share |
| --- | --- |
| A request's admission, the steps it takes before its provider (attribution, MCP sessions, vector stores, A2A and AG-UI ownership), the usage write after it, the configuration sync, the emergency stop and the metrics ping | any connection, the reserved ones included |
| Console and admin API requests | the unreserved connections, at most `admin_max_connections` at once |
| Background jobs | the unreserved connections, at most `background_max_connections` at once |
| Key-authenticated span ingest and trace reads (`/v1/traces`), a customer backend's credential lookup, the sign-in page's provider list | the unreserved connections, one per request, no cap: they never take the console's share or the reserved connections |

Queries inside one step share what its first connection took, and so does a step started inside another one (a helper called with its context): a step never waits on itself, whatever the size of the pool. A step's fan-out therefore counts once against the unreserved share.

A small pool still works: the admission class reaches the database whatever the console and background steps hold. Below about six connections the other shares get thin, and the startup checks say so (`shared_pool_single_connection`, `step_connection_caps_fill_shared_pool`, `step_connection_cap_single`); with 5 connections, one background job at a time holds the background share.

Size `max_connections` first ([how to size it](#how-to-size-and-change-it)); the shares follow it unless you write them.

### Change the step bounds from the console or the API

With `boot_settings_management` on, a global administrator can save the three step bounds without editing the YAML:

1. Open **Settings & sources** in the console and find **Database step bounds**. Each row shows the value this gateway applies now and its source (`default`, `derived`, `yaml`, `console` or `connection`), the YAML value and what the next restart applies.
2. Enter the three durations (`250ms`–`30s` each) and choose **Save for next restart**. The API equivalent is `PUT /api/v1/admin/database-settings` with `{"version": <version from GET>, "database": {"admission_timeout": "2s", "admin_timeout": "10s", "background_timeout": "5s"}}`.
3. Restart the replicas. Each one adopts the saved values before it serves and logs `database_step_bounds` with each value and its source.

`GET /api/v1/admin/database-settings` (with `boot_settings_view` or `boot_settings_management`) returns the same rows; every row carries `reload_to_apply: true`. **Revert to YAML** (`DELETE /api/v1/admin/database-settings` with `{"version": <version>}`) removes the saved values for the next restart. A save whose version moved answers `409`.

**Precedence at a restart:** a value saved from the console or the API (with `boot_settings_management` on), then the YAML, then the default. With the flag off, a saved value stays stored and is ignored. The pool's `lock_timeout` and connection shares shape the pool when it opens, before a saved value can be read, so they are set in the YAML only.

A save writes all three bounds: an `admin_timeout` that was derived from `admission_timeout` is saved as the value shown and no longer follows it (the panel says so before you save).

A saved value this release refuses (a later release widened a range and saved a value outside this one's) is left out. The replica logs `database_settings_override_ignored`, the YAML applies at the next restart, the rest of the stored configuration still applies, and the view lists `stored_override_invalid` among the next restart's warnings. Save a valid value or revert to replace it.

### Cross-checks at startup

A replica logs `database_bound_warning` once at startup (with `check`, `setting`, `value`, `bound` and `bound_value`, never the URL), and the console lists the same warnings for now and for the next restart:

| `check` | What it means |
| --- | --- |
| `statement_timeout_below_step_bound` | The database ends statements before the largest step bound would (this includes a `statement_timeout` set in the URL) |
| `idle_in_transaction_timeout_below_step_bound` | The database ends an idle transaction before the largest step bound |
| `lock_timeout_below_step_bound` | The database ends lock waits before the largest step bound |
| `acquire_timeout_above_step_bound` | A wait for a pool connection can take a step's whole bound |
| `admin_timeout_below_admission_timeout` | An explicit `admin_timeout` gives console steps less room than one request's admission |
| `shared_pool_single_connection` | One unreserved connection: console, background and every other step outside the admission class take turns on it (`max_connections` 1 or 2) |
| `step_connection_caps_fill_shared_pool` | Console and background caps, derived or written, together take every unreserved connection, leaving span ingest and trace reads none while both are busy. Its bound is `max_connections - admission_reserved_connections` |
| `step_connection_cap_single` | A derived console or background cap of one: one long step of that kind (a rollup rebuild, a console export) holds back every other of its kind. An explicit cap of one is not reported |

## Several hosts: a primary and its failover replica

A connection URL may list more than one host, for example a Cloud SQL or RDS primary followed by its cross-region replica, with `target_session_attrs=read-write` so the gateway always connects to whichever one accepts writes. After a failover the replica is promoted and new connections find it without a redeploy:

```text
postgres://gateway:PASSWORD@10.0.0.5:5432,10.8.0.7:5432/gateway?sslmode=verify-ca&sslrootcert=/run/secrets/db-ca.pem&target_session_attrs=read-write
```

Multi-host URLs need `tls.mode: dsn`: the typed TLS modes accept one endpoint only, and `dsn` keeps the URL's own `sslmode`.

Each new connection tries the hosts in order and waits up to `connect_timeout` on each one that does not answer. A stopped primary usually does not refuse connections, its address just stops answering, so every new connection spends the whole `connect_timeout` there before it reaches the replica. Set it as follows:

```yaml
storage:
  database:
    connect_timeout: 1s   # below the request bound: a dead first host costs at most 1 s
    acquire_timeout: 2s
    startup_timeout: 60s
    tls:
      mode: dsn
```

### Keep `connect_timeout` below the request bound

During traffic, a request that needs a fresh connection waits for it within the smaller of `acquire_timeout` and `admission_timeout` (the request bound, `2s` by default).

If one attempt on the dead host already takes longer, that request fails with 503. The connection keeps opening in the background and joins the pool, so service recovers as the pool refills, but every burst that needs new connections fails first.

With several hosts and `connect_timeout` at or above the request bound, the gateway still starts and warns in three places:

- the boot log line `database_failover_timeouts` (level `WARN`, with `hosts`, `connect_timeout`, `acquire_timeout`, `admission_timeout` and `request_bound`, never the URL);
- a **Failover risk** note on the database line of **Settings & sources → Infrastructure**;
- `infrastructure.database.failover_warning` of the configuration API.

:::tip[Use `1s` with a two-host URL]
The shipped `connect_timeout: 5s` with a two-host URL gets that warning: set `1s`. One second is enough on a private network, where a live server answers in milliseconds. With three or more hosts, keep `connect_timeout` times the number of hosts that may be down at once below the request bound.
:::

### What happens at startup and during a failover

- **`startup_timeout` covers the walk through the hosts.** A replica that starts after the failover connects through the same hosts within `startup_timeout`, retrying while it lasts. On GKE with Cloud SQL (2026-11-21), with the primary stopped and its replica promoted, new gateway replicas configured as above reached the promoted replica and started.
- **What a failover costs running replicas.** A connection that was open to the old primary fails the request using it (503; the provider is not called without its admission), and the pool drops it; new connections go to the new primary. Expect a short burst of 503 answers while the old connections are dropped, then normal service.
- **Measured on GKE:** about 14 s of 503 in a Cloud SQL HA failover ([what a failover looks like](/docs/operate/kubernetes-production/#what-a-failover-looks-like)), and about 48 s per region when a stopped primary's cross-region replica was promoted ([promote the replica](/docs/operate/kubernetes-production/#promote-the-replica-when-the-home-region-is-lost)).

## A database far from the gateway: `admission_timeout`

Before an inference request reaches a provider, the gateway checks it against the database: the managed key, the team and organization ceilings, the request rate limits, with the customer portal the customer the request names, with budgets on a reservation, and with `durable_usage` on the receipt written before the call. Each of these steps is bounded by `admission_timeout` (default `2s`).

Administrative reads and writes keep their own bound or take `admin_timeout` when it is larger. Left out, `admin_timeout` is `5s` or `admission_timeout` when that is larger, so raising `admission_timeout` for a far database raises console steps with it; set `admin_timeout` only to give them a different bound.

The same rule covers the steps a key-authenticated request runs before its provider, MCP server or index is called, which had a bound of their own: the [attribution](/docs/features/attribution-groups/) rules (1.5 s), MCP sessions, discovery, tool search and code-mode search (2 to 20 s), the vector store API (3 to 10 s), A2A ownership checks and bindings (3 s), and a video job's receipt (1 s) and zero measurement (3 s). They fail closed like admission.

The usage record written after each request is bounded by `admission_timeout`, never below 1.5 s. One step keeps a short fixed bound on purpose: with `quota_finance`, the provider's receipt is written after the provider answered and before its answer is relayed, so its 1 s caps what a slow database adds to the time to the first byte; a receipt it misses is logged, and the reservation still settles from the measured usage.

A step that does not finish in time refuses the request with 503 (`auth_unavailable`, `team_policy_unavailable`, `rate_limit_unavailable`, `quota_unavailable`, `durable_usage_unavailable`, `customer_unavailable`, `attribution_unavailable`, `storage_unavailable`) and the provider is not called: a budget is never bypassed because the database is slow.

A console or admin API session whose lookup does not finish in time (a named console user, an OIDC, SAML or federated MFA session, a customer portal credential) answers 503 `storage_unavailable`, never 401: the person is not signed out. The console then shows **Storage unavailable** with a **Try again** button instead of the sign-in form, and the sign-in page says when single sign-on could not be loaded instead of hiding its buttons.

### Usage records the database did not take in time

When the usage write fails, the record goes to a background writer that writes it later in batches, oldest first. Every write is idempotent: a record whose first write did commit is never written twice.

- A write is tried again only while the database does not answer (a timeout, a lost connection, a busy pool, a lock not granted, a serialization failure). The writer backs off from 0.5 s to 30 s while the database does not answer, and starts again at once as soon as it does. A record that fails alone goes to the back of the queue: it never holds up the records behind it.
- A record the database refuses for good (a constraint, a durable receipt that retention removed) is not retried for ever and is not dropped silently: the request is kept as an accounting-only row (its key, model, provider, status and tokens, error code `usage_record_refused` and, with `usage_valuation`, an unknown cost of the same reason), or by its durable receipt, which recovery records as unknown. It is logged (`usage_record_refused`) and counted with reason `refused_kept`.
- A record that carries a charge (a provider was called, a cost or measured usage) is never dropped while the gateway runs: unknown usage is not zero. Realtime responses are written the same way.
- When records the database has not answered for fill the writer (4,096 that carry a charge), the gateway stops serving until the backlog drains:
  - every request that will call a provider is refused with 503 `storage_unavailable` before anything is reserved or sent;
  - each new response of an open realtime session gets a `storage_unavailable` error event;
  - reads the gateway answers from its own records keep answering: files, batches, the model list, and the fine-tuning job and container lists, which show their stored state instead of refreshing it from the provider;
  - a provider batch's results are still recorded (the provider already ran them), and the lines of a batch the gateway runs itself wait instead of failing.
- A record without a charge is dropped only when the queue is full (the oldest first) or after 5 minutes of failures. Execution audit records of [extensions](/docs/features/extensions/) and code mode are retried the same way.
- A request the gateway refuses because it is overloaded (no inference slot in time, a durable receipt the database did not answer, or the backlog above), before any provider is called, carries no charge. Its usage record is not written while the request ends: it goes straight to the background writer, so refusing load never asks a saturated database for one more write per refused request.
- The records of refused requests hold at most 1,024 places of the writer's queue. Under a long overload the ones past that are dropped and counted, so the ledger undercounts refusals while it lasts. Alert rules still see every refusal.
- Every record given up is logged (`usage_record_lost`, `execution_record_lost`) and counted in `gateway_deferred_writes_dropped_total{record,reason}` ([metrics](/docs/features/observability/#metrics-prometheus)). Records without a charge dropped by a full queue share one `usage_record_lost` line per second, whose `records` field says how many it stands for; the counter stays exact. At shutdown each queued record gets one more attempt within the shutdown budget; the writes still running when the budget ends are stopped and counted.

The request's other records after the usage row (the client address, agent steps and runs) are written after the response has ended, not while the client waits for its end.

### Checkpoints and the WAL

With per-request persistence the gateway writes several rows per request, about 1.6 KB of table data and, right after a checkpoint, several times that in WAL. A PostgreSQL left at its defaults (`shared_buffers = 128MB`, `max_wal_size = 1GB`) then checkpoints every couple of minutes under load, and each checkpoint's sync can stall commits for about a second: the gateway's p50 stays where it was and its p99 becomes the stall.

Measured at 400 requests per second on a 4 vCPU host with a balanced persistent disk: p99 1,004 ms with the defaults, 7.5 ms with `shared_buffers = 4GB`, `max_wal_size = 16GB`, `checkpoint_timeout = 30min` and `checkpoint_completion_target = 0.9` ([how it was measured](/docs/performance/method/#what-the-load-test-showed-postgresqls-checkpoints-set-the-tail)). Managed services size these with the instance; on a self-managed PostgreSQL, set `max_wal_size` so that checkpoints start by time, not by WAL volume (the server log says `checkpoint starting: wal` when it is too small).

### See a slow database before it fails

A database step that takes more than half of its bound logs `database_step_slow` (level `WARN`) with `step`, `took_ms`, `bound_ms` and `slow_since_last_report`, at most once a minute per step. Steps that keep logging it are the first to fail when the database gets slower: raise `admission_timeout` before they do, or find what slows the database. It covers the session lookups, the data-plane steps above, the usage write and its retries, and the provider receipt.

### When to raise it

Keep the default when the gateway and the database primary are in the same region. Raise it when they are not, for example a second region whose replicas write to a primary in the first one. Each step is several round trips, and under concurrent budget contention the reservations of one key also wait for each other's row locks.

On GKE (2026-11-21), with the primary about 35 ms away, the remote region refused nearly every request with the default `2s` under concurrent budget traffic. For a primary in another region:

1. Start at `5s`.
2. Watch the rate of those 503 codes.
3. Raise it in steps; the value is the longest a client waits before such a refusal.

```yaml
storage:
  database:
    acquire_timeout: 2s
    admission_timeout: 5s   # a primary in another region, about 35 ms away
```

:::caution[Not a fix for an overloaded database]
`admission_timeout` is not a fix for an overloaded database or an exhausted pool: when every connection is busy, the step still waits for one within `acquire_timeout`, and raising `admission_timeout` only makes clients wait longer for the same 503.
:::

Values outside `250ms`–`30s` stop validation and boot. Like every `storage.database` setting it is read at startup; the console shows the applied value under **Infrastructure**, and it can be saved for the next restart from **Database step bounds**.

## A database far from the gateway at boot and between replicas

### The boot

After the schema step the boot writes the declared configuration (teams, organizations, vector stores, workloads, the role and delegation bases) and reads the stored configuration once. Each declared kind is written in a fixed number of round trips, whatever the number of keys or teams. These steps share one `startup_timeout`:

1. A step that fails because the database did not answer in time, restarted or dropped the connection is tried again with backoff (100 ms, doubling up to 2 s). The log shows `startup_step_retry` with the stage and the budget left, then `startup_step_recovered`.
2. Meanwhile nothing listens: probes see a refused connection, so the Pod is not ready and is not restarted for it.
3. A definite answer (an invalid declaration, a constraint) stops the start at once, as before.
4. When the budget ends, the process exits non-zero with `startup_failed` and the stage.

The first read of the stored configuration takes a fixed eight round trips whatever its size: about 1.2 s against a database 150 ms away, where it took 86 (about 13 s) before its reads were pipelined.

A boot can still wait up to twice `startup_timeout` plus `migration_timeout` before it listens. The Helm chart reads `migration_timeout` from the YAML only: with the chart, change the YAML value, not `GATEWAY_DATABASE_MIGRATION_TIMEOUT`, or raise the probe yourself. The Helm chart sizes its `startupProbe` from those two settings of its gateway YAML plus 30 s (210 s with the shipped `60s` and `1m`), and the Kustomize base allows the same 210 s. When the chart cannot read them (`gateway.existingConfigMap`, your own manifests), raise the probe with the settings.

### The configuration sync between replicas

Every 5 s each replica reads the emergency stop and the control version in one round trip and applies the stop at once. That read and the wait for the refresh share a 4 s bound, so a tick never outlasts the interval. These reads use the admission class, so a pool busy with console or background work never delays them.

When the version moved, the replica reads the changed configuration in full (about 50 round trips) within `startup_timeout`, outside the control lock: console writes never wait behind that read, only behind the short application of what it read (bounded by `admin_timeout`). The next ticks keep checking the emergency stop and never start a second read beside it.

- **On failure** the replica keeps the configuration it applies and logs `configuration_sync_failed`, or `configuration_sync_tripped` when a tick reached its bound, with `age_ms`, the age of that configuration.
- **Past 30 s** without hearing from the database (no refresh applied or refused) it logs `configuration_stale` and answers its data plane (`/v1`, `/v1beta`, `/a2a`, `/ag-ui`) with `503 stale_config` and `Retry-After: 5`, because it may be missing an emergency stop or a revocation. The console, the admin API, health and metrics keep working. The first successful refresh puts it back in service (`configuration_fresh`). Ages use the monotonic clock: a step of the wall clock changes nothing.
- **Readiness stays up.** During a database outage every replica is in this state at once; withdrawing readiness would leave the load balancer with no endpoint, clients with connection errors, and a recovery that waits for a probe period. Instead clients get the gateway's `503` with `Retry-After`, the same answer admission gives when the database does not answer, and each replica serves again within one sync of the database's return.
- **The cost:** a single replica cut off from a database the others still reach answers `503` to its share of the traffic instead of leaving the Service. Alert on `gateway_control_stale` or `gateway_database_up`.
- **A refresh the database answered but this replica refused** (a value a newer release saved, say) is not an outage: the replica keeps serving the last valid configuration, keeps reading the emergency stop, logs `configuration_refresh_rejected` once and exports `gateway_control_refresh_rejected 1` until a valid snapshot is accepted (`configuration_refresh_accepted`). Every replica of a release would refuse the same row, so taking them out would stop the whole fleet while the database works.
- **Where to see it:** the console's **Infrastructure** view shows, for the replica that answered, the configuration age, when it last checked the emergency stop and how long a stop engaged elsewhere would take to reach it; the [`control_snapshot_metrics`](/docs/features/observability/#control-snapshot-freshness) series show the same per replica.

## Startup and migrations in the log

Opening the database writes these lines before the gateway listens, so a start that applies schema steps shows what each one cost. In this example, measured on 2026-11-07, a start applied seven steps over 1.8 GB of data (3 million usage events, 50,000 users). On Kubernetes, the Pod became ready 2 s after the container started, a time set by the readiness probe, not by the gateway:

```json
{"msg":"migration_applied","version":108,"duration_ms":16}
{"msg":"database_ready","connect_ms":4,"migration_lock_wait_ms":0,"schema_from":101,"schema_to":108,"migrations_applied":7,"migrations_ms":69}
{"msg":"gateway starting","listen":":8080","startup_ms":104}
```

| Field | What it measures |
| --- | --- |
| `connect_ms` | The first connection, including the wait for a database that is still starting (`startup_timeout`) |
| `migration_lock_wait_ms` | The wait for the migration lock. During a rolling upgrade, one replica migrates and the others wait here |
| `schema_from`, `schema_to` | The newest schema version before and after this start; equal when nothing was pending |
| `migrations_applied`, `migrations_ms` | How many steps this process applied, and the whole migration phase |
| `duration_ms` of `migration_applied` | One step, in its own transaction |
| `migration_mode` | `apply` when this process could migrate; `verify` with `auto_migrate: false`, when it only checked the schema (`migrations_ms` is then that check) |
| `startup_ms` of `gateway starting` | From process start to the listener, the moment `/health/ready` can answer 200 |

`gateway migrate` writes the same `migration_applied` and `database_ready` lines and exits without listening. Measured on 2026-11-08 against an empty PostgreSQL 16 database on the same machine:

| Step | Result |
| --- | --- |
| `gateway migrate` | 107 migrations in 968 ms (the slowest, v31, 45 ms) |
| `gateway migrate --check` | Reported `up_to_date` |
| A server with `auto_migrate: false` | Started in verify mode in 33 ms |

### Bounded lock waits

A schema step that changes a table (`ALTER TABLE`, `CREATE INDEX`, `DROP INDEX`) takes a lock on it. When another session already holds a conflicting lock (an analytics query that runs for minutes, a transaction left open, a backup), PostgreSQL makes the step wait, and every write that arrives after it waits behind it: the replicas already serving would stall while one new replica starts.

So each step runs with `lock_timeout` set to `migration_lock_timeout`. When the lock is not granted in time, that attempt is rolled back (a step is one transaction, so nothing is left half done), the writers that queued behind it go through, and the step is tried again after a short pause, up to `migration_lock_attempts` times. `migration_timeout` still bounds the whole sequence.

A replica that starts while another one migrates waits for the migration lock within `migration_timeout` (`migration_lock_wait_ms` in the log), even when its connections carry a short `lock_timeout`. The rename of retired flag ids that follows the schema step waits the same way for a console write holding the configuration row, and is tried again with backoff when the database does not answer, within `migration_timeout`.

When every attempt finds the lock taken, the start fails with `could not take its table lock within storage.database.migration_lock_attempts attempts` and the SQLSTATE `55P03`. Find the holder with `SELECT pid, state, query_start, query FROM pg_stat_activity WHERE state <> 'idle' ORDER BY query_start;`, let it finish (or stop it), and start again; raise the two settings only for a lock you expect to be long.

Indexes the gateway builds while it serves (the evaluation, prompt and organization indexes) are built `CONCURRENTLY`, so reads and writes go on during the build. A build that was interrupted (a restart, a failure on a row) leaves an invalid index behind; the next build drops it with `DROP INDEX CONCURRENTLY` and builds it again, which does not block writes either. Schema steps themselves run in a transaction, where `CONCURRENTLY` is not allowed: their index changes are bounded by the lock waits above instead.

## Inspect and size the client pool

### Pool defaults and how the DSN interacts

- **Defaults when omitted:** the gateway explicitly applies its own maximum **10** and minimum **1**; these are fixed gateway defaults, not the driver's CPU-derived maximum.
- **Explicit `max_connections: 0`** selects the same default maximum 10 and retains **YAML** provenance.
- **Explicit `min_connections: 0`** applies a real minimum zero; omission or null selects one.
- **DSN pool parameters:** valid `pool_max_conns` and `pool_min_conns` in a DSN are parsed by pgx, then overwritten by these typed gateway settings. Invalid DSN parameters can still fail parsing before that override; do not use a DSN to bypass YAML validation.

This pool-count rule differs from the session-timeout precedence above.

### Where to see the pool

After a pool has successfully opened, the read-only `infrastructure.pool_settings` rows in `GET /api/v1/admin/config` and **Settings & sources → Infrastructure** show its consumed maximum/minimum, the field defaults, captured `default`/`yaml` source and restart requirement.

The existing [`boot_settings_view` flag](/docs/operate/http-input-limits/#boot_settings_view-flag) controls only this metadata, with the existing global configuration-read permissions. An unopened or unknown capture is **Unavailable**; the existing `postgres.configured` field denotes a configured connection reference, not a live pool or successful health check. Older PostgreSQL summary fields remain compatible and describe normalized configuration.

:::note[A client pool per process]
Maximum/minimum describe a **client pool per process**, not PostgreSQL server `max_connections`, current activity, an instantaneous floor or cluster-wide capacity. The minimum can temporarily dip during connection recycling, and startup connectivity checks can open a connection even with minimum zero. See the pinned [pgx pool contract](https://pkg.go.dev/github.com/jackc/pgx/v5@v5.11.0/pgxpool#Config).
:::

### How to size and change it

Size the maximum against **all simultaneous replicas**, including rolling-update surge, other clients, maintenance and server reserves. Configure admission and acquire timeouts separately; a larger pool is not a throughput guarantee.

To change it:

1. Change `storage.database.max_connections` or `min_connections` in the YAML.
2. Run `gateway validate`; you should see `configuration valid`, or the message `storage.database requires 1..1000 max_connections and 0..max min_connections`.
3. Coordinate the deployment and roll out.
4. Verify the new bounds in the `infrastructure.pool_settings` rows of `GET /api/v1/admin/config`, after the new replicas start.

This view adds no hot editor, DSN exposure, adapter, automatic sizing or schema migration. A configuration refresh preserves the startup capture without reopening or resizing the pool.

## Inspect PostgreSQL startup policy and selected session defaults

`GET /api/v1/admin/config` always reports `infrastructure.database`: the `engine` (`postgres`) and whether it came from the YAML or the default (`engine_source`), whether a URL reference is configured, the pool bounds, the connect and acquire timeouts and the TLS mode. The console shows it as the **Database · postgres · Configured** row of **Settings & sources → Infrastructure**.

With the [`boot_settings_view` flag](/docs/operate/http-input-limits/#boot_settings_view-flag) and the existing global configuration-read permission, the same response adds optional `infrastructure.database_settings`. In **Settings & sources → Infrastructure → Database → Inspect startup settings**, a read-only dialog, **Database startup settings**, separates two layers.

### Configured startup policy

The first layer shows twelve typed controls from the table above:

- lifetime, idle lifetime and maintenance period;
- connect, acquire, startup and migration timeouts;
- statement fallback and idle-transaction fallback;
- TLS mode;
- `auto_migrate` (shown as **Apply migrations at startup**, `true` or `false`);
- `admission_timeout` (shown as **Request admission timeout**).

Each row shows its default, captured `default`/`yaml` source and rollout requirement; Two rows can also show **Environment**: `auto_migrate`, when `GATEWAY_DATABASE_AUTO_MIGRATE` set it (the Helm migration Job does), and `migration_timeout`, when `GATEWAY_DATABASE_MIGRATION_TIMEOUT` set it.

Omitted, null or empty durations use the default; an explicit equal-default duration or valid session zero keeps YAML provenance. TLS omission/empty selects `dsn` with default provenance; omitted or null `auto_migrate` selects `true` with default provenance.

### Selected client session defaults

The second layer shows the two timeout parameters selected for the connection startup packet, with source **Policy** when inserted by the gateway or **Connection** when already present in pgx connection configuration. Connection includes DSN, pgx environment or service inputs; it does not claim which one supplied the parameter.

Only canonical decimal milliseconds from 0 through 86,400,000 are projected as a duration. Other accepted PostgreSQL formats or larger values remain **Unavailable** in this safe view; their connection behavior is unchanged.

### When the capture is taken

Capture follows successful pool creation, connectivity and migration (or, with `auto_migrate: false`, the schema verification). Pool lifetime, idle, maintenance and connect options are checked against the constructed pool; acquisition uses the owned tracer, while startup, migration and TLS mode describe the consumed boot policy.

Unknown or unopened construction is unavailable. Configuration refresh preserves the capture and does not reopen the pool. Defaults are gateway defaults, not observed server settings.

### Accepted duration values

The nine duration policies share [consumed parameter definitions](/docs/reference/parameter-registry/) with their actual Go validation/defaults and the trusted console snapshot.

- All accept positive durations from `1ms` through `24h`; only the two session fallback policies also accept exactly zero as no timeout.
- Empty/null values still select the gateway default, while numeric YAML `0` remains accepted for these existing session fields.
- The default text `60s` and its captured equivalent `1m` remain distinct representations.
- The optional explicit catalog V4 exposes these definitions; the console keeps one compatible V2 request and rejects malformed present metadata.

These constraints do not alter the separate TLS enum or the selected connection startup parameters.

The configured session policy preserves fractional durations; the existing connection constructor sends whole milliseconds by truncation, so `1.5ms` policy selects `1ms` for the startup parameter.

### What the view does not prove

The selected parameters are **not a live `SHOW` query**, a guarantee about every session or a maximum for every operation. Session settings may change and migrations/rollup transactions can use `SET LOCAL`; caller deadlines also apply.

TLS mode describes policy: `dsn` does not prove encryption, and neither mode nor this view reports negotiated TLS or the proxy's remote leg. Pool counts remain in the separate three-row pool view.

The view contains no DSN, endpoint, environment-variable name, certificate path, credential or arbitrary session text. Disabling its flag affects presentation only. An existing refresh that observes flag/access loss clears the dialog; a later authorized refresh leaves it closed.

There is no new polling, connection test, hot writer, setting, default or schema migration. Edit YAML, validate and roll out to change these boot controls.

## TLS and connection profiles

| `tls.mode` | Behavior |
| --- | --- |
| `verify_full` | TCP with TLS 1.2 minimum, validates the chain and hostname. Removes the plaintext fallback and rejects a DSN with multiple endpoints. Without its own CA, uses the system trust store. |
| `disable` | Unix socket or TCP explicitly without TLS on the gateway→endpoint connection. Use only in development or on a protected local/proxy segment. |
| `dsn` or omitted | Compatibility with the pgx configuration already in use; the DSN's SSL parameters and the pgx environment stay in effect. **It does not automatically make a legacy DSN secure.** |

### `verify_full`, private CAs and client certificates

`verify_full` takes precedence over the DSN's `sslmode=disable` and does not downgrade. It does not accept a Unix socket because there is no TLS handshake on that transport.

| Setting | Holds | Constraint |
| --- | --- | --- |
| `storage.database.tls.root_cert_file_env` | The variable holding the path of the PEM bundle of a private or self-signed CA | Only with `verify_full` |
| `storage.database.tls.client_cert_file_env` | The variable holding the path of the optional PEM client certificate | Set together with the key, and only with `verify_full` |
| `storage.database.tls.client_key_file_env` | The variable holding the path of its key | Set together with the certificate, and only with `verify_full` |

Rotating these files/variables requires a rollout. We do not use `InsecureSkipVerify` in this profile.

### Direct RDS, direct Cloud SQL and local proxies

For direct RDS, use the official DNS endpoint and the CA bundle appropriate to the region/instance, mounted as a file. For direct Cloud SQL, provision the network and certificates according to the instance profile. The DSN examples below are illustrative; put the real value in the Secret mechanism, not in Git or in logs:

```text
postgres://gateway:<password>@instance.region.rds.amazonaws.com:5432/gateway?sslmode=verify-full
postgres://gateway:<password>@127.0.0.1:5432/gateway?sslmode=disable
host=/cloudsql/project:region:instance user=gateway password=<password> dbname=gateway sslmode=disable
```

The last two examples use `tls.mode: disable` when the target is a trusted local proxy, such as the Cloud SQL Auth Proxy. The proxy handles the encrypted remote leg.

:::caution[What the gateway does not do for a proxy]
Protect the port/socket against unauthorized access; disabling TLS in the process does not protect arbitrary TCP on the network. The gateway does not install the proxy or create the IAM identity. The gateway does not automatically generate/renew RDS IAM tokens or Cloud SQL OAuth tokens; use credentials compatible with your chosen operational cycle and the official connection components.
:::

## Runbook: local → hosted

Use the [explicit PostgreSQL transfer procedure](/docs/security/business-continuity/#explicit-postgresql-transfer-procedure) for the executable export/import commands, mandatory empty-target/checksum guards and private preboot integrity manifest. The endpoint is selected explicitly; it never provisions or moves data.

The current same-engine procedure also verifies a fresh reverse restore after a destination write, rather than an unsafe return to the stale source. The following checklist retains the hosting and trust steps.

1. **Provision** a compatible PostgreSQL, network, DNS, a migration/operations user and a Secret. Check extensions, privileges and capacity outside the gateway; the current migrations need to create/alter their tables and indexes. Do not point to a read replica.
2. **Set a cutover window.** Stop writes and drain the replicas; keep the master key that encrypts provider credentials. Switching only the database without that key makes the restored data impossible to decrypt.
3. **Back up.** Produce a consistent backup with compatible PostgreSQL tools, such as `pg_dump` in custom format. Use `.pgpass`/a Secret with restricted permissions, not a password in arguments or history. Store the backup encrypted and record the checksum, PostgreSQL version and application version.
4. **Restore** with `pg_restore` into an isolated empty database; check the schema, counts and user access. Migrate the identity, configuration, audit and ledger data together. The console's CSV export does not replace a database backup.
5. **Point the gateway at it.** Mount the CA/Secrets and adjust only `database_url_env`/`storage.database` and the deployment's network. Choose `verify_full` for a direct connection; configure a local proxy explicitly when applicable. Run YAML validation and a connectivity test on the same deployment network.
6. **Start one replica.** Boot tests the connection and runs migrations under one dedicated coordination session and advisory lock, with one transaction per migration and a deadline for the complete sequence. On failure, the process does not serve traffic and does not log the DSN. Fix the cause before increasing the deadline.
7. **Check** readiness, authorized login, reading the control plane, issuing/revoking a test key, logs and budget/TPM admission. Only then release traffic and add replicas.
8. **Record evidence** of the restore, the backup path, the scope of the tests and the cutover point. Do not allow simultaneous writes to two independent databases.

### Rollback and recovery

- **Before releasing writes on the new database,** rollback can restore the previous Secret/config and the known image, with a rollout and new validation.
- **After it has received writes,** do not go back to the old, out-of-date database: that would lose revocations, limits and ledger entries. Drain, produce a new consistent backup and restore/replicate the data through the validated procedure before redirecting.
- **Rolling back the binary** is not an automatic schema downgrade. Check the earlier version's compatibility, restore the backup to a separate target when needed, and keep ciphertexts and the master key together.
- **An expired CA, invalid DNS, missing Secret or exhausted connection limit** requires fixing the network/trust/capacity. Do not switch to `disable` to recover a direct TLS connection.
- **RDS/Cloud SQL failover** must keep the endpoint and the service's guarantees. The pool recycles connections; this does not automatically repeat transactions, inferences or streams. Check interrupted journeys by request ID.

## Sizing and validation

Reserve connections for operations, maintenance and migration; the approximate ceiling of the application's pools is `replicas × max_connections`, before any other clients. Min/max are not a throughput promise.

Measure acquisition time, latency, cancellations, deadlines and queues under representative load before raising the ceiling. We do not enable an external pooler/transaction pooling as a universal configuration; prepared statements and transactional operations require their own validation.

**Historical validation:**

- local PostgreSQL 17: complete and repeatable migration, exhausted pool with bounded refusal, TLS with a trusted CA, an untrusted certificate and a wrong hostname;
- managed PostgreSQL 17 on Cloud SQL, through the Auth Proxy.

RDS, failover, database IAM authentication and direct TLS in the cloud have not been acceptance-tested yet.

## Current standalone recovery profile

### The profile

The selected local standalone profile is PostgreSQL **16.15**, Linux ARM64, from `postgres:16.15-alpine@sha256:0cefaabd882e42bcb2a2f3dc56d3ce4770560ba62fd7f197f1a2e008fd5731ab`. The actual server reports `160015`, with `fsync=on` and `synchronous_commit=on`.

The gateway and database share a private Docker network; the gateway reaches PostgreSQL through stable internal DNS, and PostgreSQL keeps its data on a named volume. This profile uses plaintext only within that isolated network.

:::note[What this profile does not certify]
It does not renew the historical Cloud SQL result or certify managed failover, cloud IAM, direct cloud TLS, another architecture, production capacity or a different PostgreSQL version.
:::

### Backend loss during finalization

The focused regression `TestPostgresRecoveryTypedFinalizationBackendLoss` interrupts the concrete Store's durable finalization at its last receipt update, after usage, rate and valuation writes inside that transaction. It terminates only the positively identified backend, guarded by PID, backend start time, application and database. A same-name peer survives.

The outcome:

- The unfinished receipt remains pending and its event/rate/valuation writes roll back.
- Previously completed history and independently committed quota settlement, counters, rates and timestamps remain unchanged.
- The same Store pool reconnects.
- An exact completion retry is idempotent and a divergent retry conflicts.

### Real gateway processes

The separate native profile runs real gateway processes and exercises:

- **Whole-server restarts.** Two genuine whole-container PostgreSQL restarts change the postmaster start timestamp while retaining the cluster system identifier, named volume and database state. Existing gateway pools recover on the same internal endpoint. SQL-backed authority checks and protected requests work again, while the revoked key remains denied without an upstream call.
- **A gateway killed mid-operation.** Killing the gateway after the controlled provider accepts an operation leaves a pending receipt and held reservation. Both survive the database restart. The fixture explicitly expires only that receipt's lease, then the existing native startup recovery marks it indeterminate. It does not wait out or certify the natural five-minute lease period. Recovery does not replay the provider call, invent terminal usage or release the unknown charge.
- **An older binary on a newer schema.** Starting an older binary against a newer schema fails before serving traffic or changing the data and migration history. Its public startup diagnostic stays sanitized; rollback requires a compatible binary or an explicit validated restore, not an automatic schema downgrade.

These are eight controlled loopback provider sends, not real-provider compatibility evidence. The transaction and postmaster cases are distinct: a backend termination is not a whole-server restart, and an HTTP response alone does not prove that later usage recording completed. The probes wait for the corresponding durable completion before inspecting settled history.

### What a restart can and cannot recover

Quota settlement and receipt/event/valuation completion have separate commit boundaries. Restart preserves committed state; it cannot turn uncertain work into a known charge or provide a global transaction across those responsibilities.

:::caution[Before any recovery action]
Check the receipt, reservation and request history before recovery action. Do not blindly replay a request or refund a held reservation.
:::

The [persistence contract](/docs/operate/persistence-contracts/) describes authorization, cached snapshots, best-effort recording and these failure boundaries; [durable usage](/docs/features/durable-usage/) describes lease recovery.

## Current external TLS endpoint profile

### The profile

An external endpoint means PostgreSQL runs outside the gateway process; it does not imply a managed cloud service.

The selected current profile uses the same pinned PostgreSQL **16.15 Linux ARM64** image above on a private network, with PostgreSQL server SSL enabled, a private test CA/server certificate and a DNS subject alternative name matching the configured server. Credentials and certificate references enter through the existing operator configuration; no credential, DSN or private key is published.

This does not certify RDS, Cloud SQL, IAM, managed failover, operating-system trust stores, client-certificate authentication or a proxy's remote leg.

### Proxy endpoint test and direct-server TLS

The deterministic regression `TestPostgresTLSActualSQLAndNoPlaintextFallback` implements PostgreSQL's SSLRequest negotiation on an owned TLS endpoint and forwards the authenticated SQL connection to the real isolated PostgreSQL fixture. The concrete `OpenConfigured` path migrates, commits and reads back through that endpoint.

This is a **TLS-terminating proxy endpoint test**, not direct-server TLS proof. A separate native run enables SSL on the actual PostgreSQL server and checks `pg_stat_ssl` for the gateway's connections: those sessions use TLS 1.3. The startup-policy console continues to describe policy, not negotiated TLS or a health check.

### No plaintext fallback

1. The gate first confirms that `sslmode=prefer` with PostgreSQL negotiation really gives the pinned pgx driver a plaintext fallback.
2. Typed `verify_full` then accepts the trusted exact endpoint even when the DSN says `sslmode=disable`.
3. It rejects wrong trust or hostname with either `disable` or `prefer`.

The endpoint counts any first message that is not the exact SSLRequest and requires **zero plaintext attempts** for those failures, as well as no SQL forwarding. A failed connection alone would not prove that a fallback was never attempted.

The existing safe error boundary must hide the password, DSN and certificate path; a closed endpoint is tested separately from certificate rejection.

### Startup failures and endpoint recovery

The direct-server native profile verifies a managed key, a versioned console alias change and a protected request with a known captured rate and settled charge.

These all fail startup before serving or mutating the stored configuration, authority, audit, migration history or usage, and their diagnostics remain sanitized:

- wrong CA;
- wrong DNS name;
- wrong CA with `sslmode=prefer`;
- missing CA file;
- invalid CA file.

Stopping only that owned PostgreSQL endpoint makes SQL-backed key inventory and managed-key inference return 503, with no provider send. Restart on the same DNS endpoint and named volume retains the cluster identifier, migration timestamps and committed state.

After a successful SQL-backed read establishes pool recovery, the native gateway again has encrypted PostgreSQL sessions and a second protected request settles correctly. No inference is retried merely to find a successful response.

These are two controlled loopback sends in the selected successful profile, not real-provider or managed-cloud evidence. Earlier private fixture/diagnostic attempts are recorded separately from that result.

Endpoint recovery does not replay an interrupted transaction or request. The [persistence contract](/docs/operate/persistence-contracts/) and standalone recovery profile above still govern uncertain receipts and quota holds. This certification adds no runtime behavior, engine adapter, flag, administrative endpoint or console control; existing YAML/API/console read-only boot metadata and permissions are unchanged.

## Official references

- [pgxpool v5.11.0: pool configuration and lifecycle](https://pkg.go.dev/github.com/jackc/pgx/v5@v5.11.0/pgxpool).
- [PostgreSQL16: certificate verification and SSL modes](https://www.postgresql.org/docs/16/libpq-ssl.html).
- [PostgreSQL16: SSL session startup protocol](https://www.postgresql.org/docs/16/protocol-flow.html#PROTOCOL-FLOW-SSL).
- [AWS: SSL for PostgreSQL on RDS](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/PostgreSQL.Concepts.General.SSL.html).
- [Google Cloud: TCP/Unix connections through the Cloud SQL Auth Proxy](https://docs.cloud.google.com/sql/docs/postgres/connect-compute-engine).

## See also

- [Operating on Kubernetes](/docs/operate/operations/).
- [Business continuity](/docs/security/business-continuity/): tested backup and restore.
- [Cache backends](/docs/operate/cache-backends/) and [network](/docs/operate/network-configuration/).

The [persistence operation contract](/docs/operate/persistence-contracts/) separates current authorization, quota accounting and receipt/event guarantees. The database can serve all three roles without making them one global transaction. The standalone process-restart profile above and managed-hosting certification remain separate from the contract and its pause/unpause outage proof.

## Shared TLS policy constraint

The existing `storage.database.tls.mode` policy shares its accepted values with the safe startup inspector: `dsn` (default), `verify_full` and `disable`. An omitted or empty mode normalizes to `dsn`, preserving the existing configured-source rules.

Certificate/key pairing and mode-specific reference validation remain separate typed checks. The inspector shows configured policy, not proof of negotiated TLS or a managed-cloud certification. See [parameter definitions](/docs/reference/parameter-registry/) and the actual external-TLS profile above.
