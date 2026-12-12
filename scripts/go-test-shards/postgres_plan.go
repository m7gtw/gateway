// The owned PostgreSQL fixture also supplies ClickHouse. Analytics runs last:
// its first copy waits for every older transaction in PostgreSQL.
package main

const gatewayDB = "./internal/gateway"
const moneyPackage = "./internal/store"

var modulePackages = []string{
	"./ee/sso",
	"./ee/evals",
	"./ee/topicsapi",
	"./ee/auditchain",
	"./ee/auditretention",
	"./ee/customroles",
	"./ee/evalcomments",
	"./ee/evaluationmetrics",
	"./ee/guardrailpolicies",
	"./ee/mcpaudit",
	"./ee/promptdelegations",
	"./ee/promptlabels",
	"./ee/requestreplay",
	"./ee/routeexperiments",
	"./ee/scim",
	"./ee/teamconsole",
}

var moneyTests = []string{
	"TestQuotaLedgerConservedUnderRandomOperationsPostgres",
	"TestQuotaLedgerDriftIsDetectedPostgres",
	"TestQuotaLedgerCountsAChargeAfterAManualReleasePostgres",
	"TestModelPartsSurviveTheMeasurementProofPostgres",
	"TestMoneyReportsCountEveryValuationStatePostgres",
	"TestQuotaHierarchyConcurrentChildrenPostgres",
	"TestQuotaSettleTwicePostgres",
	"TestQuotaBackfillOffPeriodPostgres",
	"TestCustomerCeilingsConcurrentPostgres",
	"TestUsageRecordRetryIsIdempotentPostgres",
	"TestCacheHitSavingsMigrationPostgres",
	"TestExtensionExecutionRecordRetryIsIdempotentPostgres",
	"TestUsageWriteWideProducerAndNonfinitePostgres",
	"TestTokenCoverageNeverAboveAllCallsPostgres",
	"TestUsagePromptTokensSameOnEveryRoutePostgres",
	"TestKeyLifecycleUnderRandomOperationsPostgres",
	"TestRetiredPreparedCredentialNeverActivatesPostgres",
	"TestPropertySeedOverrides",
}

var storePackages = []string{
	"./internal/clickhousestore",
}

var databaseEnv = []string{"GATEWAY_TEST_DATABASE_URL", "GATEWAY_TEST_CLICKHOUSE_ADDRESS", "GATEWAY_TEST_CLICKHOUSE_USER", "GATEWAY_TEST_CLICKHOUSE_PASSWORD"}

// The gateway appears in every shard; every other package runs in exactly one.
func postgresPackages(s shard) []string {
	packages := append([]string{}, modulePackages...)
	packages = append(packages, moneyPackage)
	packages = append(packages, storePackages...)
	return append([]string{gatewayDB}, share(packages, s)...)
}

func share(names []string, s shard) []string {
	if s.count == 0 {
		return names
	}
	var selected []string
	for i := s.index - 1; i < len(names); i += s.count {
		selected = append(selected, names[i])
	}
	return selected
}
