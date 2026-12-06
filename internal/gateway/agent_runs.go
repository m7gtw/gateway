package gateway

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Agent runs: what the request path does with a recognized run
// (agent_recognition.go reads it), and the API the Agent runs screen reads.
//
// On the request: the run becomes the request's session and agent, so the
// request log, the spans of either engine, the session graph, the request
// event and the exported OTLP spans all carry it with no path of their own.
// After the answer: one row of gateway_agent_runs is folded (the list's
// counters, the links, the task hash and, under task_capture, the sealed
// task text), and each tool step the run had not counted becomes a tool
// span under the request.
//
// Reads follow the traces': logs:read, the reader's teams and the
// organization rule in SQL. The task text is content of the sent view:
// content_sent:read of the run's team, each read audited. Tool names are
// structure: content_structure:read.

func agentRecognitionOn(c *config.Config) bool {
	return c != nil && c.Features[agentRecognitionFlag] && c.Features["agent_sessions"] && c.Features["session_tracking"]
}

// noteAgentRun recognizes the request's run from the body the input stage
// let through. It never refuses a request and never changes one.
func (s *Server) noteAgentRun(r *http.Request, dialect string, body map[string]json.RawMessage) {
	c := s.current(r)
	if body == nil || !agentRecognitionOn(c) {
		return
	}
	u := usageFor(r)
	// Only a caller's own traffic: a judge, a helper, a replay or a
	// Playground call is the gateway's or a console user's, not a run.
	if u == nil || u.keyID == "" || u.agentRun != nil || requestOrigin(r, u) != "app" {
		return
	}
	key, _ := s.agentRunKey()
	run := recognizeAgentRun(&c.AgentRecognition, key, agentScope{organization: u.organization, team: u.team, keyID: u.keyID}, r.Header, dialect, body, u.sessionID)
	if run == nil {
		return
	}
	run.notedAt = time.Now()
	if run.runBasis == store.AgentRunBasisDerived {
		// Before anything takes the run's ID: the session, the spans and
		// the sealed task all name the generation.
		run.runID = s.agentRunGeneration(r, u, run)
	}
	u.agentRun = run
	// What the client declared with the gateway's own headers stays.
	if u.agentID == "" {
		u.agentID = run.client
	}
	if u.sessionID == "" {
		u.sessionID = run.runID
	}
	if u.parentSessionID == "" && run.runBasis != store.AgentRunBasisDeclared {
		u.parentSessionID = run.parentRunID
	}
}

// agentGenerationTimeout is the whole budget of the reads a derived run
// adds to the request path, before the provider call. It is not an
// admission step: the step never refuses a request (the run keeps its
// base ID when it fails), so waiting longer protects nothing and only adds
// latency to every agent request. storage.database.admission_timeout does
// not raise it.
const agentGenerationTimeout = 150 * time.Millisecond

// agentToolCountTimeout is the budget of the read that tells which of a
// request's reported tool steps its run has not counted, made in the
// handler before the request's spans are sealed. It fails open (the
// request adds no step; a later call offers them again), so it stays
// short: a slow database must not hold the end of the response.
const agentToolCountTimeout = 150 * time.Millisecond

// agentRunGeneration tells apart two derived runs that begin with the same
// bytes. A derived ID is a digest of how the run began, so the second such
// run would join the first; the request that begins a run is recognisable
// (agentRun.freshStart), and a fresh start after a run that already got an
// answer begins the next generation: <base>-g2, -g3 and so on. Every other
// request joins the newest generation. A fresh start over a generation
// with no successful call yet is that call sent again, and stays in it.
//
// The row of a run is written after the response, and a client that
// streams has its answer, and may send its next call, before that. So a
// new generation is reserved here, where it is decided: the next call
// finds it whichever replica serves it.
//
// It never refuses a request: with no storage, no team, an error or the
// time bound passed, the run keeps its base ID.
func (s *Server) agentRunGeneration(r *http.Request, u *usageState, run *agentRun) string {
	base := run.baseRunID
	if s.store == nil || u.team == "" || base == "" {
		return base
	}
	// timeout-policy:fixed an optional enrichment before the provider call that fails open (the run keeps its base ID); a longer bound only adds latency to every agent request
	ctx, cancel := context.WithTimeout(r.Context(), agentGenerationTimeout)
	cancel = s.watchStep(ctx, "agent_run_generation", cancel)
	defer cancel()
	newest, answered, err := s.store.NewestAgentRunGeneration(ctx, u.team, u.organization, u.keyID, base)
	if err != nil {
		s.log.WarnContext(r.Context(), "agent_run_generation_failed", "error", err)
		return base
	}
	if newest == "" {
		return base
	}
	if !run.freshStart || !answered {
		return newest
	}
	// The base is generation 1.
	n := 1
	if suffix := strings.TrimPrefix(newest, base+"-g"); suffix != newest {
		if n, err = strconv.Atoi(suffix); err != nil || n < 1 {
			return newest
		}
	}
	next := base + "-g" + strconv.Itoa(n+1)
	if !corekit.ValidEndUser(next) {
		return newest
	}
	if err := s.store.ReserveAgentRunGeneration(ctx, store.AgentRunObservation{TeamID: u.team, OrganizationID: u.organization, RunID: next, KeyID: u.keyID, Principal: u.principal, Agent: run.client, RunBasis: store.AgentRunBasisDerived, At: run.notedAt}); err != nil {
		s.log.WarnContext(r.Context(), "agent_run_generation_failed", "error", err)
		return newest
	}
	return next
}

// agentToolSpans records the run's new tool steps as spans under the
// request, stored and exported under one ID. The gateway did not see the
// tools run: each span marks when it learned of the result, and lasts
// nothing.
func (s *Server) agentToolSpans(r *http.Request, u *usageState, run *agentRun) {
	if len(run.tools) == 0 {
		return
	}
	root := telemetry.FromContext(r.Context())
	at := run.notedAt
	// At most half of the request's span budget, whatever else the request
	// recorded. The run block counts all.
	budget := len(run.tools)
	if rec := u.spans; rec != nil && budget > int(rec.max)/2 {
		budget = int(rec.max) / 2
	}
	for _, tool := range run.tools[:budget] {
		child := root.Child()
		if rec := u.spans; rec != nil {
			rec.add(spanStep{kind: stepClientTool, startNS: at.UnixNano(), id: child.SpanID, failed: tool.failed, a: tool.name, b: tool.callID})
		}
		if s.tracer != nil && tool.name != "" && telemetry.SafeGenAIIdentifier(tool.name) {
			attrs := map[string]any{"gateway.tool.reported_by": "client"}
			if tool.callID != "" {
				attrs["gen_ai.tool.call.id"] = tool.callID
			}
			if tool.failed {
				attrs["gateway.tool.reported_error"] = true
			}
			s.tracer.Record(telemetry.Span{Context: child, Name: "execute_tool " + tool.name, Kind: 1, Started: at, Ended: at, RequestID: root.RequestID,
				GenAI: &telemetry.GenAI{Operation: "execute_tool", ToolName: tool.name, ToolType: "function", ConversationID: u.sessionID}, Attributes: attrs})
		}
	}
}

// agentRunAttributes is the run block of a request span, for both engines:
// labels and counts, never text.
func agentRunAttributes(run *agentRun) map[string]any {
	if run == nil {
		return nil
	}
	out := map[string]any{"client": run.client, "client_basis": run.clientBasis, "class": run.class}
	if run.runBasis != "" {
		out["basis"] = run.runBasis
	}
	if run.turn > 0 {
		out["turn"] = run.turn
	}
	if run.turnStart {
		out["turn_start"] = true
	}
	if run.compacted {
		out["compacted"] = true
	}
	setAttr(out, "window", run.windowID)
	setAttr(out, "agent_type", run.agentType)
	setAttr(out, "parent_basis", run.parentBasis)
	if n := len(run.tools) + run.toolsDropped; n > 0 {
		out["tool_steps"] = n
	}
	if run.toolsDropped > 0 {
		out["tool_steps_dropped"] = run.toolsDropped
	}
	return out
}

// agentRunSpanAttributes are the exported server span's run attributes, in
// the GenAI conventions where one exists.
func agentRunSpanAttributes(u *usageState) map[string]any {
	run := u.agentRun
	if run == nil {
		return nil
	}
	out := map[string]any{"gen_ai.agent.name": run.client, "gateway.agent_run.class": run.class}
	if run.runBasis != "" {
		out["gateway.agent_run.basis"] = run.runBasis
	}
	if run.turn > 0 {
		out["gateway.agent_run.turn"] = run.turn
	}
	if run.compacted {
		out["gateway.agent_run.compacted"] = true
	}
	if n := len(run.tools) + run.toolsDropped; n > 0 {
		out["gateway.agent_run.tool_steps"] = n
	}
	return out
}

// agentTaskAAD binds a sealed task to its run: it cannot be moved to
// another run, team or organization.
func agentTaskAAD(team, organization, runID string) []byte {
	meta, _ := json.Marshal([]string{team, organization, runID})
	return append([]byte("gateway-agent-run-task:v1\x00"), meta...)
}

// sealAgentTask encrypts a task text like a captured record: a fresh data
// key for the text, wrapped by the content key, both bound to the run.
func sealAgentTask(kek config.ContentKey, team, organization, runID, text string, expires time.Time) (*store.AgentRunTask, error) {
	dek := make([]byte, 32)
	defer clear(dek)
	if _, err := rand.Read(dek); err != nil {
		return nil, err
	}
	aad := agentTaskAAD(team, organization, runID)
	data, err := gcmFor(dek)
	if err != nil {
		return nil, err
	}
	ciphertext, err := seal(data, []byte(text), aad)
	if err != nil {
		return nil, err
	}
	wrap, err := gcmFor(kek.Key)
	if err != nil {
		return nil, err
	}
	wrapped, err := seal(wrap, dek, append([]byte("dek\x00"+kek.Ref+"\x00"), aad...))
	if err != nil {
		return nil, err
	}
	return &store.AgentRunTask{Chars: len([]rune(text)), KeyRef: kek.Ref, WrappedKey: wrapped, Ciphertext: ciphertext, ExpiresAt: expires}, nil
}

// openAgentTask decrypts a run's task with the content key it names.
func openAgentTask(keys []config.ContentKey, run store.AgentRun) (string, error) {
	for _, k := range keys {
		if k.Ref != run.TaskKeyRef {
			continue
		}
		aad := agentTaskAAD(run.TeamID, run.OrganizationID, run.RunID)
		wrap, err := gcmFor(k.Key)
		if err != nil {
			return "", err
		}
		dek, err := open(wrap, run.TaskWrappedKey, append([]byte("dek\x00"+k.Ref+"\x00"), aad...))
		if err != nil {
			return "", err
		}
		defer clear(dek)
		data, err := gcmFor(dek)
		if err != nil {
			return "", err
		}
		plain, err := open(data, run.TaskCiphertext, aad)
		if err != nil {
			return "", err
		}
		return string(plain), nil
	}
	return "", errContentKeyMissing
}

// AgentTaskRewrapTransform is ContentRewrapTransform for the task text of
// a run: the same data key, wrapped under the current content key.
func AgentTaskRewrapTransform(keys []config.ContentKey) store.AgentTaskRewrapTransform {
	return func(run store.AgentRun) ([]byte, error) {
		if len(keys) == 0 {
			return nil, store.ErrContentRewrapUnknownKey
		}
		if run.TaskKeyRef == keys[0].Ref {
			return nil, errContentRewrapCurrent
		}
		var old *config.ContentKey
		for i := 1; i < len(keys); i++ {
			if keys[i].Ref == run.TaskKeyRef {
				old = &keys[i]
			}
		}
		if old == nil {
			return nil, store.ErrContentRewrapUnknownKey
		}
		aad := agentTaskAAD(run.TeamID, run.OrganizationID, run.RunID)
		unwrap, err := gcmFor(old.Key)
		if err != nil {
			return nil, err
		}
		dek, err := open(unwrap, run.TaskWrappedKey, append([]byte("dek\x00"+old.Ref+"\x00"), aad...))
		if err != nil {
			return nil, err
		}
		defer clear(dek)
		if len(dek) != 32 {
			return nil, errContentUndecryptable
		}
		wrap, err := gcmFor(keys[0].Key)
		if err != nil {
			return nil, err
		}
		return seal(wrap, dek, append([]byte("dek\x00"+keys[0].Ref+"\x00"), aad...))
	}
}

// agentTaskFor seals the run's task text when every condition of
// task_capture holds: the mode, content capture on, a content key, and an
// active content capture policy of the team that keeps requests and covers
// the key. nil otherwise: the run keeps the hash alone.
func (s *Server) agentTaskFor(ctx context.Context, c *config.Config, u *usageState, run *agentRun, now time.Time) *store.AgentRunTask {
	if run.taskText == "" || run.taskHash == "" || c.AgentRecognition.TaskCaptureChars() == 0 || !c.Features["content_capture"] || u.team == "" {
		return nil
	}
	policies, ok := s.contentPolicies(ctx, c)
	if !ok {
		return nil
	}
	p, found := policies[u.team]
	if !found || p.Disabled || p.Capture == "response" || len(p.Keys) > 0 && !corekit.ContainsString(p.Keys, u.keyID) || !p.Covers(u.operation) {
		return nil
	}
	// The policy's model filter, as the capture itself applies it.
	model := u.requestedModel
	if model == "" {
		model = u.model
	}
	if len(p.Models) > 0 && !corekit.ContainsString(p.Models, model) {
		return nil
	}
	// The policy's sample: a team that keeps one request in a hundred keeps
	// the task of about one run in a hundred.
	if !contentSampled(p.Rate()) {
		return nil
	}
	keys, err := config.ContentEncryptionKeys(c.Storage)
	if err != nil || len(keys) == 0 {
		return nil
	}
	days := p.RetentionDays
	if days <= 0 {
		days = 30
	}
	task, err := sealAgentTask(keys[0], u.team, u.organization, run.runID, run.taskText, now.AddDate(0, 0, days))
	if err != nil {
		s.log.WarnContext(ctx, "agent_run_task_seal_failed", "error", err)
		return nil
	}
	return task
}

// countAgentRunTools reads, in the handler and before the request's spans
// are sealed, which of the tool steps the request reports its run has not
// counted yet, for the request's trace: their spans and the run block's
// tool_steps. It decides no count: recordAgentRun offers every reported
// step and the store counts each call ID once per run. Unable to read in
// time (agentToolCountTimeout), the trace shows none.
func (s *Server) countAgentRunTools(r *http.Request, c *config.Config, event store.UsageEvent, u *usageState, status int) {
	run := u.agentRun
	if run == nil || run.runID == "" || s.store == nil || !agentRecognitionOn(c) || event.Team == "" || status >= 400 || len(run.candidates) == 0 || run.toolsCounted {
		return
	}
	run.toolsCounted = true
	// timeout-policy:fixed a read that fails open (the request adds no tool step; a later call offers them again) and holds the end of the response, so a longer bound buys nothing
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), agentToolCountTimeout)
	cancel = s.watchStep(ctx, "agent_run_tool_count", cancel)
	defer cancel()
	counted, err := s.store.AgentRunCountedCalls(ctx, event.Team, event.Organization, run.runID)
	if err != nil {
		s.log.ErrorContext(r.Context(), "agent_run_counted_calls_failed", "request_id", event.RequestID, "error", err)
		return
	}
	run.tools, run.toolsDropped, _ = freshAgentTools(run.candidates, counted, c.AgentRecognition.ToolStepLimit())
	s.agentToolSpans(r, u, run)
}

// recordAgentRun folds a recognized request into its run, after the usage
// row was written. It never affects the request. ctx bounds it with the
// rest of its job (afterResponse, or a deferred usage write).
func (s *Server) recordAgentRun(ctx context.Context, r *http.Request, c *config.Config, event store.UsageEvent, u *usageState, status int) {
	run := u.agentRun
	if run == nil || run.runID == "" || s.store == nil || !agentRecognitionOn(c) || event.Team == "" {
		// A run belongs to a team; a key without one has no reader.
		if run != nil {
			run.taskText = ""
		}
		return
	}
	ctx, cancel := s.backgroundStoreContext(ctx, 1500*time.Millisecond)
	defer cancel()
	o := store.AgentRunObservation{TeamID: event.Team, OrganizationID: event.Organization, RunID: run.runID, KeyID: event.KeyID, Principal: event.Principal, Agent: run.client, AgentType: run.agentType,
		RunBasis: run.runBasis, ParentRunID: run.parentRunID, ParentBasis: run.parentBasis, TaskHash: run.taskHash, At: event.At, ModelCalls: 1,
		WindowID: run.windowID, Compacted: run.compacted, RequestID: event.RequestID, TraceID: event.TraceID, SpawnTaskHashes: run.spawnHashes,
		LinkWindow: time.Duration(c.AgentRecognition.LinkWindow()) * time.Minute}
	if run.runBasis == store.AgentRunBasisDeclared && u.parentSessionID != "" {
		o.ParentRunID, o.ParentBasis = u.parentSessionID, store.AgentRunBasisDeclared
	}
	if run.turnStart {
		o.Turns = 1
	}
	if status >= 400 {
		// A refused or failed call is sent again with the same tail: its
		// turn and tool steps count when the call that succeeds brings them.
		o.Errors, o.Turns = 1, 0
	} else if len(run.candidates) > 0 {
		// Every step the request reports is offered: a client may write
		// several of one model answer, and a compaction or a retry sends
		// again what an earlier call reported, but the store takes the
		// call IDs the run already holds off the count under the run row's
		// lock (agentRunUpsert). Each tool step is therefore counted once
		// whatever the order or timing of the folds: a fold still pending
		// when the next call is read, two replicas, a retried fold. The
		// count never depends on a read made before the fold.
		tools, dropped, ids := freshAgentTools(run.candidates, nil, c.AgentRecognition.ToolStepLimit())
		o.CountedCallIDs, o.ToolSteps = ids, len(tools)+dropped
	}
	// A compaction or a helper call says nothing of how the run began.
	if run.class == config.AgentClassCompaction || run.class == config.AgentClassAuxiliary {
		o.TaskHash, o.WindowID, o.Compacted = "", "", false
	} else {
		// The call that begins a run sets its task. A later call carries
		// the same text and seals it only for a run that recorded none yet
		// (recognition began mid-run, or the first call's fold failed): one
		// read by the run's key, made only while task capture keeps text.
		seal := run.turn == 1 && run.turnStart
		if !seal && run.taskText != "" {
			if has, err := s.store.AgentRunHasTask(ctx, o.TeamID, o.OrganizationID, o.RunID); err == nil && !has {
				seal = true
			}
		}
		if seal {
			o.Task = s.agentTaskFor(ctx, c, u, run, time.Now())
		}
		o.ContinuesLookup = run.runBasis == store.AgentRunBasisDerived && run.compacted && run.taskHash == ""
	}
	run.taskText = ""
	if err := s.store.RecordAgentRun(ctx, o); err != nil {
		s.log.ErrorContext(r.Context(), "agent_run_record_failed", "request_id", event.RequestID, "error", err)
	}
}

// runAgentRunRetention removes expired task text and the runs past
// agent_recognition.retention_days. It runs whatever the flag says: turning
// recognition off must not keep what it stored.
func (s *Server) runAgentRunRetention(ctx context.Context) {
	if s.store == nil {
		return
	}
	c := s.config.Load()
	cutoff := time.Now().AddDate(0, 0, -c.AgentRecognition.Retention())
	deadline := time.Now().Add(20 * time.Second)
	var runs, tasks int64
	defer func() {
		if runs > 0 || tasks > 0 {
			s.log.InfoContext(ctx, "agent_run_retention", "deleted_runs", runs, "expired_tasks", tasks)
		}
	}()
	for time.Now().Before(deadline) {
		bounded, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
		r, t, err := s.store.PurgeAgentRuns(bounded, cutoff, 1000)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				s.log.ErrorContext(ctx, "agent_run_retention_failed", "error", err)
			}
			return
		}
		runs, tasks = runs+r, tasks+t
		if r < 1000 && t < 1000 {
			return
		}
	}
}

// --- admin API ---

func (s *Server) agentRunRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/agent-runs", s.listAgentRuns)
	mux.HandleFunc("GET /api/admin/agent-runs/settings", s.agentRecognitionSettings)
	mux.HandleFunc("GET /api/admin/agent-runs/{id}", s.readAgentRun)
}

// agentRunsReady gates the runs API: a console session, the flag, storage,
// and the reader's team scope (nil: every team).
func (s *Server) agentRunsReady(w http.ResponseWriter, r *http.Request) (adminSession, []string, bool) {
	if !s.requireSession(w, r, false) {
		return adminSession{}, nil, false
	}
	session, _ := s.readSession(r)
	c := s.current(r)
	if !agentRecognitionOn(c) || !c.Features["request_logs"] || !c.Features["usage_analytics"] {
		problem(w, 404, "feature_disabled", "Agent recognition is disabled")
		return session, nil, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Agent run storage unavailable", errNoStorage)
		return session, nil, false
	}
	// The session's teams and, for an organization administrator, the
	// runs recorded in its organization (also by a team that left).
	teams := readerScope(session)
	w.Header().Set("Cache-Control", "private, no-store")
	return session, teams, true
}

// agentTaskView is what a reader gets of a run's task. State is shown (the
// text follows), withheld (kept, and the reader lacks content_sent:read of
// the team), hash_only (task_capture kept no text), expired, unreadable
// (its content key is not configured) or none (the run shows no task).
type agentTaskView struct {
	State string `json:"state"`
	Text  string `json:"text,omitempty"`
	Chars int    `json:"chars,omitempty"`
}

type agentRunView struct {
	store.AgentRun
	Task agentTaskView `json:"task"`
}

// agentTaskViews decides, for each run, what the reader sees of its task,
// audits the reads in one write and decrypts only what was audited.
func (s *Server) agentTaskViews(r *http.Request, session adminSession, runs []store.AgentRun) []agentRunView {
	c := s.current(r)
	out := make([]agentRunView, len(runs))
	var grant *store.ContentReader
	grantRead := false
	var reads []store.AgentRunTaskRead
	var shown []int
	for i, run := range runs {
		out[i].AgentRun = run
		switch {
		case run.TaskHash == "":
			out[i].Task.State = "none"
		case run.TaskKeyRef == "":
			out[i].Task.State = "hash_only"
		case len(run.TaskCiphertext) == 0:
			out[i].Task.State = "expired"
		case !c.Features["content_capture"]:
			// Content capture was turned off: what it kept is not shown.
			out[i].Task.State = "withheld"
		default:
			if !grantRead {
				// A storage failure reads as no grant: the ladder alone
				// decides, never more than it gives.
				grant, _ = s.contentGrant(r.Context(), session)
				grantRead = true
			}
			if !contentAccessFor(c, session, grant, run.TeamID).Sent {
				out[i].Task.State = "withheld"
				continue
			}
			out[i].Task.State, out[i].Task.Chars = "unreadable", run.TaskChars
			reads = append(reads, store.AgentRunTaskRead{TeamID: run.TeamID, RunID: run.RunID})
			shown = append(shown, i)
		}
	}
	if len(reads) == 0 {
		return out
	}
	keys, err := config.ContentEncryptionKeys(c.Storage)
	if err != nil || len(keys) == 0 {
		return out
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	// Audited first: a read that cannot be recorded shows nothing.
	if err := s.store.AuditAgentRunTaskReads(store.WithAuditActor(ctx, corekit.ConsoleActor(session)), reads, requestIDOf(r)); err != nil {
		s.log.WarnContext(r.Context(), "agent_run_task_audit_failed", "request_id", requestIDOf(r), "error", err)
		for _, i := range shown {
			out[i].Task = agentTaskView{State: "withheld"}
		}
		return out
	}
	for _, i := range shown {
		if text, err := openAgentTask(keys, runs[i]); err == nil {
			out[i].Task.State, out[i].Task.Text = "shown", text
		}
	}
	return out
}

func parseAgentRunRange(r *http.Request) (from, to time.Time, ok bool) {
	v := r.URL.Query()
	to = time.Now().UTC().Add(time.Minute)
	if raw := v.Get("to"); raw != "" {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return from, to, false
		}
		to = t.UTC()
	}
	from = to.Add(-24 * time.Hour)
	if raw := v.Get("from"); raw != "" {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return from, to, false
		}
		from = t.UTC()
	}
	return from, to, from.Before(to) && to.Sub(from) <= explorerMaxRange+time.Hour
}

// listAgentRuns answers GET /api/admin/agent-runs: the runs active in a
// range, most recent first, with the agents seen in it.
func (s *Server) listAgentRuns(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.agentRunsReady(w, r)
	if !ok {
		return
	}
	v := r.URL.Query()
	from, to, ok := parseAgentRunRange(r)
	if !ok {
		problem(w, 400, "invalid_range", "from must be before to, both RFC 3339, at most 92 days apart")
		return
	}
	f := store.AgentRunFilter{Teams: teams, From: from, To: to, Team: v.Get("team"), Agent: v.Get("agent"), KeyID: v.Get("key"), Principal: v.Get("principal"), RunPrefix: v.Get("run"), Limit: 50}
	for name, value := range map[string]string{"team": f.Team, "agent": f.Agent, "key": f.KeyID, "principal": f.Principal, "run": f.RunPrefix} {
		if value != "" && (len(value) > 256 || !validEndUserBounded(value, 256)) {
			problem(w, 400, "invalid_request", name+" must be at most 256 printable characters")
			return
		}
	}
	if f.Team != "" {
		named, admitted := namedReaderScope(session, teams, f.Team)
		if !admitted {
			problem(w, 403, "team_forbidden", "This team is outside the session membership")
			return
		}
		f.Teams, teams = named, named
	}
	switch v.Get("scope") {
	case "", "roots":
		f.Roots = true
	case "all":
	default:
		problem(w, 400, "invalid_request", "scope must be roots or all")
		return
	}
	if raw := v.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			problem(w, 400, "invalid_request", "limit must be 1 to 200")
			return
		}
		f.Limit = n
	}
	if raw := v.Get("cursor"); raw != "" {
		cur, err := store.ParseAgentRunCursor(raw)
		if err != nil {
			problem(w, 400, "invalid_request", "cursor is not one this endpoint returned")
			return
		}
		f.Cursor = cur
	}
	limit := f.Limit
	f.Limit = limit + 1
	if f.Limit > 200 {
		f.Limit = 200
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	runs, err := s.store.ListAgentRuns(ctx, f)
	if err != nil {
		s.failAs(w, r, "agent_runs_failed", 503, "storage_unavailable", "Agent runs unavailable", err)
		return
	}
	next := ""
	if len(runs) > limit {
		runs = runs[:limit]
		last := runs[len(runs)-1]
		next = store.EncodeAgentRunCursor(store.AgentRunCursor{LastAt: last.LastAt, TeamID: last.TeamID, RunID: last.RunID})
	}
	agents, err := s.store.AgentRunAgents(ctx, teams, from, to)
	if err != nil {
		agents = []string{}
	}
	c := s.current(r)
	corekit.WriteJSON(w, 200, map[string]any{"runs": s.agentTaskViews(r, session, runs), "next_cursor": next, "agents": agents, "from": from, "to": to,
		"task_capture": c.AgentRecognition.TaskCaptureMode(), "tool_names_shown": effectiveConsolePermissions(session)[permContentStructure]})
}

// validEndUserBounded is validEndUser with another length bound.
func validEndUserBounded(v string, max int) bool {
	if len(v) > max {
		return false
	}
	for len(v) > 128 {
		if !corekit.ValidEndUser(v[:128]) {
			return false
		}
		v = v[128:]
	}
	return v == "" || corekit.ValidEndUser(v)
}

// agentThreadStep is one step of a run's thread.
type agentThreadStep struct {
	// Kind is model_call (a request the gateway served), tool (a tool step
	// the client reported or a transcript named), turn (a turn of a
	// transcript), transcript_call (a model call a transcript named) or
	// compaction (where the client replaced its context with a summary).
	Kind  string    `json:"kind"`
	RunID string    `json:"run_id"`
	At    time.Time `json:"at"`
	// Source is traffic (the gateway saw the request) or transcript (a
	// client plugin uploaded it).
	Source       string `json:"source"`
	DurationMS   int64  `json:"duration_ms"`
	Status       string `json:"status"`
	HTTPStatus   *int   `json:"http_status,omitempty"`
	TraceID      string `json:"trace_id"`
	SpanID       string `json:"span_id"`
	ParentSpanID string `json:"parent_span_id,omitempty"`
	RequestID    string `json:"request_id,omitempty"`
	Model        string `json:"model,omitempty"`
	Provider     string `json:"provider,omitempty"`
	InputTokens  *int64 `json:"input_tokens,omitempty"`
	OutputTokens *int64 `json:"output_tokens,omitempty"`
	// CostUSD is set only for a reader who sees costs.
	CostUSD   *string `json:"cost_usd,omitempty"`
	Class     string  `json:"class,omitempty"`
	Turn      int     `json:"turn,omitempty"`
	TurnStart bool    `json:"turn_start,omitempty"`
	Window    string  `json:"window,omitempty"`
	// Tool is the tool's name, for a reader with content_structure:read.
	Tool       string `json:"tool,omitempty"`
	ToolFailed bool   `json:"tool_failed,omitempty"`
	// Basis is observed (the gateway saw it), reported (the client's next
	// request reported it) or uploaded (a transcript).
	Basis string `json:"basis"`
}

type agentThreadView struct {
	Run           agentRunView      `json:"run"`
	Parent        *agentRunView     `json:"parent,omitempty"`
	Branches      []agentRunView    `json:"branches"`
	Continuations []agentRunView    `json:"continuations"`
	Steps         []agentThreadStep `json:"steps"`
	// StepsTruncated: only the latest steps of a run are listed.
	StepsTruncated    bool              `json:"steps_truncated"`
	BranchesTruncated bool              `json:"branches_truncated"`
	Source            string            `json:"source"`
	ToolNamesShown    bool              `json:"tool_names_shown"`
	ValuationShown    bool              `json:"valuation_shown"`
	Gaps              []journeyGap      `json:"gaps"`
	Basis             map[string]string `json:"basis"`
}

const (
	// agentThreadSpanPages × 200 is the most spans read of one run.
	agentThreadSpanPages = 5
	// agentThreadRuns is the most runs of a family whose steps are read.
	agentThreadRuns = 20
)

// runAttrs is the run block a request span keeps.
type runAttrs struct {
	Class     string `json:"class"`
	Turn      int    `json:"turn"`
	TurnStart bool   `json:"turn_start"`
	Compacted bool   `json:"compacted"`
	Window    string `json:"window"`
}

// agentRunSpans reads the latest spans of one run from the engine that
// holds them, oldest first.
// agentRunScope is the reader scope of what belongs to a run the reader
// was shown: the team's rows of the organization the run was recorded in.
// A team keeps its ID when it moves, and a run its former organization
// recorded is made of the spans and runs recorded there, not of the team's
// of now.
func agentRunScope(run store.AgentRun) []string {
	if run.OrganizationID == "" {
		return []string{run.TeamID}
	}
	return []string{store.OrganizationTeamScope(run.OrganizationID, run.TeamID)}
}

func (s *Server) agentRunSpans(ctx context.Context, run store.AgentRun) ([]store.SpanRow, bool, error) {
	q := store.TraceQuery{Scope: store.TraceScopeSpans, Teams: agentRunScope(run), From: run.FirstAt.Add(-time.Hour), To: run.LastAt.Add(time.Hour), Limit: 200, Attributes: true,
		Terms: []store.TraceTerm{{Field: "session", Op: store.TermEq, Value: run.RunID}}}
	var all []store.SpanRow
	truncated := false
	for page := 0; page < agentThreadSpanPages; page++ {
		q.Limit = 201
		rows, err := s.explorerSpans(ctx, q)
		if err != nil {
			return nil, false, err
		}
		more := len(rows) > 200
		if more {
			rows = rows[:200]
		}
		all = append(all, rows...)
		if !more {
			break
		}
		last := rows[len(rows)-1]
		after := store.SpanCursor(last)
		q.After = &after
		truncated = page == agentThreadSpanPages-1
	}
	sort.SliceStable(all, func(i, j int) bool {
		if !all[i].StartedAt.Equal(all[j].StartedAt) {
			return all[i].StartedAt.Before(all[j].StartedAt)
		}
		return all[i].SpanID < all[j].SpanID
	})
	return all, truncated, nil
}

// threadSteps turns a run's spans into steps and places the compaction
// dividers: where a compacted context window begins.
func threadSteps(run store.AgentRun, spans []store.SpanRow, toolNames, costs bool) []agentThreadStep {
	var out []agentThreadStep
	window := ""
	for _, sp := range spans {
		step := agentThreadStep{RunID: run.RunID, At: sp.StartedAt, DurationMS: sp.DurationUS / 1000, Status: sp.Status, HTTPStatus: sp.HTTPStatus, TraceID: sp.TraceID, SpanID: sp.SpanID, ParentSpanID: sp.ParentSpanID, RequestID: sp.RequestID}
		var attrs struct {
			Run            *runAttrs `json:"run"`
			Tool           string    `json:"tool"`
			Failed         bool      `json:"reported_error"`
			Operation      string    `json:"gen_ai.operation.name"`
			TranscriptKind string    `json:"transcript_kind"`
		}
		if len(sp.Attributes) > 0 {
			_ = json.Unmarshal(sp.Attributes, &attrs)
		}
		switch {
		case sp.Kind == store.SpanKindRequest:
			step.Kind, step.Source, step.Basis = "model_call", "traffic", "observed"
			step.Model, step.Provider, step.InputTokens, step.OutputTokens = sp.Model, sp.Provider, sp.InputTokens, sp.OutputTokens
			if costs {
				step.CostUSD = sp.CostUSD
			}
			if a := attrs.Run; a != nil {
				step.Class, step.Turn, step.TurnStart, step.Window = a.Class, a.Turn, a.TurnStart, a.Window
				// A compacted window the run was not in before: the client
				// replaced its context with a summary just before this call.
				if a.Class != config.AgentClassCompaction && a.Class != config.AgentClassAuxiliary && a.Window != "" {
					if a.Compacted && a.Window != window {
						out = append(out, agentThreadStep{Kind: "compaction", RunID: run.RunID, At: sp.StartedAt, Source: "traffic", Basis: "observed", Status: "ok", TraceID: sp.TraceID, SpanID: sp.SpanID, Window: a.Window})
					}
					window = a.Window
				}
			}
		case sp.Kind == store.SpanKindTool && sp.Subkind == spanSubkindClientTool:
			step.Kind, step.Source, step.Basis, step.ToolFailed = "tool", "traffic", "reported", attrs.Failed
			if toolNames {
				step.Tool = attrs.Tool
			}
		case sp.Kind == store.SpanKindApp && sp.Subkind == spanSubkindTranscriptTurn:
			step.Kind, step.Source, step.Basis = "turn", "transcript", "uploaded"
		case sp.Kind == store.SpanKindApp && sp.Subkind == spanSubkindTranscriptCall:
			step.Kind, step.Source, step.Basis = "transcript_call", "transcript", "uploaded"
			step.Model, step.InputTokens, step.OutputTokens = sp.Model, sp.InputTokens, sp.OutputTokens
		case sp.Kind == store.SpanKindApp && sp.Subkind == spanSubkindTranscriptTool:
			step.Kind, step.Source, step.Basis, step.ToolFailed = "tool", "transcript", "uploaded", sp.Status == "error"
			if toolNames {
				step.Tool = attrs.Tool
			}
		case sp.Kind == store.SpanKindApp && sp.Subkind == spanSubkindTranscriptCompaction:
			step.Kind, step.Source, step.Basis = "compaction", "transcript", "uploaded"
		default:
			// Routing, attempts, caches and guardrails belong to the trace
			// view of a request, not to the thread.
			continue
		}
		out = append(out, step)
	}
	return out
}

// readAgentRun answers GET /api/admin/agent-runs/{id}: the run, the runs it
// spawned, and their steps as one thread.
func (s *Server) readAgentRun(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.agentRunsReady(w, r)
	if !ok {
		return
	}
	c := s.current(r)
	if !c.Features["span_store"] {
		problem(w, 404, "feature_disabled", "Span store is disabled")
		return
	}
	id := r.PathValue("id")
	if !corekit.ValidEndUser(id) {
		problem(w, 400, "invalid_run_id", "Run ID must be 1–128 printable characters")
		return
	}
	team := r.URL.Query().Get("team")
	if team != "" {
		named, admitted := namedReaderScope(session, teams, team)
		if !validEndUserBounded(team, 256) || !admitted {
			// A team outside the membership answers like a missing run.
			problem(w, 404, "run_not_found", "Agent run not found")
			return
		}
		teams = named
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	run, err := s.store.ReadAgentRun(ctx, teams, team, id)
	if errors.Is(err, pgx.ErrNoRows) {
		problem(w, 404, "run_not_found", "Agent run not found")
		return
	}
	if err != nil {
		s.failAs(w, r, "agent_run_failed", 503, "storage_unavailable", "Agent run unavailable", err)
		return
	}
	branches, continuations, branchesTruncated, err := s.store.AgentRunFamily(ctx, run)
	if err != nil {
		s.failAs(w, r, "agent_run_failed", 503, "storage_unavailable", "Agent run unavailable", err)
		return
	}
	// The family is the run's own team and organization, which the reader
	// was just shown to see: no further scope is needed for it.
	family := append([]store.AgentRun{run}, branches...)
	var parent *store.AgentRun
	if run.ParentRunID != "" {
		if p, err := s.store.ReadAgentRun(ctx, agentRunScope(run), run.TeamID, run.ParentRunID); err == nil && p.OrganizationID == run.OrganizationID {
			parent = &p
		}
	}
	grant, _ := s.contentGrant(ctx, session)
	toolNames := contentAccessFor(c, session, grant, run.TeamID).Structure
	_, _, _, costs := s.spanVisibility(r, session)
	view := agentThreadView{Branches: []agentRunView{}, Continuations: []agentRunView{}, Steps: []agentThreadStep{}, Gaps: []journeyGap{}, BranchesTruncated: branchesTruncated,
		Source: spanSourceDatabase, ToolNamesShown: toolNames, ValuationShown: costs,
		Basis: map[string]string{"observed": "A request the gateway served.", "reported": "A tool step the client's next request reported: the gateway did not see it run, so it has no duration.",
			"uploaded": "From a transcript a client plugin uploaded; not checked against the traffic.", "transcript": "Named only by a transcript a client plugin uploaded.", "client": "The client's own ID, read from its request.", "derived": "A keyed digest the gateway computed from what the run keeps sending unchanged.",
			"declared": "Declared with X-Gateway-Session-Id.", "inferred": "A tool call that started a subagent carried the same task as this run began with."}}
	if s.base.Spans.AnalyticsStoreEngine() {
		view.Source = spanSourceAnalyticsStore
	}
	for i, member := range family {
		if i >= agentThreadRuns {
			view.Gaps = append(view.Gaps, journeyGap{Code: "branch_steps_omitted", Message: "Only the steps of the run and of its first " + strconv.Itoa(agentThreadRuns-1) + " branches are listed; open a branch to read its own."})
			break
		}
		spans, truncated, err := s.agentRunSpans(ctx, member)
		if err != nil {
			s.explorerFailure(w, r, err)
			return
		}
		view.StepsTruncated = view.StepsTruncated || truncated
		view.Steps = append(view.Steps, threadSteps(member, spans, toolNames, costs)...)
	}
	sort.SliceStable(view.Steps, func(i, j int) bool { return view.Steps[i].At.Before(view.Steps[j].At) })
	views := s.agentTaskViews(r, session, append(append(append([]store.AgentRun{}, family...), continuations...), optionalRun(parent)...))
	view.Run = views[0]
	view.Branches = append(view.Branches, views[1:len(family)]...)
	view.Continuations = append(view.Continuations, views[len(family):len(family)+len(continuations)]...)
	if parent != nil {
		view.Parent = &views[len(views)-1]
	}
	gap := func(code, message string) { view.Gaps = append(view.Gaps, journeyGap{Code: code, Message: message}) }
	gap("content_not_recorded", "Prompts, answers, tool arguments and tool results are not part of a run; the trace of a model call shows its captured content to readers the capture policy and their role allow.")
	gap("tool_steps_reported", "A tool the client ran itself appears when the client's next request reports its result; a tool whose result was never sent back does not appear.")
	if view.StepsTruncated {
		gap("steps_truncated", "Only the latest "+strconv.Itoa(agentThreadSpanPages*200)+" spans of a run are read.")
	}
	if len(view.Steps) == 0 {
		gap("no_spans", "No span of this run is stored: the span store was off or sampled the requests out (spans.sample_rate), or they are past spans.retention_days.")
	}
	if run.RunBasis == store.AgentRunBasisDerived {
		gap("run_derived", "The client sent no run ID: the run is the requests of one key that begin with the same messages, from one beginning request to the next. Two such runs going on at the same time are not told apart.")
	}
	if !toolNames {
		gap("tool_names_withheld", "Tool names are shown to readers with content_structure:read of the run's team.")
	}
	corekit.WriteJSON(w, 200, view)
}

func optionalRun(r *store.AgentRun) []store.AgentRun {
	if r == nil {
		return nil
	}
	return []store.AgentRun{*r}
}

// agentRecognitionSettings answers GET /api/admin/agent-runs/settings: the
// effective agent_recognition block, each value with its source, and the
// rules in the order they are tried.
func (s *Server) agentRecognitionSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, s.agentRecognitionView(c))
}

type agentRuleView struct {
	config.AgentClientRule
	// Origin is yaml (agent_recognition.clients) or builtin.
	Origin string `json:"origin"`
}

func (s *Server) agentRecognitionView(c *config.Config) map[string]any {
	a := c.AgentRecognition
	rules := []agentRuleView{}
	for _, rule := range a.Clients {
		rules = append(rules, agentRuleView{AgentClientRule: rule, Origin: "yaml"})
	}
	if a.BuiltinsOn() {
		for _, rule := range config.BuiltinAgentClients() {
			rules = append(rules, agentRuleView{AgentClientRule: rule, Origin: "builtin"})
		}
	}
	_, keySource := s.agentRunKey()
	taskReady := "ready"
	keys, err := config.ContentEncryptionKeys(c.Storage)
	switch {
	case a.TaskCaptureChars() == 0:
		taskReady = "off"
	case !c.Features["content_capture"]:
		taskReady = "content_capture_off"
	case err != nil || len(keys) == 0:
		taskReady = "content_key_missing"
	}
	return map[string]any{
		"enabled":             agentRecognitionOn(c),
		"transcript_ingest":   agentRecognitionOn(c) && c.Features[agentTranscriptIngestFlag] && c.Features["span_store"],
		"builtin_clients":     a.BuiltinsOn(),
		"unknown_client":      a.UnknownClientMode(),
		"derive_run":          a.DerivesRun(),
		"task_capture":        a.TaskCaptureMode(),
		"task_capture_chars":  a.TaskCaptureChars(),
		"task_capture_state":  taskReady,
		"link_window_minutes": a.LinkWindow(),
		"max_tool_steps":      a.ToolStepLimit(),
		"retention_days":      a.Retention(),
		"transcript_ingest_limits": map[string]int{
			"max_request_bytes": a.IngestBytes(),
			"max_spans":         a.IngestSpans(),
		},
		"clients": rules,
		// digest_key says which secret keys the derived run IDs and the task
		// hashes. process means none is configured: each replica and each
		// restart derives other IDs, so runs split.
		"digest_key":       keySource,
		"sources":          a.Sources(),
		"restart_required": false,
	}
}
