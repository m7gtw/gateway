package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// The Analytics screen's owner breakdown reads group_by=owner and the
// owner_kind dimension of the usage query, inside the session's team scope
// and only with identity_ownership.
func TestAnalyticsQueryOwnerKindPostgres(t *testing.T) {
	s, db, admin, alpha, beta := askFixture(t, &askScript{})
	csrf := strings.Split(admin, ".")[1]
	ctx := context.Background()
	in, out := int64(10), int64(5)
	at := time.Now().UTC().Add(-30 * time.Minute)
	seed := func(team, kind, id string) {
		e := store.UsageEvent{At: at, RequestID: "own-" + corekit.RandomHex(6), TraceID: "trace", Principal: "app", KeyID: "key-" + team, Team: team, Operation: "chat", Model: "mini", Provider: "openai-main", Status: 200, DurationMS: 50, InputTokens: &in, OutputTokens: &out, OwnerKind: kind, OwnerID: id}
		if err := db.RecordValuedUsage(ctx, corekit.RandomHex(16), e, store.EvaluateUsage(e, valuationRate(), "")); err != nil {
			t.Fatal(err)
		}
	}
	human := "usr_" + strings.Repeat("a", 32)
	seed(alpha, "user", human)
	seed(alpha, "workload", "batch-jobs")
	seed(alpha, "workload", "batch-jobs")
	seed(beta, "workload", "beta-secret-workload")
	query := func(cookie, q string) (int, map[string]any) {
		w := adminGet(s, "/api/v1/admin/analytics/query?"+q, cookie)
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body
	}
	if code, _ := query(admin, "group_by=owner_kind"); code != 400 {
		t.Fatalf("owner_kind without identity_ownership: %d", code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["identity_ownership"] = true })
	code, body := query(admin, "group_by=owner&owner_kind=workload&metrics=requests&team="+alpha)
	if code != 200 {
		t.Fatalf("%d %v", code, body)
	}
	rows := body["rows"].([]any)
	if len(rows) != 1 || rows[0].([]any)[0] != "workload:batch-jobs" || rows[0].([]any)[1] != float64(2) {
		t.Fatalf("workload owners of alpha: %v", rows)
	}
	// Unowned requests (the fixture's seed) match the empty kind.
	code, body = query(admin, "group_by=owner_kind&metrics=requests&team="+alpha)
	kinds := map[string]float64{}
	for _, r := range body["rows"].([]any) {
		kinds[r.([]any)[0].(string)] = r.([]any)[1].(float64)
	}
	if code != 200 || kinds["user"] != 1 || kinds["workload"] != 2 || kinds[""] == 0 {
		t.Fatalf("kinds %d %v", code, kinds)
	}
	// A team viewer of Alpha never sees Beta's owners, grouped or filtered.
	_, viewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", alpha)
	code, body = query(viewer, "group_by=owner&metrics=requests")
	raw, _ := json.Marshal(body)
	if code != 200 || strings.Contains(string(raw), "beta-secret-workload") || !strings.Contains(string(raw), "batch-jobs") {
		t.Fatalf("viewer owners %d %s", code, raw)
	}
	if code, _ = query(viewer, "group_by=owner&team="+beta); code != 403 {
		t.Fatalf("viewer naming beta: %d", code)
	}
	code, body = query(viewer, "group_by=owner&owner=workload:beta-secret-workload&metrics=requests")
	if code != 200 || body["total_groups"] != float64(0) {
		t.Fatalf("viewer filtering another team's owner: %d %v", code, body)
	}
}
