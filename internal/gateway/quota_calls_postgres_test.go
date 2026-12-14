package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testdatabase"
)

// Per-call budgets: an agent call, an MCP tool call, a fine-tuning job and
// a container spent money no key budget saw. Each is now reserved at its
// approved per-call rate before the upstream is called and settled once
// after: one call at the rate on a whole success answer, a known zero on a
// refusal before work, unknown (held) when the upstream failed or never
// answered, released when nothing was sent. A budget with no approved rate
// refuses the call (422) and an exhausted one refuses it (429), the
// upstream untouched either way; a zero rate is a known zero; every
// counter is what the ledger accounts for, and one organization's budget
// never sees another's calls.

// callUpstream is one fake upstream for the four priced kinds: an A2A
// agent (/a2a), an AG-UI agent (/agui), an MCP server (/mcp) and the
// OpenAI files, fine-tuning and Containers APIs (/v1). mode decides how
// the billed operation answers; every other request (MCP initialize and
// listing, file copies, deletes) answers normally.
type callUpstream struct {
	mode   atomic.Value
	billed atomic.Int32
	seq    atomic.Int32
}

func newCallUpstream(t *testing.T) (*callUpstream, string) {
	u := &callUpstream{}
	u.mode.Store("ok")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var rpc struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(raw, &rpc)
		billed := r.Method == http.MethodPost && (r.URL.Path == "/a2a" || r.URL.Path == "/agui" || r.URL.Path == "/v1/fine_tuning/jobs" || r.URL.Path == "/v1/containers" || r.URL.Path == "/mcp" && rpc.Method == "tools/call")
		if billed {
			u.billed.Add(1)
			switch u.mode.Load() {
			case "boom":
				w.WriteHeader(http.StatusInternalServerError)
				return
			case "refuse":
				if r.URL.Path == "/mcp" {
					// The one refusal an MCP transport proves: the
					// server refused the credential.
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"refused","type":"invalid_request_error"}}`))
				return
			case "drop":
				if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
					_ = conn.Close()
				}
				return
			case "cut":
				// An accepted stream that breaks before its end.
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"partial\":true}\n\n"))
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}
		}
		n := u.seq.Add(1)
		switch {
		case r.URL.Path == "/a2a" && rpc.Method == "message/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":" + string(rpc.ID) + ",\"result\":{\"kind\":\"status-update\",\"final\":true}}\n\n"))
		case r.URL.Path == "/a2a":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(rpc.ID) + `,"result":{"kind":"message","role":"agent","messageId":"a` + fmt.Sprint(n) + `","parts":[{"kind":"text","text":"ok"}]}}`))
		case r.URL.Path == "/agui":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(aguiEvents))
		case r.URL.Path == "/mcp":
			if rpc.Method == "notifications/initialized" {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			if r.Method == http.MethodDelete {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			var result any
			switch rpc.Method {
			case "initialize":
				w.Header().Set("Mcp-Session-Id", "call-budget-session")
				result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
			case "tools/list":
				tools := []any{}
				for _, name := range []string{"lookup", "free", "unpriced"} {
					tools = append(tools, map[string]any{"name": name, "inputSchema": map[string]any{"type": "object"}})
				}
				result = map[string]any{"tools": tools}
			case "tools/call":
				result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/files":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"file-up-` + fmt.Sprint(n) + `","object":"file","purpose":"fine-tune"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/fine_tuning/jobs":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"ftjob-` + fmt.Sprint(n) + `","object":"fine_tuning.job","model":"x","status":"validating_files","created_at":1,"result_files":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/containers":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"cntr_` + fmt.Sprint(n) + `","object":"container","name":"box","status":"running","created_at":1}`))
		case r.Method == http.MethodDelete:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"deleted":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return u, srv.URL
}

const (
	acmeCallToken   = "gw_acme_calls_token_with_enough_entropy_for_auth"
	globexCallToken = "gw_globex_calls_token_with_enough_entropy_for_auth"
	callsAdminToken = "gw_admin_calls_token_with_enough_entropy"
	// callRate is the approved per-call rate, US$0.25, in 1e-12 USD.
	callRate = int64(250_000_000_000)
)

// callBudgetFixture is a gateway on a PostgreSQL database of its own with
// two organizations, a US$1 monthly budget each, and the priced, free and
// unpriced subject of each kind: agents echo, echo-free and echo-unpriced
// (A2A) and run, run-free and run-unpriced (AG-UI); the tools lookup, free
// and unpriced of the MCP server tools; the fine-tuning aliases tune,
// tune-free and tune-unpriced; containers of 1g, 4g and 16g.
type callBudgetFixture struct {
	s        *Server
	db       *store.Store
	conn     *pgx.Conn
	upstream *callUpstream
	files    map[string]string // token -> uploaded training file
}

func newCallBudgetFixture(t *testing.T) *callBudgetFixture {
	upstream, base := newCallUpstream(t)
	db, url := isolatedPostgresStore(t)
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	t.Setenv("TEST_CALLS_DB", url)
	t.Setenv("TEST_CALLS_MCP_SECRET", "synthetic-mcp-credential")
	openai := config.Provider{ID: "oai", Protocol: "openai", BaseURL: base + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"}
	teams := []string{"acme-team", "globex-team"}
	scopes := []string{"route:*", "agents:invoke", "mcp:read", "mcp:execute", "batches:write"}
	models := []string{"tune", "tune-free", "tune-unpriced", "box"}
	c := &config.Config{Version: 1, Features: map[string]bool{}, Providers: []config.Provider{openai},
		Keys: []config.Key{
			{ID: "acme-key", Principal: "acme-app", Kind: "service_account", Team: "acme-team", SHA256: sha256Hex(acmeCallToken), AllowedModels: models, Scopes: scopes},
			{ID: "globex-key", Principal: "globex-app", Kind: "service_account", Team: "globex-team", SHA256: sha256Hex(globexCallToken), AllowedModels: models, Scopes: scopes},
		},
		Organizations: []config.Organization{{ID: "acme", Name: "Acme", Teams: []string{"acme-team"}}, {ID: "globex", Name: "Globex", Teams: []string{"globex-team"}}},
		Models: []config.Model{
			{ID: "tune", Capabilities: []string{"fine_tuning"}, Targets: []config.Target{{Provider: "oai", Model: "ft-base"}}},
			{ID: "tune-free", Capabilities: []string{"fine_tuning"}, Targets: []config.Target{{Provider: "oai", Model: "ft-free"}}},
			{ID: "tune-unpriced", Capabilities: []string{"fine_tuning"}, Targets: []config.Target{{Provider: "oai", Model: "ft-none"}}},
			{ID: "box", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "oai", Model: "gpt-x"}}},
		},
	}
	for _, id := range []string{"echo", "echo-free", "echo-unpriced"} {
		c.Agents = append(c.Agents, config.Agent{ID: id, Name: id, URL: base + "/a2a", Teams: teams})
	}
	for _, id := range []string{"run", "run-free", "run-unpriced"} {
		c.Agents = append(c.Agents, config.Agent{ID: id, Name: id, Protocol: config.AgentProtocolAGUI, URL: base + "/agui", Teams: teams})
	}
	grants := []config.MCPToolGrant{}
	for _, name := range []string{"lookup", "free", "unpriced", "costly"} {
		grants = append(grants, config.MCPToolGrant{Name: name, AllowedTeamIDs: teams})
	}
	c.MCP = []config.MCPServer{{ID: "tools", Name: "Tools", URL: base + "/mcp", Transport: "streamable_http"}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{base}, AllowLoopbackHTTP: true, Servers: []config.MCPExecutionServer{{ID: "tools", EndpointURL: base + "/mcp", CredentialEnv: "TEST_CALLS_MCP_SECRET", Tools: grants}}}
	for _, flag := range []string{"budget_limits", "quota_management", "organizations", "team_management", "ui", "durable_usage", "usage_analytics", "a2a_agents", "ag_ui_agents", "mcp_registry", "mcp_execution", "batches", "fine_tuning", "openai_responses", "containers"} {
		c.Features[flag] = true
	}
	agent := func(id, usd string) config.QuotaRate {
		for _, a := range c.Agents {
			if a.ID == id {
				return config.QuotaRate{ProviderID: id, Model: "agent", Unit: config.QuotaUnitAgentCall, Variant: a.EffectiveProtocol(), UnitUSD: usd, Connection: config.QuotaAgentConnection(a), Revision: "calls_v1"}
			}
		}
		t.Fatal("no agent", id)
		return config.QuotaRate{}
	}
	tool := func(name, usd string) config.QuotaRate {
		return config.QuotaRate{ProviderID: "tools", Model: name, Unit: config.QuotaUnitToolCall, Variant: "mcp", UnitUSD: usd, Connection: config.QuotaToolConnection(c.MCPExecution.Servers[0]), Revision: "calls_v1"}
	}
	provider := func(unit, model, variant, usd string) config.QuotaRate {
		// An approval is stored by provider, model and revision: the rates
		// of one model's variants each have their own revision.
		return config.QuotaRate{ProviderID: "oai", Model: model, Unit: unit, Variant: variant, UnitUSD: usd, Connection: config.QuotaConnection(openai), Revision: "calls_" + variant}
	}
	c.Quotas = config.QuotaConfig{
		Policies: []config.QuotaPolicy{
			{ID: "acme", Subject: config.TenantSubject, SubjectID: "acme", BudgetUSD: "1", BudgetPeriod: "month"},
			{ID: "globex", Subject: config.TenantSubject, SubjectID: "globex", BudgetUSD: "1", BudgetPeriod: "month"},
		},
		Rates: []config.QuotaRate{
			agent("echo", "0.25"), agent("echo-free", "0"), agent("run", "0.25"), agent("run-free", "0"),
			tool("lookup", "0.25"), tool("free", "0"), tool("costly", "2"),
			provider(config.QuotaUnitFineTuningJob, "ft-base", "supervised", "0.25"), provider(config.QuotaUnitFineTuningJob, "ft-free", "supervised", "0"),
			provider(config.QuotaUnitContainer, "container", "1g", "0.25"), provider(config.QuotaUnitContainer, "container", "4g", "0"),
		},
	}
	c.Storage.DatabaseURLEnv = "TEST_CALLS_DB"
	c.Storage.Database.AdmissionTimeout = gatewaytest.AdmissionTimeout
	c.Storage.Database.AdminTimeout, c.Storage.Database.BackgroundTimeout = gatewaytest.AdmissionTimeout, gatewaytest.AdmissionTimeout
	t.Setenv("TEST_ADMIN_HASH", sha256Hex(callsAdminToken))
	t.Setenv("TEST_SESSION_KEY", strings.Repeat("k", 32))
	c.Admin = config.Admin{TokenSHA256Env: "TEST_ADMIN_HASH", SessionKeyEnv: "TEST_SESSION_KEY", AllowInsecureHTTP: true}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.SetStore(db, 0)
	ctx := context.Background()
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureDeclaredOrganizations(ctx, c.Organizations); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	f := &callBudgetFixture{s: s, db: db, conn: reviewQuotaConnection(t, url), upstream: upstream, files: map[string]string{}}
	for _, token := range []string{acmeCallToken, globexCallToken} {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("purpose", "fine-tune")
		part, _ := mw.CreateFormFile("file", "train.jsonl")
		_, _ = part.Write([]byte(fineTuneExamples))
		_ = mw.Close()
		r := httptest.NewRequest(http.MethodPost, "/v1/files", &body)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", mw.FormDataContentType())
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		var file struct{ ID string }
		_ = json.Unmarshal(w.Body.Bytes(), &file)
		if w.Code != 200 || file.ID == "" {
			t.Fatal("training file", w.Code, w.Body.String())
		}
		f.files[token] = file.ID
	}
	return f
}

// callKind sends one call of a kind for a subject: "priced", "free" (a
// zero rate) or "unpriced" (no rate).
type callKind struct {
	name string
	unit string
	send func(f *callBudgetFixture, token, subject string) *httptest.ResponseRecorder
}

func (f *callBudgetFixture) post(token, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	// MCP execution sets a read deadline on its body.
	f.s.Handler().ServeHTTP(mcpExecutionRecorder{w}, r)
	return w
}

var callKinds = []callKind{
	{"a2a", config.QuotaUnitAgentCall, func(f *callBudgetFixture, token, subject string) *httptest.ResponseRecorder {
		agent := map[string]string{"priced": "echo", "free": "echo-free", "unpriced": "echo-unpriced"}[subject]
		return f.post(token, "/a2a/"+agent, `{"jsonrpc":"2.0","id":1,"method":"message/send","params":{"message":{"role":"user","messageId":"m-`+fmt.Sprint(f.upstream.seq.Add(1))+`","parts":[{"kind":"text","text":"hi"}]}}}`)
	}},
	{"ag_ui", config.QuotaUnitAgentCall, func(f *callBudgetFixture, token, subject string) *httptest.ResponseRecorder {
		agent := map[string]string{"priced": "run", "free": "run-free", "unpriced": "run-unpriced"}[subject]
		return f.post(token, "/ag-ui/"+agent, `{"threadId":"t-`+fmt.Sprint(f.upstream.seq.Add(1))+`","runId":"r","messages":[],"tools":[],"context":[],"state":{},"forwardedProps":{}}`)
	}},
	{"mcp", config.QuotaUnitToolCall, func(f *callBudgetFixture, token, subject string) *httptest.ResponseRecorder {
		tool := map[string]string{"priced": "lookup", "free": "free", "unpriced": "unpriced"}[subject]
		return f.post(token, "/v1/mcp/servers/tools/tools/call", `{"name":"`+tool+`","arguments":{}}`)
	}},
	{"fine_tuning", config.QuotaUnitFineTuningJob, func(f *callBudgetFixture, token, subject string) *httptest.ResponseRecorder {
		model := map[string]string{"priced": "tune", "free": "tune-free", "unpriced": "tune-unpriced"}[subject]
		return f.post(token, "/v1/fine_tuning/jobs", `{"model":"`+model+`","training_file":"`+f.files[token]+`"}`)
	}},
	{"containers", config.QuotaUnitContainer, func(f *callBudgetFixture, token, subject string) *httptest.ResponseRecorder {
		memory := map[string]string{"priced": "1g", "free": "4g", "unpriced": "16g"}[subject]
		return f.post(token, "/v1/containers", `{"name":"box","model":"box","memory_limit":"`+memory+`"}`)
	}},
}

func (f *callBudgetFixture) used(t *testing.T, org string) int64 {
	t.Helper()
	var n int64
	if err := f.conn.QueryRow(context.Background(), `SELECT coalesce(sum(used),0) FROM gateway_quota_counters WHERE subject='tenant' AND subject_id=$1 AND dimension='month'`, org).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// reservation is a call's reservation as stored: its state and settled
// amount.
func (f *callBudgetFixture) reservation(t *testing.T, w *httptest.ResponseRecorder) (string, string, *int64) {
	t.Helper()
	id := w.Header().Get("X-Gateway-Quota-Reservation")
	if id == "" {
		t.Fatalf("no reservation: %d %s", w.Code, w.Body.String())
	}
	var state, unit string
	var actual *int64
	if err := f.conn.QueryRow(context.Background(), `SELECT state,measurement_unit,actual_units FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&state, &unit, &actual); err != nil {
		t.Fatal(err)
	}
	return id, state + "/" + unit, actual
}

func (f *callBudgetFixture) reservations(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_quota_reservations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPerCallBudgetsPostgres(t *testing.T) {
	for _, kind := range callKinds {
		t.Run(kind.name, func(t *testing.T) {
			f := newCallBudgetFixture(t)
			expect := func(step string, w *httptest.ResponseRecorder, state string, actual *int64, acme int64) string {
				t.Helper()
				id, got, settled := f.reservation(t, w)
				if got != state+"/"+kind.unit || (actual == nil) != (settled == nil) || actual != nil && *actual != *settled {
					t.Fatalf("%s: reservation %s at %v, want %s/%s at %v (%d %s)", step, got, settled, state, kind.unit, actual, w.Code, w.Body.String())
				}
				if used := f.used(t, "acme"); used != acme {
					t.Fatalf("%s: acme's budget holds %d, want %d", step, used, acme)
				}
				return id
			}
			rate, zero := callRate, int64(0)

			// A whole success answer settles one call at the rate.
			ok := kind.send(f, acmeCallToken, "priced")
			if ok.Code != 200 {
				t.Fatal("call", ok.Code, ok.Body.String())
			}
			first := expect("success", ok, "settled", &rate, callRate)
			// A failed or unanswered call may have run: held, never zero.
			f.upstream.mode.Store("boom")
			expect("server error", kind.send(f, acmeCallToken, "priced"), "unknown", nil, 2*callRate)
			f.upstream.mode.Store("drop")
			expect("dropped connection", kind.send(f, acmeCallToken, "priced"), "unknown", nil, 3*callRate)
			// A refusal before any work is a known zero.
			f.upstream.mode.Store("refuse")
			expect("refusal", kind.send(f, acmeCallToken, "priced"), "settled", &zero, 3*callRate)
			f.upstream.mode.Store("ok")
			// A zero rate declares the call free: a known zero, not unpriced.
			expect("zero rate", kind.send(f, acmeCallToken, "free"), "settled", &zero, 3*callRate)

			// No approved rate under a budget: refused, nothing sent.
			billed, reserved := f.upstream.billed.Load(), f.reservations(t)
			unpriced := kind.send(f, acmeCallToken, "unpriced")
			if unpriced.Code != 422 || !strings.Contains(unpriced.Body.String(), "quota_profile_unsupported") || f.upstream.billed.Load() != billed || f.reservations(t) != reserved {
				t.Fatalf("unpriced call: %d %s, upstream %d -> %d", unpriced.Code, unpriced.Body.String(), billed, f.upstream.billed.Load())
			}

			// The budget's last quarter, then the budget is spent.
			expect("last call", kind.send(f, acmeCallToken, "priced"), "settled", &rate, 4*callRate)
			billed = f.upstream.billed.Load()
			over := kind.send(f, acmeCallToken, "priced")
			if over.Code != 429 || !strings.Contains(over.Body.String(), "quota_exceeded") || f.upstream.billed.Load() != billed {
				t.Fatalf("over budget: %d %s, upstream %d -> %d", over.Code, over.Body.String(), billed, f.upstream.billed.Load())
			}

			// Another organization's budget sees only its own call.
			other := kind.send(f, globexCallToken, "priced")
			if other.Code != 200 || f.used(t, "globex") != callRate || f.used(t, "acme") != 4*callRate {
				t.Fatalf("globex call %d: globex %d, acme %d", other.Code, f.used(t, "globex"), f.used(t, "acme"))
			}

			// Settling again with the same measurement is the same
			// settlement; with another it is refused, and nothing moves.
			one := int64(config.QuotaCallMeasurement)
			if err := f.db.SettleQuotaUnits(context.Background(), first, kind.unit, &one, true, false); err != nil {
				t.Fatal("repeated settlement", err)
			}
			if err := f.db.SettleQuotaUnits(context.Background(), first, kind.unit, &zero, true, false); !errors.Is(err, store.ErrConflict) {
				t.Fatal("conflicting settlement", err)
			}
			expect("settled twice", ok, "settled", &rate, 4*callRate)
			if drift := testdatabase.QuotaLedgerDrift(t, f.conn); len(drift) > 0 {
				t.Fatalf("the counters drifted from the ledger:\n%s", strings.Join(drift, "\n"))
			}
		})
	}
}

// A call whose approved per-call price alone is larger than the whole
// budget of the organization is refused before the upstream. The
// organization's budget is not the caller's own ceiling, so the answer is
// the 429 of a full window, naming neither the limit nor the price; a
// key's own budget gets the final 422
// (TestManagementMCPToolPricedOverTheWholeBudgetPostgres).
func TestPerCallPriceOverAnOrganizationsWholeBudgetPostgres(t *testing.T) {
	f := newCallBudgetFixture(t)
	billed, reserved := f.upstream.billed.Load(), f.reservations(t)
	w := f.post(acmeCallToken, "/v1/mcp/servers/tools/tools/call", `{"name":"costly","arguments":{}}`)
	var body struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if w.Code != 429 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Code != "quota_exceeded" || w.Header().Get("Retry-After") == "" || w.Header().Get("X-Gateway-Quota-Policy") != "acme" {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if strings.Contains(body.Error.Message, "US$") || strings.Contains(body.Error.Message, "per-call rate") {
		t.Fatal(body.Error.Message)
	}
	if f.upstream.billed.Load() != billed || f.reservations(t) != reserved {
		t.Fatal("a call over the whole budget reached the upstream or held a reservation")
	}
}

// An agent's stream is billed once the agent accepted the call with its
// headers, and only its end proves it: a stream that completed settles
// one call at the rate, one that broke is unknown and held. Reading a task
// is not a priced call.
func TestAgentStreamsSettleByTheirEndPostgres(t *testing.T) {
	f := newCallBudgetFixture(t)
	stream := `{"jsonrpc":"2.0","id":3,"method":"message/stream","params":{"message":{"role":"user","messageId":"s-%d","parts":[{"kind":"text","text":"hi"}]}}}`
	rate := callRate
	check := func(step string, w *httptest.ResponseRecorder, want string, actual *int64) {
		t.Helper()
		_, got, settled := f.reservation(t, w)
		if got != want || (actual == nil) != (settled == nil) || actual != nil && *actual != *settled {
			t.Fatalf("%s: reservation %s at %v, want %s at %v", step, got, settled, want, actual)
		}
	}
	done := f.post(acmeCallToken, "/a2a/echo", fmt.Sprintf(stream, 1))
	if !strings.Contains(done.Body.String(), `"final":true`) {
		t.Fatal("stream", done.Code, done.Body.String())
	}
	check("completed A2A stream", done, "settled/agent_call", &rate)
	f.upstream.mode.Store("cut")
	check("broken A2A stream", f.post(acmeCallToken, "/a2a/echo", fmt.Sprintf(stream, 2)), "unknown/agent_call", nil)
	check("broken AG-UI run", f.post(acmeCallToken, "/ag-ui/run", `{"threadId":"t-cut","runId":"r","messages":[]}`), "unknown/agent_call", nil)
	f.upstream.mode.Store("ok")
	if used := f.used(t, "acme"); used != 3*callRate {
		t.Fatalf("acme's budget holds %d after three accepted calls", used)
	}
	reserved := f.reservations(t)
	read := f.post(acmeCallToken, "/a2a/echo", `{"jsonrpc":"2.0","id":4,"method":"tasks/get","params":{"id":"task-1"}}`)
	if read.Header().Get("X-Gateway-Quota-Reservation") != "" || f.reservations(t) != reserved {
		t.Fatal("reading a task was priced", read.Code, read.Body.String())
	}
	if drift := testdatabase.QuotaLedgerDrift(t, f.conn); len(drift) > 0 {
		t.Fatalf("the counters drifted from the ledger:\n%s", strings.Join(drift, "\n"))
	}
}

// Per-call rates are approved like provider rates: the catalog names the
// connection fingerprint of every agent and MCP server, and the admin API
// accepts a rate only for an existing agent of that protocol, a trusted
// server granting that tool, or an OpenAI connection, at the current
// endpoint.
func TestPerCallRateApprovalPostgres(t *testing.T) {
	f := newCallBudgetFixture(t)
	login := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: login}, httptest.NewRequest(http.MethodPost, "/api/admin/login", strings.NewReader(`{"token":"`+callsAdminToken+`"}`)))
	if login.Code != 200 {
		t.Fatal("login", login.Code, login.Body.String())
	}
	cookie := login.Result().Cookies()[0].String()
	csrf := strings.Split(cookie, ".")[1]
	catalog := adminProviderRequest(f.s, http.MethodGet, "/api/admin/quota-policies", cookie, csrf, "")
	var view struct {
		Version         int64               `json:"version"`
		BaseFingerprint string              `json:"base_fingerprint"`
		Rates           []config.QuotaRate  `json:"rates"`
		Connections     []map[string]string `json:"connections"`
	}
	if catalog.Code != 200 || json.Unmarshal(catalog.Body.Bytes(), &view) != nil {
		t.Fatal("catalog", catalog.Code, catalog.Body.String())
	}
	c := f.s.current(httptest.NewRequest(http.MethodGet, "/", nil))
	fingerprints := map[string]string{}
	for _, connection := range view.Connections {
		fingerprints[connection["unit"]+"/"+connection["provider_id"]] = connection["connection"]
	}
	if fingerprints[config.QuotaUnitAgentCall+"/echo"] != config.QuotaAgentConnection(c.Agents[0]) || fingerprints[config.QuotaUnitToolCall+"/tools"] != config.QuotaToolConnection(c.MCPExecution.Servers[0]) || fingerprints["/oai"] != config.QuotaConnection(c.Providers[0]) {
		t.Fatalf("catalog connections %v", view.Connections)
	}
	replace := func(extra config.QuotaRate) *httptest.ResponseRecorder {
		rates, _ := json.Marshal(append(config.CloneQuotaRates(view.Rates), extra))
		return adminProviderRequest(f.s, http.MethodPut, "/api/admin/quota-rates", cookie, csrf, fmt.Sprintf(`{"version":%d,"base_fingerprint":%q,"rates":%s}`, view.Version, view.BaseFingerprint, rates))
	}
	agent := config.QuotaRate{ProviderID: "echo-unpriced", Model: "agent", Unit: config.QuotaUnitAgentCall, Variant: "a2a", UnitUSD: "0.1", Connection: config.QuotaAgentConnection(c.Agents[2]), Revision: "console_v1"}
	for name, bad := range map[string]func(*config.QuotaRate){
		"another endpoint": func(r *config.QuotaRate) {
			r.Connection = config.QuotaAgentConnection(config.Agent{URL: "https://elsewhere.example/a2a"})
		},
		"another protocol": func(r *config.QuotaRate) { r.Variant = "ag_ui" },
		"an unknown agent": func(r *config.QuotaRate) { r.ProviderID = "ghost" },
		"a tool not granted": func(r *config.QuotaRate) {
			*r = config.QuotaRate{ProviderID: "tools", Model: "ghost", Unit: config.QuotaUnitToolCall, Variant: "mcp", UnitUSD: "0.1", Connection: config.QuotaToolConnection(c.MCPExecution.Servers[0]), Revision: "console_v1"}
		},
		"a token price": func(r *config.QuotaRate) { r.InputUSDPerMillion = "1" },
		"an undocumented memory": func(r *config.QuotaRate) {
			*r = config.QuotaRate{ProviderID: "oai", Model: "container", Unit: config.QuotaUnitContainer, Variant: "2g", UnitUSD: "0.1", Connection: config.QuotaConnection(c.Providers[0]), Revision: "console_v1"}
		},
	} {
		rate := agent
		bad(&rate)
		if got := replace(rate); got.Code != 422 {
			t.Fatalf("%s approved: %d %s", name, got.Code, got.Body.String())
		}
	}
	if got := replace(agent); got.Code != 200 {
		t.Fatal("agent rate", got.Code, got.Body.String())
	}
	// The approved rate prices the agent that had none.
	if w := callKinds[0].send(f, acmeCallToken, "unpriced"); w.Code != 200 || w.Header().Get("X-Gateway-Quota-Reservation") == "" {
		t.Fatal("newly priced agent", w.Code, w.Body.String())
	}
}

// A discovery listing is never priced: a key whose budget is spent still
// lists the tools it may call.
func TestToolListingIsNotPricedPostgres(t *testing.T) {
	f := newCallBudgetFixture(t)
	for range 4 {
		if w := f.post(acmeCallToken, "/v1/mcp/servers/tools/tools/call", `{"name":"lookup","arguments":{}}`); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/v1/mcp/servers/tools/tools", nil)
	r.Header.Set("Authorization", "Bearer "+acmeCallToken)
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(mcpExecutionRecorder{w}, r)
	if w.Code != 200 || w.Header().Get("X-Gateway-Quota-Reservation") != "" || !strings.Contains(w.Body.String(), `"lookup"`) {
		t.Fatal("listing", w.Code, w.Body.String())
	}
}
