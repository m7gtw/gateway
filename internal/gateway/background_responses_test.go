package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

// backgroundProvider is an OpenAI Responses provider whose background
// responses stay queued until the test finishes or cancels them.
type backgroundProvider struct {
	mu     sync.Mutex
	next   int
	states map[string]string
	gets   int
}

func (p *backgroundProvider) set(id, state string) {
	p.mu.Lock()
	p.states[id] = state
	p.mu.Unlock()
}

func (p *backgroundProvider) object(id, state string) string {
	switch state {
	case "completed":
		return `{"id":"` + id + `","object":"response","status":"completed","model":"upstream-model","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"done","annotations":[]}]}],"usage":{"input_tokens":7,"output_tokens":3,"total_tokens":10}}`
	case "cancelled":
		return `{"id":"` + id + `","object":"response","status":"cancelled","model":"upstream-model","output":[],"usage":null}`
	}
	return `{"id":"` + id + `","object":"response","status":"` + state + `","model":"upstream-model","output":[],"usage":null}`
}

func newBackgroundProvider(t *testing.T) (*backgroundProvider, *httptest.Server) {
	p := &backgroundProvider{states: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		p.mu.Lock()
		defer p.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/responses":
			if !strings.Contains(string(body), `"background":true`) {
				t.Errorf("create without background: %s", body)
			}
			p.next++
			id := fmt.Sprintf("resp_bg_%d", p.next)
			p.states[id] = "queued"
			_, _ = io.WriteString(w, p.object(id, "queued"))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/responses/"), "/cancel")
			p.states[id] = "cancelled"
			_, _ = io.WriteString(w, p.object(id, "cancelled"))
		case r.Method == http.MethodGet:
			id := strings.TrimPrefix(r.URL.Path, "/responses/")
			p.gets++
			state, ok := p.states[id]
			if !ok {
				w.WriteHeader(404)
				_, _ = io.WriteString(w, `{"error":{"message":"not found"}}`)
				return
			}
			_, _ = io.WriteString(w, p.object(id, state))
		case r.Method == http.MethodDelete:
			id := strings.TrimPrefix(r.URL.Path, "/responses/")
			delete(p.states, id)
			_, _ = io.WriteString(w, `{"id":"`+id+`","object":"response.deleted","deleted":true}`)
		}
	}))
	t.Cleanup(srv.Close)
	return p, srv
}

// backgroundQuotaServer is a gateway over the provider, with budgets, TPM,
// durable receipts and the single charge on, and background responses under
// the flag.
func backgroundQuotaServer(t *testing.T, providerURL string, db *store.Store, url string, tpm int64) *Server {
	t.Helper()
	s := fixture(t, providerURL)
	c := s.base
	c.Models[0].Capabilities = []string{"responses"}
	for _, flag := range []string{"openai_responses", "responses_lifecycle", "budget_limits", "tpm_limits", "durable_usage", "usage_analytics", "single_charge_settlement", "quota_background_responses"} {
		c.Features[flag] = true
	}
	c.Providers[0].ID, c.Models[0].Targets[0].Provider = "bgprov", "bgprov"
	p := c.Providers[0]
	c.Quotas = config.QuotaConfig{
		Policies: []config.QuotaPolicy{{ID: "bg", Subject: "key", SubjectID: "test", TPM: tpm, BudgetUSD: "100", BudgetPeriod: "month"}},
		Rates:    []config.QuotaRate{{ProviderID: p.ID, Model: "upstream-model", Connection: config.QuotaConnection(p), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", Revision: "bg_v1"}},
	}
	if err := config.ValidateQuotaConfig(c.Quotas); err != nil {
		t.Fatal(err)
	}
	c.Storage.DatabaseURLEnv = "TEST_BACKGROUND_DB"
	t.Setenv("TEST_BACKGROUND_DB", url)
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), c.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

const backgroundCreate = `{"model":"public","input":"hello","max_output_tokens":64,"background":true}`

func backgroundRow(t *testing.T, conn *pgx.Conn, reservation string) string {
	t.Helper()
	var state string
	if err := conn.QueryRow(context.Background(), `SELECT state FROM gateway_background_responses WHERE reservation_id=$1`, reservation).Scan(&state); err != nil {
		t.Fatalf("background row %q: %v", reservation, err)
	}
	return state
}

func createBackground(t *testing.T, s *Server) (reservation, id string) {
	t.Helper()
	got := callAs(s, testToken, "POST", "/v1/responses", backgroundCreate)
	reservation = got.Header().Get("X-Gateway-Quota-Reservation")
	var doc struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if got.Code != 200 || reservation == "" || json.Unmarshal(got.Body.Bytes(), &doc) != nil || doc.Status != "queued" || !strings.HasPrefix(doc.ID, wrappedResponsePrefix) {
		t.Fatalf("background create: %d %s", got.Code, got.Body.String())
	}
	return reservation, doc.ID
}

func TestBackgroundResponsesSettleUnderBudgetWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	provider, upstream := newBackgroundProvider(t)
	s := backgroundQuotaServer(t, upstream.URL, db, url, 1_000_000)
	ctx := context.Background()

	// Reserve, then complete: the exact usage settles once.
	reservation, id := createBackground(t, s)
	if state, _ := quotaState(t, conn, reservation); state != "reserved" || backgroundRow(t, conn, reservation) != "pending" {
		t.Fatalf("after create: reservation %s row %s", state, backgroundRow(t, conn, reservation))
	}
	var linked *string
	if err := conn.QueryRow(ctx, `SELECT quota_reservation_id FROM gateway_durable_usage WHERE quota_reservation_id=$1`, reservation).Scan(&linked); err != pgx.ErrNoRows {
		t.Fatalf("receipt linked to a background reservation: %v %v", linked, err)
	}
	if got := callAs(s, testToken, "GET", "/v1/responses/"+id, ""); got.Code != 200 {
		t.Fatalf("get queued: %d %s", got.Code, got.Body.String())
	}
	if state, _ := quotaState(t, conn, reservation); state != "reserved" {
		t.Fatalf("queued response settled: %s", state)
	}
	if got := callAs(s, testToken, "DELETE", "/v1/responses/"+id, ""); got.Code != 409 || !strings.Contains(got.Body.String(), "background_response_pending") {
		t.Fatalf("delete of an open background response: %d %s", got.Code, got.Body.String())
	}
	// Another key cannot observe it, nor settle it.
	if got := callAs(s, otherToken, "GET", "/v1/responses/"+id, ""); got.Code != 404 && got.Code != 401 {
		t.Fatalf("other key: %d", got.Code)
	}
	ref, _ := s.unwrapResponseID(id)
	provider.set(ref.Upstream, "completed")
	got := callAs(s, testToken, "GET", "/v1/responses/"+id, "")
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"status":"completed"`) {
		t.Fatalf("get completed: %d %s", got.Code, got.Body.String())
	}
	want := int64(7*1_000_000 + 3*2_000_000)
	if state, units := quotaState(t, conn, reservation); state != "settled" || units == nil || *units != want || backgroundRow(t, conn, reservation) != "settled" {
		t.Fatalf("after completion: %s %v row %s", state, units, backgroundRow(t, conn, reservation))
	}
	used := reviewQuotaUsed(t, conn, "key", "month")
	// A second observation charges nothing more.
	if got := callAs(s, testToken, "GET", "/v1/responses/"+id, ""); got.Code != 200 {
		t.Fatalf("second get: %d", got.Code)
	}
	if again := reviewQuotaUsed(t, conn, "key", "month"); again != used {
		t.Fatalf("second observation charged again: %d then %d", used, again)
	}
	if got := callAs(s, testToken, "DELETE", "/v1/responses/"+id, ""); got.Code != 200 {
		t.Fatalf("delete after settlement: %d %s", got.Code, got.Body.String())
	}

	// Cancel before any output: the reservation is released.
	reservation, id = createBackground(t, s)
	if got := callAs(s, testToken, "POST", "/v1/responses/"+id+"/cancel", ""); got.Code != 200 {
		t.Fatalf("cancel: %d %s", got.Code, got.Body.String())
	}
	if state, _ := quotaState(t, conn, reservation); state != "released" || backgroundRow(t, conn, reservation) != "released" {
		t.Fatalf("after cancel: %s row %s", state, backgroundRow(t, conn, reservation))
	}

	// Seen in progress, then cancelled with no usage: held, not released.
	reservation, id = createBackground(t, s)
	ref, _ = s.unwrapResponseID(id)
	provider.set(ref.Upstream, "in_progress")
	if got := callAs(s, testToken, "GET", "/v1/responses/"+id, ""); got.Code != 200 {
		t.Fatalf("get in progress: %d", got.Code)
	}
	if got := callAs(s, testToken, "POST", "/v1/responses/"+id+"/cancel", ""); got.Code != 200 {
		t.Fatalf("cancel in progress: %d", got.Code)
	}
	if state, _ := quotaState(t, conn, reservation); state != "unknown" || backgroundRow(t, conn, reservation) != "unknown" {
		t.Fatalf("cancel after in progress: %s row %s", state, backgroundRow(t, conn, reservation))
	}

	// A replica restart: another server and pool settle what the first
	// created, through the worker; the first's later GET charges nothing.
	reservation, id = createBackground(t, s)
	ref, _ = s.unwrapResponseID(id)
	provider.set(ref.Upstream, "completed")
	db2, err := openTestStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db2.Close)
	s2 := backgroundQuotaServer(t, upstream.URL, db2, url, 1_000_000)
	// The first poll is one interval after create; make it due.
	if _, err := conn.Exec(ctx, `UPDATE gateway_background_responses SET next_poll_at=clock_timestamp() WHERE reservation_id=$1`, reservation); err != nil {
		t.Fatal(err)
	}
	s2.backgroundResponsePass(ctx)
	if state, units := quotaState(t, conn, reservation); state != "settled" || units == nil || *units != want {
		t.Fatalf("worker after restart: %s %v", state, units)
	}
	used = reviewQuotaUsed(t, conn, "key", "month")
	if got := callAs(s, testToken, "GET", "/v1/responses/"+id, ""); got.Code != 200 {
		t.Fatalf("get after worker: %d", got.Code)
	}
	s2.backgroundResponsePass(ctx)
	if again := reviewQuotaUsed(t, conn, "key", "month"); again != used {
		t.Fatalf("settled twice across replicas: %d then %d", used, again)
	}

	// Expiry without a terminal observation holds the reservation.
	reservation, _ = createBackground(t, s)
	if _, err := conn.Exec(ctx, `UPDATE gateway_background_responses SET expires_at=clock_timestamp()-interval '1 second' WHERE reservation_id=$1`, reservation); err != nil {
		t.Fatal(err)
	}
	s.backgroundResponsePass(ctx)
	if state, _ := quotaState(t, conn, reservation); state != "unknown" || backgroundRow(t, conn, reservation) != "expired" {
		t.Fatalf("after expiry: %s row %s", state, backgroundRow(t, conn, reservation))
	}

	// Without the flag, budgets refuse background mode as before.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["quota_background_responses"] = false })
	if got := callAs(s, testToken, "POST", "/v1/responses", backgroundCreate); got.Code != 422 {
		t.Fatalf("background without the flag: %d %s", got.Code, got.Body.String())
	}
}

func TestBackgroundResponsesShareOneBudgetWithPostgres(t *testing.T) {
	ctx := context.Background()
	_, upstream := newBackgroundProvider(t)
	// Probe the reservation size of one background create.
	probeDB, probeURL := isolatedPostgresStore(t)
	probe := backgroundQuotaServer(t, upstream.URL, probeDB, probeURL, 1_000_000)
	reservation, _ := createBackground(t, probe)
	var reserved int64
	if err := reviewQuotaConnection(t, probeURL).QueryRow(ctx, `SELECT reserved_tokens FROM gateway_quota_reservations WHERE id=$1`, reservation).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	// Room for exactly two open background responses.
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	s := backgroundQuotaServer(t, upstream.URL, db, url, 2*reserved)
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = callAs(s, testToken, "POST", "/v1/responses", backgroundCreate).Code
		}(i)
	}
	wg.Wait()
	if codes[0] != 200 || codes[1] != 200 {
		t.Fatalf("concurrent creates: %v", codes)
	}
	var open int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_background_responses b JOIN gateway_quota_reservations r ON r.id=b.reservation_id WHERE b.state='pending' AND r.state='reserved'`).Scan(&open); err != nil || open != 2 {
		t.Fatalf("open background reservations: %d %v", open, err)
	}
	// The open reservations still hold the budget: a third is refused at
	// create, before the provider is called.
	if got := callAs(s, testToken, "POST", "/v1/responses", backgroundCreate); got.Code != 429 {
		t.Fatalf("over-budget background create: %d %s", got.Code, got.Body.String())
	}
}

func TestBackgroundOutcomeClassification(t *testing.T) {
	rate := &config.QuotaRate{ProviderID: "a", Model: "upstream-model", InputUSDPerMillion: "1", OutputUSDPerMillion: "2"}
	b := store.BackgroundResponse{UpstreamModel: "upstream-model", Rate: rate, LastStatus: "queued"}
	p := &backgroundProvider{}
	for _, tc := range []struct {
		raw, kind string
		terminal  bool
	}{
		{p.object("r", "queued"), "", false},
		{p.object("r", "in_progress"), "", false},
		{p.object("r", "completed"), "settle", true},
		{p.object("r", "cancelled"), "release", true},
		{`{"id":"r","object":"response","status":"cancelled","model":"upstream-model","output":[{"type":"message"}],"usage":null}`, "unknown", true},
		{`{"id":"r","object":"response","status":"failed","model":"upstream-model","output":[{"type":"message"}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`, "settle", true},
		{`{"id":"r","object":"response","status":"completed","model":"other-model","output":[],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`, "unknown", true},
		{`not json`, "", false},
	} {
		o, terminal := backgroundOutcome(b, []byte(tc.raw))
		if terminal != tc.terminal || o.Kind != tc.kind {
			t.Errorf("%s: %q %v", tc.raw, o.Kind, terminal)
		}
	}
	// One seen running may have billed its prefill: no release without usage.
	b.LastStatus = "in_progress"
	if o, _ := backgroundOutcome(b, []byte(p.object("r", "cancelled"))); o.Kind != "unknown" {
		t.Fatalf("cancel after in_progress: %q", o.Kind)
	}
}
