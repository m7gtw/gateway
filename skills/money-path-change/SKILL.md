---
name: money-path-change
description: Change anything in m7gtw that measures, values, reserves, settles, reports or shows money or usage (usage capture, the usage ledger and its retry, valuation and price units, quotas and budgets, charge lines, reconciliation, analytics sums, the customer portal, spend alerts, cost headers) without recording, computing or showing a wrong value.
---

# Money-path change

Wrong data is inadmissible ([AGENTS](../../AGENTS.md#feature-flags-never-distort-data)); on these paths it is also somebody's bill. Use this skill with [gateway-change](../gateway-change/SKILL.md), which covers the general cycle (task ID, review, docs, cleanup). This one says what a money change must keep, which tests prove it, and how to check it against PostgreSQL and a real provider. Background: [usage valuation](../../docs/usage-valuation.md), [budgets and TPM](../../docs/budgets-and-tpm.md), [durable usage](../../docs/durable-usage.md), [quota finance](../../docs/quota-finance.md).

## The paths

| Path | Code | Proving tests |
| --- | --- | --- |
| Usage capture (JSON, SSE, large answers, media units, embeddings, image tokens) | `internal/gateway/usage.go`, `stream_usage*.go`, `quota_protocol_*.go`, `image_token_usage.go` | `stream_valuation_golden_test.go` (golden file), `stream_usage_test.go`, `large_answer_cost_test.go`, `*_postgres_test.go` per route |
| Valuation (states, reasons, units, tiers, discounts, FX, parts, charge lines) | `internal/usagerepo/valuation.go`, `model_parts.go`, `charge_lines.go`; `internal/gateway/valuation_capture.go` | `internal/usagerepo/valuation_golden_test.go` with `testdata/valuation_golden.txt` |
| Usage ledger, durable receipts, background retry | `internal/store/valuation.go`, `durable_usage*.go`; `internal/gateway/usage_retry.go` | `TestUsageRecordRetryIsIdempotentPostgres`, `TestUsageWriteRetriedAfterSlowDatabasePostgres`, `TestDurableUsageAtomicFinalizeAndRecoveryPostgres` |
| What a caller is shown (cost header, trailer, in-band and body cost, request events, cost metric) | `internal/gateway/response_headers.go`, `stream_cost.go`, `body_cost.go`, `request_events.go` | `cost_surfaces_test.go`, `TestCostSurfacesRealOpenAI` (opt-in real call) |
| Quotas: admission, reservation, settlement, release, reconciliation, backfill, hierarchy | `internal/store/quota_ledger.go`, `charge_settlement.go`, `quota_finance_*.go`, `quota_manual_release.go`, `quota_backfill.go`; `internal/gateway/quota_admission.go` | `quota_ledger_conservation_postgres_test.go` (drift check, and a model checked after every step of seeded random operations), `single_charge_postgres_test.go`, `quota_measurement_failure_postgres_test.go` |
| Reports and sums (usage query, customer portal, attribution groups, valuation report, alerts) | `internal/store/usage_query.go`, `customer_portal.go`, `attribution_groups.go`, `valuation_read.go`, `alert_scan.go`; analytics store in `internal/clickhousestore/` | `money_report_coverage_postgres_test.go`, `TestTokenCoverageNeverAboveAllCallsPostgres`, `TestAnalyticsRollupReadsMatchRawEvents` |

## Invariants to keep

1. **Unknown is never zero.** An amount exists exactly when the state is `known`; `partial`, `unknown` and `covered` carry none. The database enforces it (`gateway_usage_valuations`, `gateway_usage_charge_lines` CHECK constraints) and the golden test checks every case.
2. **One valuation for everything.** The ledger and every surface that shows a cost read the same valuation: `usageState.requestValuation` (final send composed with its charge lines) from `usageState.inputsFor` (covered by a plan, batch tier, meter). Never value a request a second way for a header, a trailer or an event. The one exception is deliberate: the cost metric and pricing coverage are labelled with the provider and model that answered, so they read that last send's own valuation (`lastSendCost`, `sendValuationOf`).
3. **A dollar total adds known amounts only,** with the coverage counts beside it: known, partial, unknown, covered and not valued add up to the requests. A covered request's list price is information, never added.
4. **The quota ledger is conserved.** Every counter equals what its reservations account for: reserved or unknown hold the reserved amount, settled the measured amount (parts included), an attested provider charge replaces the money amount, released nothing. `quotaLedgerDrift` in `internal/store/quota_ledger_conservation_postgres_test.go` recomputes it.
5. **Every settlement is idempotent.** Settling twice with the same measurement is once; with another measurement it is `ErrConflict` and changes nothing. A usage write is keyed by its internal event ID.
6. **A finished call never stays `reserved`.** Its reservation is settled, released, or held as `unknown`, which an audited release or a reconciliation can resolve.
7. **A settlement from a stored proof charges what the request path would.** The measurement proof keeps every priced part (cache categories, service tier, image tokens, tool-model parts); a new priced field goes into the proof with `omitempty`, so earlier proofs keep their checksum.
8. **One charge per provider send;** a send without an answer, or answered with a status that may come after work, is unknown, never estimated; a refusal before any work (a client error other than 408, 503, 529) is a known zero.
9. **Exact decimals.** Valuation uses `big.Rat` and 24-decimal strings; quota money is integer micro-units with overflow guards. No float on a money path except a metric's value.
10. **The organization is the tenant.** A money read filters by the reader's teams and organization; a change adds a two-organization test.

## Change it

1. Name the invariants above that the change touches, and the path's proving tests.
2. Write the test first and watch it fail on the current code (red before green). For a state space (reservations, settlements, retries, concurrency) add the operation to the model test (`TestQuotaLedgerConservedUnderRandomOperationsPostgres`: the model predicts each answer and every counter from the contract, never from the store) or `assertQuotaLedgerConserved` at the end of a scenario instead of adding single examples. Explore new seeds with `-property.explore=200`; a seed that fails is printed with the command that reruns it (`-property.seeds=N`) and joins the test's fixed seeds with its fix.
3. **New price unit, state or reason string:** add a case to `goldenValuationCases` at a published-shaped price, run `go test ./internal/usagerepo -run TestValuationGolden -update-valuation-golden`, and check every changed amount in the diff by hand (a unit a thousand times off shows here). The test refuses a unit or reason with no case.
4. **New measured field that prices money:** carry it in the measurement proof (`quotarepo.QuotaMeasurement`, `omitempty`), in `Tokens()`, in the reconciliation and in the drift SQL if it moves counters.
5. **New report or sum:** add every valuation state to its coverage counts, sum `amount_usd` with `FILTER (WHERE v.state='known')`, filter by organization, and add the report to `money_report_coverage_postgres_test.go`.
6. **New migration on a money table:** it runs once inside the migration runner's transaction; add the upgrade case to the table's PostgreSQL test (existing rows keep their amounts and fingerprints).
7. **New money-path test in `internal/store`:** add its name to `moneyTests` in `scripts/go-test-shards/postgres_plan.go`, so the fast gate runs it on PostgreSQL; a listed name that disappears fails the step.

## Verify

```sh
export GATEWAY_TEST_DATABASE_URL=postgres://...   # an owned PostgreSQL 16, never a shared one
export TEST_OWNERSHIP_DATABASE_URL=$GATEWAY_TEST_DATABASE_URL
go test ./internal/usagerepo ./internal/quotarepo -count=1
go test ./internal/store -run 'Quota|Usage|Valuation|Charge|Durable|Customer|Attribution|Money' -count=1
go test ./internal/gateway -run 'Cost|Valuation|ChargeLines|Quota|SingleCharge|Durable|Usage|Subscription' -count=1
sh scripts/go-test-shards.sh postgres      # the fast gate's PostgreSQL step, money-path part included
```

- **Analytics store:** a change to a sum the analytics store also serves runs its ClickHouse variant (`GATEWAY_TEST_CLICKHOUSE_ADDRESS`). Until the ClickHouse tests run in the gate, run them yourself and say so.
- **Real provider:** a change to how usage is read from a provider or how a cost reaches the caller is verified with real calls: the fewest tokens that prove it, with their count and cost recorded with the change. `GATEWAY_TEST_REAL_CALLS=1 GATEWAY_TEST_REAL_CALL_TASK=<task> GATEWAY_TEST_REAL_KEYS_FILE=<keys file> go test ./internal/gateway -run TestCostSurfacesRealOpenAI` checks that a fallen-back request's header, trailer and in-band cost equal its ledger amount.
- **Records:** a product-visible fix goes to CHANGELOG `### Fixed` and the reader docs of the field it changes (OpenAPI, CSV columns, the docs page and its site copy).

## The review record

The money path is on the list of sensitive paths (`scripts/sensitive-paths.txt`, area `money`), so the pull request's description carries the record of its review by a second reader, and the integration pipeline and the CI refuse the change without it ([AGENTS](../../AGENTS.md) rule 2, [CI](../../docs/ci.md#sensitive-paths-and-the-review-record)):

```markdown
## Review record

- Reviewer: who read it and did not write it (a second agent that did not write the change counts)
- Read: what they read, naming the money area (and `migrations` when the change adds a step)
- Result: the verdict, and what was found and settled
```

The review itself follows the [change review](../change-review/SKILL.md) skill; the reviewer checks the invariants above against the diff, unknown versus zero and the second run of every write first.
