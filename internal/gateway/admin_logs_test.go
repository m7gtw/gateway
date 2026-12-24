package gateway

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

type fakeUsageReader struct {
	filter store.LogFilter
	called int
}

type fakeExportReader struct {
	filter store.LogFilter
}

func (f *fakeExportReader) ListUsage(_ context.Context, filter store.LogFilter) (store.LogPage, error) {
	f.filter = filter
	return store.LogPage{Items: []store.UsageEvent{{At: time.Date(2026, 10, 22, 22, 0, 0, 0, time.UTC), RequestID: "request-1", Principal: "=SUM(1,1)", Team: "platform", Model: " \t+cmd", Status: 500}}, HasMore: true, NextOffset: 1}, nil
}

func TestAdminLogsCSVExportGuardsAndFormulaSafety(t *testing.T) {
	s, cookie := adminFixture(t)
	fake := &fakeExportReader{}
	s.usageReader = fake
	path := "/api/admin/logs/export?team=platform&request_id=request-1&status=error"
	if got := adminGet(s, path, cookie); got.Code != 404 {
		t.Fatalf("export flag off = %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_log_export"] = true })
	if got := adminGet(s, path, ""); got.Code != 401 {
		t.Fatalf("unauthenticated export = %d", got.Code)
	}
	for _, query := range []string{"format=xml", "format=json&format=csv", "status=unknown", "request_id=bad%20id", "from=2026-01-01T00%3A00%3A00Z&to=2026-05-01T00%3A00%3A00Z"} {
		if got := adminGet(s, "/api/admin/logs/export?"+query, cookie); got.Code != 400 {
			t.Errorf("invalid export %q = %d", query, got.Code)
		}
	}
	got := adminGet(s, path, cookie)
	if got.Code != 200 || got.Header().Get("Cache-Control") != "no-store" || got.Header().Get("X-Export-Truncated") != "true" || !strings.HasPrefix(got.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("export headers = %d %+v", got.Code, got.Header())
	}
	rows, err := csv.NewReader(strings.NewReader(got.Body.String())).ReadAll()
	if err != nil || len(rows) != 2 || rows[1][3] != "'=SUM(1,1)" || rows[1][7] != "' \t+cmd" || rows[1][11] != "" || fake.filter.Team != "platform" || fake.filter.RequestID != "request-1" || fake.filter.Status != "error" || fake.filter.Limit != maxLogExportRows || fake.filter.Offset != 0 {
		t.Fatalf("CSV or filter = %v %+v %+v", err, rows, fake.filter)
	}
	got = adminGet(s, path+"&format=json&project_id=billing", cookie)
	var items []requestLogRow
	if err := json.Unmarshal(got.Body.Bytes(), &items); err != nil || got.Code != 200 ||
		got.Header().Get("Content-Type") != "application/json" || len(items) != 1 ||
		items[0].Principal != "=SUM(1,1)" || fake.filter.ProjectID != "billing" {
		t.Fatalf("JSON export = %d %s, %v", got.Code, got.Body.String(), err)
	}

}

func (f *fakeUsageReader) ListUsage(_ context.Context, filter store.LogFilter) (store.LogPage, error) {
	f.filter, f.called = filter, f.called+1
	return store.LogPage{Items: []store.UsageEvent{{RequestID: "request-1", Team: "platform"}}, HasMore: true, NextOffset: filter.Offset + 1}, nil
}

func adminGet(s *Server, path, cookie string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	if cookie != "" {
		r.Header.Set("Cookie", cookie)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestAdminLogsFiltersAndGuards(t *testing.T) {
	s, cookie := adminFixture(t)
	fake := &fakeUsageReader{}
	s.usageReader = fake
	if got := adminGet(s, "/api/admin/logs", ""); got.Code != 401 {
		t.Fatalf("unauthorized = %d", got.Code)
	}
	for _, query := range []string{"limit=0", "limit=101", "offset=-1", "offset=10001", "status=unknown", "project_id=bad%2Fid", "project_id=aa&project_id=bb", "trace_id=not-a-trace", "request_id=bad%20id", "from=2026-01-01T00%3A00%3A00Z&to=2026-05-01T00%3A00%3A00Z"} {
		if got := adminGet(s, "/api/admin/logs?"+query, cookie); got.Code != 400 {
			t.Errorf("%s = %d", query, got.Code)
		}
	}
	if got := adminGet(s, "/api/admin/logs?status_code=429", cookie); got.Code != 404 {
		t.Fatalf("exact status flag off = %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_log_status_code"] = true })
	for _, code := range []string{"99", "600", "abc", "429.1"} {
		if got := adminGet(s, "/api/admin/logs?status_code="+code, cookie); got.Code != 400 {
			t.Fatalf("invalid HTTP status %q = %d", code, got.Code)
		}
	}
	if fake.called != 0 {
		t.Fatalf("invalid filters reached storage: %d", fake.called)
	}
	to := time.Now().UTC().Truncate(time.Second)
	from := to.Add(-time.Hour)
	path := "/api/admin/logs?from=" + from.Format(time.RFC3339) + "&to=" + to.Format(time.RFC3339) + "&team=platform&principal=app&key_id=test&model=public&provider=a&operation=chat&status=error&status_code=429&request_id=request-1&trace_id=0123456789abcdef0123456789abcdef&limit=1&offset=3"
	got := adminGet(s, path, cookie)
	if got.Code != 200 {
		t.Fatalf("logs = %d %s", got.Code, got.Body.String())
	}
	if fake.called != 1 || fake.filter.Team != "platform" || fake.filter.RequestID != "request-1" || fake.filter.TraceID != "0123456789abcdef0123456789abcdef" || fake.filter.Status != "error" || fake.filter.StatusCode != 429 || fake.filter.Limit != 1 || fake.filter.Offset != 3 {
		t.Fatalf("filter = %+v", fake.filter)
	}
	var page store.LogPage
	if err := json.Unmarshal(got.Body.Bytes(), &page); err != nil || !page.HasMore || page.NextOffset != 4 {
		t.Fatalf("page = %+v %v", page, err)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_logs"] = false })
	if got := adminGet(s, "/api/admin/logs", cookie); got.Code != 404 {
		t.Fatalf("disabled = %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_logs"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["usage_analytics"] = false })
	if got := adminGet(s, "/api/admin/logs", cookie); got.Code != 404 {
		t.Fatalf("analytics disabled = %d", got.Code)
	}
}

func TestAdminConfigExposesFeatureStatesWithoutSecrets(t *testing.T) {
	s, cookie := adminFixture(t)
	s.config.Load().Features["otlp_logs"] = false
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Providers[0].BaseURL = "https://example.org/v1?token=secret-query-value-123#hidden-fragment-123"
	})
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.MCP[0].URL = "https://example.org/mcp?key=secret-query-value-123#hidden-fragment-123"
	})
	got := adminGet(s, "/api/v1/admin/config", cookie)
	if got.Code != 200 {
		t.Fatalf("config = %d", got.Code)
	}
	var out struct {
		FeatureCatalog []struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
			Edition string `json:"edition"`
		} `json:"feature_catalog"`
		Keys []struct{ ID, Team string } `json:"keys"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.FeatureCatalog) != len(config.FeatureCatalog) || len(out.Keys) != 1 || out.Keys[0].Team != "platform" {
		t.Fatalf("catalog or keys = %+v", out)
	}
	editions := map[string]string{"otlp_logs": "community", "audit_explorer": "enterprise"}
	for _, f := range out.FeatureCatalog {
		if f.ID == "otlp_logs" && f.Enabled {
			t.Fatal("disabled flag shown enabled")
		}
		if want, ok := editions[f.ID]; ok {
			if f.Edition != want {
				t.Errorf("%s edition = %q, want %q", f.ID, f.Edition, want)
			}
			delete(editions, f.ID)
		}
	}
	if len(editions) != 0 {
		t.Errorf("catalog missing flags: %v", editions)
	}
	for _, secret := range []string{"sha256", "TEST_ADMIN_HASH", "upstream-secret", "secret-query-value-123", "hidden-fragment-123"} {
		if strings.Contains(got.Body.String(), secret) {
			t.Fatalf("secret metadata leaked: %s", secret)
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["api_access_catalog"] = false })
	got = adminGet(s, "/api/admin/config", cookie)
	if strings.Contains(got.Body.String(), `"id":"test"`) {
		t.Fatal("key catalog leaked while disabled")
	}
}

func TestRequestLogIdentityAndValuationPostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	editLiveConfig(l.s, func(c *config.Config) {
		for _, flag := range []string{"request_log_export", "request_journey", "usage_valuation", "span_store", "identity_ownership"} {
			c.Features[flag] = true
		}
	})
	const projectID = "billing"
	owner, secret := l.user(`{"name":"Acme Owner","role":"team_viewer","team_ids":["` + l.acmeTeam + `"],"organization_id":"` + l.acme + `"}`)
	creator, _ := l.user(`{"name":"Acme Creator","role":"team_viewer","team_ids":["` + l.acmeTeam + `"],"organization_id":"` + l.acme + `"}`)
	foreign, _ := l.user(`{"name":"Globex Owner","role":"team_viewer","team_ids":["` + l.globTeam + `"],"organization_id":"` + l.globex + `"}`)
	cookie, _ := l.login(secret)
	const traceID = "0123456789abcdef0123456789abcdef"
	const requestID = "billing-request-shared"
	const amount = "0.000027"
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	if err := l.db.EnsureSpanPartitions(t.Context(), []time.Time{at}, 1); err != nil {
		t.Fatal(err)
	}
	rate := &store.RateSnapshot{
		Source: "test-catalog", Confidence: higherOfDisagreeing, Unit: "per_million_text_tokens",
		Currency: "USD", InputPerMillion: "2", OutputPerMillion: "3",
	}
	var spans []store.SpanRow
	for i, sample := range []struct {
		organization, team, name, owner, creator, cost, state string
	}{
		{l.acme, l.acmeTeam, "Acme Billing", owner, creator, amount, "estimated"},
		{l.globex, l.globTeam, "Globex Billing", foreign, foreign, "0.000091", "known"},
	} {
		l.exec(`INSERT INTO gateway_projects(team_id,id,name) VALUES($1,$2,$3)`, sample.team, projectID, sample.name)
		event := store.UsageEvent{
			At: at, RequestID: requestID, TraceID: traceID, Principal: "billing-worker", KeyID: "billing-key",
			Team: sample.team, Organization: sample.organization, ProjectID: projectID,
			OwnerKind: "user", OwnerID: sample.owner, KeyCreatedBy: sample.creator, Operation: "chat", Status: 200,
		}
		if err := l.db.RecordValuedUsage(t.Context(), fmt.Sprintf("%032x", i+1), event, store.UsageValuation{
			State: sample.state, AmountUSD: &sample.cost, Reason: "token_count_estimate",
			Basis: []string{"input from output: 3 USD/1M", "token_count_estimate: counts used: 9 input, 3 output"}, Rate: rate,
		}); err != nil {
			t.Fatal(err)
		}
		spans = append(spans, store.SpanRow{
			TraceID: traceID, SpanID: "0123456789abcdef", TraceSource: "gateway", Kind: store.SpanKindRequest,
			Name: "Billing request", Origin: "app", StartedAt: at, DurationUS: 12, Status: "ok",
			RequestID: requestID, TeamID: sample.team, OrganizationID: sample.organization,
			KeyID: event.KeyID, Principal: event.Principal,
		})
	}
	// A row written after the same team and supplied IDs were used in a
	// different organization cannot supply this span's ledger cost.
	moved := store.UsageEvent{
		At: at.Add(time.Second), RequestID: requestID, TraceID: traceID, Principal: "billing-worker", KeyID: "billing-key",
		Team: l.acmeTeam, Organization: l.globex, ProjectID: projectID, Operation: "chat", Status: 200,
	}
	foreignAmount := "0.000091"
	if err := l.db.RecordValuedUsage(t.Context(), fmt.Sprintf("%032x", 3), moved, store.UsageValuation{
		State: "known", AmountUSD: &foreignAmount, Reason: "price_applied", Rate: rate,
	}); err != nil {
		t.Fatal(err)
	}
	for i, organization := range []string{l.acme, l.globex} {
		receipt := moved
		receipt.Organization, receipt.Model = organization, "test-model"
		if err := l.db.BeginDurableUsage(t.Context(), fmt.Sprintf("%032x", i+4), receipt, nil); err != nil {
			t.Fatal(err)
		}
		l.exec(`INSERT INTO gateway_quota_reservations(id,request_id,trace_id,key_id,team_id,organization_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,charges)
			VALUES($1,$2,$3,$4,$5,$6,$7,'test-provider','test-model','reserved',1,0,'[]')`,
			fmt.Sprintf("log-reservation-%d", i), requestID, traceID, moved.KeyID, moved.Team, organization, receipt.Model)
	}
	if _, err := l.db.WriteSpans(t.Context(), spans, 100, 1); err != nil {
		t.Fatal(err)
	}

	asViewer := func(path string) string {
		t.Helper()
		resp := adminGet(l.s, "/api/v1/admin/"+path, cookie)
		if resp.Code != 200 || strings.Contains(resp.Body.String(), "Globex") || strings.Contains(resp.Body.String(), "0.000091") {
			t.Fatalf("%s = %d %s", path, resp.Code, resp.Body.String())
		}
		return resp.Body.String()
	}
	checkRow := func(row requestLogRow) {
		t.Helper()
		if row.Organization != l.acme || row.OrganizationName != "Acme" || row.ProjectID != projectID ||
			row.ProjectName != "Acme Billing" || row.OwnerID != owner || row.OwnerName != "Acme Owner" ||
			row.KeyCreatedBy != creator || row.CreatedByName != "Acme Creator" {
			t.Fatalf("wrong recorded identity: %+v", row)
		}
		value := row.Valuation
		if value == nil || value.State != "estimated" || value.AmountUSD == nil || *value.AmountUSD != amount ||
			value.RateSnapshotID == "" || value.PriceRule != higherOfDisagreeing || len(value.Basis) != 2 ||
			value.Basis[0] != "input from output" || !strings.Contains(value.Basis[1], "9 input, 3 output") {
			t.Fatalf("wrong valuation: %+v", value)
		}
	}
	var page struct {
		Items []requestLogRow `json:"items"`
	}
	if err := json.Unmarshal([]byte(asViewer("logs?project_id="+projectID)), &page); err != nil || len(page.Items) != 1 {
		t.Fatalf("log page = %+v, %v", page, err)
	}
	checkRow(page.Items[0])
	var exported []requestLogRow
	if err := json.Unmarshal([]byte(asViewer("logs/export?format=json&project_id="+projectID)), &exported); err != nil || len(exported) != 1 {
		t.Fatalf("JSON export = %+v, %v", exported, err)
	}
	checkRow(exported[0])
	body := asViewer("logs/export?project_id=" + projectID)
	records, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil || len(records) != 2 {
		t.Fatalf("CSV export = %s, %v", body, err)
	}
	cells := map[string]string{}
	for i, name := range records[0] {
		cells[name] = records[1][i]
	}
	if cells["project_name"] != "Acme Billing" || cells["owner_name"] != "Acme Owner" || cells["created_by_name"] != "Acme Creator" ||
		cells["valuation_state"] != "estimated" || cells["rate_snapshot_id"] != page.Items[0].Valuation.RateSnapshotID {
		t.Fatalf("CSV fields = %+v", cells)
	}
	var journey struct {
		Event        requestLogRow              `json:"event"`
		Receipts     []store.JourneyReceipt     `json:"receipts"`
		Reservations []store.JourneyReservation `json:"reservations"`
	}
	if err := json.Unmarshal([]byte(asViewer("requests/"+requestID+"/journey")), &journey); err != nil {
		t.Fatal(err)
	}
	checkRow(journey.Event)
	if len(journey.Receipts) != 1 || len(journey.Reservations) != 1 || journey.Reservations[0].ID != "log-reservation-0" {
		t.Fatalf("journey includes another organization's receipts or reservations: %+v", journey)
	}
	checkTrace := func() {
		t.Helper()
		var trace traceView
		if err := json.Unmarshal([]byte(asViewer("traces/"+traceID)), &trace); err != nil || trace.RootIdentity == nil ||
			trace.RootIdentity.ProjectName != "Acme Billing" || trace.RootIdentity.OwnerID != owner ||
			trace.Summary == nil || trace.Summary.Spans != 1 || trace.Summary.CostState != "estimated" ||
			trace.Summary.CostUSD == nil || *trace.Summary.CostUSD != amount {
			t.Fatalf("trace = %+v, %v", trace, err)
		}
	}
	checkTrace()
	movedSpan := spans[0]
	movedSpan.SpanID, movedSpan.OrganizationID, movedSpan.StartedAt = "0123456789abcde0", l.globex, moved.At
	movedSpan.UsageID, movedSpan.CostResolved = nil, false
	if _, err := l.db.WriteSpans(t.Context(), []store.SpanRow{movedSpan}, 100, 1); err != nil {
		t.Fatal(err)
	}
	checkTrace()
	combined := adminGet(l.s, "/api/v1/admin/logs?organization="+l.acme+"&team="+l.acmeTeam+"&project_id="+projectID, l.admin)
	if combined.Code != 200 || strings.Count(combined.Body.String(), `"request_id"`) != 1 || strings.Contains(combined.Body.String(), foreign) {
		t.Fatalf("combined filters = %d %s", combined.Code, combined.Body.String())
	}
	for _, path := range []string{"logs", "logs/export"} {
		if denied := adminGet(l.s, "/api/v1/admin/"+path+"?organization="+l.globex, cookie); denied.Code < 400 {
			t.Fatalf("scoped viewer widened %s: %d", path, denied.Code)
		}
	}
}
