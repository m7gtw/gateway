package gateway

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testwait"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const videoAuthorProviderID = "17f20503-6c24-4c16-946b-35dbbce2af2f"
const videoAuthorBody = `{"model":"public","promptText":"Synthetic landscape","ratio":"1280:720","duration":5,"outputFormat":"mp4"}`

func videoAuthorFixture(t *testing.T, upstream string) (*Server, *store.Store, string) {
	t.Helper()
	db, dsn := isolatedPostgresStore(t)
	s := fixture(t, upstream)
	s.base.Keys[0].Team = "platform"
	s.base.Providers[0].ID = "runway"
	s.base.Providers[0].Protocol = "runway"
	s.base.Providers[0].APIVersion = "2024-11-06"
	s.base.Models[0].Capabilities = []string{"video"}
	s.base.Models[0].Targets = []config.Target{{Provider: "runway", Model: "gen4.5", Paths: map[string]string{"video": "/text_to_video"}}}
	for _, f := range []string{"quota_video", "quota_media", "budget_limits", "durable_usage", "usage_analytics"} {
		s.base.Features[f] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_QUOTA_VIDEO_DB"
	t.Setenv("TEST_QUOTA_VIDEO_DB", dsn)
	s.base.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "video_daily", Subject: "team", SubjectID: "platform", BudgetUSD: "10", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: "runway", Model: "gen4.5", Connection: config.QuotaConnection(s.base.Providers[0]), Revision: "video_approved_1", Unit: "video_second", Variant: "runway_gen45_mp4", UnitUSD: "0.12"}}}
	s.SetStore(db, 0)
	if e := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); e != nil {
		t.Fatal(e)
	}
	if e := s.RefreshControl(context.Background()); e != nil {
		t.Fatal(e)
	}
	return s, db, dsn
}
func videoAuthorCall(s *Server, method, path, body, idem string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", idem)
	r.Header.Set("X-Request-Id", "synthetic-video-journey")
	r.Header.Set("traceparent", "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}
func videoAuthorJob(t *testing.T, w *httptest.ResponseRecorder) store.QuotaVideoJob {
	t.Helper()
	var j store.QuotaVideoJob
	if e := json.Unmarshal(w.Body.Bytes(), &j); e != nil || j.ID == "" {
		t.Fatalf("job status=%d body=%s err=%v", w.Code, w.Body, e)
	}
	return j
}
func videoAuthorReady(t *testing.T, dsn, id string) {
	t.Helper()
	c, e := pgx.Connect(context.Background(), dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close(context.Background())
	if _, e = c.Exec(context.Background(), `UPDATE gateway_quota_video_jobs SET last_polled_at=clock_timestamp()-interval '6 seconds',lease_until=NULL WHERE id=$1`, id); e != nil {
		t.Fatal(e)
	}
}
func TestQuotaVideoAuthorLifecycleRestartIsolationAndIdempotencyPostgres(t *testing.T) {
	var creates, reads, deletes atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer upstream-secret" || r.Header.Get("X-Runway-Version") != "2024-11-06" || r.Header.Get("X-Request-Id") != "synthetic-video-journey" || !strings.HasPrefix(r.Header.Get("traceparent"), "00-0123456789abcdef0123456789abcdef-") {
			t.Error("native auth/correlation", r.Header)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case "POST":
			creates.Add(1)
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if body["model"] != "gen4.5" {
				t.Error("alias not rewritten")
			}
			w.Write([]byte(`{"id":"` + videoAuthorProviderID + `"}`))
		case "GET":
			reads.Add(1)
			w.Write([]byte(`{"id":"` + videoAuthorProviderID + `","status":"SUCCEEDED","output":["https://synthetic.example/video.mp4?signature=private"]}`))
		case "DELETE":
			deletes.Add(1)
			w.WriteHeader(204)
		}
	}))
	defer upstream.Close()
	s, db, dsn := videoAuthorFixture(t, upstream.URL)
	created := videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "video_intent_author_1")
	if created.Code != 202 {
		t.Fatal(created.Code, created.Body.String())
	}
	j := videoAuthorJob(t, created)
	if j.State != "queued" || j.ReservationID == "" {
		t.Fatal(j)
	}
	ledger, e := db.QuotaLedger(context.Background(), 10, 0)
	if e != nil || len(ledger) != 1 || ledger[0].State != "reserved" || ledger[0].ReservedUSD != "0.6" {
		t.Fatal(ledger, e)
	}
	replay := videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "video_intent_author_1")
	if replay.Code != 200 || videoAuthorJob(t, replay).ID != j.ID || creates.Load() != 1 {
		t.Fatal("paid create replay", replay.Code, creates.Load())
	}
	mismatch := videoAuthorCall(s, "POST", "/v1/videos/generations", strings.Replace(videoAuthorBody, "landscape", "different", 1), "video_intent_author_1")
	if mismatch.Code != 409 || creates.Load() != 1 {
		t.Fatal("idempotency context mismatch")
	}
	// A new process uses only the database receipt; it never resubmits generation.
	restarted := New(s.base, s.log)
	restarted.SetStore(db, 0)
	got := videoAuthorCall(restarted, "GET", "/v1/video-jobs/"+j.ID, "", "")
	if got.Code != 200 || reads.Load() != 0 {
		t.Fatal("GET made a provider call")
	}
	refreshed := videoAuthorCall(restarted, "POST", "/v1/video-jobs/"+j.ID+"/refresh", `{"version":`+jsonNumber(j.Version)+`}`, "")
	if refreshed.Code != 200 {
		t.Fatal(refreshed.Code, refreshed.Body.String())
	}
	j = videoAuthorJob(t, refreshed)
	if j.State != "succeeded" || j.TerminalProof == "" || reads.Load() != 1 {
		t.Fatal(j, reads.Load())
	}
	videoAuthorReady(t, dsn, j.ID)
	again := videoAuthorCall(restarted, "POST", "/v1/video-jobs/"+j.ID+"/refresh", `{"version":`+jsonNumber(j.Version)+`}`, "")
	if again.Code != 200 || reads.Load() != 2 {
		t.Fatal("terminal refresh did not obtain fresh expiring output")
	}
	ledger, _ = db.QuotaLedger(context.Background(), 10, 0)
	if ledger[0].State != "settled" || ledger[0].ActualMeasurement == nil || *ledger[0].ActualMeasurement != 5000000 || ledger[0].InputTokens == nil || *ledger[0].InputTokens != 0 {
		t.Fatal("unit settlement", ledger)
	}
	encoded, _ := json.Marshal(j)
	if strings.Contains(string(encoded), "Synthetic") || strings.Contains(string(encoded), "signature") || strings.Contains(string(encoded), videoAuthorProviderID) || strings.Contains(string(encoded), "upstream-secret") {
		t.Fatal("private payload persisted/exposed")
	}
	other := *s.base
	other.Keys = append([]config.Key{}, s.base.Keys...)
	other.Keys[0].ID = "other_key"
	outsider := New(&other, s.log)
	outsider.SetStore(db, 0)
	denied := videoAuthorCall(outsider, "GET", "/v1/video-jobs/"+j.ID, "", "")
	if denied.Code != 404 {
		t.Fatal("cross key access", denied.Code)
	}
	other.Keys[0].ID = s.base.Keys[0].ID
	other.Keys[0].Team = "other_team"
	if e := db.EnsureDeclaredTeams(context.Background(), other.Keys); e != nil {
		t.Fatal(e)
	}
	moved := New(&other, s.log)
	moved.SetStore(db, 0)
	if cross := videoAuthorCall(moved, "POST", "/v1/videos/generations", videoAuthorBody, "video_intent_author_1"); cross.Code != 404 {
		t.Fatal("idempotency exposed a job after key team changed", cross.Code, cross.Body.String())
	}

	j = videoAuthorJob(t, again)
	videoAuthorReady(t, dsn, j.ID)
	deleted := videoAuthorCall(restarted, "DELETE", "/v1/video-jobs/"+j.ID, `{"version":`+jsonNumber(j.Version)+`}`, "")
	if deleted.Code != 200 || videoAuthorJob(t, deleted).State != "deleted" || deletes.Load() != 1 {
		t.Fatal(deleted.Code, deleted.Body.String())
	}
	ledger, _ = db.QuotaLedger(context.Background(), 10, 0)
	if ledger[0].State != "settled" || *ledger[0].ActualUSD != "0.6" {
		t.Fatal("deleting output released cost")
	}
}
func jsonNumber(n int64) string { raw, _ := json.Marshal(n); return string(raw) }
func TestQuotaVideoAuthorUnknownCancellationAndLeasePostgres(t *testing.T) {
	var creates, observations atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var mode atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" {
			creates.Add(1)
			w.Write([]byte(`{"id":"` + videoAuthorProviderID + `"}`))
			return
		}
		observations.Add(1)
		if mode.Load() == 0 {
			entered <- struct{}{}
			testwait.Hold(t, r, release, "release")
			w.Write([]byte(`{"id":"` + videoAuthorProviderID + `","status":"RUNNING"}`))
			return
		}
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		w.Write([]byte(`{"id":"wrong","status":"SUCCEEDED","output":["https://synthetic.example/a"]}`))
	}))
	defer upstream.Close()
	s, db, dsn := videoAuthorFixture(t, upstream.URL)
	j := videoAuthorJob(t, videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "video_intent_author_2"))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		w := videoAuthorCall(s, "POST", "/v1/video-jobs/"+j.ID+"/refresh", `{"version":`+jsonNumber(j.Version)+`}`, "")
		if w.Code != 200 {
			t.Error(w.Code, w.Body.String())
		}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("poll not started")
	}
	parallel := videoAuthorCall(s, "DELETE", "/v1/video-jobs/"+j.ID, `{"version":`+jsonNumber(j.Version)+`}`, "")
	if parallel.Code != 429 || observations.Load() != 1 {
		t.Fatal("parallel action escaped lease", parallel.Code)
	}
	close(release)
	wg.Wait()
	mode.Store(1)
	got := videoAuthorJob(t, videoAuthorCall(s, "GET", "/v1/video-jobs/"+j.ID, "", ""))
	videoAuthorReady(t, dsn, j.ID)
	malformed := videoAuthorCall(s, "POST", "/v1/video-jobs/"+j.ID+"/refresh", `{"version":`+jsonNumber(got.Version)+`}`, "")
	if malformed.Code != 502 {
		t.Fatal(malformed.Code)
	}
	got = videoAuthorJob(t, videoAuthorCall(s, "GET", "/v1/video-jobs/"+j.ID, "", ""))
	videoAuthorReady(t, dsn, j.ID)
	cancelled := videoAuthorCall(s, "DELETE", "/v1/video-jobs/"+j.ID, `{"version":`+jsonNumber(got.Version)+`}`, "")
	if cancelled.Code != 200 || videoAuthorJob(t, cancelled).State != "cancelled" {
		t.Fatal(cancelled.Code, cancelled.Body.String())
	}
	ledger, e := db.QuotaLedger(context.Background(), 10, 0)
	if e != nil || len(ledger) != 1 || ledger[0].State != "unknown" || ledger[0].ActualUSD != nil {
		t.Fatal("cancel refunded unknown charges", ledger, e)
	}
	if creates.Load() != 1 {
		t.Fatal("retry submitted a video")
	}
}
func TestQuotaVideoAuthorStrictProfileAndFlagInverse(t *testing.T) {
	s := fixture(t, "https://api.dev.runwayml.com/v1")
	p := s.base.Providers[0]
	p.Protocol = "runway"
	p.APIVersion = "2024-11-06"
	s.base.Features["quota_video"], s.base.Features["quota_media"] = true, true
	valid, e := jwtJSONObject([]byte(videoAuthorBody))
	if e != nil {
		t.Fatal(e)
	}
	a, reason := quotaVideoRequest(s.base, &p, valid, store.QuotaAdmission{UpstreamModel: "gen4.5"})
	if reason != "" || a.UnitCount != 5000000 || a.Unit != "video_second" {
		t.Fatal(a, reason)
	}
	for _, bad := range []string{strings.Replace(videoAuthorBody, `"mp4"`, `"prores"`, 1), strings.Replace(videoAuthorBody, `"duration":5`, `"duration":1`, 1), strings.Replace(videoAuthorBody, `"duration":5`, `"duration":"5"`, 1), strings.TrimSuffix(videoAuthorBody, "}") + `,"input_reference":"https://private.example/"}`, strings.Replace(videoAuthorBody, `"1280:720"`, `"1024:1024"`, 1)} {
		body, e := jwtJSONObject([]byte(bad))
		if e != nil {
			continue
		}
		if _, reason := quotaVideoRequest(s.base, &p, body, store.QuotaAdmission{UpstreamModel: "gen4.5"}); reason == "" {
			t.Fatal("unsupported variant admitted", bad)
		}
	}
	s.base.Features["quota_video"] = false
	if _, reason := quotaVideoRequest(s.base, &p, valid, store.QuotaAdmission{UpstreamModel: "gen4.5"}); reason == "" {
		t.Fatal("disabled profile admitted")
	}
	for _, bad := range []string{`{"id":"` + videoAuthorProviderID + `","status":"SUCCEEDED","output":["http://private.example/a"]}`, `{"id":"other","status":"SUCCEEDED","output":["https://synthetic.example/a"]}`, `{"id":"` + videoAuthorProviderID + `","status":"FUTURE"}`} {
		if _, ok := quotaVideoStatus([]byte(bad), videoAuthorProviderID); ok {
			t.Fatal("invalid terminal evidence admitted")
		}
	}
}

func TestQuotaVideoAuthorAmbiguousCreateCannotReplayPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"id":"not-a-canonical-receipt"}`))
	}))
	defer upstream.Close()
	s, db, _ := videoAuthorFixture(t, upstream.URL)
	first := videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "video_intent_unknown_1")
	if first.Code != 502 {
		t.Fatal(first.Code, first.Body.String())
	}
	retry := videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "video_intent_unknown_1")
	j := videoAuthorJob(t, retry)
	if retry.Code != 200 || j.State != "unknown" || calls.Load() != 1 {
		t.Fatal("unknown acceptance replayed", j, calls.Load())
	}
	poll := videoAuthorCall(s, "POST", "/v1/video-jobs/"+j.ID+"/refresh", `{"version":`+jsonNumber(j.Version)+`}`, "")
	if poll.Code != 409 || calls.Load() != 1 {
		t.Fatal("unproven task was contacted", poll.Code)
	}
	ledger, e := db.QuotaLedger(context.Background(), 10, 0)
	if e != nil || len(ledger) != 1 || ledger[0].State != "unknown" || ledger[0].ActualUSD != nil {
		t.Fatal(ledger, e)
	}
}
