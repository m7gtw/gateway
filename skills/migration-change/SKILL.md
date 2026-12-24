---
name: migration-change
description: Add or change a schema migration of the m7gtw PostgreSQL store, a data rewrite or an analytics-store schema step, covering every case it must prove - a fresh database, an upgrade from the previous release, a second run, bounded batched rewrites under a lock_timeout, and the rollback notes.
---

# Migration change

A migration runs once on every database the gateway will ever meet, while replicas of the previous release keep serving from it. Use this skill with [gateway change](../gateway-change/SKILL.md), which covers the general cycle, and the [store guide](../../internal/store/AGENTS.md). The operator's side of an upgrade is in [upgrading and rolling back](https://m7gtw.com/docs/operate/operations/#upgrading-and-rolling-back) and [schema upgrades](https://m7gtw.com/docs/operate/operations/#how-a-schema-upgrade-runs).

## How a step runs

- **Steps are Go functions in `internal/store`,** listed in order in `schemaMigrations()` (`internal/store/migration_runner.go`) as `{version, migrateX}`. Versions are unique and increasing; take the next free number after the last step and any range a `// Holds` comment keeps.
- **The runner** takes an advisory lock, then applies each pending step in its own transaction under `SET LOCAL lock_timeout` (`storage.database.migration_lock_timeout`), retried up to `migration_lock_attempts` times; `migration_timeout` bounds the whole sequence. A step that does not insert its version into `gateway_schema_migrations` is refused.
- **A step guards itself:** it reads its own version row and returns when present, runs its DDL, then records its version, as `migrateValuationCovered` does (`internal/store/valuation_covered.go`). It is idempotent even outside the runner.
- **A released step never changes.** A correction is a new step; a step that reads a catalog or a flag list keeps the frozen list it was released with.
- **The analytics store** (`internal/clickhousestore/`) has no version history: its `Ensure*Schema` functions run at boot with `CREATE TABLE IF NOT EXISTS` and `ADD COLUMN IF NOT EXISTS`, so the same cases apply to them: an empty store, a table without the new column, a second call.

## The cases a change covers

Name each case in the change's description with the test that proves it; "not applicable" needs a reason.

1. **A fresh database.** `TestMigrationsFreshUpgradeAndSecondRunPostgres` (`internal/store/migration_runner_test.go`, contract D5) checks that every listed version is applied. Add assertions for what the step creates: a valid row is accepted and each invalid shape is refused by its constraint.
2. **An upgrade from the previous release.** Start from a migrated clone, undo the step's DDL and delete its version row, insert rows shaped as the previous release wrote them, run `migrate`, then assert that every existing row keeps its values (amounts, fingerprints, timestamps) and meets the new constraints. `TestMigrationsFreshUpgradeAndSecondRunPostgres` proves that the upgraded schema equals a fresh one; extend its fixture when the step changes a table it covers. When the step touches a table the previous release reads or writes, run the real binaries too: `scripts/upgrade-n1-n.sh --previous <ref>` keeps N-1 serving while N migrates and proves a restarted N-1 refuses the newer schema.
3. **A second run.** Call `migrate` again: history and catalog are unchanged and nothing is written. `TestMigrationsFreshUpgradeAndSecondRunPostgres` runs it on the fresh and the upgraded database; concurrent boots are covered by `TestPendingMigrationsPostgresConcurrentUpgrade`; a step with a new lock pattern adds its own case.
4. **Bounded rewrites.** A step is one transaction and holds its locks until it commits, so it never rewrites a table that grows with traffic (usage events, request logs, spans, captures). Add the schema in the step (a nullable column, a column without a volatile default, a constraint `NOT VALID` to validate in a later step) and rewrite the data outside it, in batches: keyset order and `LIMIT`, one transaction per batch, `SET LOCAL lock_timeout`, `FOR UPDATE SKIP LOCKED` where a live writer may hold a row, and counts of scanned, changed and skipped rows in the output. A second run changes nothing. `internal/store/content_rewrap.go` is the pattern. A rewrite that is small by construction (a single settings row, a fixed catalog) may stay in the step, with the reason in its comment.
5. **Lock waits are bounded.** The runner sets `lock_timeout` for every step; a rewrite or backfill outside the runner sets its own, and a `statement_timeout` where a query may run long. A busy table must fail the step cleanly after its bounded attempts (`TestMigrationStepWaitsForLocksInBoundedAttempts`), never queue every later write behind it.
6. **Identity keys.** A new unique index or `ON CONFLICT` target carries the owning organization or team and the whole natural identity; follow [identity keys and enumerated sets](../gateway-change/SKILL.md#identity-keys-and-enumerated-sets).
7. **Rollback notes.** There are no down migrations: an older binary refuses a newer schema (`SchemaAheadError`), and a rollback means restoring the backup taken before the upgrade, or running the new release again. The change's upgrade notes (CHANGELOG, the operations page) say what the step does that a rollback cannot undo (renamed or rewritten data, a dropped or narrowed column), and the release's rollback steps (flags and fields an older binary refuses) go into `RELEASED.md`.

A step on a money table also follows the [money-path change skill](../money-path-change/SKILL.md) (step 6: existing rows keep their amounts and fingerprints).

## Verify

```sh
python3 scripts/with-test-services.py -- go test ./internal/store -run 'Migration|PendingMigrations|<TheStepTests>' -count=1 -v
scripts/upgrade-n1-n.sh --previous <ref>     # when the step touches a table the previous release uses
```

The store's PostgreSQL tests skip without `GATEWAY_TEST_DATABASE_URL`, which the owned fixture sets: read the `-v` output, because a `--- SKIP` line is not a pass.

## The review record

The migration runner, which lists every step, and the schema steps is on the list of sensitive paths (`scripts/sensitive-paths.txt`, area `migrations`), so the pull request's description carries the record of its review by a second reader, and the integration pipeline and the CI refuse the change without it ([AGENTS](../../AGENTS.md) rule 2, [CI](../../docs/ci.md#sensitive-paths-and-the-review-record)):

```markdown
## Review record

- Reviewer: who read it and did not write it (a second agent that did not write the change counts)
- Read: what they read, naming the migrations area (and `money` for a step on a money table)
- Result: the verdict, and what was found and settled
```

The review itself follows the [change review](../change-review/SKILL.md) skill; the reviewer checks the seven cases above against the step, the upgrade from the previous release and the bounded locks first.
