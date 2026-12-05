package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

func journeyStageState(v requestJourneyView, id string) string {
	for _, s := range v.Stages {
		if s.ID == id {
			return s.State
		}
	}
	return ""
}

func journeyHasGap(v requestJourneyView, code string) bool {
	for _, g := range v.Gaps {
		if g.Code == code {
			return true
		}
	}
	return false
}

func TestBuildRequestJourneyStagesAndGaps(t *testing.T) {
	two, five := 2, int64(5)
	amount := "0.0012"
	base := store.UsageEvent{At: time.Unix(10, 0), RequestID: "r1", TraceID: strings.Repeat("a", 32), Team: "t1", Model: "m", Provider: "p", Status: 200, DurationMS: 9, Tags: map[string]string{"app": "x"}, SessionID: "s1"}
	all := journeyVisibility{Tags: true, Session: true, Valuation: true, EndUser: true, Owner: true, RequestedModel: true, Savings: true}

	ok := base
	ok.Attempts, ok.TTFBMS, ok.InputTokens, ok.OutputTokens = &two, &five, &five, &five
	v := buildRequestJourney("r1", store.RequestJourneyRecords{Events: []store.JourneyEvent{{UsageEvent: ok, ValuationState: "known", ValuationReason: "priced", AmountUSD: &amount}}}, all)
	if journeyStageState(v, "upstream") != "recorded" || journeyStageState(v, "response") != "succeeded" || journeyStageState(v, "accounting") != "known" || !v.ValuationShown {
		t.Fatalf("success stages: %+v", v.Stages)
	}
	if journeyHasGap(v, "attempts_not_recorded") || journeyHasGap(v, "first_byte_not_recorded") || journeyHasGap(v, "usage_not_reported") {
		t.Fatalf("recorded facts reported as gaps: %+v", v.Gaps)
	}
	// The storage contract's own limits are always stated.
	for _, code := range []string{"attempt_detail_not_persisted", "stage_timing_not_persisted", "guardrail_passes_not_persisted", "spans_in_trace_backend", "bodies_not_stored"} {
		if !journeyHasGap(v, code) {
			t.Fatal("missing storage gap", code)
		}
	}
	if v.Permalink != "/ui/#/logs/request/r1" || v.Session == nil || v.Event.Tags == nil {
		t.Fatalf("permalink/session/tags: %+v", v)
	}
	// Found by the real run: a stage without facts must encode as [], not null.
	encoded, _ := json.Marshal(v)
	if strings.Contains(string(encoded), `"facts":null`) {
		t.Fatalf("null facts: %s", encoded)
	}

	// Unknown values are gaps, never zero; hidden valuation leaves no stage.
	v = buildRequestJourney("r1", store.RequestJourneyRecords{Events: []store.JourneyEvent{{UsageEvent: base, ValuationState: "known", AmountUSD: &amount}}}, journeyVisibility{})
	if !journeyHasGap(v, "attempts_not_recorded") || !journeyHasGap(v, "first_byte_not_recorded") || !journeyHasGap(v, "usage_not_reported") {
		t.Fatalf("unknown facts not reported: %+v", v.Gaps)
	}
	if v.ValuationShown || journeyStageState(v, "accounting") != "" || v.Event.AmountUSD != nil || v.Event.Tags != nil || v.Event.SessionID != "" || v.Session != nil {
		t.Fatalf("hidden projections leaked: %+v", v)
	}
	// Fields follow their flags, as in the CSV export.
	gated := base
	gated.EndUser, gated.OwnerKind, gated.OwnerID, gated.RequestedModel, gated.AutoRouteBaseline, gated.CachedInputTokens = "alice", "user", "usr_1", "alias", "expensive", &five
	v = buildRequestJourney("r1", store.RequestJourneyRecords{Events: []store.JourneyEvent{{UsageEvent: gated}}}, journeyVisibility{})
	if v.Event.EndUser != "" || v.Event.OwnerID != "" || v.Event.RequestedModel != "" || v.Event.AutoRouteBaseline != "" || v.Event.CachedInputTokens != nil {
		t.Fatalf("flagged fields leaked: %+v", v.Event)
	}
	// Visible but never valued: unknown cost, stated as such.
	v = buildRequestJourney("r1", store.RequestJourneyRecords{Events: []store.JourneyEvent{{UsageEvent: base}}}, all)
	if journeyStageState(v, "accounting") != "unvalued" || !journeyHasGap(v, "valuation_not_recorded") {
		t.Fatalf("unvalued record: %+v %+v", v.Stages, v.Gaps)
	}

	refused := base
	refused.Provider, refused.Status, refused.ErrorCode = "", 429, "rate_limited"
	v = buildRequestJourney("r1", store.RequestJourneyRecords{Events: []store.JourneyEvent{{UsageEvent: refused}}}, all)
	if journeyStageState(v, "admission") != "refused" || journeyStageState(v, "routing") != "not_reached" || journeyStageState(v, "upstream") != "not_reached" || journeyStageState(v, "response") != "failed" {
		t.Fatalf("refused stages: %+v", v.Stages)
	}
	blocked := base
	blocked.Status, blocked.ErrorCode, blocked.GuardrailBlocked = 400, "guardrail_blocked", "pii"
	v = buildRequestJourney("r1", store.RequestJourneyRecords{Events: []store.JourneyEvent{{UsageEvent: blocked}}}, all)
	if journeyStageState(v, "admission") != "blocked" || journeyStageState(v, "upstream") != "recorded" {
		t.Fatalf("response-side guardrail block: %+v", v.Stages)
	}
	cached := base
	cached.CacheKind = "exact"
	v = buildRequestJourney("r1", store.RequestJourneyRecords{Events: []store.JourneyEvent{{UsageEvent: cached}}}, all)
	if journeyStageState(v, "routing") != "cache_hit" || journeyStageState(v, "upstream") != "skipped" || journeyHasGap(v, "attempts_not_recorded") {
		t.Fatalf("cache stages: %+v", v.Stages)
	}
	failed := base
	failed.Status = 502
	noTrace := failed
	noTrace.TraceID = ""
	v = buildRequestJourney("r1", store.RequestJourneyRecords{Events: []store.JourneyEvent{{UsageEvent: noTrace}}, EventsTruncated: true, RelatedTrunc: true}, all)
	if journeyStageState(v, "upstream") != "failed" || !journeyHasGap(v, "trace_id_missing") || !journeyHasGap(v, "events_truncated") || !journeyHasGap(v, "related_truncated") || v.Trace.Related == nil {
		t.Fatalf("failure gaps: %+v %+v", v.Stages, v.Gaps)
	}
}

// TestRequestJourneyScopedPostgres proves the journey's authorization: the
// flag gate, the identical 404 for missing and foreign IDs, team filtering
// before both bounds, and a live membership change revoking a permalink.
func TestRequestJourneyScopedPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, bootstrap := adminFixture(t)
	s.SetStore(db, 0)
	for _, feature := range []string{"console_users", "team_scoped_console", "team_management", "identity_management", "usage_analytics", "request_logs", "ui", "session_tracking"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[feature] = true })
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	csrf := strings.Split(bootstrap, ".")[1]
	createTeam := func(name string) string {
		t.Helper()
		w := adminProviderRequest(s, "POST", "/api/admin/teams", bootstrap, csrf, `{"name":"`+name+`"}`)
		var result struct {
			ID string `json:"id"`
		}
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("team create: %d %s", w.Code, w.Body.String())
		}
		return result.ID
	}
	one, two := createTeam("Journey One"), createTeam("Journey Two")
	for _, id := range []string{one, two} {
		digest := sha256.Sum256([]byte(id))
		if err := db.CreateManagedKey(ctx, store.ManagedKey{ID: "key_" + id, Alias: "key_" + id, Kind: "virtual", Principal: id, Team: id, AllowedModels: []string{"public"}, Scopes: []string{"route:models"}}, digest[:], "test-key", 0); err != nil {
			t.Fatal(err)
		}
	}
	trace := strings.Repeat("c", 32)
	now := time.Now().UTC().Add(-time.Minute)
	record := func(at time.Time, id, team string, status int) {
		t.Helper()
		if err := db.Record(ctx, store.UsageEvent{At: at, RequestID: id, TraceID: trace, Principal: team, KeyID: "key_" + team, Team: team, Operation: "chat", Model: "public", Provider: "example", Status: status, DurationMS: 3, SessionID: "run-" + team}); err != nil {
			t.Fatal(err)
		}
	}
	// The same request ID in both teams, and 25 other requests of the trace
	// in team two that must neither appear for team one nor consume its bound.
	record(now, "journey-shared", one, 200)
	record(now.Add(time.Millisecond), "journey-shared", two, 500)
	record(now.Add(2*time.Millisecond), "journey-one-child", one, 200)
	for i := 0; i < 25; i++ {
		record(now.Add(time.Duration(10+i)*time.Millisecond), "journey-two-"+itoa64(int64(i)), two, 200)
	}

	if got := adminGet(s, "/api/admin/requests/journey-shared/journey", bootstrap); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
		t.Fatalf("flag off: %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_journey"] = true })
	if got := adminGet(s, "/api/admin/requests/bad%20id/journey", bootstrap); got.Code != 400 {
		t.Fatalf("invalid ID: %d", got.Code)
	}

	var view requestJourneyView
	decode := func(path, cookie string) int {
		t.Helper()
		view = requestJourneyView{}
		got := adminGet(s, path, cookie)
		if got.Code == 200 {
			if got.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("journey must not be cached")
			}
			if err := json.Unmarshal(got.Body.Bytes(), &view); err != nil {
				t.Fatal(err)
			}
		}
		return got.Code
	}
	// A global administrator sees both records and the bounded trace.
	if code := decode("/api/admin/requests/journey-shared/journey", bootstrap); code != 200 || len(view.Events) != 2 || view.Event.Team != two || len(view.Trace.Related) != store.JourneyEventLimit || !view.Trace.Truncated {
		t.Fatalf("admin journey: %d %+v", code, view)
	}

	userCreate := adminProviderRequest(s, "POST", "/api/admin/users", bootstrap, csrf, `{"name":"Journey Reader","role":"team_viewer","team_ids":["`+one+`"]}`)
	var created struct {
		User struct {
			ID      string `json:"id"`
			Version int64  `json:"version"`
		} `json:"user"`
		Secret string `json:"secret"`
	}
	if userCreate.Code != 201 || json.Unmarshal(userCreate.Body.Bytes(), &created) != nil {
		t.Fatalf("user create: %d %s", userCreate.Code, userCreate.Body.String())
	}
	login := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+created.Secret+`"}`)
	if login.Code != 200 {
		t.Fatal(login.Code, login.Body.String())
	}
	viewer := login.Result().Cookies()[0].String()
	if code := decode("/api/admin/requests/journey-shared/journey", viewer); code != 200 || len(view.Events) != 1 || view.Event.Team != one || view.Event.Status != 200 {
		t.Fatalf("scoped records: %d %+v", code, view)
	}
	if len(view.Trace.Related) != 1 || view.Trace.Related[0].RequestID != "journey-one-child" || view.Trace.Truncated {
		t.Fatalf("trace filtered after the bound: %+v", view.Trace)
	}
	body, _ := json.Marshal(view)
	if strings.Contains(string(body), two) || strings.Contains(string(body), "journey-two-") {
		t.Fatalf("foreign team leaked: %s", body)
	}
	foreign := adminGet(s, "/api/admin/requests/journey-two-3/journey", viewer)
	missing := adminGet(s, "/api/admin/requests/journey-never/journey", viewer)
	if foreign.Code != 404 || missing.Code != 404 || foreign.Body.String() != missing.Body.String() {
		t.Fatalf("foreign and missing must be indistinguishable: %d %s / %d %s", foreign.Code, foreign.Body.String(), missing.Code, missing.Body.String())
	}

	// Moving the user to team two is live: the old permalink now answers as
	// missing and team two's record appears, without a new login.
	moved := adminProviderRequest(s, "PUT", "/api/admin/users/"+created.User.ID, bootstrap, csrf, `{"version":`+itoa64(created.User.Version)+`,"name":"Journey Reader","role":"team_viewer","team_ids":["`+two+`"]}`)
	if moved.Code != 200 {
		t.Fatalf("membership change: %d %s", moved.Code, moved.Body.String())
	}
	if code := decode("/api/admin/requests/journey-one-child/journey", viewer); code != 404 {
		t.Fatalf("revoked membership still reads: %d", code)
	}
	if code := decode("/api/admin/requests/journey-shared/journey", viewer); code != 200 || len(view.Events) != 1 || view.Event.Team != two || view.Event.Status != 500 {
		t.Fatalf("new membership: %d %+v", code, view)
	}
	// Disabling the user ends every read.
	if got := adminProviderRequest(s, "DELETE", "/api/admin/users/"+created.User.ID, bootstrap, csrf, ""); got.Code != 200 && got.Code != 204 {
		t.Fatalf("disable: %d %s", got.Code, got.Body.String())
	}
	if code := decode("/api/admin/requests/journey-shared/journey", viewer); code != 401 {
		t.Fatalf("disabled user: %d", code)
	}
	// request_logs off closes the journey too.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_logs"] = false })
	if code := decode("/api/admin/requests/journey-shared/journey", bootstrap); code != 404 {
		t.Fatalf("request_logs off: %d", code)
	}
}
