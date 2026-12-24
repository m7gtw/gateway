package gateway

// Adversarial cases: these cases exercise the shared PostgreSQL
// boundary through a second pool, and deliberately do not reuse author fixtures.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func reviewQuotaBase() config.QuotaConfig {
	return config.QuotaConfig{
		Policies: []config.QuotaPolicy{
			{ID: "key_quota", Subject: "key", SubjectID: "review_key", TPM: 100, BudgetUSD: "0.000060", BudgetPeriod: "day"},
			{ID: "team_quota", Subject: "team", SubjectID: "review_team", TPM: 60, BudgetUSD: "0.000060", BudgetPeriod: "day"},
		},
		Rates: []config.QuotaRate{{ProviderID: "provider", Model: "exact/upstream", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "review_v1"}},
	}
}

func reviewQuotaAdmission(id int) store.QuotaAdmission {
	return store.QuotaAdmission{ID: fmt.Sprintf("%032x", id), KeyID: "review_key", TeamID: "review_team", Model: "public", ProviderID: "provider", UpstreamModel: "exact/upstream", Connection: strings.Repeat("a", 64), InputTokens: 10, OutputTokens: 10, EnforceTPM: true, EnforceBudget: true}
}

func reviewQuotaConnection(t *testing.T, url string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func reviewQuotaUsed(t *testing.T, conn *pgx.Conn, subject, dimension string) int64 {
	t.Helper()
	var used int64
	if err := conn.QueryRow(context.Background(), `SELECT coalesce(sum(used),0)::bigint FROM gateway_quota_counters WHERE subject=$1 AND dimension=$2`, subject, dimension).Scan(&used); err != nil {
		t.Fatal(err)
	}
	return used
}

func TestQuotaReviewConcurrentCumulativeAdmissionAcrossPoolsWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	replica, err := openTestStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer replica.Close()
	base := reviewQuotaBase()
	const count = 24
	var wg sync.WaitGroup
	results := make(chan error, count)
	for i := range count {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			pool := db
			if i%2 != 0 {
				pool = replica
			}
			_, e := pool.ReserveQuota(ctx, base, reviewQuotaAdmission(i+1))
			results <- e
		}(i)
	}
	wg.Wait()
	close(results)
	admitted, denied := 0, 0
	for e := range results {
		var exceeded *store.QuotaExceeded
		switch {
		case e == nil:
			admitted++
		case errors.As(e, &exceeded):
			denied++
			if exceeded.RetryAfter < 1 {
				t.Fatal("rejected reservation omitted reset hint")
			}
		default:
			t.Fatalf("unexpected admission error: %v", e)
		}
	}
	if admitted != 3 || denied != count-3 {
		t.Fatalf("cumulative ceiling admitted=%d denied=%d", admitted, denied)
	}
	conn := reviewQuotaConnection(t, url)
	for _, subject := range []string{"key", "team"} {
		if used := reviewQuotaUsed(t, conn, subject, "tokens"); used != 60 {
			t.Fatalf("%s partial token admission=%d", subject, used)
		}
		if used := reviewQuotaUsed(t, conn, subject, "day"); used != 60_000_000 {
			t.Fatalf("%s exact decimal budget=%d", subject, used)
		}
	}
	var n int
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_reservations`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("rejected work acquired receipt: count=%d error=%v", n, err)
	}
}

func TestQuotaReviewAtomicRollbackPolicyEditAndBaseFenceWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := store.WithAuditActor(context.Background(), "bootstrap_admin")
	base := reviewQuotaBase()
	base.Policies[1].TPM = 10
	_, err := db.ReserveQuota(ctx, base, reviewQuotaAdmission(1))
	var exceeded *store.QuotaExceeded
	if !errors.As(err, &exceeded) {
		t.Fatalf("tight team policy admitted: %v", err)
	}
	conn := reviewQuotaConnection(t, url)
	if reviewQuotaUsed(t, conn, "key", "tokens") != 0 || reviewQuotaUsed(t, conn, "key", "day") != 0 {
		t.Fatal("later team denial partially charged key")
	}
	view, err := db.QuotaCatalog(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	team := base.Policies[1]
	team.TPM = 60
	version, err := db.UpsertQuotaPolicy(ctx, base, team, view.Version, view.BaseFingerprint, "review-raise")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ReserveQuota(ctx, base, reviewQuotaAdmission(2)); err != nil {
		t.Fatal(err)
	}
	key := base.Policies[0]
	key.TPM = 19
	version, err = db.UpsertQuotaPolicy(ctx, base, key, version, view.BaseFingerprint, "review-lower")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ReserveQuota(ctx, base, reviewQuotaAdmission(3)); !errors.As(err, &exceeded) {
		t.Fatalf("policy revision reset held balance: %v", err)
	}
	if used := reviewQuotaUsed(t, conn, "key", "tokens"); used != 20 {
		t.Fatalf("rejected/lowered policy changed balance=%d", used)
	}
	// A new YAML snapshot must be adopted explicitly, and adoption is not a reset.
	changed := config.CloneQuotaConfig(base)
	changed.Rates[0].Revision = "review_v2"
	if _, err = db.ReserveQuota(ctx, changed, reviewQuotaAdmission(4)); !errors.Is(err, store.ErrQuotaBaseMismatch) {
		t.Fatalf("stale replica base was accepted: %v", err)
	}
	if _, err = db.AdoptQuotaBase(ctx, changed, version, config.QuotaBaseFingerprint(changed), "review-adopt"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ReserveQuota(ctx, changed, reviewQuotaAdmission(5)); !errors.As(err, &exceeded) {
		t.Fatalf("base adoption reset balances: %v", err)
	}
	var actor, requestID string
	if err = conn.QueryRow(ctx, `SELECT actor,request_id FROM gateway_control_audit WHERE action='quota.base.adopt' ORDER BY id DESC LIMIT 1`).Scan(&actor, &requestID); err != nil || actor != "bootstrap_admin" || requestID != "review-adopt" {
		t.Fatalf("quota mutation audit lost attribution: %q %q %v", actor, requestID, err)
	}
}

func TestQuotaReviewUnknownOverageAndNoAttemptAreConservativeWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	base := reviewQuotaBase()
	base.Policies = base.Policies[:1]
	conn := reviewQuotaConnection(t, url)
	reserve := func(id int) {
		t.Helper()
		if _, err := db.ReserveQuota(ctx, base, reviewQuotaAdmission(id)); err != nil {
			t.Fatal(err)
		}
	}
	reserve(1)
	if err := db.SettleQuota(ctx, reviewQuotaAdmission(1).ID, nil, nil, false, false); err != nil {
		t.Fatal(err)
	}
	zero := int64(0)
	// An old owner cannot erase an uncertain reservation after a recovery decision.
	if err := db.SettleQuota(ctx, reviewQuotaAdmission(1).ID, &zero, &zero, true, true); err != nil {
		t.Fatal(err)
	}
	if used := reviewQuotaUsed(t, conn, "key", "tokens"); used != 20 {
		t.Fatalf("unknown work was refunded: %d", used)
	}
	reserve(2)
	for range 3 {
		if err := db.SettleQuota(ctx, reviewQuotaAdmission(2).ID, nil, nil, false, true); err != nil {
			t.Fatal(err)
		}
	}
	if used := reviewQuotaUsed(t, conn, "key", "tokens"); used != 20 {
		t.Fatalf("no-attempt idempotency debited another reservation: %d", used)
	}
	reserve(3)
	input, output := int64(150), int64(60)
	for range 3 {
		if err := db.SettleQuota(ctx, reviewQuotaAdmission(3).ID, &input, &output, true, false); err != nil {
			t.Fatal(err)
		}
	}
	if used := reviewQuotaUsed(t, conn, "key", "tokens"); used != 230 {
		t.Fatalf("above-reservation provider use was hidden/duplicated: %d", used)
	}
	if used := reviewQuotaUsed(t, conn, "key", "day"); used != 230_000_000 {
		t.Fatalf("overage exact debit=%d", used)
	}
	var exceeded *store.QuotaExceeded
	if _, err := db.ReserveQuota(ctx, base, reviewQuotaAdmission(4)); !errors.As(err, &exceeded) {
		t.Fatalf("overdrawn account admitted more work: %v", err)
	}
	var unknown int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_reservations WHERE state='unknown'`).Scan(&unknown); err != nil || unknown != 1 {
		t.Fatalf("unknown reservation lost: %d %v", unknown, err)
	}
}

func TestQuotaReviewLateSettlementUsesCapturedWindowWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	base := reviewQuotaBase()
	base.Policies = []config.QuotaPolicy{{ID: "token_quota", Subject: "key", SubjectID: "review_key", TPM: 100}}
	if _, err := db.ReserveQuota(ctx, base, reviewQuotaAdmission(1)); err != nil {
		t.Fatal(err)
	}
	conn := reviewQuotaConnection(t, url)
	// Move the admission to the preceding minute, avoiding sleeps near a clock edge.
	if _, err := conn.Exec(ctx, `UPDATE gateway_quota_counters SET window_start=window_start-interval '1 minute' WHERE dimension='tokens'`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_quota_reservations SET charges=(SELECT jsonb_agg(jsonb_set(value,'{window}',to_jsonb((value->>'window')::timestamptz-interval '1 minute'))) FROM jsonb_array_elements(charges)) WHERE id=$1`, reviewQuotaAdmission(1).ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReserveQuota(ctx, base, reviewQuotaAdmission(2)); err != nil {
		t.Fatal(err)
	}
	one := int64(1)
	if err := db.SettleQuota(ctx, reviewQuotaAdmission(1).ID, &one, &one, true, false); err != nil {
		t.Fatal(err)
	}
	// The two windows by their own order, never against the clock at query
	// time: a minute that turns between the second admission and this query
	// would leave the "current" window empty and fail a correct settlement.
	var current, prior int64
	if err := conn.QueryRow(ctx, `SELECT (SELECT used FROM gateway_quota_counters WHERE dimension='tokens' ORDER BY window_start DESC LIMIT 1),(SELECT used FROM gateway_quota_counters WHERE dimension='tokens' ORDER BY window_start DESC OFFSET 1 LIMIT 1)`).Scan(&current, &prior); err != nil || current != 20 || prior != 2 {
		t.Fatalf("late settlement modified wrong minute current=%d prior=%d error=%v", current, prior, err)
	}
}

func TestQuotaReviewExactRateBindingAndAbsentUsageNeverZeroWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	base := reviewQuotaBase()
	for i, mutate := range []func(*store.QuotaAdmission){
		func(a *store.QuotaAdmission) { a.ProviderID = "other_provider" },
		func(a *store.QuotaAdmission) { a.UpstreamModel = "public" },
		func(a *store.QuotaAdmission) { a.Connection = strings.Repeat("b", 64) },
		func(a *store.QuotaAdmission) { a.ProfileError = "unbounded_tools" },
	} {
		a := reviewQuotaAdmission(i + 1)
		mutate(&a)
		if _, err := db.ReserveQuota(ctx, base, a); !errors.Is(err, store.ErrQuotaProfile) {
			t.Fatalf("unproven rate/profile %d accepted: %v", i, err)
		}
	}
	if _, err := db.ReserveQuota(ctx, base, reviewQuotaAdmission(10)); err != nil {
		t.Fatal(err)
	}
	one := int64(1)
	if err := db.SettleQuota(ctx, reviewQuotaAdmission(10).ID, &one, nil, true, false); err != nil {
		t.Fatal(err)
	}
	conn := reviewQuotaConnection(t, url)
	if used := reviewQuotaUsed(t, conn, "team", "day"); used != 20_000_000 {
		t.Fatalf("missing output became zero spend: %d", used)
	}
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_reservations`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rejected profile created durable balance: %d %v", n, err)
	}
}

func TestQuotaReviewProfileRejectsAmbiguityAndUnsafeModes(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:12345/v1")
	m := &s.base.Models[0]
	valid := `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":8}`
	if a, reason := quotaProfile(s.base, m, "chat", []byte(valid)); reason != "" || a.OutputTokens != 8 || a.InputTokens < int64(len(valid)) {
		t.Fatalf("positive textual profile: %+v %q", a, reason)
	}
	for name, body := range map[string]string{
		"duplicate_limit":   strings.Replace(valid, `"max_completion_tokens":8`, `"max_completion_tokens":8,"max_completion_tokens":1`, 1),
		"duplicate_content": strings.Replace(valid, `"content":"hi"`, `"content":"hi","content":"other"`, 1),
		"both_limits":       strings.TrimSuffix(valid, "}") + `,"max_tokens":1}`,
		"null_limit":        strings.Replace(valid, ":8", ":null", 1),
		"fractional_limit":  strings.Replace(valid, ":8", ":1.5", 1),
		"exponent_limit":    strings.Replace(valid, ":8", ":1e3", 1),
		"string_limit":      strings.Replace(valid, ":8", `:"8"`, 1),
		"multiple_choices":  strings.TrimSuffix(valid, "}") + `,"n":2}`,
		"stream":            strings.TrimSuffix(valid, "}") + `,"stream":true}`,
		"tools":             strings.TrimSuffix(valid, "}") + `,"tools":[]}`,
		"unknown_effort":    strings.TrimSuffix(valid, "}") + `,"reasoning_effort":"extreme"}`,
		"hosted_tool":       strings.TrimSuffix(valid, "}") + `,"tools":[{"type":"web_search"}]}`,
		"media":             strings.Replace(valid, `"content":"hi"`, `"content":[{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav"}}]`, 1),
		"tool_role":         strings.Replace(valid, `"role":"user"`, `"role":"tool"`, 1),
		"trailing_object":   valid + `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, reason := quotaProfile(s.base, m, "chat", []byte(body)); reason == "" {
				t.Fatal("unsafe profile acquired a reservation estimate")
			}
		})
	}
	for _, capability := range []string{"responses", "embeddings", "messages", "generate_content", "audio_speech"} {
		if _, reason := quotaProfile(s.base, m, capability, []byte(valid)); reason == "" {
			t.Fatalf("unproven capability accepted: %s", capability)
		}
	}
}

func TestQuotaReviewEndToEndUnknownProviderAndFlagBoundaryWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	var calls atomic.Int32
	var missing atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer upstream-secret" {
			t.Error("wrong upstream credential")
		}
		w.Header().Set("Content-Type", "application/json")
		if missing.Load() {
			_, _ = w.Write([]byte(`{"model":"upstream-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"model":"upstream-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, _ := adminFixture(t)
	s.base.Providers[0].ID = "provider"
	s.base.PriceBook[0].ProviderID = "provider"
	s.base.Providers[0].BaseURL = upstream.URL + "/v1"
	s.base.Models[0].Targets[0].Provider = "provider"
	for _, flag := range []string{"budget_limits", "tpm_limits", "quota_management", "durable_usage"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_QUOTA_REVIEW_DB"
	t.Setenv("TEST_QUOTA_REVIEW_DB", url)
	s.base.Quotas = reviewQuotaBase()
	for i := range s.base.Quotas.Policies {
		p := &s.base.Quotas.Policies[i]
		p.TPM = 100000
		p.BudgetUSD = "1"
		if p.Subject == "key" {
			p.SubjectID = "test"
		} else {
			p.SubjectID = "platform"
		}
	}
	s.base.Quotas.Rates[0].Model = "upstream-model"
	s.base.Quotas.Rates[0].Connection = config.QuotaConnection(s.base.Providers[0])
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":8}`
	first := call(s, "POST", "/v1/chat/completions", testToken, request)
	if first.Code != 200 || first.Header().Get("X-Gateway-Quota-Reservation") == "" {
		t.Fatalf("positive end-to-end %d %s", first.Code, first.Body.String())
	}
	conn := reviewQuotaConnection(t, url)
	if used := reviewQuotaUsed(t, conn, "key", "tokens"); used != 3 {
		t.Fatalf("observed output not reconciled: %d", used)
	}
	missing.Store(true)
	second := call(s, "POST", "/v1/chat/completions", testToken, request)
	if second.Code != 200 {
		t.Fatalf("quota changed successful provider response=%d", second.Code)
	}
	var state string
	var held int64
	if err := conn.QueryRow(context.Background(), `SELECT state,reserved_tokens FROM gateway_quota_reservations WHERE id=$1`, second.Header().Get("X-Gateway-Quota-Reservation")).Scan(&state, &held); err != nil || state != "unknown" {
		t.Fatalf("missing usage treated known: %s %v", state, err)
	}
	if used := reviewQuotaUsed(t, conn, "key", "tokens"); used != 3+held {
		t.Fatalf("unknown usage refunded reservation=%d held=%d", used, held)
	}
	// A route flag still denies before quota state and provider work.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["chat_completions"] = false })
	if got := call(s, "POST", "/v1/chat/completions", testToken, request); got.Code != 404 || calls.Load() != 2 {
		t.Fatalf("disabled route called provider: status=%d calls=%d", got.Code, calls.Load())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["chat_completions"] = true })
	bad := strings.TrimSuffix(request, "}") + `,"stream":true}`
	if got := call(s, "POST", "/v1/chat/completions", testToken, bad); got.Code != 422 || calls.Load() != 2 {
		t.Fatalf("protected streaming reached upstream: %d calls=%d", got.Code, calls.Load())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["budget_limits"] = false })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["tpm_limits"] = false })
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 || calls.Load() != 3 {
		t.Fatalf("flag-off changed legacy contract=%d calls=%d", got.Code, calls.Load())
	}
}

func TestQuotaReviewClonePrivateSerializationAndScopedInventoryWithPostgres(t *testing.T) {
	s, _ := adminFixture(t)
	s.base.Quotas = reviewQuotaBase()
	cloned, err := cloneConfig(s.base)
	if err != nil {
		t.Fatal(err)
	}
	cloned.Quotas.Policies[0].BudgetUSD = "123"
	cloned.Quotas.Rates[0].Revision = "mutated"
	if s.base.Quotas.Policies[0].BudgetUSD != "0.000060" || s.base.Quotas.Rates[0].Revision != "review_v1" {
		t.Fatal("private config clone aliases quota slices")
	}
	raw, err := json.Marshal(s.base)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"review_key", "review_team", "review_v1", "0.000060", "exact/upstream"} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("generic serialization exposed protected quota config: %s", private)
		}
	}
	// Reuse the real named-user bootstrap, but do not grant a global quota role.
	f := newRotationFixture(t)
	f.server.base.Quotas = reviewQuotaBase()
	f.server.base.Features["budget_limits"] = true
	f.server.base.Features["tpm_limits"] = true
	f.server.base.Features["quota_management"] = true
	f.server.config.Store(f.server.base)
	user, err := f.db.CreateConsoleUser(context.Background(), "Quota scoped reviewer", "team_viewer", []string{"platform"}, make([]byte, 32), "test", "quota-scoped")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.server.signSession(fmt.Sprintf("%d.%s.%s", time.Now().Add(time.Hour).Unix(), user.ID, "review-csrf"), f.server.base)
	for _, path := range []string{"/api/v1/admin/quota-policies", "/api/v1/admin/quota-policies/status", "/api/v1/admin/quota-policies/ledger"} {
		got := adminGet(f.server, path, adminCookie+"="+cookie)
		if got.Code != 403 {
			t.Fatalf("team role accessed global quota inventory %s: %d", path, got.Code)
		}
	}
	got := adminGet(f.server, "/api/v1/admin/config", adminCookie+"="+cookie)
	if got.Code != 200 {
		t.Fatalf("scoped config unavailable=%d %s", got.Code, got.Body.String())
	}
	for _, private := range []string{"review_key", "review_team", "review_v1", "exact/upstream", "quota_management\":true", "0.000060"} {
		if strings.Contains(got.Body.String(), private) {
			t.Fatalf("scoped config leaked quota inventory: %s", private)
		}
	}
}

func TestQuotaReviewAdministrativeNullCSRFRoleAndSanitizationWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	f.server.base.Features["quota_management"] = true
	f.server.config.Store(f.server.base)
	got := adminGet(f.server, "/api/v1/admin/quota-policies", f.cookie)
	var view store.QuotaCatalog
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil {
		t.Fatalf("positive quota catalog=%d %s", got.Code, got.Body.String())
	}
	for _, suffix := range []string{``, `,"rates":null`} {
		body := fmt.Sprintf(`{"version":%d,"base_fingerprint":%q%s}`, view.Version, view.BaseFingerprint, suffix)
		got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/quota-rates", f.cookie, f.csrf, body)
		if got.Code != 400 || !strings.Contains(got.Body.String(), `"error"`) {
			t.Errorf("missing/null rates falsely succeeded=%d %s", got.Code, got.Body.String())
		}
	}
	policyBody := fmt.Sprintf(`{"version":%d,"base_fingerprint":%q,"policy":{"id":"review_limit","subject":"key","subject_id":"test","tpm":10000}}`, view.Version, view.BaseFingerprint)
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/quota-policies/review_limit", f.cookie, "wrong", policyBody); got.Code != 403 {
		t.Fatalf("quota mutation bypassed CSRF=%d", got.Code)
	}
	if got := adminGet(f.server, "/api/v1/admin/quota-policies", ""); got.Code != 401 {
		t.Fatalf("quota inventory did not require session=%d", got.Code)
	}
	viewer, err := f.db.CreateConsoleUser(context.Background(), "Quota global viewer", "viewer", nil, make([]byte, 32), "review", "quota-global-viewer")
	if err != nil {
		t.Fatal(err)
	}
	viewerCookie := adminCookie + "=" + f.server.signSession(fmt.Sprintf("%d.%s.%s", time.Now().Add(time.Hour).Unix(), viewer.ID, "viewer-csrf"), f.server.base)
	if got := adminGet(f.server, "/api/v1/admin/quota-policies", viewerCookie); got.Code != 200 {
		t.Fatalf("global viewer positive read=%d", got.Code)
	}
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/quota-policies/review_limit", viewerCookie, "viewer-csrf", policyBody); got.Code != 403 {
		t.Fatalf("viewer acquired quota management=%d", got.Code)
	}
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/quota-policies/review_limit", f.cookie, f.csrf, policyBody); got.Code != 200 {
		t.Fatalf("positive policy write=%d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/quota-policies/review_limit", f.cookie, f.csrf, policyBody); got.Code != 409 {
		t.Fatalf("stale quota draft replaced current policy=%d", got.Code)
	}
	f.server.base.Providers[0].BaseURL = "https://operator:credential-in-url@example.invalid/v1?api_key=private-query#private-fragment"
	// Handlers read the published snapshot, so each mutation is published.
	f.server.config.Store(f.server.base)
	got = adminGet(f.server, "/api/v1/admin/quota-policies", f.cookie)
	for _, secret := range []string{"credential-in-url", "private-query", "private-fragment"} {
		if strings.Contains(got.Body.String(), secret) {
			t.Errorf("quota catalog leaked URL secret: %s", secret)
		}
	}
	f.server.base.Features["quota_management"] = false
	f.server.config.Store(f.server.base)
	if got := adminGet(f.server, "/api/v1/admin/quota-policies", f.cookie); got.Code != 404 {
		t.Fatalf("disabled quota menu still exposed inventory=%d", got.Code)
	}
}

func TestQuotaReviewCrashRecoveryRetentionAndDuplicateIngressPreserveBalanceWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	base := reviewQuotaBase()
	base.Policies = base.Policies[:1]
	base.Policies[0].BudgetUSD = "1"
	conn := reviewQuotaConnection(t, url)
	for id := 1; id <= 2; id++ {
		if _, err := db.ReserveQuota(ctx, base, reviewQuotaAdmission(id)); err != nil {
			t.Fatal(err)
		}
		event := store.UsageEvent{At: time.Now().Add(-10 * 24 * time.Hour), RequestID: "same-client-correlation-id", Principal: "synthetic", KeyID: "review_key", Team: "review_team", Operation: "chat", Model: "public", Provider: "provider", Status: 200}
		if err := db.BeginDurableUsage(ctx, reviewQuotaAdmission(id).ID, event, nil); err != nil {
			t.Fatal(err)
		}
		if id == 1 {
			if err := db.FinalizeDurableUsage(ctx, reviewQuotaAdmission(id).ID, event, nil, false); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET accepted_at=$2,lease_until=$2,updated_at=$2,finalized_at=$2 WHERE internal_event_id=$1`, reviewQuotaAdmission(id).ID, event.At); err != nil {
				t.Fatal(err)
			}
		} else {
			if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET accepted_at=$2,lease_until=$2,updated_at=$2 WHERE internal_event_id=$1`, reviewQuotaAdmission(id).ID, event.At); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n, err := db.ReconcileDurableUsage(ctx, 10); err != nil || n != 1 {
		t.Fatalf("synthetic crash recovery=%d %v", n, err)
	}
	if used := reviewQuotaUsed(t, conn, "key", "tokens"); used != 40 {
		t.Fatalf("expired execution lease released quota=%d", used)
	}
	retention := config.MetadataRetentionConfig{Revision: 1, RetainDays: 7, BatchSize: 10, Interval: "10m"}
	if _, err := db.RunRetentionBatch(ctx, retention, true, "review-retention-init"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_metadata_retention SET next_run_at=clock_timestamp()-interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	run, err := db.RunRetentionBatch(ctx, retention, true, "review-retention-purge")
	if err != nil || run.DeletedUsage != 1 || run.DeletedReceipts != 1 {
		t.Fatalf("retention positive control=%+v error=%v", run, err)
	}
	if used := reviewQuotaUsed(t, conn, "key", "tokens"); used != 40 {
		t.Fatalf("analytics retention erased quota balance=%d", used)
	}
	if _, err = db.ReserveQuota(ctx, base, reviewQuotaAdmission(1)); err == nil {
		t.Fatal("retention allowed reuse of internal quota ID")
	}
	if used := reviewQuotaUsed(t, conn, "key", "tokens"); used != 40 {
		t.Fatalf("duplicate reserve partially charged quota=%d", used)
	}
	one := int64(1)
	if err = db.SettleQuota(ctx, reviewQuotaAdmission(1).ID, &one, &one, true, false); err != nil {
		t.Fatal(err)
	}
	if used := reviewQuotaUsed(t, conn, "key", "tokens"); used != 22 {
		t.Fatalf("receipt retention prevented immutable quota reconciliation=%d", used)
	}
	var reservations, receipts int
	if err = conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_quota_reservations),(SELECT count(*) FROM gateway_durable_usage)`).Scan(&reservations, &receipts); err != nil || reservations != 2 || receipts != 1 {
		t.Fatalf("quota/history retention coupling reservations=%d receipts=%d error=%v", reservations, receipts, err)
	}
}

func TestQuotaReviewSwitchBudgetPeriodCannotEraseCommittedUSDWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := store.WithAuditActor(context.Background(), "bootstrap_admin")
	base := reviewQuotaBase()
	base.Policies = base.Policies[:1]
	base.Policies[0].BudgetUSD = "0.000040"
	if _, err := db.ReserveQuota(ctx, base, reviewQuotaAdmission(1)); err != nil {
		t.Fatal(err)
	}
	view, err := db.QuotaCatalog(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	monthly := base.Policies[0]
	monthly.BudgetPeriod = "month"
	monthly.BudgetUSD = "0.000020"
	if _, err = db.UpsertQuotaPolicy(ctx, base, monthly, view.Version, view.BaseFingerprint, "review-period-change"); err != nil {
		t.Fatal(err)
	}
	var exceeded *store.QuotaExceeded
	if _, err = db.ReserveQuota(ctx, base, reviewQuotaAdmission(2)); !errors.As(err, &exceeded) {
		t.Fatalf("day-to-month edit erased USD already committed: %v", err)
	}
	conn := reviewQuotaConnection(t, url)
	for _, period := range []string{"day", "month"} {
		if used := reviewQuotaUsed(t, conn, "key", period); used != 20_000_000 {
			t.Fatalf("calendar balance %s=%d", period, used)
		}
	}
	one := int64(1)
	if err = db.SettleQuota(ctx, reviewQuotaAdmission(1).ID, &one, &one, true, false); err != nil {
		t.Fatal(err)
	}
	for _, period := range []string{"day", "month"} {
		if used := reviewQuotaUsed(t, conn, "key", period); used != 2_000_000 {
			t.Fatalf("captured calendar adjustment %s=%d", period, used)
		}
	}
}

func TestQuotaReviewSampleFlagsDefaultOnAndRequireDurability(t *testing.T) {
	for name, value := range map[string]string{
		"OPENAI_API_KEY":                  "synthetic-provider",
		"GATEWAY_DATABASE_URL":            "postgres://synthetic",
		"GATEWAY_UI_ADMIN_SHA256":         strings.Repeat("a", 64),
		"GATEWAY_UI_VIEWER_SHA256":        strings.Repeat("b", 64),
		"GATEWAY_UI_SESSION_KEY":          strings.Repeat("s", 32),
		"GATEWAY_CLIENT_KEY_SHA256":       strings.Repeat("c", 64),
		"GATEWAY_PROVIDER_ENCRYPTION_KEY": strings.Repeat("d", 64),
	} {
		t.Setenv(name, value)
	}
	c, err := config.Load("../../config/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"budget_limits", "tpm_limits", "quota_management"} {
		if !c.FeatureRequested(flag) || !config.KnownFeature(flag) {
			t.Fatalf("quota feature must be known and default on: %s", flag)
		}
	}
	if config.RuntimeMutableFeature("budget_limits") || config.RuntimeMutableFeature("tpm_limits") || !config.RuntimeMutableFeature("quota_management") {
		t.Fatal("admission activation must require rollout; only management runtime")
	}
	for _, flag := range []string{"budget_limits", "tpm_limits"} {
		c.Features[flag] = true
		c.Features["durable_usage"] = true
		if err = c.ValidateQuotas(); err != nil {
			t.Fatalf("positive durable dependency %s: %v", flag, err)
		}
		c.Features["durable_usage"] = false
		if err = c.ValidateQuotas(); err == nil {
			t.Fatalf("%s admitted without durable receipt", flag)
		}
		c.Features["durable_usage"] = true
		c.Features[flag] = false
	}
}
