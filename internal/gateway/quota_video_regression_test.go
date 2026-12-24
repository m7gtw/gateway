package gateway

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testwait"
)

// Separate pools and Server instances exercise the database fence rather than
// accidentally proving only the process-local destination semaphore.
func TestQuotaVideoReviewConcurrentCreateAcrossReplicasPostgres(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	pollEntered, pollRelease := make(chan struct{}), make(chan struct{})
	var creates atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			close(pollEntered)
			testwait.Hold(t, r, pollRelease, "pollRelease")
			_, _ = w.Write([]byte(`{"id":"` + videoAuthorProviderID + `","status":"RUNNING"}`))
			return
		}
		if r.Method != http.MethodPost {
			t.Error("concurrent cancellation escaped database lease")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		creates.Add(1)
		close(entered)
		testwait.Hold(t, r, release, "release")
		_, _ = w.Write([]byte(`{"id":"` + videoAuthorProviderID + `"}`))
	}))
	defer upstream.Close()
	s, db, dsn := videoAuthorFixture(t, upstream.URL)
	otherDB, err := openTestStore(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer otherDB.Close()
	other := New(s.base, s.log)
	other.SetStore(otherDB, 0)
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		first <- videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "independent_video_intent_1")
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("create did not reach upstream")
	}
	replayed := videoAuthorCall(other, "POST", "/v1/videos/generations", videoAuthorBody, "independent_video_intent_1")
	close(release)
	created := <-first
	if created.Code != 202 || replayed.Code != 200 || creates.Load() != 1 {
		t.Fatalf("create=%d replay=%d paid creates=%d", created.Code, replayed.Code, creates.Load())
	}
	if videoAuthorJob(t, created).ID != videoAuthorJob(t, replayed).ID {
		t.Fatal("replicas returned different jobs for one intent")
	}
	ledger, err := db.QuotaLedger(context.Background(), 10, 0)
	if err != nil || len(ledger) != 1 || ledger[0].ReservedUSD != "0.6" {
		t.Fatalf("duplicate reservation: %+v %v", ledger, err)
	}
	j := videoAuthorJob(t, created)
	pollDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		pollDone <- videoAuthorCall(s, "POST", "/v1/video-jobs/"+j.ID+"/refresh", `{"version":`+jsonNumber(j.Version)+`}`, "")
	}()
	select {
	case <-pollEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("poll not started")
	}
	concurrent := videoAuthorCall(other, "DELETE", "/v1/video-jobs/"+j.ID, `{"version":`+jsonNumber(j.Version)+`}`, "")
	close(pollRelease)
	if observed := <-pollDone; observed.Code != 200 {
		t.Fatal(observed.Code, observed.Body.String())
	}
	if concurrent.Code != 429 {
		t.Fatalf("second replica escaped active poll lease: %d", concurrent.Code)
	}
}

func TestQuotaVideoReviewRejectedProviderReceiptNeverRefundsPostgres(t *testing.T) {
	cases := []struct {
		name, body string
		status     int
	}{
		{"duplicate id", `{"id":"` + videoAuthorProviderID + `","id":"` + videoAuthorProviderID + `"}`, 200},
		{"trailing object", `{"id":"` + videoAuthorProviderID + `"}{}`, 200},
		{"error envelope", `{"id":"` + videoAuthorProviderID + `","error":null}`, 200},
		{"wrong task type", `{"id":17}`, 200},
		{"acceptance error", `{"id":"` + videoAuthorProviderID + `"}`, 429},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer upstream.Close()
			s, db, _ := videoAuthorFixture(t, upstream.URL)
			first := videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "independent_video_bad_receipt")
			repeat := videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "independent_video_bad_receipt")
			if first.Code != 502 || repeat.Code != 200 || videoAuthorJob(t, repeat).State != "unknown" || calls.Load() != 1 {
				t.Fatalf("first=%d repeat=%d calls=%d", first.Code, repeat.Code, calls.Load())
			}
			ledger, err := db.QuotaLedger(context.Background(), 10, 0)
			if err != nil || len(ledger) != 1 || ledger[0].State != "unknown" || ledger[0].ActualUSD != nil {
				t.Fatalf("ambiguous receipt released money: %+v %v", ledger, err)
			}
		})
	}
}

func TestQuotaVideoReviewManagedKeyRevocationAndScopePostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"id":"` + videoAuthorProviderID + `"}`))
	}))
	defer upstream.Close()
	s, db, dsn := videoAuthorFixture(t, upstream.URL)
	digest := sha256.Sum256([]byte(testToken))
	key := store.ManagedKey{ID: "review_video_key", Alias: "Synthetic review", Kind: "service_account", Principal: "synthetic", Team: "platform", AllowedModels: []string{"public"}, Scopes: []string{"route:video"}}
	if err := db.CreateManagedKey(context.Background(), key, digest[:], "review-key-create", 0); err != nil {
		t.Fatal(err)
	}
	s.base.Keys[0].SHA256 = strings.Repeat("0", 64)
	s.config.Store(s.base) // Changed bootstrap fixture must force the first refresh.
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	created := videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "independent_managed_video_1")
	if created.Code != 202 {
		t.Fatal(created.Code, created.Body.String())
	}
	j := videoAuthorJob(t, created)
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err = conn.Exec(context.Background(), `UPDATE gateway_managed_keys SET scopes=ARRAY['route:models']::text[] WHERE id=$1`, key.ID); err != nil {
		t.Fatal(err)
	}
	if got := videoAuthorCall(s, "GET", "/v1/video-jobs/"+j.ID, "", ""); got.Code != 403 {
		t.Fatalf("downgraded scope retained job access: %d", got.Code)
	}
	if _, err = conn.Exec(context.Background(), `UPDATE gateway_managed_keys SET scopes=ARRAY['route:video']::text[],allowed_models=ARRAY['other']::text[] WHERE id=$1`, key.ID); err != nil {
		t.Fatal(err)
	}
	if got := videoAuthorCall(s, "GET", "/v1/video-jobs/"+j.ID, "", ""); got.Code != 404 {
		t.Fatalf("removed model retained job access: %d", got.Code)
	}
	if _, err = conn.Exec(context.Background(), `UPDATE gateway_managed_keys SET allowed_models=ARRAY['public']::text[] WHERE id=$1`, key.ID); err != nil {
		t.Fatal(err)
	}
	if err = db.RevokeManagedKey(context.Background(), key.ID, "review-revoke"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/video-jobs", "/v1/video-jobs/" + j.ID} {
		if got := videoAuthorCall(s, "GET", path, "", ""); got.Code != 401 {
			t.Fatalf("revoked key accessed %s: %d", path, got.Code)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("authorization denial contacted provider")
	}
}

func TestQuotaVideoReviewQueuedCreateRevalidatesKeyPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"id":"` + videoAuthorProviderID + `"}`))
	}))
	defer upstream.Close()
	s, db, _ := videoAuthorFixture(t, upstream.URL)
	digest := sha256.Sum256([]byte(testToken))
	if err := db.CreateManagedKey(context.Background(), store.ManagedKey{ID: "review_queued_key", Alias: "Queued synthetic", Kind: "service_account", Principal: "synthetic", Team: "platform", AllowedModels: []string{"public"}, Scopes: []string{"route:video"}}, digest[:], "review-key-create", 0); err != nil {
		t.Fatal(err)
	}
	s.base.Keys[0].SHA256 = strings.Repeat("0", 64)
	s.base.Features["destination_limits"] = true
	s.base.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 1, QueueCapacity: 1, QueueTimeout: "5s"}
	s.config.Store(s.base)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	c := s.config.Load()
	release, err := s.acquireDestination(context.Background(), c, c.Models[0].Targets[0], &c.Providers[0])
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "independent_queued_video_1")
	}()
	deadline := time.Now().Add(3 * time.Second)
	queued := false
	for time.Now().Before(deadline) {
		s.admission.mu.Lock()
		for _, entry := range s.admission.entries {
			queued = queued || len(entry.queue) > 0
		}
		s.admission.mu.Unlock()
		if queued {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !queued {
		t.Fatal("request did not enter destination queue")
	}
	if err = db.RevokeManagedKey(context.Background(), "review_queued_key", "review-revoke"); err != nil {
		t.Fatal(err)
	}
	release()
	got := <-done
	if got.Code != 401 || calls.Load() != 0 {
		t.Fatalf("delayed create escaped revocation: %d, calls=%d, %s", got.Code, calls.Load(), got.Body.String())
	}
	ledger, err := db.QuotaLedger(context.Background(), 10, 0)
	if err != nil || len(ledger) != 1 || ledger[0].State != "released" {
		t.Fatalf("unsent request retained quota: %+v %v", ledger, err)
	}
	if strings.Contains(got.Body.String(), "upstream-secret") {
		t.Fatal("provider secret in denial")
	}
}

func TestQuotaVideoReviewClientDisconnectAfterAcceptanceNeverReplaysPostgres(t *testing.T) {
	accepted, release := make(chan struct{}), make(chan struct{})
	var creates atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		creates.Add(1)
		close(accepted)
		testwait.Hold(t, r, release, "release")
		_, _ = w.Write([]byte(`{"id":"` + videoAuthorProviderID + `"}`))
	}))
	defer upstream.Close()
	s, db, dsn := videoAuthorFixture(t, upstream.URL)
	ctx, cancel := context.WithCancel(context.Background())
	r := httptest.NewRequest("POST", "/v1/videos/generations", strings.NewReader(videoAuthorBody)).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", "independent_disconnected_video")
	done := make(chan struct{})
	go func() { s.Handler().ServeHTTP(httptest.NewRecorder(), r); close(done) }()
	select {
	case <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("provider did not accept create")
	}
	// The client goes away while the provider still holds its answer: the
	// gateway must end the create before any receipt reaches it. Releasing
	// the provider at once let a slow runner read the full answer first;
	// that answer carries the provider's task ID, so the gateway
	// rightly records the job as queued, a proven acceptance, which is not
	// the case under test.
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not terminate create")
	}
	close(release)
	// A new process cannot infer whether the accepted job was generated, nor
	// use client retry to recreate it after losing the provider receipt.
	restarted := New(s.base, s.log)
	restarted.SetStore(db, 0)
	retry := videoAuthorCall(restarted, "POST", "/v1/videos/generations", videoAuthorBody, "independent_disconnected_video")
	if retry.Code != 200 || creates.Load() != 1 {
		t.Fatalf("restart replayed paid create: %d calls=%d", retry.Code, creates.Load())
	}
	j := videoAuthorJob(t, retry)
	if j.State != "unknown" {
		var receipt string
		if c, e := pgx.Connect(context.Background(), dsn); e == nil {
			_ = c.QueryRow(context.Background(), `SELECT provider_job_id FROM gateway_quota_video_jobs WHERE id=$1`, j.ID).Scan(&receipt)
			c.Close(context.Background())
		}
		t.Fatalf("unproven acceptance became %s (stored provider job %q)", j.State, receipt)
	}
	ledger, err := db.QuotaLedger(context.Background(), 10, 0)
	if err != nil || len(ledger) != 1 || ledger[0].State != "unknown" || ledger[0].ActualUSD != nil {
		t.Fatalf("disconnection refunded money: %+v %v", ledger, err)
	}
}

func TestQuotaVideoReviewGenericPassthroughWithJobFeatureInverse(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/legacy-video" {
			t.Error("generic video path changed", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"legacy":"unchanged"}`))
	}))
	defer upstream.Close()
	for _, jobs := range []bool{false, true} {
		s := fixture(t, upstream.URL)
		s.base.Features["quota_video"] = jobs
		s.base.Models[0].Capabilities = []string{"video"}
		addTestMediaPrices(s.base, "a", "per_video_second", "upstream-model")
		s.base.Models[0].Targets[0].Paths = map[string]string{"video": "/legacy-video"}
		got := videoAuthorCall(s, "POST", "/v1/videos/generations", `{"model":"public","legacy_parameter":"preserve"}`, "")
		if got.Code != 200 || !strings.Contains(got.Body.String(), `"legacy":"unchanged"`) {
			t.Fatalf("job feature %v broke generic video: %d %s", jobs, got.Code, got.Body.String())
		}
	}
	if calls.Load() != 2 {
		t.Fatal("generic passthrough was not forwarded")
	}
}

func TestQuotaVideoReviewDeletedBootstrapTeamCannotObserveJobPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"id":"` + videoAuthorProviderID + `"}`))
	}))
	defer upstream.Close()
	s, db, _ := videoAuthorFixture(t, upstream.URL)
	team, err := db.CreateTeam(context.Background(), "Synthetic deletable team", "review-team-create")
	if err != nil {
		t.Fatal(err)
	}
	s.base.Keys[0].Team = team.ID
	s.base.Quotas.Policies[0].SubjectID = team.ID
	s.config.Store(s.base)
	// The fixture committed the base before the team existed; adopt the
	// changed base, as an operator would after editing it.
	cat, err := db.QuotaCatalog(context.Background(), s.base.Quotas)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.AdoptQuotaBase(context.Background(), s.base.Quotas, cat.Version, cat.BaseFingerprint, "review-adopt"); err != nil {
		t.Fatal(err)
	}
	if err = s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	created := videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, "independent_deleted_team_video")
	if created.Code != 202 {
		t.Fatal(created.Code, created.Body.String())
	}
	j := videoAuthorJob(t, created)
	if err := db.DeleteTeam(context.Background(), team.ID, "review-delete-team"); err != nil {
		t.Fatal(err)
	}
	for _, intent := range []string{"independent_deleted_team_video", "independent_deleted_team_new"} {
		if got := videoAuthorCall(s, "POST", "/v1/videos/generations", videoAuthorBody, intent); got.Code != 403 {
			t.Errorf("deleted team created/replayed an intent: %d", got.Code)
		}
	}
	for _, request := range []struct{ method, path, body string }{
		{"GET", "/v1/video-jobs", ""},
		{"GET", "/v1/video-jobs/" + j.ID, ""},
		{"POST", "/v1/video-jobs/" + j.ID + "/refresh", `{"version":` + jsonNumber(j.Version) + `}`},
		{"DELETE", "/v1/video-jobs/" + j.ID, `{"version":` + jsonNumber(j.Version) + `}`},
	} {
		got := videoAuthorCall(s, request.method, request.path, request.body, "")
		if got.Code < 400 {
			t.Errorf("deleted team accessed %s %s: %d", request.method, request.path, got.Code)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("deleted team contacted provider", calls.Load())
	}
}
