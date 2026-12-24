# Store and migrations guide

Read the [contributor guide](../../AGENTS.md) before editing `internal/store/` (PostgreSQL and migrations) or `internal/clickhousestore/` (analytics). Persist features under the [gateway contracts](../gateway/AGENTS.md), including rotation lock order, SQL single-use MFA timesteps/codes, OIDC generations, database-clock windows and fences.

## Migrations

- Prove migrations on a fresh database, upgrading from the previous release and on rerun. Batch and bound rewrites under `lock_timeout`. `TestMigrationGuard` rejects data/table rewrites, table scans under lock, write-blocking indexes on tables the step did not create and runner timeout changes unless the step explains its bound in `// migration-guard:<rule> <reason>`.
- Follow the [migration change skill](../../skills/migration-change/SKILL.md) for cases and owned PostgreSQL runs.

## Storage engines

- Measure every engine a feature can use. For high-volume reads/writes (spans, request logs, evaluation results, analytics), publish same-load PostgreSQL and ClickHouse comparisons of request-path cost, database CPU and WAL or disk, copy lag and read latency for deploy-time selection.
- Telemetry may write directly to a configured analytics store. Financial records, keys and authorization stay in the transactional database.

Follow the [money-path change skill](../../skills/money-path-change/SKILL.md) when measuring, valuing, reserving, settling or summing money or usage.
