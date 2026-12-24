package store

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The migration guard reads the SQL of every schema step and refuses work
// that holds a table's locks for a time that grows with the table, or that
// escapes the timeouts the runner sets. A step runs in one transaction under
// SET LOCAL lock_timeout (applyMigrationWith), so it cannot batch: work in a
// step is bounded only by the table it touches. The rules, on a table the
// step did not create itself:
//
//   - data-rewrite: UPDATE, DELETE, or INSERT ... SELECT that reads a table.
//   - table-rewrite: an ADD with a volatile default or a serial, identity
//     or stored generated column; ALTER COLUMN ... TYPE; SET LOGGED or
//     UNLOGGED; VACUUM FULL; CLUSTER. Each rewrites the whole table under
//     an ACCESS EXCLUSIVE lock. (SET DEFAULT and a stable default such as
//     now() rewrite nothing.)
//   - table-scan: ADD of a CHECK or FOREIGN KEY constraint without NOT
//     VALID, ADD COLUMN with a CHECK or REFERENCES written in it (which
//     cannot be NOT VALID), or SET NOT NULL: the whole table is read under
//     the lock, and a foreign key also locks the table it references.
//   - index-lock: CREATE INDEX, REINDEX, or an added UNIQUE, PRIMARY KEY or
//     EXCLUDE constraint, all of which build an index while writes wait. An
//     index on a table that already holds data is built CONCURRENTLY outside
//     the steps, as EnsurePromptIndexes and EnsureEvaluationIndexes do.
//   - timeouts: a step that sets lock_timeout or statement_timeout, or
//     RESET ALL, which the runner owns.
//
// A step may still do one of these when it says why it is bounded, in a
// comment inside the step function or on it:
//
//	// migration-guard:data-rewrite the table holds one row per team
//
// A marker that excuses nothing fails, so markers stay true. Steps up to
// migrationGuardGrandfatheredThrough were written before the guard; the
// ones with findings are listed with exactly what each does, and the list
// can only shrink.

// migrationGuardGrandfatheredThrough is the newest step when the guard was
// added. A later step is never grandfathered: it carries markers.
const migrationGuardGrandfatheredThrough = 410

// migrationGuardGrandfathered lists the steps written before the guard that
// it would refuse, with exactly the findings of each.
var migrationGuardGrandfathered = map[int][]string{
	2:   {"index-lock: CREATE INDEX ON gateway_usage_events"},
	3:   {"index-lock: CREATE INDEX ON gateway_usage_events"},
	11:  {"table-scan: ALTER TABLE gateway_console_users: ADD CHECK"},
	14:  {"table-scan: ALTER TABLE gateway_console_users: ADD CHECK"},
	16:  {"index-lock: CREATE INDEX ON gateway_control_audit", "index-lock: CREATE INDEX ON gateway_identity_audit"},
	17:  {"table-scan: ALTER TABLE gateway_console_users: ADD CHECK"},
	18:  {"table-scan: ALTER TABLE gateway_managed_keys: ADD COLUMN credential_version CHECK"},
	26:  {"index-lock: CREATE INDEX ON gateway_durable_usage"},
	28:  {"index-lock: CREATE INDEX ON gateway_durable_usage", "index-lock: CREATE INDEX ON gateway_usage_events", "table-scan: ALTER TABLE gateway_durable_usage: ADD COLUMN tags CHECK", "table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN tags CHECK"},
	30:  {"table-scan: ALTER TABLE gateway_quota_reservations: ADD CHECK", "table-scan: ALTER TABLE gateway_quota_reservations: ADD COLUMN alert_policies CHECK", "table-scan: ALTER TABLE gateway_quota_reservations: ADD COLUMN attribution CHECK"},
	32:  {"table-scan: ALTER TABLE gateway_quota_reservations: ADD COLUMN actual_measurement CHECK", "table-scan: ALTER TABLE gateway_quota_reservations: ADD COLUMN reserved_measurement CHECK"},
	35:  {"index-lock: CREATE INDEX ON gateway_managed_keys", "index-lock: CREATE INDEX ON gateway_usage_events", "table-scan: ALTER TABLE gateway_durable_usage: ADD COLUMN owner_kind CHECK", "table-scan: ALTER TABLE gateway_managed_keys: ADD CHECK", "table-scan: ALTER TABLE gateway_managed_keys: ADD COLUMN owner_kind CHECK", "table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN owner_kind CHECK"},
	37:  {"data-rewrite: UPDATE gateway_console_user_teams", "table-scan: ALTER TABLE gateway_console_user_teams: ADD COLUMN role CHECK"},
	40:  {"index-lock: CREATE INDEX ON gateway_usage_events", "table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN end_user CHECK", "table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN ttfb_ms CHECK"},
	43:  {"index-lock: CREATE INDEX ON gateway_usage_events", "table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN session_id CHECK"},
	47:  {"table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN attempts CHECK"},
	50:  {"data-rewrite: DELETE FROM gateway_usage_rollup_days"},
	51:  {"table-scan: ALTER TABLE gateway_quota_counters: ADD CHECK"},
	52:  {"table-scan: ALTER TABLE gateway_console_users: ADD COLUMN disabled_by CHECK"},
	53:  {"index-lock: CREATE INDEX ON gateway_teams", "table-scan: ALTER TABLE gateway_teams: ADD COLUMN organization_id REFERENCES gateway_organizations"},
	60:  {"index-lock: CREATE INDEX ON gateway_vector_documents", "table-scan: ALTER TABLE gateway_files: ADD CHECK"},
	66:  {"table-scan: ALTER TABLE gateway_files: ADD CHECK"},
	67:  {"index-lock: CREATE INDEX ON gateway_eval_scores"},
	69:  {"index-lock: CREATE INDEX ON gateway_eval_runs", "table-scan: ALTER TABLE gateway_eval_runs: ADD COLUMN description CHECK", "table-scan: ALTER TABLE gateway_eval_runs: ADD COLUMN origin CHECK"},
	71:  {"table-scan: ALTER TABLE gateway_eval_queue_items: ADD CHECK", "table-scan: ALTER TABLE gateway_eval_queues: ADD COLUMN description CHECK"},
	72:  {"index-lock: CREATE INDEX ON gateway_usage_events", "table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN auto_route CHECK", "table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN auto_route_baseline CHECK", "table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN avoided_input_tokens CHECK", "table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN avoided_output_tokens CHECK", "table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN cache_kind CHECK", "table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN cached_input_tokens CHECK"},
	73:  {"table-scan: ALTER TABLE gateway_teams: ADD COLUMN member_permissions CHECK"},
	76:  {"table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN rule CHECK"},
	77:  {"table-scan: ALTER TABLE gateway_eval_rules: ADD COLUMN filter CHECK"},
	79:  {"table-scan: ALTER TABLE gateway_eval_comments: ADD CHECK"},
	82:  {"table-scan: ALTER TABLE gateway_eval_scores: ADD CHECK"},
	85:  {"data-rewrite: DELETE FROM gateway_feature_overrides"},
	86:  {"index-lock: CREATE INDEX ON gateway_batches", "index-lock: CREATE INDEX ON gateway_eval_runs"},
	87:  {"data-rewrite: UPDATE gateway_eval_jobs", "index-lock: CREATE INDEX ON gateway_eval_jobs"},
	88:  {"index-lock: CREATE INDEX ON gateway_quota_counters", "index-lock: CREATE INDEX ON gateway_quota_reservations"},
	92:  {"table-scan: ALTER TABLE gateway_quota_reservations: ADD COLUMN overrun_alert CHECK", "table-scan: ALTER TABLE gateway_quota_state: ADD COLUMN settings_override CHECK"},
	94:  {"table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN timeout_kind CHECK"},
	101: {"table-scan: ALTER TABLE gateway_quota_reservations: ADD CHECK"},
	108: {"table-scan: ALTER TABLE gateway_console_users: ADD CHECK"},
	109: {"table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN requested_model CHECK"},
	110: {"table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN service_tier CHECK"},
	111: {"table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN error_code CHECK", "table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN guardrail_blocked CHECK"},
	113: {"table-scan: ALTER TABLE gateway_managed_keys: ADD COLUMN require_version CHECK", "table-scan: ALTER TABLE gateway_managed_keys: ADD COLUMN required_tags CHECK", "table-scan: ALTER TABLE gateway_teams: ADD COLUMN required_tags CHECK"},
	115: {"table-scan: ALTER TABLE gateway_federated_identities: ADD CHECK"},
	118: {"table-scan: ALTER TABLE gateway_managed_keys: ADD COLUMN allowed_source_cidrs CHECK", "table-scan: ALTER TABLE gateway_managed_keys: ADD COLUMN source_cidr_version CHECK"},
	120: {"data-rewrite: INSERT INTO gateway_quota_counters SELECT", "data-rewrite: UPDATE gateway_quota_reservations", "table-scan: ALTER TABLE gateway_quota_counters: ADD CHECK", "table-scan: ALTER TABLE gateway_quota_reservations: ADD CHECK"},
	121: {"data-rewrite: INSERT INTO gateway_quota_counters SELECT", "data-rewrite: UPDATE gateway_quota_reservations", "table-scan: ALTER TABLE gateway_quota_counters: ADD CHECK", "table-scan: ALTER TABLE gateway_quota_reservations: ADD CHECK"},
	122: {"table-scan: ALTER TABLE gateway_quota_reservations: ADD CHECK", "table-scan: ALTER TABLE gateway_quota_state: ADD COLUMN base_temporary_snapshot CHECK"},
	123: {"data-rewrite: INSERT INTO gateway_quota_counters SELECT", "data-rewrite: UPDATE gateway_quota_reservations", "table-scan: ALTER TABLE gateway_quota_reservations: ADD CHECK"},
	125: {"table-scan: ALTER TABLE gateway_managed_keys: ADD COLUMN tags CHECK", "table-scan: ALTER TABLE gateway_managed_keys: ADD COLUMN tags_version CHECK"},
	132: {"index-lock: CREATE INDEX ON gateway_control_audit", "index-lock: CREATE INDEX ON gateway_identity_audit"},
	133: {"index-lock: CREATE INDEX ON gateway_durable_usage"},
	136: {"table-scan: ALTER TABLE gateway_quota_reservations: ADD CHECK"},
	142: {"table-scan: ALTER TABLE gateway_mcp_managed_servers: ADD CHECK", "table-scan: ALTER TABLE gateway_mcp_managed_servers: ADD COLUMN kind CHECK"},
	144: {"index-lock: CREATE INDEX ON gateway_control_audit", "index-lock: CREATE INDEX ON gateway_identity_audit"},
	146: {"index-lock: CREATE INDEX ON gateway_content_captures"},
	147: {"table-scan: ALTER TABLE gateway_quota_reservations: ADD CHECK"},
	151: {"table-scan: ALTER TABLE gateway_mcp_tool_snapshots: ADD COLUMN request_id CHECK", "table-scan: ALTER TABLE gateway_mcp_tool_snapshots: ADD COLUMN source CHECK"},
	153: {"index-lock: CREATE INDEX ON gateway_mcp_managed_servers", "table-scan: ALTER TABLE gateway_mcp_ingress_sessions: ADD CHECK", "table-scan: ALTER TABLE gateway_mcp_managed_servers: ADD CHECK", "table-scan: ALTER TABLE gateway_mcp_managed_servers: ADD COLUMN submission_notes CHECK", "table-scan: ALTER TABLE gateway_mcp_managed_servers: ADD COLUMN submitted_team CHECK"},
	154: {"table-scan: ALTER TABLE gateway_mcp_user_tokens: ADD COLUMN resource CHECK"},
	158: {"table-scan: ALTER TABLE gateway_mcp_executions: ADD CHECK"},
	162: {"table-scan: ALTER TABLE gateway_customer_records: ADD COLUMN model_allowances CHECK", "table-scan: ALTER TABLE gateway_customer_records: ADD COLUMN tpd_limit CHECK", "table-scan: ALTER TABLE gateway_customer_records: ADD COLUMN tpm_limit CHECK"},
	164: {"index-lock: CREATE INDEX ON gateway_durable_usage", "index-lock: CREATE INDEX ON gateway_usage_events", "table-scan: ALTER TABLE gateway_end_user_deletions: ADD CHECK", "table-scan: ALTER TABLE gateway_end_user_deletions: ADD COLUMN customer_org CHECK", "table-scan: ALTER TABLE gateway_end_user_deletions: ADD COLUMN subject_kind CHECK"},
	166: {"index-lock: CREATE INDEX ON gateway_durable_usage", "index-lock: CREATE INDEX ON gateway_usage_events", "table-scan: ALTER TABLE gateway_durable_usage: ADD CHECK", "table-scan: ALTER TABLE gateway_durable_usage: ADD COLUMN charge_resolution CHECK", "table-scan: ALTER TABLE gateway_durable_usage: ADD COLUMN quota_reservation_id CHECK", "table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN quota_reservation_id CHECK"},
	168: {"table-scan: ALTER TABLE gateway_alert_channel_overrides: ADD CHECK"},
	170: {"table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN tag_sources CHECK"},
	171: {"table-scan: ALTER TABLE gateway_quota_video_jobs: ADD CHECK", "table-scan: ALTER TABLE gateway_quota_video_jobs: ADD COLUMN owner_id CHECK", "table-scan: ALTER TABLE gateway_quota_video_jobs: ADD COLUMN owner_kind CHECK"},
	172: {"index-lock: CREATE INDEX ON gateway_console_invitations", "table-scan: ALTER TABLE gateway_console_invitations: ADD COLUMN email CHECK", "table-scan: ALTER TABLE gateway_federated_identities: ADD COLUMN origin CHECK"},
	173: {"table-scan: ALTER TABLE gateway_console_user_teams: ADD COLUMN source CHECK"},
	174: {"index-lock: CREATE INDEX ON gateway_console_users", "table-scan: ALTER TABLE gateway_console_users: ADD CHECK", "table-scan: ALTER TABLE gateway_console_users: ADD COLUMN organization_id REFERENCES gateway_organizations"},
	175: {"data-rewrite: DELETE FROM gateway_console_user_teams", "data-rewrite: INSERT INTO gateway_identity_audit SELECT", "data-rewrite: UPDATE gateway_console_users", "index-lock: CREATE INDEX ON gateway_identity_audit", "table-scan: ALTER TABLE gateway_console_users: ADD CHECK", "table-scan: ALTER TABLE gateway_native_mfa_requirements: ADD CHECK"},
	176: {"index-lock: CREATE INDEX ON gateway_console_invitations", "table-scan: ALTER TABLE gateway_console_invitations: ADD COLUMN organization_id REFERENCES gateway_organizations", "table-scan: ALTER TABLE gateway_organizations: ADD COLUMN jit_email_domains CHECK"},
	177: {"index-lock: CREATE INDEX ON gateway_control_audit"},
	186: {"table-scan: ALTER TABLE gateway_managed_keys: ADD COLUMN disabled_scope CHECK", "table-scan: ALTER TABLE gateway_teams: ADD COLUMN disabled_scope CHECK"},
	188: {"table-scan: ALTER TABLE gateway_mcp_executions: ADD COLUMN protocol_version CHECK", "table-scan: ALTER TABLE gateway_mcp_executions: ADD COLUMN upstream_protocol_version CHECK"},
	189: {"table-scan: ALTER TABLE gateway_mcp_tool_snapshots: ADD CHECK"},
	191: {"index-lock: CREATE INDEX ON gateway_mcp_executions"},
	192: {"table-scan: ALTER TABLE gateway_mcp_executions: ADD CHECK"},
	195: {"data-rewrite: DELETE FROM gateway_feature_overrides", "data-rewrite: UPDATE gateway_feature_overrides"},
	196: {"data-rewrite: UPDATE gateway_entitlement_base_approval"},
	199: {"data-rewrite: INSERT INTO gateway_identity_audit SELECT", "data-rewrite: UPDATE gateway_eval_scores", "index-lock: ALTER TABLE gateway_eval_team_captures: ADD PRIMARY KEY", "index-lock: CREATE INDEX ON gateway_eval_team_captures", "table-scan: ALTER TABLE gateway_eval_scores: ADD COLUMN redacted_reason CHECK", "table-scan: ALTER TABLE gateway_eval_team_captures: ADD COLUMN content_context CHECK"},
	211: {"table-scan: ALTER TABLE gateway_eval_runs: ADD COLUMN organization_id CHECK"},
	213: {"data-rewrite: DELETE FROM gateway_usage_rollup_days", "index-lock: ALTER TABLE gateway_usage_rollups: ADD PRIMARY KEY"},
	235: {"table-scan: ALTER TABLE gateway_usage_rollup_rebuild: ADD COLUMN staged_hours CHECK"},
	236: {"table-scan: ALTER TABLE gateway_alerts: ADD COLUMN recorded_organization_id CHECK"},
	238: {"data-rewrite: UPDATE gateway_usage_rollup_rebuild"},
	240: {"data-rewrite: UPDATE gateway_eval_evaluators", "index-lock: CREATE INDEX ON gateway_eval_evaluators", "index-lock: CREATE INDEX ON gateway_eval_jobs", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN description CHECK", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN filter CHECK", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN managed_by CHECK", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN max_daily_cost_usd CHECK", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN max_tokens CHECK", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN paused_reason CHECK", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN runs_on CHECK", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN sample_rate CHECK", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN scope CHECK", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN session_idle_seconds CHECK", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN status CHECK", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN temperature CHECK", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN trace_idle_seconds CHECK", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN type CHECK", "table-scan: ALTER TABLE gateway_eval_jobs: ADD COLUMN kind CHECK", "table-scan: ALTER TABLE gateway_eval_jobs: ADD COLUMN outcome CHECK", "table-scan: ALTER TABLE gateway_eval_jobs: ADD COLUMN scope CHECK", "table-scan: ALTER TABLE gateway_eval_jobs: ADD COLUMN target CHECK"},
	250: {"index-lock: CREATE INDEX ON gateway_eval_queue_items", "table-scan: ALTER TABLE gateway_eval_queue_items: ADD CHECK", "table-scan: ALTER TABLE gateway_eval_queue_items: ADD COLUMN annotators_required CHECK", "table-scan: ALTER TABLE gateway_eval_queue_items: ADD COLUMN finals CHECK", "table-scan: ALTER TABLE gateway_eval_queue_items: ADD COLUMN source CHECK", "table-scan: ALTER TABLE gateway_eval_queues: ADD COLUMN annotators_per_item CHECK", "table-scan: ALTER TABLE gateway_eval_queues: ADD COLUMN instructions CHECK", "table-scan: ALTER TABLE gateway_eval_queues: ADD COLUMN lock_timeout_seconds CHECK", "table-scan: ALTER TABLE gateway_eval_queues: ADD COLUMN scope CHECK"},
	260: {"index-lock: CREATE INDEX ON gateway_eval_jobs", "table-scan: ALTER TABLE gateway_eval_evaluator_versions: ADD CHECK", "table-scan: ALTER TABLE gateway_eval_evaluators: ADD COLUMN code CHECK", "table-scan: ALTER TABLE gateway_eval_jobs: ADD COLUMN run_id CHECK"},
	280: {"data-rewrite: UPDATE gateway_session_summaries", "index-lock: CREATE INDEX ON gateway_session_summaries", "index-lock: CREATE INDEX ON gateway_trace_summaries"},
	285: {"index-lock: CREATE INDEX ON gateway_eval_run_items", "index-lock: CREATE INDEX ON gateway_eval_runs", "table-scan: ALTER TABLE gateway_eval_dataset_items: ADD COLUMN created_by CHECK", "table-scan: ALTER TABLE gateway_eval_dataset_items: ADD COLUMN source CHECK", "table-scan: ALTER TABLE gateway_eval_dataset_items: ADD COLUMN source_span_id CHECK", "table-scan: ALTER TABLE gateway_eval_dataset_items: ADD COLUMN source_trace_id CHECK", "table-scan: ALTER TABLE gateway_eval_run_items: ADD COLUMN span_id CHECK", "table-scan: ALTER TABLE gateway_eval_run_items: ADD COLUMN trace_id CHECK", "table-scan: ALTER TABLE gateway_eval_runs: ADD COLUMN suite_id CHECK"},
	286: {"index-lock: CREATE INDEX ON gateway_eval_runs", "table-scan: ALTER TABLE gateway_eval_runs: ADD COLUMN caller_traceparent CHECK"},
	287: {"table-scan: ALTER TABLE gateway_eval_run_items: ADD COLUMN session_id CHECK", "table-scan: ALTER TABLE gateway_eval_run_items: ADD COLUMN trial CHECK", "table-scan: ALTER TABLE gateway_eval_runs: ADD COLUMN remote_endpoint_id CHECK", "table-scan: ALTER TABLE gateway_eval_runs: ADD COLUMN run_token_hash CHECK", "table-scan: ALTER TABLE gateway_eval_runs: ADD COLUMN trials CHECK"},
	297: {"index-lock: ALTER TABLE gateway_spans_retained: ADD PRIMARY KEY"},
	300: {"table-scan: ALTER TABLE gateway_customer_override_requests: ADD COLUMN budget_period CHECK", "table-scan: ALTER TABLE gateway_customer_records: ADD COLUMN auto_registered CHECK", "table-scan: ALTER TABLE gateway_customer_records: ADD COLUMN budgets CHECK", "table-scan: ALTER TABLE gateway_customer_records: ADD COLUMN override_period CHECK"},
	305: {"index-lock: CREATE INDEX ON gateway_batches", "table-scan: ALTER TABLE gateway_batches: ADD COLUMN mode CHECK", "table-scan: ALTER TABLE gateway_batches: ADD COLUMN phase CHECK"},
	310: {"index-lock: CREATE INDEX ON gateway_eval_run_items", "index-lock: CREATE INDEX ON gateway_eval_runs"},
	325: {"index-lock: CREATE INDEX ON gateway_quota_reservations"},
	350: {"table-scan: ALTER TABLE gateway_managed_keys: ADD COLUMN stream_settle_on_disconnect CHECK", "table-scan: ALTER TABLE gateway_managed_keys: ADD COLUMN stream_settle_version CHECK"},
	355: {"table-scan: ALTER TABLE gateway_quota_reservations: ADD COLUMN part_rates CHECK", "table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN model_parts CHECK"},
	360: {"table-scan: ALTER TABLE gateway_agent_runs: ADD COLUMN counted_request_ids CHECK"},
	390: {"table-scan: ALTER TABLE gateway_usage_events: ADD COLUMN client CHECK"},
	395: {"data-rewrite: DELETE FROM gateway_usage_rollup_days", "data-rewrite: DELETE FROM gateway_usage_rollup_stage", "data-rewrite: INSERT INTO gateway_usage_rollup_rebuild SELECT", "data-rewrite: UPDATE gateway_usage_rollup_rebuild"},
	400: {"data-rewrite: UPDATE gateway_eval_jobs"},
	410: {"table-scan: ALTER TABLE gateway_audit_chain_head: ADD COLUMN domain_cutover_seq CHECK", "table-scan: ALTER TABLE gateway_audit_chain_head: ADD COLUMN domain_version CHECK", "table-scan: ALTER TABLE gateway_mcp_execution_chain_head: ADD COLUMN domain_cutover_seq CHECK", "table-scan: ALTER TABLE gateway_mcp_execution_chain_head: ADD COLUMN domain_version CHECK"},
}

var migrationGuardRules = []string{"data-rewrite", "index-lock", "table-rewrite", "table-scan", "timeouts"}

type migrationStepAudit struct {
	// findings maps a rule to what broke it ("UPDATE gateway_usage_events").
	findings map[string][]string
	// markers maps a rule to the reason the step gives.
	markers map[string]string
}

var (
	migrationGuardMarker = regexp.MustCompile(`migration-guard:([a-z-]+)\s*(.*)`)
	sqlLineComment       = regexp.MustCompile(`--[^\n]*`)
	sqlBlockComment      = regexp.MustCompile(`(?s)/\*.*?\*/`)
	sqlDollarTag         = regexp.MustCompile(`\$([A-Za-z_][A-Za-z_0-9]*)?\$`)
	sqlFunctionHeader    = regexp.MustCompile(`(?is)\bCREATE\s+(?:OR\s+REPLACE\s+)?(?:FUNCTION|PROCEDURE)\s+([A-Za-z_][\w.]*)\s*\([^;]*$`)
	sqlCreateTable       = regexp.MustCompile(`(?i)\bCREATE\s+(?:UNLOGGED\s+|TEMP(?:ORARY)?\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(\S+?)\s*\(`)
	sqlUpdate            = regexp.MustCompile(`(?i)(\b(?:DO|FOR)\s+)?\bUPDATE\s+(?:ONLY\s+)?(\S+)(?:\s+(?:AS\s+)?[A-Za-z_]\w*)?\s+SET\b`)
	sqlDelete            = regexp.MustCompile(`(?i)\bDELETE\s+FROM\s+(?:ONLY\s+)?(\S+)`)
	sqlInsertTarget      = regexp.MustCompile(`(?i)\bINSERT\s+INTO\s+(\S+?)(?:\s|\()`)
	sqlWord              = regexp.MustCompile(`\(|\)|[A-Za-z_]+`)
	sqlAlterTable        = regexp.MustCompile(`(?i)\bALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?(\S+)`)
	sqlRewriteAdd        = regexp.MustCompile(`(?is)^\s*ADD\b.*?(\bDEFAULT\b.*?\b(?:clock_timestamp|random|gen_random_uuid|gen_random_bytes|uuid_generate_v[14]|nextval|timeofday)\s*\(|\b(?:SMALL|BIG)?SERIAL\b|\bAS\s+IDENTITY\b|\bGENERATED\s+ALWAYS\s+AS\b.*\bSTORED\b)`)
	sqlRewriteAlter      = regexp.MustCompile(`(?i)^\s*(?:ALTER\s+(?:COLUMN\s+)?\S+\s+(?:SET\s+DATA\s+)?TYPE\b|SET\s+(?:UN)?LOGGED\b)`)
	sqlAddConstraint     = regexp.MustCompile(`(?is)^\s*ADD\s+(?:CONSTRAINT\s+\S+\s+)?(CHECK|FOREIGN\s+KEY|UNIQUE|PRIMARY\s+KEY|EXCLUDE)\b`)
	sqlAddColumnCheck    = regexp.MustCompile(`(?is)^\s*ADD\s+(?:COLUMN\s+)?(?:IF\s+NOT\s+EXISTS\s+)?("?[A-Za-z_]\w*"?)\s.*\bCHECK\s*\(`)
	sqlAddColumnRefs     = regexp.MustCompile(`(?is)^\s*ADD\s+(?:COLUMN\s+)?(?:IF\s+NOT\s+EXISTS\s+)?("?[A-Za-z_]\w*"?)\s.*\bREFERENCES\s+([^\s(]+)`)
	sqlNotValid          = regexp.MustCompile(`(?i)\bNOT\s+VALID\b`)
	sqlUsingIndex        = regexp.MustCompile(`(?i)\bUSING\s+INDEX\s+[A-Za-z_"]`)
	sqlSetNotNull        = regexp.MustCompile(`(?i)^\s*ALTER\s+(?:COLUMN\s+)?\S+\s+SET\s+NOT\s+NULL\b`)
	sqlRewriteCommand    = regexp.MustCompile(`(?i)\bVACUUM\s+(?:\(\s*)?FULL\b|^\s*CLUSTER\b`)
	sqlReindex           = regexp.MustCompile(`(?i)\bREINDEX\s+(?:\([^)]*\)\s*)?(?:TABLE|INDEX|SCHEMA|DATABASE)\s+(CONCURRENTLY\s+)?(\S+)`)
	sqlCreateIndex       = regexp.MustCompile(`(?i)\bCREATE\s+(?:UNIQUE\s+)?INDEX\s+(CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?(?:\S+\s+)?ON\s+(?:ONLY\s+)?(\S+?)(?:\s|\()`)
	sqlTimeouts          = regexp.MustCompile(`(?i)\b(?:lock_timeout|statement_timeout)\b|\bRESET\s+ALL\b`)
)

// TestMigrationGuard audits every step of schemaMigrations(), after proving
// the guard on planted steps.
func TestMigrationGuard(t *testing.T) {
	t.Run("planted steps", migrationGuardCatchesPlantedSteps)
	steps := map[int]string{}
	for _, step := range schemaMigrations() {
		name := runtime.FuncForPC(reflect.ValueOf(step.apply).Pointer()).Name()
		name = name[strings.LastIndex(name, ".")+1:]
		if !strings.HasPrefix(name, "migrate") {
			t.Fatalf("step %d is %q, not a named function: the guard cannot read its SQL", step.version, name)
		}
		steps[step.version] = name
	}
	audits, err := auditMigrationSteps(".", steps)
	if err != nil {
		t.Fatal(err)
	}
	// The SQL the guard reads must be the SQL the steps run.
	if !slices.Contains(audits[1].created, "gateway_usage_events") {
		t.Fatal("the guard read no CREATE TABLE in step 1: the SQL extraction is broken")
	}
	for _, v := range migrationGuardViolations(audits, migrationGuardGrandfathered, migrationGuardGrandfatheredThrough) {
		t.Error(v)
	}
	// The runner's own bound: a zero or negative setting still waits a
	// finite time per attempt.
	if p := (MigrationLockPolicy{}).normalized(); p.Wait <= 0 || p.Attempts <= 0 {
		t.Fatalf("an unset lock policy normalizes to %+v: every step must run under a lock_timeout", p)
	}
}

type migrationStepSQL struct {
	migrationStepAudit
	created []string
}

// auditMigrationSteps parses the package's non-test Go files in dir and
// audits the SQL of each step function (version -> function name): every
// string the function holds, the package-level strings it names and the
// package functions it calls or names, followed transitively. Methods are
// not followed: a step is a function of a transaction.
func auditMigrationSteps(dir string, steps map[int]string) (map[int]migrationStepSQL, error) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	funcs := map[string][]*ast.FuncDecl{}
	values := map[string][]ast.Expr{}
	var files []*ast.File
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					funcs[d.Name.Name] = append(funcs[d.Name.Name], d)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						for i, name := range vs.Names {
							if i < len(vs.Values) {
								values[name.Name] = append(values[name.Name], vs.Values[i])
							}
						}
					}
				}
			}
		}
	}
	// A package constant or variable that is one string reads as its text
	// inside a + chain.
	constant := func(name string) (string, bool) {
		if exprs := values[name]; len(exprs) == 1 {
			if s, ok := renderSQL(exprs[0], nil); ok {
				return s, true
			}
		}
		return "", false
	}
	out := map[int]migrationStepSQL{}
	for version, name := range steps {
		decls := funcs[name]
		if len(decls) == 0 {
			return nil, fmt.Errorf("step %d: function %s not found in %s", version, name, dir)
		}
		var texts []string
		seen := map[string]bool{}
		var walk func(ast.Node)
		walk = func(n ast.Node) {
			ast.Inspect(n, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BinaryExpr:
					// The joined chain, and then its parts: an identifier in
					// it may name a function or a constant to follow.
					if n.Op == token.ADD {
						if s, ok := renderSQL(n, constant); ok {
							texts = append(texts, s)
						}
					}
				case *ast.BasicLit:
					if n.Kind == token.STRING {
						if s, err := strconv.Unquote(n.Value); err == nil {
							texts = append(texts, s)
						}
					}
				case *ast.Ident:
					if seen[n.Name] {
						return true
					}
					if exprs, ok := values[n.Name]; ok {
						seen[n.Name] = true
						for _, e := range exprs {
							walk(e)
						}
					}
					if ds, ok := funcs[n.Name]; ok {
						seen[n.Name] = true
						for _, d := range ds {
							walk(d.Body)
						}
					}
				}
				return true
			})
		}
		seen[name] = true
		audit := migrationStepSQL{migrationStepAudit: migrationStepAudit{findings: map[string][]string{}, markers: map[string]string{}}}
		for _, d := range decls {
			walk(d.Body)
			for _, f := range files {
				for _, group := range f.Comments {
					if group.Pos() < d.Pos() && (d.Doc == nil || group != d.Doc) || group.End() > d.End() {
						continue
					}
					for _, c := range group.List {
						if m := migrationGuardMarker.FindStringSubmatch(c.Text); m != nil {
							audit.markers[m[1]] = strings.TrimSpace(m[2])
						}
					}
				}
			}
		}
		auditSQL(strings.Join(texts, ";\n"), &audit)
		out[version] = audit
	}
	return out, nil
}

// renderSQL renders a + chain of strings, reading named constants through
// constant (when not nil) and any other part as "?", so
// `"UPDATE " + table + " SET"` reads as "UPDATE ? SET".
func renderSQL(e ast.Expr, constant func(string) (string, bool)) (string, bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			return s, err == nil
		}
	case *ast.Ident:
		if constant != nil {
			if s, ok := constant(e.Name); ok {
				return s, true
			}
		}
	case *ast.ParenExpr:
		return renderSQL(e.X, constant)
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			l, lok := renderSQL(e.X, constant)
			r, rok := renderSQL(e.Y, constant)
			return l + r, lok || rok
		}
	}
	return "?", false
}

// executedSQL drops comments and the bodies of functions and procedures a
// step only defines. A DO block's body runs, so it stays, and so does the
// body of a function the step calls after defining it.
func executedSQL(sql string) string {
	sql = sqlBlockComment.ReplaceAllString(sqlLineComment.ReplaceAllString(sql, ""), " ")
	var b strings.Builder
	bodies := map[string]string{}
	for {
		open := sqlDollarTag.FindStringIndex(sql)
		if open == nil {
			b.WriteString(sql)
			break
		}
		tag := sql[open[0]:open[1]]
		end := strings.Index(sql[open[1]:], tag)
		if end < 0 {
			// Unterminated: keep everything, so nothing is hidden.
			b.WriteString(sql)
			break
		}
		body := sql[open[1] : open[1]+end]
		before := sql[:open[0]]
		b.WriteString(before)
		if strings.HasSuffix(strings.ToUpper(strings.TrimSpace(before)), "DO") {
			b.WriteString(" " + body + " ")
		} else if m := sqlFunctionHeader.FindStringSubmatch(before); m != nil {
			bodies[strings.ToLower(m[1])] += body + ";\n"
		}
		sql = sql[open[1]+end+len(tag):]
	}
	text := b.String()
	for name, body := range bodies {
		calls := regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(name)+`\s*\(`).FindAllStringIndex(text, -1)
		headers := regexp.MustCompile(`(?i)\b(?:FUNCTION|PROCEDURE)\s+`+regexp.QuoteMeta(name)+`\s*\(`).FindAllStringIndex(text, -1)
		if len(calls) > len(headers) {
			text += ";\n" + body
		}
	}
	return text
}

func sqlTableName(s string) string {
	s = strings.ToLower(strings.Trim(s, `"(;,`))
	if i := strings.LastIndex(s, "."); i >= 0 {
		s = s[i+1:]
	}
	return strings.Trim(s, `"`)
}

// sqlActions splits the actions of an ALTER TABLE at its top-level commas.
func sqlActions(s string) []string {
	var out []string
	depth, start := 0, 0
	for i, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

// selectReadsTable reports whether the first SELECT in s, at its own
// nesting level, has a FROM: INSERT ... SELECT 1 WHERE NOT EXISTS (...)
// writes one row; INSERT ... SELECT ... FROM t copies a table.
func selectReadsTable(s string) bool {
	// The column list after the target closes first, so depth may start
	// below zero; selected says a SELECT was seen, at depth level.
	depth, level, selected := 0, 0, false
	for _, w := range sqlWord.FindAllString(s, -1) {
		switch strings.ToUpper(w) {
		case "(":
			depth++
		case ")":
			depth--
			if selected && depth < level {
				return false
			}
		case "SELECT":
			if !selected {
				selected, level = true, depth
			}
		case "FROM":
			if selected && depth == level {
				return true
			}
		case "VALUES":
			if !selected {
				return false
			}
		}
	}
	return false
}

func auditSQL(sql string, audit *migrationStepSQL) {
	sql = executedSQL(sql)
	created := map[string]bool{"gateway_schema_migrations": true}
	for _, m := range sqlCreateTable.FindAllStringSubmatch(sql, -1) {
		// A name built at run time ("?", "%s") is never known to be new.
		if name := sqlTableName(m[1]); !strings.ContainsAny(name, "?%") {
			created[name] = true
			audit.created = append(audit.created, name)
		}
	}
	add := func(rule, what string) {
		if !slices.Contains(audit.findings[rule], what) {
			audit.findings[rule] = append(audit.findings[rule], what)
		}
	}
	for _, stmt := range strings.Split(sql, ";") {
		for _, m := range sqlUpdate.FindAllStringSubmatch(stmt, -1) {
			if m[1] == "" && !created[sqlTableName(m[2])] {
				add("data-rewrite", "UPDATE "+sqlTableName(m[2]))
			}
		}
		for _, m := range sqlDelete.FindAllStringSubmatch(stmt, -1) {
			if !created[sqlTableName(m[1])] {
				add("data-rewrite", "DELETE FROM "+sqlTableName(m[1]))
			}
		}
		if m := sqlInsertTarget.FindStringSubmatchIndex(stmt); m != nil {
			target := sqlTableName(stmt[m[2]:m[3]])
			if !created[target] && selectReadsTable(stmt[m[1]:]) {
				add("data-rewrite", "INSERT INTO "+target+" SELECT")
			}
		}
		alters := sqlAlterTable.FindAllStringSubmatchIndex(stmt, -1)
		for i, m := range alters {
			table := sqlTableName(stmt[m[2]:m[3]])
			if created[table] {
				continue
			}
			end := len(stmt)
			if i+1 < len(alters) {
				end = alters[i+1][0]
			}
			for _, action := range sqlActions(stmt[m[1]:end]) {
				label := "ALTER TABLE " + table + ": "
				if a := sqlRewriteAlter.FindString(action); a != "" {
					add("table-rewrite", label+strings.Join(strings.Fields(a), " "))
				}
				if sub := sqlRewriteAdd.FindStringSubmatch(action); sub != nil {
					add("table-rewrite", label+strings.Join(strings.Fields(sub[1]), " "))
				}
				if a := sqlSetNotNull.FindString(action); a != "" {
					add("table-scan", label+strings.Join(strings.Fields(a), " "))
				}
				if sub := sqlAddColumnCheck.FindStringSubmatch(action); sub != nil && sqlAddConstraint.FindString(action) == "" {
					add("table-scan", label+"ADD COLUMN "+strings.ToLower(strings.Trim(sub[1], `"`))+" CHECK")
				}
				if sub := sqlAddColumnRefs.FindStringSubmatch(action); sub != nil && sqlAddConstraint.FindString(action) == "" {
					add("table-scan", label+"ADD COLUMN "+strings.ToLower(strings.Trim(sub[1], `"`))+" REFERENCES "+sqlTableName(sub[2]))
				}
				if sub := sqlAddConstraint.FindStringSubmatch(action); sub != nil {
					kind := strings.ToUpper(strings.Join(strings.Fields(sub[1]), " "))
					switch {
					case (kind == "CHECK" || kind == "FOREIGN KEY") && !sqlNotValid.MatchString(action):
						add("table-scan", label+"ADD "+kind)
					case (kind == "UNIQUE" || kind == "PRIMARY KEY" || kind == "EXCLUDE") && !sqlUsingIndex.MatchString(action):
						add("index-lock", label+"ADD "+kind)
					}
				}
			}
		}
		if a := sqlRewriteCommand.FindString(stmt); a != "" {
			add("table-rewrite", strings.Join(strings.Fields(a), " "))
		}
		for _, m := range sqlCreateIndex.FindAllStringSubmatch(stmt, -1) {
			if m[1] == "" && !created[sqlTableName(m[2])] {
				add("index-lock", "CREATE INDEX ON "+sqlTableName(m[2]))
			}
		}
		for _, m := range sqlReindex.FindAllStringSubmatch(stmt, -1) {
			if m[1] == "" {
				add("index-lock", "REINDEX "+sqlTableName(m[2]))
			}
		}
		if sqlTimeouts.MatchString(stmt) {
			add("timeouts", strings.Join(strings.Fields(stmt), " "))
		}
	}
	for _, list := range audit.findings {
		slices.Sort(list)
	}
}

// migrationGuardViolations lists, sorted, every finding that is neither
// excused by a reasoned marker nor grandfathered, every marker that excuses
// nothing or gives no reason, and every grandfathered entry that no longer
// matches its step's findings exactly ("rule: what").
func migrationGuardViolations(audits map[int]migrationStepSQL, grandfathered map[int][]string, through int) []string {
	var out []string
	for version, audit := range audits {
		listed := grandfathered[version]
		var unexcused []string
		for rule, what := range audit.findings {
			reason, marked := audit.markers[rule]
			if marked && len(strings.Fields(reason)) < 3 {
				out = append(out, fmt.Sprintf("migration %d: the migration-guard:%s marker needs a reason of at least three words", version, rule))
			}
			if marked {
				continue
			}
			for _, w := range what {
				finding := rule + ": " + w
				unexcused = append(unexcused, finding)
				if !slices.Contains(listed, finding) {
					out = append(out, fmt.Sprintf("migration %d: %s; make it bounded or add `// migration-guard:%s <why it is bounded>` to the step", version, finding, rule))
				}
			}
		}
		for _, finding := range listed {
			if !slices.Contains(unexcused, finding) {
				out = append(out, fmt.Sprintf("migration %d is grandfathered for %q, which it no longer does: delete that line", version, finding))
			}
		}
		for rule := range audit.markers {
			if !slices.Contains(migrationGuardRules, rule) {
				out = append(out, fmt.Sprintf("migration %d: unknown marker migration-guard:%s (rules: %s)", version, rule, strings.Join(migrationGuardRules, ", ")))
			} else if len(audit.findings[rule]) == 0 {
				out = append(out, fmt.Sprintf("migration %d: the migration-guard:%s marker excuses nothing: delete it", version, rule))
			}
		}
	}
	for version := range grandfathered {
		if version > through {
			out = append(out, fmt.Sprintf("migration %d is grandfathered but newer than %d: a new step carries markers instead", version, through))
		}
		if _, ok := audits[version]; !ok {
			out = append(out, fmt.Sprintf("migration %d is grandfathered but is not a step", version))
		}
	}
	slices.Sort(out)
	return out
}

// migrationGuardCatchesPlantedSteps plants steps that break each rule,
// and steps that only look like they do, in a scratch package, and checks
// the exact violations, markers and grandfathered entries included.
func migrationGuardCatchesPlantedSteps(t *testing.T) {
	dir := t.TempDir()
	q := func(sql string) string { return "_, err := tx.Exec(ctx, `" + sql + "`)\n\treturn err" }
	step := func(name, body string) string {
		return "func " + name + "(ctx context.Context, tx pgx.Tx) error {\n\t" + body + "\n}\n\n"
	}
	src := "package store\n\n" +
		"const backfillSQL = \"INSERT INTO gateway_usage_tags(tag) SELECT DISTINCT tag FROM gateway_usage_events\"\n\n" +
		"const lowerModels = \"UPDATE gateway_usage_events SET model=lower(model)\"\n\n" +
		step("migrateUpdate", q(`UPDATE gateway_usage_events u SET model=lower(model) WHERE true`)) +
		step("migrateDeleteAndCopy", q(`DELETE FROM ONLY public.gateway_spans WHERE ended_at IS NULL; INSERT INTO gateway_rollups (day) SELECT date_trunc('day', occurred_at) FROM gateway_usage_events`)) +
		step("migrateRewrite", q(`ALTER TABLE gateway_keys ADD COLUMN token UUID NOT NULL DEFAULT gen_random_uuid(), ADD COLUMN salt BYTEA DEFAULT gen_random_bytes(16); ALTER TABLE gateway_teams ALTER COLUMN budget TYPE NUMERIC`)) +
		step("migrateIndex", q(`CREATE UNIQUE INDEX IF NOT EXISTS gateway_x_idx ON gateway_usage_events(request_id); REINDEX TABLE gateway_spans; ALTER TABLE gateway_keys ADD CONSTRAINT k UNIQUE (hash), ADD PRIMARY KEY (id)`)) +
		step("migrateScan", q(`ALTER TABLE gateway_keys ADD CONSTRAINT c CHECK (spent >= 0), ADD FOREIGN KEY (team) REFERENCES gateway_teams(id), ALTER COLUMN team SET NOT NULL, ADD COLUMN IF NOT EXISTS limit_usd NUMERIC CHECK(limit_usd IS NULL OR limit_usd >= 0), ADD COLUMN owner TEXT REFERENCES gateway_teams (id) ON DELETE SET NULL`)) +
		step("migrateTimeouts", q(`SET LOCAL lock_timeout=0; SET LOCAL statement_timeout=0; RESET ALL`)) +
		step("migrateBuiltSQL", "table := \"gateway_keys\"\n\tif _, err := tx.Exec(ctx, \"UPDATE \"+table+\" SET spent=0\"); err != nil {\n\t\treturn err\n\t}\n\tif _, err := tx.Exec(ctx, \"-- lower case\\n\"+lowerModels); err != nil {\n\t\treturn err\n\t}\n\treturn backfill(ctx, tx)") +
		step("backfill", "_, err := tx.Exec(ctx, backfillSQL)\n\treturn err") +
		step("migrateDynamic", q(`DO $$ BEGIN EXECUTE format('UPDATE %I SET x=1', 'gateway_keys'); IF true THEN ALTER TABLE gateway_spans ALTER COLUMN tokens TYPE BIGINT; END IF; END $$; /* widen */ ALTER TABLE gateway_teams ALTER COLUMN spent TYPE NUMERIC`)) +
		step("migrateCalledFunction", q(`CREATE FUNCTION gateway_fix() RETURNS void LANGUAGE sql AS $f$ DELETE FROM gateway_usage_events WHERE status=0 $f$; SELECT gateway_fix()`)) +
		step("migrateBuiltTable", "t := \"gateway_scratch\"\n\t_, err := tx.Exec(ctx, \"CREATE TABLE \"+t+\" (id INT); CREATE INDEX x ON \"+t+\"(id)\")\n\treturn err") +
		"// Nothing here holds an existing table's locks for a time that grows with it.\n" +
		step("migrateClean", q(`CREATE TABLE IF NOT EXISTS gateway_new (id TEXT PRIMARY KEY, at TIMESTAMPTZ);
CREATE INDEX gateway_new_at ON gateway_new(at);
UPDATE gateway_new SET at=now();
INSERT INTO gateway_new(id) SELECT id FROM gateway_keys;
ALTER TABLE gateway_new ADD CONSTRAINT n CHECK (id <> ''), ALTER COLUMN at SET NOT NULL, ADD COLUMN n INT CHECK (n > 0), ADD COLUMN team TEXT REFERENCES gateway_teams(id);
CREATE FUNCTION gateway_touch() RETURNS trigger LANGUAGE plpgsql AS $f$ BEGIN UPDATE gateway_keys SET touched=now(); DELETE FROM gateway_teams; RETURN NEW; END $f$;
INSERT INTO gateway_state(id) VALUES(1) ON CONFLICT (id) DO UPDATE SET id=excluded.id;
INSERT INTO gateway_settings(id) SELECT 1 WHERE NOT EXISTS (SELECT 1 FROM gateway_settings WHERE id=1);
SELECT id FROM gateway_keys FOR UPDATE;
ALTER TABLE gateway_keys ADD COLUMN seen TIMESTAMPTZ NOT NULL DEFAULT now(), ALTER COLUMN id SET DEFAULT gen_random_uuid()::text;
ALTER TABLE gateway_keys ADD CONSTRAINT v CHECK (spent >= 0) NOT VALID, ADD CONSTRAINT u UNIQUE USING INDEX gateway_keys_u;
CREATE INDEX CONCURRENTLY gateway_keys_seen ON gateway_keys(seen);
-- UPDATE gateway_keys SET x=1 in a comment
INSERT INTO gateway_schema_migrations(version) VALUES(510)`)) +
		"// migration-guard:data-rewrite gateway_teams holds one row per team, a few hundred at most\n" +
		step("migrateMarked", q(`UPDATE gateway_teams SET budget=0`)) +
		step("migrateShortReason", "// migration-guard:data-rewrite small\n\t"+q(`DELETE FROM gateway_teams`)) +
		step("migrateStaleMarker", "// migration-guard:index-lock the table is tiny, built in a blink\n\t"+q(`ALTER TABLE gateway_keys ADD COLUMN note TEXT`)) +
		step("migrateUnknownMarker", "// migration-guard:everything because I said so today\n\t"+q(`SELECT 1`))
	if err := os.WriteFile(filepath.Join(dir, "steps.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	steps := map[int]string{
		501: "migrateUpdate", 502: "migrateDeleteAndCopy", 503: "migrateRewrite", 504: "migrateIndex",
		505: "migrateScan", 506: "migrateTimeouts", 507: "migrateBuiltSQL", 508: "migrateDynamic",
		509: "migrateCalledFunction", 510: "migrateClean", 511: "migrateMarked", 512: "migrateShortReason",
		513: "migrateStaleMarker", 514: "migrateUnknownMarker", 515: "migrateBuiltTable",
		// Grandfathered: exactly right, a finding the entry lacks, an entry
		// the step no longer does.
		520: "migrateUpdate", 521: "migrateDeleteAndCopy", 522: "migrateClean",
	}
	audits, err := auditMigrationSteps(dir, steps)
	if err != nil {
		t.Fatal(err)
	}
	grandfathered := map[int][]string{
		520: {"data-rewrite: UPDATE gateway_usage_events"},
		521: {"data-rewrite: DELETE FROM gateway_spans"},
		522: {"data-rewrite: UPDATE gateway_new"},
		540: {"data-rewrite: UPDATE gateway_keys"},
	}
	got := migrationGuardViolations(audits, grandfathered, 530)
	want := []string{
		"migration 501: data-rewrite: UPDATE gateway_usage_events;",
		"migration 502: data-rewrite: DELETE FROM gateway_spans;",
		"migration 502: data-rewrite: INSERT INTO gateway_rollups SELECT;",
		"migration 503: table-rewrite: ALTER TABLE gateway_keys: DEFAULT gen_random_bytes(;",
		"migration 503: table-rewrite: ALTER TABLE gateway_keys: DEFAULT gen_random_uuid(;",
		"migration 503: table-rewrite: ALTER TABLE gateway_teams: ALTER COLUMN budget TYPE;",
		"migration 504: index-lock: ALTER TABLE gateway_keys: ADD PRIMARY KEY;",
		"migration 504: index-lock: ALTER TABLE gateway_keys: ADD UNIQUE;",
		"migration 504: index-lock: CREATE INDEX ON gateway_usage_events;",
		"migration 504: index-lock: REINDEX gateway_spans;",
		"migration 505: table-scan: ALTER TABLE gateway_keys: ADD CHECK;",
		"migration 505: table-scan: ALTER TABLE gateway_keys: ADD COLUMN limit_usd CHECK;",
		"migration 505: table-scan: ALTER TABLE gateway_keys: ADD COLUMN owner REFERENCES gateway_teams;",
		"migration 505: table-scan: ALTER TABLE gateway_keys: ADD FOREIGN KEY;",
		"migration 505: table-scan: ALTER TABLE gateway_keys: ALTER COLUMN team SET NOT NULL;",
		"migration 506: timeouts: RESET ALL;",
		"migration 506: timeouts: SET LOCAL lock_timeout=0;",
		"migration 506: timeouts: SET LOCAL statement_timeout=0;",
		"migration 507: data-rewrite: INSERT INTO gateway_usage_tags SELECT;",
		"migration 507: data-rewrite: UPDATE ?;",
		"migration 507: data-rewrite: UPDATE gateway_usage_events;",
		"migration 508: data-rewrite: UPDATE %i;",
		"migration 508: table-rewrite: ALTER TABLE gateway_spans: ALTER COLUMN tokens TYPE;",
		"migration 508: table-rewrite: ALTER TABLE gateway_teams: ALTER COLUMN spent TYPE;",
		"migration 509: data-rewrite: DELETE FROM gateway_usage_events;",
		"migration 512: the migration-guard:data-rewrite marker needs a reason",
		"migration 513: the migration-guard:index-lock marker excuses nothing",
		"migration 514: unknown marker migration-guard:everything",
		"migration 515: index-lock: CREATE INDEX ON ?;",
		"migration 521: data-rewrite: INSERT INTO gateway_rollups SELECT;",
		"migration 522 is grandfathered for \"data-rewrite: UPDATE gateway_new\", which it no longer does",
		"migration 540 is grandfathered but is not a step",
		"migration 540 is grandfathered but newer than 530",
	}
	if len(got) != len(want) {
		t.Fatalf("violations:\n%s\nwant %d", strings.Join(got, "\n"), len(want))
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("violation %d = %q\nwant prefix %q", i, got[i], want[i])
		}
	}
	// The clean step read every statement it holds, so its silence is not
	// a parse that saw nothing.
	if created := audits[510].created; !slices.Equal(created, []string{"gateway_new"}) {
		t.Fatalf("clean step created %v", created)
	}
}
