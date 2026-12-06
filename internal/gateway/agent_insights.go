package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// The agents page (agent_insights): usage over time,
// the recent agents with last seen, versions, p95 latency, tokens, cost,
// spans and error rate, the most expensive and the slowest, an agent's
// versions and a comparison of two. An agent is what the client declared
// (X-Gateway-Agent-Id) or what a recognized run named; a
// version is what the client declared (X-Gateway-Agent-Version), else a
// fingerprint of the request's instructions, tools and model, as an agent
// observability product versions an agent by its manifest. Reads follow
// the trace explorer's gate and team filter; tool names show to readers of
// the records' structure, instructions text to readers of the sent view.

const (
	agentInsightsFlag  = "agent_insights"
	agentVersionHeader = "X-Gateway-Agent-Version"
	maxAgentTools      = 64
)

// agentManifest is what a request tells of its agent.
type agentManifest struct {
	instructionsHash, toolsHash string
	tools                       []string
}

// noteAgentManifest hashes the request's instructions and tool names, by
// dialect, when agent_insights is on.
func (s *Server) noteAgentManifest(r *http.Request, dialect string, body map[string]json.RawMessage) {
	u := usageFor(r)
	if u == nil || body == nil || !s.current(r).Features[agentInsightsFlag] {
		return
	}
	text := agentInstructions(dialect, body)
	tools := agentToolNames(dialect, body)
	m := &agentManifest{tools: tools}
	if text != "" {
		m.instructionsHash = s.manifestDigest(text)
	}
	if len(tools) > 0 {
		m.toolsHash = s.manifestDigest(strings.Join(tools, "\n"))
	}
	u.agentManifest = m
}

// manifestDigest is a keyed digest of instructions or tool names: a reader
// of span attributes without the sent view cannot test a guessed system
// prompt against it. The key comes, like the routing key, from the
// provider encryption key, else the session signing key, else a
// per-process key (versions then differ between replicas).
func (s *Server) manifestDigest(v string) string {
	as := &s.agentSecretState
	as.once.Do(func() {
		if s.base != nil {
			if ring, err := s.base.ProviderSecretRing(); err == nil && ring != nil {
				as.key, as.source = ring.Derive("gateway-agent-manifest:v1"), "provider_encryption_key"
				return
			}
			if key := s.base.SessionSigningKey(); len(key) > 0 {
				mac := hmac.New(sha256.New, key)
				_, _ = mac.Write([]byte("gateway-agent-manifest:v1"))
				as.key, as.source = mac.Sum(nil), "session_signing_key"
				return
			}
		}
		as.key = make([]byte, 32)
		_, _ = rand.Read(as.key)
		as.source = "process"
	})
	mac := hmac.New(sha256.New, as.key)
	_, _ = mac.Write([]byte(v))
	return hex.EncodeToString(mac.Sum(nil)[:8])
}

func shortHash(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:8])
}

// agentInstructions is the system text of a request: chat system and
// developer messages, Messages' system, Responses' instructions.
func agentInstructions(dialect string, body map[string]json.RawMessage) string {
	textOf := func(raw json.RawMessage) string {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		var parts []struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &parts) == nil {
			out := []string{}
			for _, p := range parts {
				out = append(out, p.Text)
			}
			return strings.Join(out, "\n")
		}
		return ""
	}
	switch dialect {
	case "chat":
		var msgs []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		_ = json.Unmarshal(body["messages"], &msgs)
		out := []string{}
		for _, m := range msgs {
			if m.Role == "system" || m.Role == "developer" {
				out = append(out, textOf(m.Content))
			}
		}
		return strings.Join(out, "\n")
	case "messages":
		return textOf(body["system"])
	case "responses":
		return textOf(body["instructions"])
	}
	return ""
}

// agentToolNames lists the tool names a request offered, sorted.
func agentToolNames(dialect string, body map[string]json.RawMessage) []string {
	var tools []struct {
		Name     string `json:"name"`
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	switch dialect {
	case "chat", "messages", "responses":
	default:
		return nil
	}
	if json.Unmarshal(body["tools"], &tools) != nil {
		return nil
	}
	seen := map[string]bool{}
	out := []string{}
	for _, t := range tools {
		name := t.Function.Name
		if name == "" {
			name = t.Name
		}
		if name == "" {
			name = t.Type
		}
		if !utf8.ValidString(name) {
			name = strings.ToValidUTF8(name, "")
		}
		name = corekit.BoundText(name, 64)
		if name == "" || seen[name] || len(out) >= maxAgentTools {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// agentVersionOf is a request span's agent version: declared, else the
// fingerprint of instructions, tools and model. nil without an agent.
func agentVersionOf(agent, declared string, m *agentManifest, requested, model string) *store.AgentVersionFacts {
	if agent == "" || m == nil && declared == "" {
		return nil
	}
	alias := requested
	if alias == "" {
		alias = model
	}
	v := &store.AgentVersionFacts{Declared: declared, Model: corekit.BoundText(alias, 256)}
	if m != nil {
		v.InstructionsHash, v.ToolsHash, v.Tools = m.instructionsHash, m.toolsHash, m.tools
	}
	if declared != "" {
		v.Version = corekit.BoundText(declared, 64)
	} else {
		v.Version = "v-" + shortHash(v.InstructionsHash + "\n" + v.ToolsHash + "\n" + v.Model)[:8]
	}
	return v
}

// recordAgentVersions writes the versions of a stored batch to the
// catalogue, on either span engine; a failure is logged, never fatal.
func (s *Server) recordAgentVersions(rows []store.SpanRow) {
	if s.store == nil || !s.config.Load().Features[agentInsightsFlag] {
		return
	}
	for _, r := range rows {
		if r.AgentVersion != nil {
			ctx, cancel := s.backgroundStoreContext(context.Background(), 3*time.Second)
			defer cancel()
			if err := s.store.UpsertAgentVersions(ctx, rows); err != nil {
				s.log.Warn("agent_versions_write_failed", "error", err)
			}
			return
		}
	}
}

func (s *Server) agentInsightsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/agent-usage", s.agentUsage)
	mux.HandleFunc("GET /api/admin/agent-usage/{agent}", s.agentUsageDetail)
	mux.HandleFunc("GET /api/admin/agent-usage/{agent}/compare", s.agentUsageCompare)
}

func (s *Server) agentInsightsReady(w http.ResponseWriter, r *http.Request) (adminSession, []string, bool) {
	session, teams, ok := s.explorerReady(w, r)
	if !ok {
		return session, nil, false
	}
	if !s.current(r).Features[agentInsightsFlag] {
		problem(w, 404, "feature_disabled", "The agents page is disabled")
		return session, nil, false
	}
	return session, teams, true
}

func (s *Server) agentFigures(ctx context.Context, q store.TraceQuery, agent string) ([]store.AgentFigure, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.AgentFigures(ctx, q, agent)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return nil, err
	}
	out, err := ch.AgentFigures(ctx, q, agent)
	if err != nil {
		return nil, &copyReadError{Err: err}
	}
	return out, nil
}

func (s *Server) agentSeries(ctx context.Context, q store.TraceQuery, step time.Duration) ([]store.AgentBucket, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.AgentSeries(ctx, q, step)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return nil, err
	}
	out, err := ch.AgentSeries(ctx, q, step)
	if err != nil {
		return nil, &copyReadError{Err: err}
	}
	return out, nil
}

func redactAgentFigure(f *store.AgentFigure, valuation bool) {
	if !valuation {
		f.CostUSD, f.CostState = nil, ""
	}
}

// agentRanked is a ranking: the agents ordered by a figure, at most ten.
func agentRanked(list []store.AgentFigure, less func(a, b store.AgentFigure) bool) []store.AgentFigure {
	out := append([]store.AgentFigure{}, list...)
	sort.SliceStable(out, func(i, j int) bool { return less(out[i], out[j]) })
	return out[:min(len(out), 10)]
}

func costValue(f store.AgentFigure) float64 {
	if f.CostUSD == nil {
		return -1
	}
	var v float64
	_ = json.Unmarshal([]byte(*f.CostUSD), &v)
	return v
}

// agentUsage answers GET /api/admin/agent-usage: the agents of the range
// with their figures, the series of requests per step for the eight most
// used, and the rankings by cost and by p95 latency.
func (s *Server) agentUsage(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.agentInsightsReady(w, r)
	if !ok {
		return
	}
	q, ok := s.agentRange(w, r, teams)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	list, err := s.agentFigures(ctx, q, "")
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	step := store.HistogramStep(q.From, q.To)
	buckets, err := s.agentSeries(ctx, q, step)
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	// A gateway-wide reader naming a team keeps an unscoped read (see
	// narrowToTeam): the rows of other teams are dropped here.
	if team := r.URL.Query().Get("team"); team != "" {
		list = slices.DeleteFunc(list, func(f store.AgentFigure) bool { return f.TeamID != team })
		buckets = slices.DeleteFunc(buckets, func(b store.AgentBucket) bool { return b.TeamID != team })
	}
	_, _, _, valuation := s.spanVisibility(r, session)
	for i := range list {
		redactAgentFigure(&list[i], valuation)
	}
	// The eight most used agents get a series each; the rest is folded.
	byUse := agentRanked(list, func(a, b store.AgentFigure) bool { return a.Requests > b.Requests })
	top := map[[2]string]bool{}
	for i, f := range byUse {
		if i < 8 {
			top[[2]string{f.TeamID, f.Agent}] = true
		}
	}
	type point struct {
		At       time.Time `json:"at"`
		Requests int64     `json:"requests"`
		Errors   int64     `json:"errors"`
	}
	type series struct {
		TeamID string  `json:"team_id,omitempty"`
		Agent  string  `json:"agent"`
		Folded bool    `json:"folded,omitempty"`
		Points []point `json:"points"`
	}
	index := map[string]*series{}
	order := []string{}
	for _, b := range buckets {
		key, se := b.TeamID+"\x00"+b.Agent, series{TeamID: b.TeamID, Agent: b.Agent}
		if !top[[2]string{b.TeamID, b.Agent}] {
			key, se = "\x00other", series{Agent: "(other agents)", Folded: true}
		}
		cur := index[key]
		if cur == nil {
			cur = &se
			index[key] = cur
			order = append(order, key)
		}
		if n := len(cur.Points); n > 0 && cur.Points[n-1].At.Equal(b.At) {
			cur.Points[n-1].Requests += b.Requests
			cur.Points[n-1].Errors += b.Errors
		} else {
			cur.Points = append(cur.Points, point{At: b.At, Requests: b.Requests, Errors: b.Errors})
		}
	}
	out := []series{}
	for _, k := range order {
		out = append(out, *index[k])
	}
	body := map[string]any{"from": q.From, "to": q.To, "step_seconds": int64(step / time.Second), "agents": list, "series": out, "valuation_shown": valuation,
		"highest_latency": agentRanked(list, func(a, b store.AgentFigure) bool { return a.P95US > b.P95US })}
	if valuation {
		body["most_expensive"] = agentRanked(list, func(a, b store.AgentFigure) bool { return costValue(a) > costValue(b) })
	}
	corekit.WriteJSON(w, 200, body)
}

// agentRange reads from, to and team (the explorer's bounds).
func (s *Server) agentRange(w http.ResponseWriter, r *http.Request, teams []string) (store.TraceQuery, bool) {
	q := store.TraceQuery{Scope: store.TraceScopeSpans, Teams: teams}
	to := time.Now().UTC()
	v := r.URL.Query()
	if raw := v.Get("to"); raw != "" {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			problem(w, 400, "invalid_range", "to must be an RFC 3339 time")
			return q, false
		}
		to = t.UTC()
	}
	from := to.Add(-explorerDefaultRange)
	if raw := v.Get("from"); raw != "" {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			problem(w, 400, "invalid_range", "from must be an RFC 3339 time")
			return q, false
		}
		from = t.UTC()
	}
	if !from.Before(to) || to.Sub(from) > explorerMaxRange {
		problem(w, 400, "invalid_range", "from must be before to, at most 92 days apart")
		return q, false
	}
	q.From, q.To = from, to
	var ok bool
	q.Teams, ok = narrowToTeam(w, r, teams)
	return q, ok
}

// agentVersionView is one version of an agent: its figures over the range
// and what the catalogue knows of it.
type agentVersionView struct {
	store.AgentFigure
	Declared           bool     `json:"declared"`
	Models             []string `json:"models"`
	InstructionsHashes []string `json:"instructions_hashes"`
	ToolsHashes        []string `json:"tools_hashes"`
	Tools              []string `json:"tools,omitempty"`
	ToolsShown         bool     `json:"tools_shown"`
}

func (s *Server) agentVersionViews(w http.ResponseWriter, r *http.Request, session adminSession, teams []string) (store.TraceQuery, []agentVersionView, []store.AgentVersionRow, bool) {
	q, ok := s.agentRange(w, r, teams)
	if !ok {
		return q, nil, nil, false
	}
	agent := r.PathValue("agent")
	if !corekit.ValidEndUser(agent) {
		problem(w, 400, "invalid_request", "agent must be 1–128 printable characters")
		return q, nil, nil, false
	}
	team := r.URL.Query().Get("team")
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	figs, err := s.agentFigures(ctx, q, agent)
	if err != nil {
		s.explorerFailure(w, r, err)
		return q, nil, nil, false
	}
	catalogue, err := s.store.AgentVersions(ctx, teams, agent, team)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Agent versions unavailable", err)
		return q, nil, nil, false
	}
	_, _, _, valuation := s.spanVisibility(r, session)
	c := s.current(r)
	grant, grantErr := s.contentGrant(r.Context(), session)
	views := []agentVersionView{}
	for _, f := range figs {
		if team != "" && f.TeamID != team {
			continue
		}
		redactAgentFigure(&f, valuation)
		v := agentVersionView{AgentFigure: f, Models: []string{}, InstructionsHashes: []string{}, ToolsHashes: []string{}}
		for _, row := range catalogue {
			if row.TeamID == f.TeamID && row.Version == f.Version {
				v.Declared = row.Declared
				v.Models = append(v.Models, row.Models...)
				v.InstructionsHashes = append(v.InstructionsHashes, row.InstructionsHashes...)
				v.ToolsHashes = append(v.ToolsHashes, row.ToolsHashes...)
				if c.Features["content_capture"] && grantErr == nil && contentAccessFor(c, session, grant, row.TeamID).Structure {
					v.Tools, v.ToolsShown = row.Tools, true
				}
			}
		}
		v.Models, v.InstructionsHashes, v.ToolsHashes = uniqueStrings(v.Models), uniqueStrings(v.InstructionsHashes), uniqueStrings(v.ToolsHashes)
		views = append(views, v)
	}
	return q, views, catalogue, true
}

// agentUsageDetail answers GET /api/admin/agent-usage/{agent}: the agent's
// versions over the range (team narrows to one team's agent).
func (s *Server) agentUsageDetail(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.agentInsightsReady(w, r)
	if !ok {
		return
	}
	q, views, _, ok := s.agentVersionViews(w, r, session, teams)
	if !ok {
		return
	}
	sort.SliceStable(views, func(i, j int) bool { return views[i].LastAt.After(views[j].LastAt) })
	corekit.WriteJSON(w, 200, map[string]any{"agent": r.PathValue("agent"), "from": q.From, "to": q.To, "versions": views})
}

// agentUsageCompare answers GET /api/admin/agent-usage/{agent}/compare:
// two versions of one team's agent side by side: models, tools added and
// removed (structure readers), instructions the same or not, and their
// text for a reader of the sent view (one audited read per version).
func (s *Server) agentUsageCompare(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.agentInsightsReady(w, r)
	if !ok {
		return
	}
	v := r.URL.Query()
	a, b, team := v.Get("a"), v.Get("b"), v.Get("team")
	if a == "" || b == "" || team == "" {
		problem(w, 400, "invalid_request", "compare takes team, a and b (two versions)")
		return
	}
	_, views, catalogue, ok := s.agentVersionViews(w, r, session, teams)
	if !ok {
		return
	}
	pick := func(version string) *agentVersionView {
		for i := range views {
			if views[i].Version == version && views[i].TeamID == team {
				return &views[i]
			}
		}
		return nil
	}
	va, vb := pick(a), pick(b)
	if va == nil || vb == nil {
		problem(w, 404, "not_found", "No such version of this agent in the range")
		return
	}
	body := map[string]any{"agent": r.PathValue("agent"), "team_id": team, "a": va, "b": vb,
		"models_changed":       strings.Join(va.Models, ",") != strings.Join(vb.Models, ","),
		"instructions_changed": strings.Join(va.InstructionsHashes, ",") != strings.Join(vb.InstructionsHashes, ","),
		"tools_changed":        strings.Join(va.ToolsHashes, ",") != strings.Join(vb.ToolsHashes, ","),
		"tools_shown":          va.ToolsShown && vb.ToolsShown}
	if va.ToolsShown && vb.ToolsShown {
		body["tools_added"], body["tools_removed"] = setDiff(vb.Tools, va.Tools), setDiff(va.Tools, vb.Tools)
	}
	// The instructions themselves, read from a recent captured request of
	// each version, for a reader of the sent view.
	c := s.current(r)
	body["instructions_shown"] = false
	if c.Features["content_capture"] {
		if grant, err := s.contentGrant(r.Context(), session); err == nil && contentAccessFor(c, session, grant, team).Sent {
			texts := map[string]string{}
			for _, row := range catalogue {
				if row.TeamID == team && (row.Version == a || row.Version == b) && row.SampleRequestID != "" {
					texts[row.Version] = s.requestInstructions(r, session, grant, team, row.SampleRequestID)
				}
			}
			body["instructions_shown"] = true
			body["instructions_a"], body["instructions_b"] = texts[a], texts[b]
		}
	}
	corekit.WriteJSON(w, 200, body)
}

func setDiff(a, b []string) []string {
	in := map[string]bool{}
	for _, x := range b {
		in[x] = true
	}
	out := []string{}
	for _, x := range a {
		if !in[x] {
			out = append(out, x)
		}
	}
	return out
}

// requestInstructions is the system text of a captured request's sent
// view (audited read), cut to 8,000 characters; "" when not captured.
func (s *Server) requestInstructions(r *http.Request, session adminSession, grant *store.ContentReader, team, requestID string) string {
	c := s.current(r)
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	records, err := s.store.ListContentCaptures(ctx, store.ContentCaptureFilter{Teams: recordScope(session, team), Team: team, RequestID: requestID, Limit: 1})
	if err != nil || len(records) == 0 {
		return ""
	}
	rec, err := s.store.RevealContentCapture(store.WithAuditActor(ctx, corekit.ConsoleActor(session)), store.ContentCaptureFilter{Teams: recordScope(session, team), ID: records[0].ID}, requestIDOf(r), func(recordTeam string) string {
		if !contentAccessFor(c, session, grant, recordTeam).Sent {
			return ""
		}
		return "sent"
	})
	if err != nil {
		return ""
	}
	keys, err := config.ContentEncryptionKeys(c.Storage)
	if err != nil {
		return ""
	}
	plain, err := openContent(keys, rec)
	if err != nil {
		return ""
	}
	defer clear(plain)
	var doc contentPlain
	if json.Unmarshal(plain, &doc) != nil {
		return ""
	}
	sent := doc.Sent
	if sent != nil && sent.SameAsReceived && doc.Request != nil {
		same := *doc.Request
		same.Dialect = sent.Dialect
		sent = &same
	}
	if sent == nil || sent.Truncated {
		return ""
	}
	raw, err := sideBytes(sent)
	if err != nil {
		return ""
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil {
		return ""
	}
	return transcriptText(agentInstructions(sent.Dialect, body))
}
