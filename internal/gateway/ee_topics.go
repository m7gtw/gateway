package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Topics is an Enterprise module (ee/topicsapi): its
// routes, its worker, its findings and the resolution of a topic term live
// there. What stays here is what the core itself names: the flags and the
// permissions of the catalogue, the identity of a map's helper calls, and
// the places where the core hands over to the module.

const (
	topicsFlag             = "topics"
	topicsFindingsFlag     = "topics_findings"
	topicsCustomFacetsFlag = "topics_custom_facets"

	permTopicsRead   = "topics:read"
	permTopicsManage = "topics:manage"
)

// topicsOn is the gateway-wide switch.
func topicsOn(c *config.Config) bool {
	return c != nil && c.Features[topicsFlag] && keyPolicyLicenseAvailable(c, topicsFlag)
}

// topicsRoutes mounts the routes of the Topics module, when it is in the
// build.
func (s *Server) topicsRoutes(mux *http.ServeMux) {
	for _, route := range eehooks.TopicsRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
}

// topicsWorkerLoop runs the Topics worker until ctx ends; without the
// module it has nothing to run.
func (s *Server) topicsWorkerLoop(ctx context.Context) {
	if eehooks.Topics == nil {
		<-ctx.Done()
		return
	}
	eehooks.Topics.Worker(ctx, serverHost{s})
}

// resolveTopicTerm turns a topic term into the set an engine reads, among
// the maps the query's reader sees: the session's, or for a reader with no
// session (a scheduled read) the teams it was given.
func (s *Server) resolveTopicTerm(ctx context.Context, t querylang.TopicTerm, who queryReader) (*querylang.Expr, error) {
	if eehooks.Topics == nil {
		return nil, querylang.Errorf("topic terms need the topics feature, which is off")
	}
	v := store.TopicReadVisibility(who.teams, "")
	if who.request != nil {
		c := s.current(who.request)
		v = eehooks.Topics.ReadVisibility(serverHost{s}, c, topicsSessionOf(c, who.session))
	}
	return eehooks.Topics.ResolveTerm(ctx, serverHost{s}, t, v)
}

// resolveTopicTermIn is resolveTopicTerm for a visibility the caller
// built: an evaluator's team and its organization, as a rule reads them.
func (s *Server) resolveTopicTermIn(ctx context.Context, t querylang.TopicTerm, v store.TopicVisibility) (*querylang.Expr, error) {
	if eehooks.Topics == nil {
		return nil, querylang.Errorf("topic terms need the topics feature, which is off")
	}
	return eehooks.Topics.ResolveTerm(ctx, serverHost{s}, t, v)
}

// unitTopicFacts are a unit's topics by facet, in every live map of its
// team and of its organization: what an evaluator's topic term may name.
func (s *Server) unitTopicFacts(ctx context.Context, m store.TopicMap, team, unitID string) (map[string]querylang.UnitTopics, error) {
	if eehooks.Topics == nil {
		return map[string]querylang.UnitTopics{}, nil
	}
	return eehooks.Topics.UnitFacts(ctx, serverHost{s}, m, team, unitID)
}

// manualPriceOf is the manual price of an alias's first target, per
// million input and output tokens.
func manualPriceOf(c *config.Config, alias string) (input, output float64, ok bool) {
	var m *config.Model
	for i := range c.Models {
		if c.Models[i].ID == alias {
			m = &c.Models[i]
			break
		}
	}
	if m == nil || len(m.Targets) == 0 {
		return 0, 0, false
	}
	for _, p := range c.PriceBook {
		if p.ProviderID == m.Targets[0].Provider && p.ModelID == m.Targets[0].Model {
			in, errIn := strconv.ParseFloat(p.InputPerMillion, 64)
			out, errOut := strconv.ParseFloat(p.OutputPerMillion, 64)
			if errIn == nil && errOut == nil {
				return in, out, true
			}
		}
	}
	return 0, 0, false
}

// topicsSessionOf is a console session as the Topics module reads it.
func topicsSessionOf(c *config.Config, session adminSession) eehooks.TopicsSession {
	return eehooks.TopicsSession{
		UserID: session.UserID, Role: session.Role, OrganizationID: session.OrganizationID, TeamIDs: session.TeamIDs,
		Global: corekit.ConsoleRoleGlobal(session.Role), OrganizationReads: session.OrganizationReads,
		Permissions: effectiveConsolePermissions(session), ReaderScope: readerScope(session), AdminTeams: corekit.KeyAdminTeams(c, session),
	}
}

var _ eehooks.TopicsHost = serverHost{}

func (h serverHost) TopicsSession(c *config.Config, r *http.Request) eehooks.TopicsSession {
	session, _ := h.s.readSession(r)
	return topicsSessionOf(c, session)
}
func (h serverHost) EvalCostVisible(r *http.Request) bool {
	session, _ := h.s.readSession(r)
	return h.s.evalCostVisible(r, session)
}
func (h serverHost) ContentSentReader(c *config.Config, r *http.Request) (func(team string) bool, error) {
	session, _ := h.s.readSession(r)
	grant, err := h.s.contentGrant(r.Context(), session)
	if err != nil {
		return nil, err
	}
	return func(team string) bool { return contentAccessFor(c, session, grant, team).Sent }, nil
}
func (h serverHost) HelperContext(ctx context.Context, kind, parent string) context.Context {
	return asHelper(ctx, kind, parent)
}
func (h serverHost) WorkOwner() string { return h.s.workOwner() }
func (h serverHost) Idle() bool        { return h.s.Panicked() || h.s.stopping() }
func (h serverHost) LogWorkerPanic(name string, p any) {
	h.s.log.Error("background_panic", "worker", name, "error", fmt.Sprint(p), "stack", corekit.PanicStack())
}
func (h serverHost) ExplorerTraces(ctx context.Context, q store.TraceQuery) ([]store.TraceListRow, error) {
	return h.s.explorerTraces(ctx, q)
}
func (h serverHost) ExplorerSpans(ctx context.Context, q store.TraceQuery) ([]store.SpanRow, error) {
	return h.s.explorerSpans(ctx, q)
}
func (h serverHost) EngineSpans() (clickhousestore.SpanSink, error) { return h.s.engineSpans() }
func (h serverHost) EngineSpansFor(ctx context.Context, teams []string) (clickhousestore.SpanSink, error) {
	return h.s.engineSpansFor(ctx, teams)
}
func (h serverHost) CopyReadError(err error) error { return &copyReadError{Err: err} }
func alertSignalOf(sig eehooks.AlertSignal) AlertSignal {
	return AlertSignal{Source: sig.Source, MonitorID: sig.MonitorID, Name: sig.Name, TeamID: sig.TeamID, OrganizationID: sig.OrganizationID,
		Group: sig.Group, GroupPrefix: sig.GroupPrefix, Severity: sig.Severity, Title: sig.Title, Detail: sig.Detail, Channels: sig.Channels}
}
func (h serverHost) RaiseAlertSignal(ctx context.Context, sig eehooks.AlertSignal) (store.Alert, error) {
	alert, err := h.s.RaiseAlertSignal(ctx, alertSignalOf(sig))
	if err == ErrAlertRulesDisabled {
		err = eehooks.ErrAlertRulesDisabled
	}
	return alert, err
}
func (h serverHost) ResolveAlertSignal(ctx context.Context, sig eehooks.AlertSignal, firing []string) error {
	return h.s.ResolveAlertSignal(ctx, alertSignalOf(sig), firing)
}
func (h serverHost) QueueTopicEvaluators(ctx context.Context, m store.TopicMap, team, unitID string) {
	h.s.queueTopicEvaluators(ctx, m, team, unitID)
}
func (h serverHost) DatasetItemsFromCaptures(w http.ResponseWriter, r *http.Request) {
	h.s.datasetItemsFromCaptures(w, r)
}
func (h serverHost) CaptureSentView(c store.Capture) (json.RawMessage, string, error) {
	content, err := h.s.openCapture(c)
	if err != nil {
		return nil, "", err
	}
	input := content.Input
	if evaltypes.MayHoldReasoning(input) {
		input = projectMessages(input, contentAccess{Sent: true, Media: true})
	}
	return input, content.Output, nil
}
func (h serverHost) SealTopicSummary(kek config.ContentKey, r *store.TopicSummary, text string) error {
	return sealTopicSummary(kek, r, text)
}
func (h serverHost) OpenTopicSummary(keys []config.ContentKey, r store.TopicSummary) (string, error) {
	return openTopicSummary(keys, r)
}
func (h serverHost) ErrContentKeyMissing() error { return errContentKeyMissing }
func (h serverHost) CountTopicUnits(facet, topic, origin string, n int) {
	h.s.metrics.TopicUnits(facet, topic, origin, n)
}
func (h serverHost) Sampled(id, salt string, rate float64) bool {
	return evaltypes.Sampled(id, salt, rate)
}
func (h serverHost) JobBackoff(attempts int) time.Duration { return evaltypes.JobBackoff(attempts) }
func (h serverHost) ManualPrice(c *config.Config, alias string) (float64, float64, bool) {
	return manualPriceOf(c, alias)
}
