package eehooks

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// EvalsHost is what the gateway gives the evaluation module (ee/evals):
// experiments, evaluators, judges, live evaluation and review. The module
// is itself the host of the evaluation modules built on it (EvalHost,
// ReviewHost, SimulationHost, EvalCommentsHost): it answers what is its
// own and passes on the core's share, listed last here.
type EvalsHost interface {
	// ModuleState is the state a module keeps on this gateway between
	// requests, by module name, made at its first use.
	ModuleState(name string, make func() any) any
	AdmittedFeature(ctx context.Context, team string, flag string) (bool, bool)
	AliasRateKnown(ctx context.Context, c *config.Config, alias string) bool
	AliasTokenRate(ctx context.Context, c *config.Config, alias string, inputTokens int64) (float64, float64, bool)
	AnalyticsStore() *clickhousestore.Store
	AuditEvaluationRead(ctx context.Context, actor string, requestID string, c store.Capture, view string) error
	// AwaitUsageRetries waits until no usage write of the requests is
	// queued for a retry, or ctx ends; true when none is.
	AwaitUsageRetries(ctx context.Context, requestIDs []string) bool
	Base() *config.Config
	BeginBackground() func()
	CallerFor(w http.ResponseWriter, r *http.Request, scope string) *config.Key
	CancelLocalWork(id string)
	CapturePolicyMoved(w http.ResponseWriter)
	Config(r *http.Request) *config.Config
	ConsoleRoleEnabled(c *config.Config, role string) bool
	ContentAccessFor(c *config.Config, session consolesession.Session, grant *store.ContentReader, team string) consolesession.ContentAccess
	ContentGrant(ctx context.Context, session consolesession.Session) (*store.ContentReader, error)
	CustomRoleContext(ctx context.Context) context.Context
	DecodeEvalBody(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool
	DecodeIdentity(w http.ResponseWriter, r *http.Request, dst any) bool
	DecryptProviderSecret(c *config.Config, id string, encrypted []byte) (string, error)
	EffectivePermissions(session consolesession.Session) map[string]bool
	EncryptProviderSecret(c *config.Config, id string, secret string) ([]byte, error)
	EnsureContentFold(ctx context.Context, c *config.Config, wait bool)
	EvalCostVisibleTo(r *http.Request, session consolesession.Session) bool
	EvalKey(w http.ResponseWriter, r *http.Request, scope string) *config.Key
	EvalProblem(w http.ResponseWriter, r *http.Request, err error)
	EvalRunCustomer(w http.ResponseWriter, r *http.Request, team string, id store.CustomerIdentity) (store.CustomerIdentity, bool)
	EvalSession(w http.ResponseWriter, r *http.Request, write bool) (consolesession.Session, evaltypes.Scope, bool)
	EvaluationGroups(ctx context.Context, q store.EvaluationQuery) ([]store.EvaluationGroup, string, error)
	EvaluationPolicyAliases(ctx context.Context, c *config.Config, scope evaltypes.Scope) ([]store.CapturePolicy, error)
	ExplorerFailure(w http.ResponseWriter, r *http.Request, err error)
	ExplorerSpans(ctx context.Context, q store.TraceQuery) ([]store.SpanRow, error)
	ExplorerStats(ctx context.Context, q store.TraceQuery) (store.TraceStats, error)
	ExplorerTraces(ctx context.Context, q store.TraceQuery) ([]store.TraceListRow, error)
	Fail(w http.ResponseWriter, r *http.Request, status int, code string, detail string, err error)
	FailAs(w http.ResponseWriter, r *http.Request, event string, status int, code string, detail string, err error)
	HasInternalCustomer(ctx context.Context) bool
	HelperContext(ctx context.Context, kind string, parent string) context.Context
	IdentityRepository() identityrepo.Repository
	ImportedMessages(input json.RawMessage) json.RawMessage
	InlineCaptureMedia(ctx context.Context, c store.Capture, input json.RawMessage) json.RawMessage
	InputProblem(w http.ResponseWriter, r *http.Request, err error, status int, code string)
	InternalCallRecorder(ctx context.Context, method string, path string, body []byte, caller *config.Key, requestID string, headers ...string) *httptest.ResponseRecorder
	KeyTeamFeature(r *http.Request, team string, feature string) bool
	LicenseAvailable(c *config.Config, feature string) bool
	Log() *slog.Logger
	ManualPrice(c *config.Config, alias string) (float64, float64, bool)
	Metrics() *telemetry.Metrics
	MonitorReadVisibility(ctx context.Context, c *config.Config, session consolesession.Session) (store.MonitorVisibility, error)
	NoteJudgeGuardFact(ctx context.Context, f evaltypes.JudgeGuardFact)
	ObserveAlertExperimentEvent(detail map[string]string)
	ObserveResult(ctx context.Context, r store.EvalScore)
	OfferSpanRow(row store.SpanRow) bool
	OpenEvaluationRecord(c *config.Config, rec store.ContentCapture) (evaltypes.CaptureContent, error)
	Panicked() bool
	PersistResult(ctx context.Context, write func(context.Context) error) error
	Problem(w http.ResponseWriter, status int, code string, detail string)
	ProjectMessages(input json.RawMessage, a consolesession.ContentAccess) json.RawMessage
	PromptTrackingEntitled(ctx context.Context, c *config.Config, team string) (bool, error)
	PublicFields(w http.ResponseWriter, r *http.Request, offered []string, defaults []string) (map[string]bool, bool)
	PublicKeyFor(w http.ResponseWriter, r *http.Request, spans bool, scopes ...string) (*config.Key, *config.Config, bool)
	QueryVisibilityFor(r *http.Request, session consolesession.Session, scope string, teams []string) (querylang.Visibility, []string)
	ReadSession(r *http.Request) (consolesession.Session, bool)
	ReadStoredSpan(ctx context.Context, traceID string, spanID string, teams []string) (store.SpanRow, error)
	ReadStoredTrace(ctx context.Context, id string, teams []string) (store.TraceRead, string, error)
	ReaderScope(session consolesession.Session) []string
	RecordAlertEvent(c *config.Config, event string, subject string, detail map[string]string, bucket time.Duration) bool
	RecordedOrganization(ctx context.Context, team string) (string, error)
	RequestID(r *http.Request) string
	RequireSession(w http.ResponseWriter, r *http.Request, write bool) bool
	ResolveQueryFor(ctx context.Context, scope string, e *querylang.Expr, r *http.Request, session consolesession.Session, teams []string, resultTeams []string, from time.Time, to time.Time) (*querylang.Expr, bool, bool, error)
	ResolveTopicTermIn(ctx context.Context, t querylang.TopicTerm, v store.TopicVisibility) (*querylang.Expr, error)
	ResumeWork(ctx context.Context, w LeasedWork, claim func(ctx context.Context, owner string, ttl time.Duration, limit int) ([]string, error))
	ScopeNamed(e evaltypes.Scope, session consolesession.Session, team string) ([]string, bool)
	ScopeNarrowed(e evaltypes.Scope, w http.ResponseWriter, r *http.Request, session consolesession.Session) (evaltypes.Scope, bool)
	ScopeRecordedIn(e evaltypes.Scope, session consolesession.Session, team string) (string, bool)
	ScopeWithFeature(r *http.Request, scope []string, feature string) []string
	ScopeWritable(e evaltypes.Scope, w http.ResponseWriter, team string) bool
	ScopeWritableTeam(e evaltypes.Scope, w http.ResponseWriter, team string) bool
	SessionsOfEndUsers(ctx context.Context, teams []string, users []string) ([]store.EndUserSession, error)
	ShadowCall(r *http.Request) bool
	ShownCapture(ctx context.Context, c store.Capture) (evaltypes.CaptureContent, error)
	SpanHeadKept(traceID string, rate float64) bool
	SpanWriterOn() bool
	StartWork(w LeasedWork, id string, claimed bool)
	Stopping() bool
	Store() *store.Store
	TeamsWithPlanFeature(ctx context.Context, c *config.Config, flag string, teams []string) ([]string, error)
	TopicsOn(c *config.Config) bool
	TraceOfRequest(ctx context.Context, id string, teams []string) (string, string, string, error)
	Tracer() *telemetry.Tracer
	UnitTopicFacts(ctx context.Context, m store.TopicMap, team string, unitID string) (map[string]querylang.UnitTopics, error)
	WaitWhilePanicked(ctx context.Context) bool
	WithEvalReader(ctx context.Context, c *config.Config, session consolesession.Session, requestID string) (context.Context, error)
	WithExperimentItem(ctx context.Context, m *evaltypes.ExperimentItemMark) context.Context
	WithInternalCustomer(ctx context.Context, team string, identity store.CustomerIdentity, trustKey string) context.Context
	WithOrganizationScope(session consolesession.Session, teams []string) []string
	WithSimulationSpend(ctx context.Context) context.Context
	WorkOwner() string
	// The core's share of the facets of the modules built on this one.
	AddSimulationSpend(ctx context.Context, amount string)
	AgentEvaluationsOn(c *config.Config) bool
	BoundText(v string, max int) string
	ChatContent(body []byte) (content string, inputTokens int64, outputTokens int64)
	ConsoleActor(r *http.Request) string
	ConsoleRoleHolds(c *config.Config, role string, permission string) bool
	DecodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool
	EvalNamedScope(r *http.Request, scope EvalScope, team string) ([]string, bool)
	EvalReady(w http.ResponseWriter, r *http.Request, write bool) (EvalScope, bool)
	EvalWritableTeam(w http.ResponseWriter, scope EvalScope, team string) bool
	ExperimentTracesOn(c *config.Config) bool
	Governance(w http.ResponseWriter, r *http.Request, write bool, feature string, label string) bool
	GovernanceText(v string, max int, required bool) (string, bool)
	AdminStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc)
	BackgroundStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc)
	AdmissionStepContext(parent context.Context, step string, own time.Duration) (context.Context, context.CancelFunc)
	RequestStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc)
	InternalCall(ctx context.Context, method string, path string, body []byte, caller *config.Key, requestID string, headers ...string) (status int, header http.Header, response []byte)
	JSON(w http.ResponseWriter, status int, body any)
	NewEvalID(prefix string) string
	ProblemCode(body []byte) string
	PromptTeam(ctx context.Context, r *http.Request, id, team string) (string, error)
	Running() *config.Config
	Session(r *http.Request) (userID string, role string, ok bool)
	SessionPermissions(r *http.Request) []string
	SimulationSpent(ctx context.Context) float64
	ValidDatasetItemID(id string) bool
	ValidEvalName(name string, max int) bool
	ValidEvaluatorID(id string) bool
	ValidIdentityID(id string) bool
}

// EvalsHooks is where the core hands over to the evaluation module. Evals
// is nil in a build without it: every caller in the core then behaves as
// with the feature off.
type EvalsHooks struct {
	ResumeEvalRuns func(h EvalsHost, ctx context.Context)
	// StartWorkers starts the module's background loops, each through run
	// (the gateway's worker group); RecoverJobs returns to the queue the
	// evaluator jobs of replicas that stopped.
	StartWorkers               func(h EvalsHost, ctx context.Context, run func(name string, loop func(context.Context)))
	RecoverJobs                func(h EvalsHost, ctx context.Context)
	CaptureTarget              func(h EvalsHost, r *http.Request, k *config.Key, alias string) (store.CapturePolicy, bool)
	CheckEvaluatorDefinition   func(h EvalsHost, c *config.Config, e *store.EvalEvaluator) (evaltypes.EvaluatorOutput, error)
	CheckJudge                 func(h EvalsHost, ctx context.Context, g config.Guardrail, texts []string, call GuardCall) (int, []string, error)
	CodeEvaluatorAllowed       func(h EvalsHost, w http.ResponseWriter, r *http.Request, def store.EvalEvaluator) bool
	DatasetItemsFromCaptures   func(h EvalsHost, w http.ResponseWriter, r *http.Request)
	EvalLiveRoutes             func(h EvalsHost, mux *http.ServeMux)
	EvalRoutes                 func(h EvalsHost, mux *http.ServeMux)
	EvaluationAnalytics        func(h EvalsHost, w http.ResponseWriter, r *http.Request, uq store.UsageQuery, echo map[string]any)
	EvaluationSettings         func(h EvalsHost, w http.ResponseWriter, r *http.Request)
	EvaluatorRoutes            func(h EvalsHost, mux *http.ServeMux)
	EvaluatorSpecText          func(h EvalsHost, c *config.Config, e store.EvalEvaluator) string
	EvaluatorViewOf            func(h EvalsHost, c *config.Config, e store.EvalEvaluator) evaltypes.EvaluatorView
	EvaluatorWriteProblem      func(h EvalsHost, w http.ResponseWriter, r *http.Request, err error)
	EvaluatorsHealth           func(h EvalsHost, ctx context.Context, all bool, teams []string, evaluators []store.EvalEvaluator, costShown bool) (map[string]evaltypes.EvaluatorHealth, error)
	ExperimentOfTrace          func(h EvalsHost, r *http.Request, teams []string, traceID string, traceTeam string, spans []store.SpanRow) *store.ExperimentOfTrace
	JudgeFieldHider            func(h EvalsHost, r *http.Request, session consolesession.Session) func(*store.EvalScore)
	JudgeOf                    func(h EvalsHost, r *http.Request, session consolesession.Session, teams []string, traceID string, spans []store.SpanRow) (*evaltypes.JudgeOfView, []evaltypes.EvaluationView)
	RefreshLiveEvaluators      func(h EvalsHost, ctx context.Context)
	ListResults                func(h EvalsHost, ctx context.Context, f store.EvaluationFilter) ([]store.EvalScore, error)
	ObserveEvaluatorSpans      func(h EvalsHost, rows []store.SpanRow)
	OpenCapture                func(h EvalsHost, c store.Capture) (evaltypes.CaptureContent, error)
	PendingEvaluationsOf       func(h EvalsHost, r *http.Request, session consolesession.Session, teams []string, traceID string, sessionID string) []store.PendingEvaluation
	QueueTopicEvaluators       func(h EvalsHost, ctx context.Context, m store.TopicMap, team string, unitID string)
	ReadVersion                func(h EvalsHost, ctx context.Context, c *config.Config, id string, version int64) (store.EvaluatorVersion, error)
	RegisterPublicReviewRoutes func(h EvalsHost, mux *http.ServeMux)
	ResultReaderTeams          func(h EvalsHost, r *http.Request, session consolesession.Session, teams []string) ([]string, bool)
	ResultSinkFor              func(h EvalsHost, ctx context.Context, teams []string) (clickhousestore.ResultSink, error)
	ResultsFor                 func(h EvalsHost, r *http.Request, session consolesession.Session, teams []string, f store.EvaluationFilter) ([]evaltypes.EvaluationView, error)
	ReviewRoutes               func(h EvalsHost, mux *http.ServeMux)
	SaveCapture                func(h EvalsHost, team string, organization string, alias string, requestID string, policy store.CapturePolicy, facts evaltypes.CaptureFacts, messages json.RawMessage, response []byte)
	SessionTracing             func(h EvalsHost, r *http.Request, team string) bool
	// CheckPromptPaths and PlaceholderField are checks of an evaluator
	// definition being saved or published.
	CheckPromptPaths func(c *config.Config, e store.EvalEvaluator) error
	PlaceholderField func(e store.EvalEvaluator, out evaltypes.EvaluatorOutput) string
	TeamResultsOn    func(h EvalsHost, ctx context.Context, team string) (bool, error)
	// PublishRefusedByGuardrail answers 409 evaluator_in_use, and reports
	// that it did, when the version being published is one a judge
	// guardrail could not run while an enabled one depends on the
	// evaluator. Every publish path asks it.
	PublishRefusedByGuardrail func(h EvalsHost, w http.ResponseWriter, c *config.Config, evaluator string, def store.EvalEvaluator, out evaltypes.EvaluatorOutput) bool
}

// Evals is set by ee/evals.
var Evals *EvalsHooks
