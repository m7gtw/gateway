package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// What the evaluation module (ee/evals) asks of the gateway: each
// method answers with the core's own rule or state.

var _ eehooks.EvalsHost = serverHost{}

func (h serverHost) ModuleState(name string, make func() any) any {
	return h.s.moduleStateOf(name, make)
}
func (h serverHost) AdmittedFeature(ctx context.Context, team string, flag string) (bool, bool) {
	return admittedFeature(ctx, team, flag)
}
func (h serverHost) AliasRateKnown(ctx context.Context, c *config.Config, alias string) bool {
	return h.s.aliasRateKnown(ctx, c, alias)
}
func (h serverHost) AliasTokenRate(ctx context.Context, c *config.Config, alias string, inputTokens int64) (float64, float64, bool) {
	return h.s.aliasTokenRate(ctx, c, alias, inputTokens)
}
func (h serverHost) AnalyticsStore() *clickhousestore.Store { return h.s.analyticsStore }
func (h serverHost) AuditEvaluationRead(ctx context.Context, actor string, requestID string, c store.Capture, view string) error {
	return h.s.auditEvaluationRead(ctx, actor, requestID, c, view)
}
func (h serverHost) AwaitUsageRetries(ctx context.Context, requestIDs []string) bool {
	return h.s.awaitUsageRetries(ctx, requestIDs)
}
func (h serverHost) BeginBackground() func() {
	return h.s.beginBackground()
}
func (h serverHost) CallerFor(w http.ResponseWriter, r *http.Request, scope string) *config.Key {
	return h.s.callerFor(w, r, scope)
}
func (h serverHost) CancelLocalWork(id string) {
	h.s.cancelLocalWork(id)
}
func (h serverHost) CapturePolicyMoved(w http.ResponseWriter) {
	capturePolicyMoved(w)
}
func (h serverHost) ContentAccessFor(c *config.Config, session consolesession.Session, grant *store.ContentReader, team string) consolesession.ContentAccess {
	return contentAccessFor(c, session, grant, team)
}
func (h serverHost) ContentGrant(ctx context.Context, session consolesession.Session) (*store.ContentReader, error) {
	return h.s.contentGrant(ctx, session)
}
func (h serverHost) DecodeIdentity(w http.ResponseWriter, r *http.Request, dst any) bool {
	return decodeIdentity(w, r, dst)
}
func (h serverHost) DecryptProviderSecret(c *config.Config, id string, encrypted []byte) (string, error) {
	return decryptProviderSecret(c, id, encrypted)
}
func (h serverHost) EffectivePermissions(session consolesession.Session) map[string]bool {
	return effectiveConsolePermissions(session)
}
func (h serverHost) EncryptProviderSecret(c *config.Config, id string, secret string) ([]byte, error) {
	return encryptProviderSecret(c, id, secret)
}
func (h serverHost) EnsureContentFold(ctx context.Context, c *config.Config, wait bool) {
	h.s.ensureContentFold(ctx, c, wait)
}
func (h serverHost) EvalCostVisibleTo(r *http.Request, session consolesession.Session) bool {
	return h.s.evalCostVisible(r, session)
}
func (h serverHost) EvalRunCustomer(w http.ResponseWriter, r *http.Request, team string, id store.CustomerIdentity) (store.CustomerIdentity, bool) {
	return h.s.evalRunCustomer(w, r, team, id)
}
func (h serverHost) EvalSession(w http.ResponseWriter, r *http.Request, write bool) (consolesession.Session, evaltypes.Scope, bool) {
	return h.s.evalReady(w, r, write)
}
func (h serverHost) EvaluationGroups(ctx context.Context, q store.EvaluationQuery) ([]store.EvaluationGroup, string, error) {
	return h.s.evaluationGroups(ctx, q)
}
func (h serverHost) EvaluationPolicyAliases(ctx context.Context, c *config.Config, scope evaltypes.Scope) ([]store.CapturePolicy, error) {
	return h.s.evaluationPolicyAliases(ctx, c, scope)
}
func (h serverHost) HasInternalCustomer(ctx context.Context) bool {
	return hasInternalCustomer(ctx)
}
func (h serverHost) ImportedMessages(input json.RawMessage) json.RawMessage {
	return importedMessages(input)
}
func (h serverHost) InlineCaptureMedia(ctx context.Context, c store.Capture, input json.RawMessage) json.RawMessage {
	return h.s.inlineCaptureMedia(ctx, c, input)
}
func (h serverHost) InternalCallRecorder(ctx context.Context, method string, path string, body []byte, caller *config.Key, requestID string, headers ...string) *httptest.ResponseRecorder {
	return h.s.internalCall(ctx, method, path, body, caller, requestID, headers...)
}
func (h serverHost) Metrics() *telemetry.Metrics { return h.s.metrics }
func (h serverHost) MonitorReadVisibility(ctx context.Context, c *config.Config, session consolesession.Session) (store.MonitorVisibility, error) {
	return h.s.monitorReadVisibility(ctx, c, session)
}
func (h serverHost) NoteJudgeGuardFact(ctx context.Context, f evaltypes.JudgeGuardFact) {
	noteJudgeGuardFact(ctx, f)
}
func (h serverHost) ObserveAlertExperimentEvent(detail map[string]string) {
	h.s.observeAlertExperimentEvent(detail)
}
func (h serverHost) ObserveResult(ctx context.Context, r store.EvalScore) {
	h.s.observeResult(ctx, r)
}
func (h serverHost) OfferSpanRow(row store.SpanRow) bool {
	return h.s.offerSpanRow(row)
}
func (h serverHost) OpenEvaluationRecord(c *config.Config, rec store.ContentCapture) (evaltypes.CaptureContent, error) {
	return h.s.openEvaluationRecord(c, rec)
}
func (h serverHost) Panicked() bool {
	return h.s.Panicked()
}
func (h serverHost) PersistResult(ctx context.Context, write func(context.Context) error) error {
	return h.s.persistResult(ctx, write)
}
func (h serverHost) ProjectMessages(input json.RawMessage, a consolesession.ContentAccess) json.RawMessage {
	return projectMessages(input, a)
}
func (h serverHost) PromptTrackingEntitled(ctx context.Context, c *config.Config, team string) (bool, error) {
	return h.s.promptTrackingEntitled(ctx, c, team)
}
func (h serverHost) PublicFields(w http.ResponseWriter, r *http.Request, offered []string, defaults []string) (map[string]bool, bool) {
	return publicFields(w, r, offered, defaults)
}
func (h serverHost) PublicKeyFor(w http.ResponseWriter, r *http.Request, spans bool, scopes ...string) (*config.Key, *config.Config, bool) {
	return h.s.publicKeyFor(w, r, spans, scopes...)
}
func (h serverHost) QueryVisibilityFor(r *http.Request, session consolesession.Session, scope string, teams []string) (querylang.Visibility, []string) {
	return h.s.queryVisibilityFor(r, session, scope, teams)
}
func (h serverHost) ReadSession(r *http.Request) (consolesession.Session, bool) {
	return h.s.readSession(r)
}
func (h serverHost) ReadStoredSpan(ctx context.Context, traceID string, spanID string, teams []string) (store.SpanRow, error) {
	return h.s.readStoredSpan(ctx, traceID, spanID, teams)
}
func (h serverHost) ReadStoredTrace(ctx context.Context, id string, teams []string) (store.TraceRead, string, error) {
	return h.s.readStoredTrace(ctx, id, teams)
}
func (h serverHost) ReaderScope(session consolesession.Session) []string {
	return readerScope(session)
}
func (h serverHost) RecordAlertEvent(c *config.Config, event string, subject string, detail map[string]string, bucket time.Duration) bool {
	return h.s.recordAlertEvent(c, event, subject, detail, bucket)
}
func (h serverHost) ResolveQueryFor(ctx context.Context, scope string, e *querylang.Expr, r *http.Request, session consolesession.Session, teams []string, resultTeams []string, from time.Time, to time.Time) (*querylang.Expr, bool, bool, error) {
	return h.s.resolveQueryFor(ctx, scope, e, r, session, teams, resultTeams, from, to)
}
func (h serverHost) ResolveTopicTermIn(ctx context.Context, t querylang.TopicTerm, v store.TopicVisibility) (*querylang.Expr, error) {
	return h.s.resolveTopicTermIn(ctx, t, v)
}
func (h serverHost) ResumeWork(ctx context.Context, w eehooks.LeasedWork, claim func(ctx context.Context, owner string, ttl time.Duration, limit int) ([]string, error)) {
	h.s.resumeWork(ctx, w, claim)
}
func (h serverHost) ScopeNamed(e evaltypes.Scope, session consolesession.Session, team string) ([]string, bool) {
	return evalScopeNamed(e, session, team)
}
func (h serverHost) ScopeNarrowed(e evaltypes.Scope, w http.ResponseWriter, r *http.Request, session consolesession.Session) (evaltypes.Scope, bool) {
	return evalScopeNarrowed(e, w, r, session)
}
func (h serverHost) ScopeRecordedIn(e evaltypes.Scope, session consolesession.Session, team string) (string, bool) {
	return evalScopeRecordedIn(e, session, team)
}
func (h serverHost) ScopeWritable(e evaltypes.Scope, w http.ResponseWriter, team string) bool {
	return evalScopeWritable(e, w, team)
}
func (h serverHost) ScopeWritableTeam(e evaltypes.Scope, w http.ResponseWriter, team string) bool {
	return evalScopeWritableTeam(e, w, team)
}
func (h serverHost) SessionsOfEndUsers(ctx context.Context, teams []string, users []string) ([]store.EndUserSession, error) {
	return h.s.sessionsOfEndUsers(ctx, teams, users)
}
func (h serverHost) ShadowCall(r *http.Request) bool {
	return shadowCall(r)
}
func (h serverHost) ShownCapture(ctx context.Context, c store.Capture) (evaltypes.CaptureContent, error) {
	return h.s.shownCapture(ctx, c)
}
func (h serverHost) SpanHeadKept(traceID string, rate float64) bool {
	return h.s.spanHeadKept(traceID, rate)
}
func (h serverHost) SpanWriterOn() bool {
	return h.s.spanWriterOn()
}
func (h serverHost) StartWork(w eehooks.LeasedWork, id string, claimed bool) {
	h.s.startWork(w, id, claimed)
}
func (h serverHost) Stopping() bool {
	return h.s.stopping()
}
func (h serverHost) TopicsOn(c *config.Config) bool {
	return topicsOn(c)
}
func (h serverHost) TraceOfRequest(ctx context.Context, id string, teams []string) (string, string, string, error) {
	return h.s.traceOfRequest(ctx, id, teams)
}
func (h serverHost) Tracer() *telemetry.Tracer { return h.s.tracer }
func (h serverHost) UnitTopicFacts(ctx context.Context, m store.TopicMap, team string, unitID string) (map[string]querylang.UnitTopics, error) {
	return h.s.unitTopicFacts(ctx, m, team, unitID)
}
func (h serverHost) WaitWhilePanicked(ctx context.Context) bool {
	return h.s.waitWhilePanicked(ctx)
}
func (h serverHost) WithEvalReader(ctx context.Context, c *config.Config, session consolesession.Session, requestID string) (context.Context, error) {
	return h.s.withEvalReader(ctx, c, session, requestID)
}
func (h serverHost) WithExperimentItem(ctx context.Context, m *evaltypes.ExperimentItemMark) context.Context {
	return withExperimentItem(ctx, m)
}
func (h serverHost) WithInternalCustomer(ctx context.Context, team string, identity store.CustomerIdentity, trustKey string) context.Context {
	return withInternalCustomer(ctx, team, identity, trustKey)
}
func (h serverHost) WithOrganizationScope(session consolesession.Session, teams []string) []string {
	return withOrganizationScope(session, teams)
}
func (h serverHost) WithSimulationSpend(ctx context.Context) context.Context {
	return withNewSimulationSpend(ctx)
}
