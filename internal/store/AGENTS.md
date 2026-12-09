# Store and migrations guide

Read this with the [contributor guide](../../AGENTS.md) before changing `internal/store/` (the PostgreSQL store and its schema migrations) or `internal/clickhousestore/` (the analytics store). Every rule of the contributor guide applies here as well; this file adds the rules for persistence and never relaxes one.

The feature contracts in the [gateway package guide](../gateway/AGENTS.md) bind the code here that persists those features too: key rotation's lock order, single-use MFA timesteps and codes in SQL, OIDC generations, database-clock windows and fences.

## Migrations

- **Migrations are proven three ways:** on a fresh database, as an upgrade from the previous release, and run a second time. Data rewrites are batched and bounded, under a `lock_timeout`.
- The cases a migration must cover, and how to run them on an owned PostgreSQL, are in the [migration change skill](../../skills/migration-change/SKILL.md).

## Storage engines

- Measure every storage engine a feature can use. A feature that writes or reads a lot of data (spans, request logs, evaluation results, analytics) is measured on PostgreSQL and on the analytics store (ClickHouse) under the same load: request-path cost, database CPU and WAL or disk, copy lag and read latency, and the comparison is published so an operator can choose the engine at deploy time. Telemetry may be written straight to the analytics store when one is configured. Financial records, keys and authorization stay in the transactional database.

Anything here that measures, values, reserves, settles or sums money or usage also follows the [money-path change skill](../../skills/money-path-change/SKILL.md).
