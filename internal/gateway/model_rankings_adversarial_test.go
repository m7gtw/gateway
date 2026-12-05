package gateway

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
)

func independentRankingArchive(t *testing.T, rows [][]string, extraNames ...string) []byte {
	t.Helper()
	var csvData, archive bytes.Buffer
	w := csv.NewWriter(&csvData)
	_ = w.Write([]string{"Model", "Display name", "eci", "eci_ci_low", "eci_ci_high", "date", "Organization", "Country (of organization)", "Model accessibility", "Accessibility group", "model_versions"})
	for _, r := range rows {
		if err := w.Write(r); err != nil {
			t.Fatal(err)
		}
	}
	w.Flush()
	if w.Error() != nil {
		t.Fatal(w.Error())
	}
	z := zip.NewWriter(&archive)
	for _, name := range append([]string{"epoch_capabilities_index/eci_scores.csv"}, extraNames...) {
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(csvData.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}
func independentRankingRow(id, score, low, high string) []string {
	return []string{id, "Display " + id, score, low, high, "2026-09-03", "Lab", "", "", "", ""}
}

func TestModelRankingsIndependentExactOrderingAndAmbiguousZIP(t *testing.T) {
	rows := [][]string{
		independentRankingRow("zeta", "9007199254740992.9", "", ""),
		independentRankingRow("leading", "9007199254740993.1", "9007199254740993", "9007199254740994"),
		independentRankingRow("alpha", "9007199254740992.9", "", ""),
	}
	got, err := parseEpochRankings(independentRankingArchive(t, rows))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Model != "leading" || got[1].Model != "alpha" || got[2].Model != "zeta" || got[0].Score != "9007199254740993.1" {
		t.Fatal("numeric float rounding or unstable exact tie", got)
	}
	for i, r := range got {
		if r.Rank != i+1 {
			t.Fatal("rank sequence")
		}
	}
	invalid := map[string][][]string{
		"duplicate-identity":     {rows[0], rows[0]},
		"half-interval":          {independentRankingRow("one", "1", "0", "")},
		"inverted-interval":      {independentRankingRow("one", "1", "2", "0")},
		"score-outside-interval": {independentRankingRow("one", "1", "2", "3")},
		"exponent-number":        {independentRankingRow("one", "1e2", "", "")},
		"nonfinite-number":       {independentRankingRow("one", "NaN", "", "")},
	}
	badDate := independentRankingRow("one", "1", "", "")
	badDate[5] = "2026-02-31"
	invalid["normalized-impossible-date"] = [][]string{badDate}
	for name, r := range invalid {
		t.Run(name, func(t *testing.T) {
			if _, err := parseEpochRankings(independentRankingArchive(t, r)); err == nil {
				t.Fatal("accepted ambiguous source rows")
			}
		})
	}
	for _, name := range []string{"epoch_capabilities_index/eci_scores.csv", "./epoch_capabilities_index/eci_scores.csv", `epoch_capabilities_index\eci_scores.csv`} {
		if _, err := parseEpochRankings(independentRankingArchive(t, rows, name)); err == nil {
			t.Fatal("accepted duplicate/alternate archive member", name)
		}
	}
	bomb := independentRankingRow("one", "1", "", "")
	bomb[7] = strings.Repeat("x", (2<<20)+1)
	if _, err := parseEpochRankings(independentRankingArchive(t, [][]string{bomb})); err == nil {
		t.Fatal("accepted compressed member above protocol bound")
	}
}

func TestModelRankingsIndependentDeadlineStaleAndOwnedCopies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := adminFixture(t)
		raw := independentRankingArchive(t, [][]string{independentRankingRow("reference", "1.25", "1", "2")})
		calls := 0
		s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.String() != "https://epoch.ai/data/benchmark_data.zip" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Fatal("untrusted ranking fetch")
			}
			if calls == 1 {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(raw)), Header: make(http.Header)}, nil
			}
			return nil, errors.New("controlled independent source failure")
		})
		first, err := s.cachedModelRankings(context.Background(), time.Second, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		original := first.Models[0].Name
		first.Models[0].Name = "tampered by consumer"
		first.Warnings[0] = "tampered by consumer"
		second, err := s.cachedModelRankings(context.Background(), time.Second, time.Minute)
		if err != nil || second.Models[0].Name != original || second.Warnings[0] == "tampered by consumer" {
			t.Fatal("cached source snapshot shared mutable ownership", err)
		}
		time.Sleep(2 * time.Minute)
		stale, err := s.cachedModelRankings(context.Background(), time.Second, time.Minute)
		if err != nil || !stale.Stale || !stale.FetchedAt.Equal(second.FetchedAt) || stale.DataSHA256 != second.DataSHA256 {
			t.Fatal("stale result lost original source identity", err)
		}
		semaphore, _ := s.catalogFetchMu.LoadOrStore("rankings:epoch_eci", make(chan struct{}, 1))
		lock := semaphore.(chan struct{})
		lock <- struct{}{}
		type outcome struct {
			snapshot modelRankingsSnapshot
			err      error
		}
		completed := make(chan outcome, 1)
		go func() {
			snapshot, err := s.cachedModelRankings(context.Background(), time.Second, time.Minute)
			completed <- outcome{snapshot, err}
		}()
		synctest.Wait()
		time.Sleep(2 * time.Second)
		select {
		case got := <-completed:
			// V028-018: an expired refresh budget, here while another fetch holds
			// the semaphore, answers a live caller with the previous snapshot,
			// explicitly marked stale and keeping its source identity.
			if got.err != nil || !got.snapshot.Stale || !slices.Contains(got.snapshot.Warnings, "source_refresh_failed") || !got.snapshot.FetchedAt.Equal(second.FetchedAt) || got.snapshot.DataSHA256 != second.DataSHA256 {
				t.Fatal("contended expired ranking operation lost the marked-stale fallback", got.err)
			}
		default:
			<-lock
			t.Fatal("fetch timeout did not bound semaphore admission")
		}
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := s.cachedModelRankings(canceled, time.Second, time.Minute); err == nil {
			t.Fatal("canceled caller received stale success")
		}
		<-lock
	})
}

func TestModelRankingsContendedFreshCacheIsNotMarkedStale(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := adminFixture(t)
		raw := independentRankingArchive(t, [][]string{independentRankingRow("reference", "1.25", "1", "2")})
		s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(raw)), Header: make(http.Header)}, nil
		})
		first, err := s.cachedModelRankings(context.Background(), time.Second, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		semaphore, _ := s.catalogFetchMu.LoadOrStore("rankings:epoch_eci", make(chan struct{}, 1))
		lock := semaphore.(chan struct{})
		lock <- struct{}{}
		defer func() { <-lock }()
		// Another fetch holds the semaphore past this caller's budget, but the
		// cache is inside its TTL: no refresh was due, so nothing failed.
		got, err := s.cachedModelRankings(context.Background(), time.Second, time.Minute)
		if err != nil || got.Stale || slices.Contains(got.Warnings, "source_refresh_failed") || !got.FetchedAt.Equal(first.FetchedAt) {
			t.Fatalf("fresh cache reported as a failed refresh: stale=%v warnings=%v err=%v", got.Stale, got.Warnings, err)
		}
	})
}

func TestModelRankingsIndependentPrivateRouteGuardAndNoStore(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["external_model_catalog"] = true
	c.Features["model_rankings"] = true
	raw := independentRankingArchive(t, [][]string{independentRankingRow("external-source-id", "-0.25", "", "")})
	calls := 0
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://attacker.invalid/forbidden"}}, Body: io.NopCloser(strings.NewReader("private diagnostic canary"))}, nil
	})
	request := func(query, session string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/api/v1/admin/model-rankings"+query, nil)
		if session != "" {
			r.Header.Set("Cookie", session)
		}
		r.Header.Set("X-Request-Id", "independent-rankings")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if got := request("", ""); got.Code != 401 {
		t.Fatal("anonymous catalog", got.Code)
	}
	for _, query := range []string{"?source=epoch_eci&source=epoch_eci", "?url=https://attacker.invalid", "?source=local_usage"} {
		if got := request(query, cookie); got.Code != 400 {
			t.Fatal("accepted unregistered source/query", got.Code)
		}
	}
	failed := request("", cookie)
	if failed.Code != 503 || strings.Contains(failed.Body.String(), "private diagnostic canary") || calls != 1 {
		t.Fatal("redirect followed, diagnostic leaked or fabricated ranking", failed.Code, calls)
	}
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(raw))}, nil
	})
	got := request("?source=epoch_eci", cookie)
	if got.Code != 200 || got.Header().Get("Cache-Control") != "no-store" || got.Header().Get("X-Request-Id") != "independent-rankings" {
		t.Fatal("missing readonly privacy/correlation", got.Code)
	}
	c.Features["model_rankings"] = false
	if got := request("", cookie); got.Code != 404 {
		t.Fatal("ranking flag off", got.Code)
	}
	for _, role := range []string{"user", "team_viewer", "team_admin"} {
		r := httptest.NewRequest("GET", "/api/admin/model-rankings", nil)
		r.Pattern = "GET /api/admin/model-rankings"
		if consoleRouteAllowed(role, r) {
			t.Fatal("global source surface granted to scoped role", role)
		}
	}
}

func TestModelRankingsIndependentSourceTimeoutKeepsStaleForLiveCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := adminFixture(t)
		captured := time.Now().Add(-2 * time.Minute)
		s.rankingsCache = &modelRankingsSnapshot{Source: "epoch_eci", FetchedAt: captured, DataSHA256: strings.Repeat("a", 64), Models: []modelRanking{{Model: "reference", Score: "1"}}, Warnings: []string{"source_coverage"}}
		s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		caller, cancel := context.WithCancel(context.Background())
		defer cancel()
		result, err := s.cachedModelRankings(caller, time.Second, time.Minute)
		if caller.Err() != nil {
			t.Fatal("source timeout cancelled the caller")
		}
		if err != nil || !result.Stale || !result.FetchedAt.Equal(captured) || result.DataSHA256 != strings.Repeat("a", 64) {
			t.Fatal("live caller lost last valid snapshot after bounded source timeout", err)
		}
		cancel()
		if _, err := s.cachedModelRankings(caller, time.Second, time.Minute); !errors.Is(err, context.Canceled) {
			t.Fatal("cancelled caller received stale success", err)
		}
	})
}

func TestModelRankingsIndependentPostgresAuditFailureIsAtomic(t *testing.T) {
	db, dsn := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	c := s.base
	t.Setenv("INDEPENDENT_RANKINGS_DATABASE", dsn)
	c.Storage.DatabaseURLEnv = "INDEPENDENT_RANKINGS_DATABASE"
	for _, flag := range []string{"external_model_catalog", "model_rankings", "model_rankings_management"} {
		c.Features[flag] = true
	}
	s.SetStore(db, 0)
	ctx := context.Background()
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	create := func() {
		t.Helper()
		_, err := conn.Exec(ctx, `CREATE OR REPLACE FUNCTION independent_rankings_audit_failure() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action LIKE 'model_rankings.%' THEN RAISE EXCEPTION 'controlled independent audit failure'; END IF; RETURN NEW; END $$; CREATE TRIGGER independent_rankings_audit_failure BEFORE INSERT ON gateway_control_audit FOR EACH ROW EXECUTE FUNCTION independent_rankings_audit_failure()`)
		if err != nil {
			t.Fatal(err)
		}
	}
	drop := func() {
		t.Helper()
		if _, err := conn.Exec(ctx, `DROP TRIGGER independent_rankings_audit_failure ON gateway_control_audit`); err != nil {
			t.Fatal(err)
		}
	}
	csrf := strings.Split(cookie, ".")[1]
	before := s.version.Load()
	putBody := fmt.Sprintf(`{"version":%d,"model_rankings":{"fetch_timeout":"7s","cache_ttl":"2m"}}`, before)
	mutate := func(method, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, "/api/v1/admin/model-rankings/settings", cookie, csrf, body)
	}
	create()
	if got := mutate("PUT", putBody); got.Code != 503 {
		t.Fatal("audit failure not surfaced", got.Code)
	}
	snapshot, err := db.ControlSnapshot(ctx)
	if err != nil || snapshot.Version != before || snapshot.ModelRankings != nil || s.version.Load() != before {
		t.Fatal("failed write leaked policy/version", err)
	}
	drop()
	if got := mutate("PUT", putBody); got.Code != 204 {
		t.Fatal("write could not recover using original CAS", got.Code, got.Body.String())
	}
	committed := s.version.Load()
	create()
	if got := mutate("DELETE", fmt.Sprintf(`{"version":%d}`, committed)); got.Code != 503 {
		t.Fatal("revert audit failure not surfaced", got.Code)
	}
	snapshot, err = db.ControlSnapshot(ctx)
	if err != nil || snapshot.Version != committed || snapshot.ModelRankings == nil || snapshot.ModelRankings.FetchTimeout != "7s" || s.version.Load() != committed {
		t.Fatal("failed revert lost committed policy", err)
	}
	drop()
	if got := mutate("DELETE", fmt.Sprintf(`{"version":%d}`, committed)); got.Code != 204 {
		t.Fatal("revert recovery", got.Code)
	}
	var count int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action LIKE 'model_rankings.%'`).Scan(&count); err != nil || count != 2 {
		t.Fatal("failed changes left audit or lost accepted audit", count, err)
	}
}
