package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

var scheduledDatabaseURL string

func scheduledFixture(t *testing.T) (*Server, string, string) {
	t.Helper()
	db, url := isolatedPostgresStore(t)
	scheduledDatabaseURL = url
	s, cookie, csrf := mcpHealthFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	c.Features["mcp_health_checks"], c.Features["mcp_scheduled_health"] = true, true
	return s, cookie, csrf
}

func sqlExec(t *testing.T, q string, args ...any) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, scheduledDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, q, args...); err != nil {
		t.Fatal(err)
	}
}

// countingUpstream serves fakeMutableMCP and counts its initialize requests
// (one per check).
func countingUpstream(t *testing.T, s *Server, variant *atomic.Int32) *atomic.Int32 {
	var checks atomic.Int32
	srv := fakeMutableMCP(t, variant)
	inner := srv.Config.Handler
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"method":"initialize"`)) {
			checks.Add(1)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		inner.ServeHTTP(w, r)
	})
	pointAt(s, srv.URL)
	c := s.config.Load()
	c.MCPExecution.Servers[0].Tools = []config.MCPToolGrant{{Name: "lookup", AllowedTeamIDs: []string{"platform"}}}
	return &checks
}

func dueNow(t *testing.T, s *Server, id string) {
	t.Helper()
	sqlExec(t, `UPDATE gateway_mcp_scheduled_health SET next_due_at=clock_timestamp()-interval '1 second' WHERE server_id=$1`, id)
}

func adminWriteMethod(s *Server, method, path, cookie, csrf, body string) *httptest.ResponseRecorder {
	return adminProviderRequest(s, method, path, cookie, csrf, body)
}

func TestMCPScheduledHealthOptInLeaseAndDriftPostgres(t *testing.T) {
	s, cookie, csrf := scheduledFixture(t)
	var variant atomic.Int32
	checks := countingUpstream(t, s, &variant)
	ctx := context.Background()

	// Default off: nothing is contacted, and nothing is read on a request.
	s.runMCPScheduledHealth(ctx)
	if checks.Load() != 0 {
		t.Fatal("a server was checked without opting in")
	}
	list := adminGet(s, "/api/admin/mcp/scheduled-health", cookie)
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"enabled":false`) || !strings.Contains(list.Body.String(), `"enabled_source":"default"`) || checks.Load() != 0 {
		t.Fatal(list.Code, list.Body.String())
	}
	// YAML opt-in.
	on := true
	s.base.MCPExecution.Servers[0].ScheduledHealth = &on

	// Two concurrent schedulers (as two replicas) check the due server once.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); s.runMCPScheduledHealth(ctx) }()
	}
	wg.Wait()
	if checks.Load() != 1 {
		t.Fatal("single-flight lease broken", checks.Load())
	}
	// Not due again before the interval.
	s.runMCPScheduledHealth(ctx)
	if checks.Load() != 1 {
		t.Fatal("checked before due")
	}
	list = adminGet(s, "/api/admin/mcp/scheduled-health", cookie)
	var view struct {
		Items []struct {
			ServerID      string             `json:"server_id"`
			Enabled       bool               `json:"enabled"`
			EnabledSource string             `json:"enabled_source"`
			NextDueAt     *time.Time         `json:"next_due_at"`
			Result        mcpScheduledResult `json:"result"`
		} `json:"items"`
	}
	if json.Unmarshal(list.Body.Bytes(), &view) != nil || len(view.Items) != 1 {
		t.Fatal(list.Body.String())
	}
	item := view.Items[0]
	if !item.Enabled || item.EnabledSource != "yaml" || item.NextDueAt == nil || time.Until(*item.NextDueAt) < 4*time.Minute || !item.Result.Reachable || item.Result.ToolCount != 2 || item.Result.Source != "scheduled" || item.Result.Schemas != nil {
		t.Fatalf("%+v", item)
	}
	if strings.Contains(list.Body.String(), "synthetic-mcp-upstream-credential") || strings.Contains(list.Body.String(), "schemas") {
		t.Fatal("credential or baseline exposed")
	}

	// Drift: the lookup schema changes; the next due check reports it.
	variant.Store(1)
	dueNow(t, s, "internal")
	s.runMCPScheduledHealth(ctx)
	list = adminGet(s, "/api/admin/mcp/scheduled-health", cookie)
	json.Unmarshal(list.Body.Bytes(), &view)
	if checks.Load() != 2 || len(view.Items[0].Result.ChangedTools) != 1 || view.Items[0].Result.ChangedTools[0] != "lookup" {
		t.Fatalf("drift %d %+v", checks.Load(), view.Items[0].Result)
	}
	var metrics strings.Builder
	s.metrics.Write(&metrics)
	if !strings.Contains(metrics.String(), `gateway_mcp_scheduled_checks_total{outcome="drift"} 1`) {
		t.Fatal(metrics.String())
	}

	// A console override beats YAML: off stops the checks.
	if got := adminWriteMethod(s, "PUT", "/api/admin/mcp/servers/internal/scheduled-health", cookie, csrf, `{"enabled":false}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"enabled_source":"console"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	dueNow(t, s, "internal")
	s.runMCPScheduledHealth(ctx)
	if checks.Load() != 2 {
		t.Fatal("checked while disabled by the console")
	}
	// Unknown servers and bad bodies are refused; CSRF is required.
	for path, body := range map[string]string{"/api/admin/mcp/servers/nope/scheduled-health": `{"enabled":true}`, "/api/admin/mcp/servers/internal/scheduled-health": `{"enabled":"yes"}`} {
		if got := adminWriteMethod(s, "PUT", path, cookie, csrf, body); got.Code != 404 && got.Code != 400 {
			t.Fatal(path, got.Code)
		}
	}
	if got := adminWriteMethod(s, "PUT", "/api/admin/mcp/servers/internal/scheduled-health", cookie, "wrong", `{"enabled":true}`); got.Code != 403 {
		t.Fatal("CSRF", got.Code)
	}
	// An expired lease of a crashed replica does not block; a live one does.
	sqlExec(t, `UPDATE gateway_mcp_scheduled_health SET enabled=true,next_due_at=NULL,lease_token=repeat('a',32),lease_until=clock_timestamp()+interval '1 minute' WHERE server_id='internal'`)
	s.runMCPScheduledHealth(ctx)
	if checks.Load() != 2 {
		t.Fatal("a live lease was ignored")
	}
	sqlExec(t, `UPDATE gateway_mcp_scheduled_health SET lease_until=clock_timestamp()-interval '1 second' WHERE server_id='internal'`)
	s.runMCPScheduledHealth(ctx)
	if checks.Load() != 3 {
		t.Fatal("an expired lease blocked the check")
	}
	// Flag off: the worker contacts nothing.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["mcp_scheduled_health"] = false })
	dueNow(t, s, "internal")
	s.runMCPScheduledHealth(ctx)
	if checks.Load() != 3 {
		t.Fatal("flag off still checked")
	}
	if got := adminGet(s, "/api/admin/mcp/scheduled-health", cookie); got.Code != 404 {
		t.Fatal("flag off listing", got.Code)
	}
}

func TestMCPScheduledHealthManagedDriftRaisesReviewPostgres(t *testing.T) {
	s, _, _ := scheduledFixture(t)
	var variant atomic.Int32
	srv := fakeMutableMCP(t, &variant)
	c := s.config.Load()
	c.Features["mcp_connect"], c.Features["ui"] = true, true
	s.base.MCPExecution.ScheduledHealthDefaults.DefaultEnabled = true
	ctx := store.WithAuditActor(context.Background(), "admin:test")
	m, err := s.store.CreateMCPManaged(ctx, store.MCPManagedServer{ID: "weather", Name: "Weather", EndpointURL: srv.URL, Auth: "none", Source: "console", SubmittedBy: "admin:test"}, "req-1")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := []store.MCPSnapshotTool{
		{Name: "admin_reset", SchemaSHA256: schemaHash(json.RawMessage(`{"type":"object"}`))},
		{Name: "ask", SchemaSHA256: schemaHash(json.RawMessage(`{"properties":{"repo":{"anyOf":[{"type":"string"},{"type":"array"}]}},"type":"object"}`)), Unsupported: true},
		{Name: "lookup", SchemaSHA256: schemaHash(json.RawMessage(`{"properties":{"city":{"type":"string"}},"type":"object"}`))},
	}
	snapID, err := s.store.RecordMCPSnapshotFrom(ctx, m.ID, snapshot, false, "req-2")
	if err != nil {
		t.Fatal(err)
	}
	team, err := s.store.CreateTeam(ctx, "Weather team", "req-team")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.ApproveMCPManaged(ctx, m.ID, snapID, []store.MCPToolApproval{{Name: "lookup", SchemaSHA256: snapshot[2].SchemaSHA256, AllowedTeamIDs: []string{team.ID}}}, "", m.Version, "admin:test", "req-3"); err != nil {
		t.Fatal(err)
	}
	// The live tools match the reviewed snapshot: no new snapshot, no review.
	s.runMCPScheduledHealth(context.Background())
	got, _ := s.store.GetMCPManaged(context.Background(), m.ID)
	if got.DriftPending || got.LatestSnapshot == nil || got.LatestSnapshot.ID != snapID {
		t.Fatalf("no drift expected: %+v", got)
	}
	// The approved tool changes: a scheduled snapshot and the review flag,
	// never a new approval.
	variant.Store(1)
	dueNow(t, s, m.ID)
	s.runMCPScheduledHealth(context.Background())
	got, _ = s.store.GetMCPManaged(context.Background(), m.ID)
	if !got.DriftPending || got.LatestSnapshot == nil || got.LatestSnapshot.ID == snapID || got.ApprovedSnapshot == nil || *got.ApprovedSnapshot != snapID || len(got.Approvals) != 1 || got.Approvals[0].SchemaSHA256 != snapshot[2].SchemaSHA256 {
		t.Fatalf("drift must raise review only: %+v", got)
	}
	history, _ := s.store.ListMCPSnapshots(context.Background(), m.ID, 0, 10)
	if len(history) != 2 || history[0].Source != "scheduled" {
		t.Fatal(history)
	}
}
