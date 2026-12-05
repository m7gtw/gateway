package gateway

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/telemetry"
)

var rankingHeader = []string{"Model", "Display name", "eci", "eci_ci_low", "eci_ci_high", "date", "Organization", "Country (of organization)", "Model accessibility", "Accessibility group", "model_versions"}

func rankingRow(id, score, lo, hi string) []string {
	return []string{id, "Display " + id, score, lo, hi, "2026-09-03", "Lab", "", "", "", ""}
}
func rankingsArchive(t *testing.T, rows ...[]string) []byte {
	t.Helper()
	var raw bytes.Buffer
	z := zip.NewWriter(&raw)
	w, e := z.Create(epochRankingsMember)
	if e != nil {
		t.Fatal(e)
	}
	c := csv.NewWriter(w)
	c.Write(rankingHeader)
	c.WriteAll(rows)
	if e = z.Close(); e != nil {
		t.Fatal(e)
	}
	return raw.Bytes()
}
func TestModelRankingsGlobalRolePolicy(t *testing.T) {
	for _, role := range []string{"admin", "viewer", "operator", "user", "team_admin", "team_viewer"} {
		for _, method := range []string{"GET", "PUT", "DELETE"} {
			r := httptest.NewRequest(method, "/", nil)
			r.Pattern = method + " /api/admin/model-rankings/settings"
			want := role == "admin" || role == "operator" || method == "GET" && role == "viewer"
			if consoleRouteAllowed(role, r) != want {
				t.Fatal("global settings role", role, method)
			}
		}
	}
}
func TestEpochRankingsExactOrderingAndMissingFields(t *testing.T) {
	raw := rankingsArchive(t, rankingRow("b", "1.000000000000000000001", "1", "2"), rankingRow("a", "1.000000000000000000001", "", ""), rankingRow("c", "1", "0", "2"), rankingRow("negative", "-2.25", "-3", "-1"))
	rows, e := parseEpochRankings(raw)
	if e != nil {
		t.Fatal(e)
	}
	for i, id := range []string{"a", "b", "c", "negative"} {
		if rows[i].Model != id || rows[i].Rank != i+1 {
			t.Fatal("exact ordering", rows)
		}
	}
	if rows[0].CILow != "" || rows[0].CIHigh != "" {
		t.Fatal("invented missing interval")
	}
	r := rankingRow("missing", "0", "", " ")
	if _, e = parseEpochRankings(rankingsArchive(t, r)); e == nil {
		t.Fatal("unpaired interval")
	}
}
func TestEpochRankingsRejectAmbiguousOrUnboundedSource(t *testing.T) {
	for _, mutate := range []func([]string){func(r []string) { r[2] = "NaN" }, func(r []string) { r[2] = "1e5" }, func(r []string) { r[2] = "+1" }, func(r []string) { r[3] = "3" }, func(r []string) { r[4] = "" }, func(r []string) { r[5] = "2026-9-03" }, func(r []string) { r[0] = " a" }, func(r []string) { r[1] = "line\nbreak" }} {
		r := rankingRow("a", "1", "0", "2")
		mutate(r)
		if _, e := parseEpochRankings(rankingsArchive(t, r)); e == nil {
			t.Fatal("invalid row accepted")
		}
	}
	if _, e := parseEpochRankings(rankingsArchive(t, rankingRow("a", "1", "", ""), rankingRow("a", "2", "", ""))); e == nil {
		t.Fatal("duplicate ID")
	}
	if _, e := parseEpochRankings(rankingsArchive(t)); e == nil {
		t.Fatal("empty source")
	}
	for _, names := range [][]string{{epochRankingsMember, epochRankingsMember}, {"./" + epochRankingsMember}, {"other/../" + epochRankingsMember}, {"/" + epochRankingsMember}, {"epoch_capabilities_index\\eci_scores.csv"}, {"other.csv"}} {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		for _, n := range names {
			w, _ := z.Create(n)
			io.WriteString(w, "irrelevant")
		}
		z.Close()
		if _, e := parseEpochRankings(b.Bytes()); e == nil {
			t.Fatal("archive ambiguity")
		}
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, _ := z.Create(epochRankingsMember)
	io.Copy(w, io.LimitReader(zeroReader{}, rankingsCSVLimit+1))
	z.Close()
	if _, e := parseEpochRankings(b.Bytes()); e == nil {
		t.Fatal("expanded CSV bound")
	}
	if _, e := parseEpochRankings(make([]byte, rankingsZIPLimit+1)); e == nil {
		t.Fatal("ZIP bound")
	}
	r := rankingsArchive(t, rankingRow("a", "1", "0", "2"))
	r[len(r)/3] ^= 1
	if _, e := parseEpochRankings(r); e == nil {
		t.Fatal("corrupt ZIP/CRC accepted")
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }
func TestEpochRankingsHTTPBoundaryCacheAndStale(t *testing.T) {
	s, cookie := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["model_rankings"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["external_model_catalog"] = true })
	raw := rankingsArchive(t, rankingRow("actual/source:id", "2.01", "2", "3"))
	var calls atomic.Int32
	offline := false
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.String() != epochRankingsURL || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Request-Id") == "" || r.Header.Get("traceparent") == "" {
			t.Error("fetch origin/privacy/IDs")
		}
		if offline {
			return nil, errors.New("SECRET response https://bad/?token=SECRET")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(raw))}, nil
	})
	get := func(path string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "GET", path, cookie, "", "")
	}
	first := get("/api/v1/admin/model-rankings")
	var snap modelRankingsSnapshot
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &snap) != nil {
		t.Fatal(first.Code, first.Body.String())
	}
	sum := sha256.Sum256(raw)
	if snap.DataSHA256 != hex.EncodeToString(sum[:]) || snap.Stale || snap.Models[0].Model != "actual/source:id" || !strings.Contains(first.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("provenance", snap)
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, e := s.cachedModelRankings(context.Background(), time.Second, time.Minute)
			if e != nil || v.Stale {
				t.Error("cache read")
			}
			v.Models[0].Name = "mutated"
			v.Warnings[0] = "mutated"
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("nonserialized cache")
	}
	s.catalogMu.Lock()
	s.rankingsCache.FetchedAt = s.rankingsCache.FetchedAt.Add(-2 * time.Hour)
	original := s.rankingsCache.FetchedAt
	s.catalogMu.Unlock()
	offline = true
	stale := get("/api/v1/admin/model-rankings?source=epoch_eci")
	var old modelRankingsSnapshot
	json.Unmarshal(stale.Body.Bytes(), &old)
	if stale.Code != 200 || !old.Stale || old.DataSHA256 != snap.DataSHA256 || !old.FetchedAt.Equal(original) || old.Models[0].Name == "mutated" || stale.Header().Get("Warning") == "" {
		t.Fatal("lost immutable stale provenance")
	}
	for _, q := range []string{"?source=unknown", "?source=epoch_eci&source=epoch_eci", "?url=https://evil", "?source=", "?%zz"} {
		if got := get("/api/v1/admin/model-rankings" + q); got.Code != 400 {
			t.Fatal("ambiguous query", q, got.Code)
		}
	}
	s.catalogMu.Lock()
	s.rankingsCache = nil
	s.catalogMu.Unlock()
	failed := get("/api/v1/admin/model-rankings")
	if failed.Code != 503 || strings.Contains(failed.Body.String(), "SECRET") {
		t.Fatal("failure disclosure")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["model_rankings"] = false })
	if get("/api/v1/admin/model-rankings").Code != 404 {
		t.Fatal("flag")
	}
	if adminProviderRequest(s, "GET", "/api/v1/admin/model-rankings", "", "", "").Code != 401 {
		t.Fatal("session")
	}
}
func TestEpochRankingsRefreshAdmissionCancellationAndClientClone(t *testing.T) {
	s, _ := adminFixture(t)
	sem := make(chan struct{}, 1)
	sem <- struct{}{}
	s.catalogFetchMu.Store("rankings:epoch_eci", sem)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := s.cachedModelRankings(ctx, time.Second, time.Minute); !errors.Is(e, context.Canceled) {
		t.Fatal("queued cancellation")
	}
	if _, e := s.cachedModelRankings(context.Background(), time.Nanosecond, time.Minute); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal("queue exceeds total timeout")
	}
	<-sem
	if _, e := s.cachedModelRankings(ctx, time.Second, time.Minute); !errors.Is(e, context.Canceled) {
		t.Fatal("uncontended canceled admission")
	}
	original := s.catalogClient.Timeout
	raw := rankingsArchive(t, rankingRow("a", "1", "", ""))
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok || time.Until(deadline) < 20*time.Second {
			t.Error("configured timeout truncated by catalog client")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(raw))}, nil
	})
	ctx = telemetry.ContextWithSpan(context.Background(), telemetry.FromContext(context.Background()).Child())
	if _, e := s.fetchModelRankings(ctx, 30*time.Second); e != nil {
		t.Fatal(e)
	}
	if s.catalogClient.Timeout != original {
		t.Fatal("shared client mutated")
	}
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://evil.invalid"}}, Body: io.NopCloser(strings.NewReader("SECRET"))}, nil
	})
	if _, e := s.fetchModelRankings(ctx, time.Second); e == nil || strings.Contains(e.Error(), "SECRET") {
		t.Fatal("redirect followed or disclosure")
	}
}

// Optional author compatibility probe, not a public-network gate dependency.
func TestEpochRankingsRealArchiveCompatibility(t *testing.T) {
	file := os.Getenv("RANKINGS_EPOCH_ARCHIVE")
	if file == "" {
		t.Skip("explicit local original archive required")
	}
	raw, e := os.ReadFile(file)
	if e != nil {
		t.Fatal(e)
	}
	rows, e := parseEpochRankings(raw)
	if e != nil || len(rows) != 253 {
		t.Fatal("real source compatibility", len(rows), e)
	}
	ci, org := 0, 0
	for _, r := range rows {
		if r.CILow == "" {
			ci++
		}
		if r.Organization == "" {
			org++
		}
	}
	if ci != 2 || org != 16 || !slices.ContainsFunc(rows, func(r modelRanking) bool { return r.Model == "GPT-6 Astra" && r.Score == "169.07" }) {
		t.Fatal("real source fields", ci, org)
	}
}

func TestEpochRankingsSourceBudgetUsesStaleButCallerCancellationWins(t *testing.T) {
	for _, cancelCaller := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelCaller), func(t *testing.T) {
			s, _ := adminFixture(t)
			old := modelRankingsSnapshot{Source: "epoch_eci", DataSHA256: strings.Repeat("a", 64), FetchedAt: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), Warnings: []string{"original"}, Models: []modelRanking{{Model: "original"}}}
			s.rankingsCache = &old
			caller, stopCaller := context.WithCancel(context.Background())
			defer stopCaller()
			operation, expire := context.WithCancelCause(caller)
			defer expire(nil)
			s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				expire(context.DeadlineExceeded)
				if cancelCaller {
					stopCaller()
				}
				return nil, context.DeadlineExceeded
			})
			got, err := s.lookupModelRankings(caller, operation, time.Second, time.Minute)
			if cancelCaller {
				if !errors.Is(err, context.Canceled) {
					t.Fatal("caller cancellation lost", err)
				}
				return
			}
			if err != nil || !got.Stale || got.DataSHA256 != old.DataSHA256 || !got.FetchedAt.Equal(old.FetchedAt) || got.Models[0].Model != "original" || !slices.Contains(got.Warnings, "source_refresh_failed") {
				t.Fatal("source timeout lost stale provenance", got, err)
			}
			if old.Stale || slices.Contains(old.Warnings, "source_refresh_failed") {
				t.Fatal("fallback mutated original snapshot")
			}
		})
	}
}

func TestEpochRankingsOTLPJourneyAndPrivacy(t *testing.T) {
	payloads := make(chan []byte, 10)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, e := io.ReadAll(r.Body)
		if e != nil {
			t.Error(e)
		}
		payloads <- b
	}))
	defer collector.Close()
	tracer, e := telemetry.NewTracer(collector.URL+"/v1/traces", telemetry.ProtocolJSON)
	if e != nil {
		t.Fatal(e)
	}
	s, cookie := adminFixture(t)
	s.SetTelemetry(nil, tracer)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["model_rankings"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["external_model_catalog"] = true })
	archive := rankingsArchive(t, rankingRow("private-payload-canary", "1", "", ""))
	var childTrace string
	s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		childTrace = r.Header.Get("traceparent")
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("credential forwarded")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(archive))}, nil
	})
	const trace = "0123456789abcdef0123456789abcdef"
	r := httptest.NewRequest("GET", "/api/v1/admin/model-rankings", nil)
	r.Header.Set("Cookie", cookie)
	r.Header.Set("X-Request-Id", "rankings-otlp-journey")
	r.Header.Set("traceparent", "00-"+trace+"-0123456789abcdef-01")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	// A separate failed transport proves no external error/header/body enters spans.
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("authorization-secret-canary") })
	parent := telemetry.FromContext(context.Background()).Child()
	if _, err := s.fetchModelRankings(telemetry.ContextWithSpan(context.Background(), parent), time.Second); err == nil {
		t.Fatal("missing controlled transport failure")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if e := tracer.Shutdown(ctx); e != nil {
		t.Fatal(e)
	}
	close(payloads)
	all := []map[string]any{}
	for b := range payloads {
		text := string(b)
		for _, secret := range []string{"private-payload-canary", "authorization-secret-canary", cookie, "gen_ai."} {
			if strings.Contains(text, secret) {
				t.Fatal("OTLP disclosure", secret)
			}
		}
		var payload map[string]any
		if json.Unmarshal(b, &payload) != nil {
			t.Fatal("invalid OTLP")
		}
		for _, resource := range payload["resourceSpans"].([]any) {
			for _, scope := range resource.(map[string]any)["scopeSpans"].([]any) {
				for _, span := range scope.(map[string]any)["spans"].([]any) {
					all = append(all, span.(map[string]any))
				}
			}
		}
	}
	var root, child map[string]any
	failed := false
	for _, span := range all {
		if span["name"] == "GET catalog.model_rankings" {
			if span["traceId"] == trace {
				child = span
			} else {
				failed = span["status"] != nil
			}
		} else if span["traceId"] == trace {
			root = span
		}
	}
	if root == nil || child == nil || child["parentSpanId"] != root["spanId"] || child["traceId"] != root["traceId"] || child["kind"] != float64(3) || !failed {
		t.Fatal("missing linked outbound/failure spans")
	}
	_, id, _, ok := telemetry.ParseTraceparent(childTrace)
	if !ok || child["spanId"] != id {
		t.Fatal("outbound header does not match recorded child")
	}
}
