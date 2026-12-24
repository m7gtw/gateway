package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/m7gtw/gateway/internal/config"
)

const migrationLockID int64 = 714662108

type schemaMigration struct {
	version int
	apply   func(context.Context, pgx.Tx) error
}

// The ordered accepted history deliberately has no version89. Legacy193/194
// are adoption markers, not executable steps; their schemas are preflighted.
func schemaMigrations() []schemaMigration {
	return []schemaMigration{
		{1, migrateBase1},
		{2, migrateBase2},
		{3, migrateBase3},
		{4, migrateBase4},
		{5, migrateBase5},
		{6, migrateBase6},
		{7, migrateBase7},
		{8, migrateBase8},
		{9, migrateBase9},
		{10, migrateBase10},
		{11, migrateBase11},
		{12, migrateBase12},
		{13, migrateBase13},
		{14, migrateBase14},
		{15, migrateBase15},
		{16, migrateBase16},
		{17, migrateBase17},
		{18, migrateKeyRotation},
		{19, migratePriceBook},
		{20, migrateUsageValuation},
		{21, migrateJWTBindings},
		{22, migrateOIDCLogout},
		{23, migrateResiliency},
		{24, migrateDurableUsage},
		{25, migrateEntitlements},
		{26, migrateRetention},
		{27, migratePrompts},
		{28, migrateUsageTags},
		{29, migrateQuota},
		{30, migrateQuotaGovernance},
		{31, migrateQuotaFinance},
		{32, migrateQuotaUnits},
		{33, migrateQuotaVideo},
		{34, migrateSkills},
		{35, migrateOwnership},
		{36, migrateCacheBackend},
		{37, migrateMembershipRoles},
		{38, migrateInvitations},
		{39, migrateAccessGroups},
		{40, migrateRequestTiming},
		{41, migrateBranding},
		{42, migrateAlerting},
		{43, migrateSessions},
		{44, migrateGuardrails},
		{45, migrateAlertEvents},
		{46, migrateMCPTeamCredentials},
		{47, migrateAttempts},
		{48, migrateRollups},
		{49, migrateSCIM},
		{50, migrateRollupReads},
		{51, migrateTokensPerDay},
		{52, migrateSCIMReactivation},
		{53, migrateOrganizations},
		{54, migrateMCPUserOAuth},
		{55, migrateMCPManaged},
		{56, migrateVectorStores},
		{57, migrateEvals},
		{58, migrateEvalsLive},
		{59, migrateBatches},
		{60, migrateVectorStoreFiles},
		{61, migrateVectorFileBatches},
		{62, migrateAgents},
		{63, migratePanic},
		{64, migrateSCIMGroups},
		{65, migrateSemanticCache},
		{66, migrateFineTuning},
		{67, migrateEvalsAnalytics},
		{68, migrateContainers},
		{69, migrateEvalsPublicAPI},
		{70, migrateJudgeVariables},
		{71, migrateQueueManagement},
		{72, migrateUsageSavings},
		{73, migrateTeamMemberPermissions},
		{74, migrateGuardrailEvals},
		{75, migrateGuardrailPolicies},
		{76, migrateEvalCodeEvaluators},
		{77, migrateEvalRuleFilters},
		{78, migrateEvalComments},
		{79, migrateEvalPromptComments},
		{80, migrateEvalMentions},
		{81, migrateScoreCategoryValues},
		{82, migrateRunScores},
		{83, migrateJudgeMessages},
		{84, migrateMultimodalJudges},
		{85, migrateRetiredFeatureOverrides},
		{86, migrateWorkLeases},
		{87, migrateEvalJobLeases},
		{88, migrateQuotaCounterPruning},
		{90, migrateMCPUserTokenRefreshClaim},
		{91, migrateRealtimeSessions},
		{92, migrateQuotaSettings},
		{93, migrateCostAdjustments},
		{94, migrateTimeoutKind},
		{95, migrateStreamClocks},
		{96, migrateLicense},
		{97, migrateLogging},
		{98, migrateRealtimePolicy},
		{99, migrateLogDestinationPolicy},
		{100, migrateBootSettings},
		{101, migrateQuotaChargeCapacity},
		{102, migrateLicenseTrial},
		{103, migrateOrganizationEntitlements},
		{104, migrateEntitlementBaseApproval},
		{105, migrateModelRankings},
		{106, migrateModelRegistry},
		{107, migrateSAML},
		{108, migrateFederatedJIT},
		{109, migrateModelAliases},
		{110, migrateServiceTier},
		{111, migrateUsageOutcome},
		{112, migrateContentCapture},
		{113, migrateAttributionRequirements},
		{114, migratePublicHub},
		{115, migrateFederatedIssuerCapacity},
		{116, migrateAlertDigests},
		{117, migrateManagedKeyCache},
		{118, migrateKeySourceCIDRs},
		{119, migrateProviderCredentialPools},
		{120, migrateCalendarBudgets},
		{121, migrateLifetimeBudgets},
		{122, migrateTemporaryBudgetIncreases},
		{123, migrateQuotaScopes},
		{124, migrateActiveResilience},
		{125, migrateKeyLifecycle},
		{126, migrateCustomRoles},
		{127, migratePromptDelegations},
		{128, migrateNamedOIDC},
		{129, migrateAskAIProposals},
		{130, migrateClientSources},
		{131, migrateSkillSubmissions},
		{132, migrateAuditRetention},
		{133, migrateEndUserDeletions},
		{134, migrateAgentSteps},
		{135, migrateAnalyticsViews},
		{136, migrateQuotaHierarchy},
		{137, migrateFederatedMFA},
		{140, migrateNativeMFA},
		{141, migrateLocalMFAPolicy},
		{142, migrateMCPOpenAPISources},
		{144, migrateAuditChain},
		{146, migrateContentKeyRefIndex},
		{147, migrateAttributionGroups},
		{148, migrateBillingConnectors},
		{149, migrateUsageTokenSplit},
		{150, migrateMCPExecutions},
		{151, migrateMCPDiscoveryHistory},
		{152, migrateMCPIngressSessions},
		{153, migrateMCPSubmissions},
		{154, migrateMCPCredentialReuse},
		{155, migrateDurableQueues},
		{156, migrateExtensions},
		{157, migrateExtensionExecutions},
		{158, migrateCodeModeSurface},
		{159, migrateAnalyticsCopy},
		{160, migrateCustomerPortal},
		{161, migrateCustomerCredentials},
		{162, migrateCustomerAllowances},
		{163, migrateCustomerOverrideRequests},
		{164, migrateCustomerErasure},
		{165, migrateCustomerSelfService},
		{166, migrateSingleCharge},
		{167, migrateChargeLines},
		{168, migrateAlertSigningRotation},
		{169, migrateOIDCSessionEpochs},
		{170, migrateUsageTagSources},
		{171, migrateVideoJobOwner},
		{172, migrateInvitationEmail},
		{173, migrateIdPTeamSync},
		{174, migrateOrganizationAdmins},
		{175, migrateOrganizationAdminsHardening},
		{176, migrateOrganizationPeople},
		{177, migrateOrganizationBudgets},
		{178, migrateOrganizationModelAliases},
		{179, migrateBackgroundResponses},
		{180, migrateFileChunks},
		{181, migrateStageCounts},
		{182, migrateRoutingState},
		{183, migrateCatalogReview},
		{184, migrateFX},
		{185, migrateTrash},
		{186, migrateDisableScope},
		{187, migrateRoutingVersions},
		{188, migrateMCPExecutionProtocol},
		{189, migrateMCPScheduledHealth},
		{190, migrateMCPBootSnapshots},
		{191, migrateMCPExecutionChain},
		{192, migrateMCPUserCredentials},
		// 193 and 194 are adopted legacy markers, never steps.
		{195, migrateRenamedFeatureOverrides},
		{196, migrateRenamedFeatureGrants},
		{197, migrateSpanStore},
		{198, migrateIdentityOrganization},
		{199, migrateCaptureTeamKey},
		{200, migrateA2ABindings},
		{201, migrateEvaluationResults},
		{202, migrateFeedbackKey},
		{203, migrateUsageOrigin},
		{204, migrateUsageOriginLinks},
		{205, migrateSharedCircuitCutPending},
		{206, migrateContentCaptureViews},
		{207, migrateAlertRules},
		{208, migrateContentCaptureMedia},
		{209, migrateLocalInference},
		{210, migrateTraceReconstruction},
		{211, migrateEvalRunOrganization},
		{212, migrateTraceSummaryOrganization},
		{213, migrateRollupOrganization},
		{214, migrateCopyOrganization},
		{215, migrateSavedViews},
		// 216 to 219 are reserved (unused); 221 to 229 by other
		// tasks; holds 230 to 234; 235 to 239 are
		// taken.
		{220, migrateAgentRuns},
		{230, migrateAutoRouteDecision},
		{235, migrateRollupStaging},
		{236, migrateAlertOrganization},
		{237, migrateTeamDepartures},
		{238, migrateRollupSlices},
		// Holds 240 to 244.
		{240, migrateEvaluators},
		// Holds 245 to 249.
		{245, migrateMonitors},
		// Holds 250 to 254.
		{250, migrateReviewV2},
		// Holds 255 to 259.
		{255, migrateTopics},
		{256, migrateTopicHelperKinds},
		{257, migrateTopicMirrorErasures},
		// Holds 260 to 264 (258 and 259 are taken).
		{260, migrateCodeEvaluators},
		// Holds 265 to 269; holds 270 to 274.
		{270, migrateRecordedOrganizationRows},
		// Holds 275 to 279.
		{275, migratePromptTracking},
		{276, migratePromptImprove},
		{277, migratePromptLabels},
		// Holds 280 to 284.
		{280, migrateSessionExplorer},
		{281, migrateSessionOrgSummaries},
		{282, migrateEndUserHours},
		{283, migrateAgentVersions},
		// Holds 285 to 289.
		{285, migrateExperimentTraces},
		{286, migrateRegressionSuites},
		{287, migrateExperimentMore},
		// Holds 290 to 294.
		{290, migrateRouteExperiments},
		{291, migrateInsightStatus},
		// Holds 295 to 299.
		{295, migrateOTLPIngest},
		{296, migrateAppSpanContent},
		{297, migrateRetainedSpansTeamKey},
		// Holds 300 to 304.
		{300, migrateCustomerBudgetWindows},
		// Holds 305 to 309.
		{305, migrateProviderBatches},
		// Holds 310 to 314.
		{310, migrateAgentEvaluations},
		// Holds 315 to 319.
		{315, migrateAttemptTimeoutKind},
		// Holds 320 to 324.
		{320, migrateDashboards},
		{321, migrateDashboardLibrary},
		// 322 to 324 are reserved; holds 325 to 329.
		{325, migrateQuotaManualRelease},
		{326, migrateQuotaReleaseCharges},
		// Holds 330 to 334.
		{330, migrateRequestCeilings},
		// Holds 345 to 349.
		{345, migrateAskAISettings},
		// Holds 350 to 354.
		{350, migrateStreamSettleOverrides},
		// Holds 355 to 359.
		{355, migrateQuotaParts},
		// Holds 360 to 364.
		{360, migrateAgentRunCountedRequests},
		{361, migrateQuotaOffPeriods},
		// Holds 365 to 369; holds 370 to 374.
		{370, migrateQuotaResponseModels},
		// Holds 390 to 394.
		{390, migrateUsageClient},
		// Holds 395 to 399.
		{395, migrateRollupCalls},
		// Holds 400 to 404.
		{400, migrateEvaluatorSpanTargets},
		// Holds 405 to 409.
		{405, migrateValuationCovered},
		// Holds 410 to 414.
		{410, migrateChainDomainCutover},
		// Holds 415 to 419.
		{415, migrateValuationCoveredValidate},
		// Holds 420 to 424.
		{420, migrateInvitationBatchScope},
		{421, migratePromptTeamIdentity},
		// Holds 425 to 429.
		{425, migrateMCPOAuthClientKind},
		// Holds 430 to 434.
		{430, migrateDatabaseSettings},
		// Holds 435 to 439.
		{435, migrateConsoleSetup},
		// Holds 440 to 444.
		{440, migrateMCPArgumentConditions},
		// Holds 445 to 449.
		{445, migrateKeyCacheOnly},
		{446, migrateCacheGroups},
		{447, migrateCacheHitSavings},
		{448, migrateMCPApps},
		{449, migrateMCPAppsOverride},
		// Holds 450 to 454.
		{450, migrateManagementMCP},
		{451, migrateReplayClaims},
		{452, migrateArtifacts},
		{453, migrateResponseHeadersPolicy},
		{454, migrateArtifactStores},
		// Holds 455 to 459.
		{455, migrateArtifactObjectRecords},
		{456, migrateArtifactLinkPolicies},
		{457, migrateSCIMGroupTeamSyncMapping},
		{458, migrateUsageRevaluation},
		{460, migrateManagedKeyUpdatedAt},
		{461, migrateEventWebhooks},
		{462, migrateValuationEstimated},
		{463, migrateValuationEstimatedValidate},
		{465, migrateKeyOwnership},
		{466, migrateValuationBackfill},
		{467, migrateTraceEstimatedCost},
		{468, migrateDurableUsageEstimate},
	}
}

// ErrMigrationLockTimeout: storage.database.migration_timeout expired while
// another session (a replica or `gateway migrate`) held the migration lock.
var ErrMigrationLockTimeout = errors.New("timed out waiting for the migration lock, which another gateway or `gateway migrate` holds; let it finish or raise storage.database.migration_timeout")

// SchemaBehindError refuses a serving process with auto_migrate false whose
// database lacks migrations this binary needs. It carries only versions.
type SchemaBehindError struct {
	Current, Required, Pending int
}

func (e *SchemaBehindError) Error() string {
	noun := "migrations"
	if e.Pending == 1 {
		noun = "migration"
	}
	return fmt.Sprintf("database schema is at version %d but this binary requires version %d (%d %s pending) and storage.database.auto_migrate is false: run `gateway migrate` with this release first", e.Current, e.Required, e.Pending, noun)
}

// SchemaAheadError refuses a database migrated by a newer release: this binary
// does not know its history and must not run against it.
type SchemaAheadError struct {
	Version, Supported int
}

func (e *SchemaAheadError) Error() string {
	return fmt.Sprintf("database schema has migration %d, newer than this binary supports (%d): a newer gateway release migrated it; run that release or a later one, or restore a backup taken before the upgrade", e.Version, e.Supported)
}

// MigrationStepError is a step that failed after the steps before it
// committed: Version is the failed step, Reached the newest version now
// recorded. The next run resumes at Version.
type MigrationStepError struct {
	Version, Reached int
	err              error
}

func (e *MigrationStepError) Error() string {
	return fmt.Sprintf("%v at step %d; the schema is at version %d and the next run resumes there", e.err, e.Version, e.Reached)
}

func (e *MigrationStepError) Unwrap() error { return e.err }

// unsupportedHistoryError is a recorded version this binary never had, below
// its newest one (the historical gap, zero, negative): an edited history.
type unsupportedHistoryError struct{ version int }

func (e *unsupportedHistoryError) Error() string {
	return fmt.Sprintf("unsupported migration history version %d", e.version)
}

// SchemaStatus compares the recorded history with this binary's migrations.
type SchemaStatus struct {
	// Current is the newest applied canonical version (0 for an empty database).
	Current int
	// Required is the newest version this binary has.
	Required int
	// Pending lists the versions this binary would apply, in order.
	Pending []int
}

// UpToDate reports whether every migration this binary has is recorded.
func (s SchemaStatus) UpToDate() bool { return len(s.Pending) == 0 }

func latestMigration(steps []schemaMigration) int { return steps[len(steps)-1].version }

// historyVersionError classifies a recorded version this binary does not
// know. 193/194 are adopted legacy markers, never newer releases.
func historyVersionError(version int, steps []schemaMigration) error {
	if latest := latestMigration(steps); version > latest && version != 193 && version != 194 {
		return &SchemaAheadError{Version: version, Supported: latest}
	}
	return &unsupportedHistoryError{version: version}
}

type historyReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// schemaStatus reads the history without taking the migration lock or
// creating anything: it serves `gateway migrate --check` and a process with
// auto_migrate false. A migration in progress elsewhere reads as pending.
func schemaStatus(ctx context.Context, db historyReader) (SchemaStatus, error) {
	steps := schemaMigrations()
	status := SchemaStatus{Required: latestMigration(steps)}
	var exists bool
	if err := db.QueryRow(ctx, `SELECT to_regclass('gateway_schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		return SchemaStatus{}, err
	}
	history := map[int]bool{}
	if exists {
		supported := map[int]bool{193: true, 194: true}
		for _, step := range steps {
			supported[step.version] = true
		}
		rows, err := db.Query(ctx, `SELECT version FROM gateway_schema_migrations ORDER BY version`)
		if err != nil {
			return SchemaStatus{}, err
		}
		for rows.Next() {
			var version int
			if err := rows.Scan(&version); err != nil {
				rows.Close()
				return SchemaStatus{}, err
			}
			if !supported[version] {
				rows.Close()
				return SchemaStatus{}, historyVersionError(version, steps)
			}
			history[version] = true
			if version != 193 && version != 194 {
				status.Current = max(status.Current, version)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return SchemaStatus{}, err
		}
	}
	for _, step := range steps {
		if !history[step.version] {
			status.Pending = append(status.Pending, step.version)
		}
	}
	return status, nil
}

func (s *Store) migrate(ctx context.Context) error {
	acquired, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	// This session must never return to the pool with an advisory lock. Hijack
	// transfers ownership; closing it releases the lock on success, rollback,
	// cancellation and connection failure, without changing pool session policy.
	conn := acquired.Hijack()
	defer conn.Close(ctx)
	steps := schemaMigrations()
	started := time.Now()
	history, err := preflightMigrations(ctx, conn, steps, &s.boot.LockWait)
	if err != nil {
		return err
	}
	for version := range history {
		// 193/194 are adopted legacy markers, not steps of this sequence.
		if version != 193 && version != 194 {
			s.boot.SchemaFrom = max(s.boot.SchemaFrom, version)
		}
	}
	s.boot.SchemaTo = s.boot.SchemaFrom
	for _, step := range steps {
		if history[step.version] {
			continue
		}
		stepStarted := time.Now()
		if err := applyMigrationBounded(ctx, conn, step, s.migrationLocks); errors.Is(err, errMigrationRecorded) {
			// Recorded by another session since the history was read:
			// not applied here, so not reported as applied.
			continue
		} else if err != nil {
			return &MigrationStepError{Version: step.version, Reached: s.boot.SchemaTo, err: err}
		}
		applied := AppliedMigration{Version: step.version, Duration: time.Since(stepStarted)}
		s.boot.Applied = append(s.boot.Applied, applied)
		s.boot.SchemaTo = max(s.boot.SchemaTo, step.version)
		if s.progress != nil {
			s.progress(applied)
		}
	}
	s.boot.Migrations = time.Since(started)
	return nil
}

func preflightMigrations(ctx context.Context, conn *pgx.Conn, steps []schemaMigration, lockWait *time.Duration) (map[int]bool, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// relaxStatementTimeout also lifts lock_timeout: waiting for another
	// replica's migration is bounded by migration_timeout (ctx) alone, since
	// a session lock_timeout (from the URL, or the pool's policy for request
	// traffic) would make a replica booting during a rolling deploy fail
	// with 55P03 and restart instead of waiting. The schema steps set their
	// own short lock_timeout (applyMigrationWith).
	if err := relaxStatementTimeout(ctx, tx); err != nil {
		return nil, err
	}
	// Same identifier as the old transaction-scoped lock: old and new replicas
	// coordinate during a rolling upgrade while this session spans step commits.
	waiting := time.Now()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationLockID); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w (waited %d ms): %w", ErrMigrationLockTimeout, time.Since(waiting).Milliseconds(), context.DeadlineExceeded)
		}
		return nil, err
	}
	*lockWait = time.Since(waiting)
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS gateway_schema_migrations (version INTEGER PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return nil, err
	}
	supported := map[int]bool{193: true, 194: true}
	for _, step := range steps {
		supported[step.version] = true
	}
	rows, err := tx.Query(ctx, `SELECT version FROM gateway_schema_migrations ORDER BY version`)
	if err != nil {
		return nil, err
	}
	history := map[int]bool{}
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			rows.Close()
			return nil, err
		}
		if !supported[version] {
			rows.Close()
			return nil, historyVersionError(version, steps)
		}
		history[version] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Refuse incompatible adopted schemas before committing any pending step,
	// preserving the existing malformed-legacy no-change startup contract.
	if history[193] && !history[94] {
		if err := validateLegacyTimeoutSchema(ctx, tx); err != nil {
			return nil, err
		}
	}
	if history[194] && !history[95] {
		if err := validateLegacyStreamSchema(ctx, tx); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return history, nil
}

// MigrationLockPolicy bounds the table-lock waits of the schema steps.
// A step that needs a lock another session holds (a long query, an
// open transaction, a backup) would otherwise wait for it without limit, and
// every write that arrives after it would queue behind its pending lock: a
// boot could stall the traffic of the replicas already serving. Each attempt
// waits at most Wait (lock_timeout), is rolled back when the lock is not
// granted, and is tried again after a short pause, up to Attempts times;
// migration_timeout still bounds the whole sequence.
type MigrationLockPolicy struct {
	Wait     time.Duration
	Attempts int
}

// ErrMigrationLockBusy: every bounded attempt of one schema step found a
// table lock taken.
var ErrMigrationLockBusy = errors.New("a schema step could not take its table lock within storage.database.migration_lock_attempts attempts of migration_lock_timeout each; another session holds it (a long query or an open transaction): let it finish and start again, or raise the two settings")

func (p MigrationLockPolicy) normalized() MigrationLockPolicy {
	if p.Wait <= 0 {
		p.Wait = config.DefaultMigrationLockTimeout
	}
	if p.Attempts <= 0 {
		p.Attempts = config.DefaultMigrationLockAttempts
	}
	return p
}

// lockNotAvailable is SQLSTATE 55P03, what lock_timeout raises.
func lockNotAvailable(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "55P03"
}

// applyMigrationBounded applies one step in attempts bounded by the lock
// policy. A step is one transaction, so a refused attempt leaves nothing
// behind and the next one starts from the same state.
func applyMigrationBounded(ctx context.Context, conn *pgx.Conn, step schemaMigration, policy MigrationLockPolicy) error {
	policy = policy.normalized()
	for attempt := 1; ; attempt++ {
		err := applyMigrationWith(ctx, conn, step, policy.Wait)
		if err == nil || !lockNotAvailable(err) {
			return err
		}
		if attempt >= policy.Attempts {
			return fmt.Errorf("%w (step %d, %d attempts of %s): %w", ErrMigrationLockBusy, step.version, attempt, policy.Wait, err)
		}
		pause := min(time.Duration(attempt)*250*time.Millisecond, 2*time.Second)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

// errMigrationRecorded: the step's version was already recorded when its
// transaction began, so nothing was applied.
var errMigrationRecorded = errors.New("migration already recorded")

// applyMigrationWith applies one step in its own transaction; a positive
// lockWait becomes the transaction's lock_timeout.
func applyMigrationWith(ctx context.Context, conn *pgx.Conn, step schemaMigration, lockWait time.Duration) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := relaxStatementTimeout(ctx, tx); err != nil {
		return err
	}
	if lockWait > 0 {
		if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout=%d", max(lockWait.Milliseconds(), 1))); err != nil {
			return err
		}
	}
	// A step whose version is already recorded is not applied again, so a
	// second run of any step is a no-op whatever its own body checks (not
	// every step body returns early when its version is recorded).
	var done bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=$1)`, step.version).Scan(&done); err != nil {
		return err
	}
	if done {
		return errMigrationRecorded
	}
	if err := step.apply(ctx, tx); err != nil {
		return err
	}
	var recorded bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=$1)`, step.version).Scan(&recorded); err != nil {
		return err
	}
	if !recorded {
		return fmt.Errorf("migration did not record its canonical version")
	}
	return tx.Commit(ctx)
}

// Frozen accepted-base semantics for migration85, captured from
// config.RuntimeMutableFeature at b018827/f1407c1 (equivalent catalog). This is
// not a reconstruction of the original historical v85 release. New catalog
// additions must not retroactively rewrite this migration's data selection.
const migration85RuntimeMutableIDs = `
 a2a_agents
 access_group_management
 access_groups
 admin_model_editor
 alert_channel_management
 alert_channels
 analytics_comparison
 analytics_export
 analytics_rollup_reads
 analytics_rollups
 analytics_status_breakdown
 anthropic_messages
 api_access_catalog
 ask_ai
 audio_speech
 audio_transcriptions
 audit_explorer
 audit_export
 authenticated_provider_catalog
 auto_routing
 automatic_price_catalog
 batches
 boot_settings_view
 branding_management
 cache_backend_management
 catalog_onboarding
 chat_completions
 circuit_breaker
 console_branding
 containers
 conversations
 cost_adjustments
 cost_optimization
 decision_translation
 destination_limits
 distributed_exact_cache
 durable_usage
 embeddings
 end_user_budgets
 end_user_rate_limits
 end_user_tracking
 endpoint_catalog
 entitlement_management
 eval_capture
 evals
 evals_public_api
 exact_cache
 external_model_catalog
 fine_tuning
 gemini_generate_content
 guardrail_compliance
 guardrail_management
 guardrail_policies
 guardrails
 identity_details
 identity_inventory
 identity_management
 identity_ownership
 image_generation
 inference_retries
 key_deletion
 key_rotation
 latency_routing
 log_destinations
 manual_price_catalog
 mcp_catalog
 mcp_connect
 mcp_health_checks
 mcp_management
 mcp_registry
 mcp_team_credentials
 mcp_user_oauth
 metadata_retention
 model_info
 moderations
 ocr
 oidc_rp_logout
 openai_decisions
 openai_responses
 organization_management
 plan_entitlements
 playground
 playground_images
 playground_media
 playground_streaming
 preserve_chat_body
 price_book_management
 price_source_cost_map
 price_source_modelsdev
 prometheus_metrics
 prompt_entitlements
 prompt_management
 prompt_registry
 prompt_render
 prompt_scoped_read
 provider_catalog
 provider_management
 provider_model_discovery
 quota_embeddings
 quota_finance
 quota_management
 quota_media
 quota_native_protocols
 quota_streaming
 quota_video
 rate_limits
 rate_policy_management
 realtime
 realtime_client_secrets
 recycle_bin
 request_attempts
 request_log_columns
 request_log_export
 request_log_live_tail
 request_log_status_code
 request_logs
 request_timeout_header
 request_timing
 rerank
 resilience_management
 responses_lifecycle
 routing_strategies
 scim
 scim_groups
 semantic_cache
 semantic_fallbacks
 session_tracking
 skill_entitlements
 skill_management
 skill_registry
 stream_timeout_management
 stream_timeouts
 stream_usage
 systemone_decisions
 tag_routing
 team_deletion
 team_management
 usage_analytics
 usage_tag_defaults
 usage_tag_management
 usage_tags
 usage_valuation
 user_bulk_management
 user_invitations
 vector_stores
 video_generation
 weighted_routing
`

func migration85MutableFeature(id string) bool {
	for _, allowed := range strings.Fields(migration85RuntimeMutableIDs) {
		if id == allowed {
			return true
		}
	}
	return false
}
