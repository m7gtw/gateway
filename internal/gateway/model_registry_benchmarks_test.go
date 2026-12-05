package gateway

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const benchmarkFixture = `{"source_filter":{"agent":"agent","agent_version":"1.0","model_name":"provider/Model","reasoning_effort":null},"metadata":{"agent_display":{"label":"Agent"},"model_display":{"label":"Model"},"model_org":{"label":"Lab"},"date":"2026-01-02","reasoning_effort":"none"},"metrics":{"n_trials":3,"successes":1,"accuracy":33.33,"accuracy_ci95_half_width":2.5,"total_cost_usd":0.3,"avg_trial_duration_sec":0},"trials":["one","two","three"]}`

func benchmarkTestRow(t *testing.T, body, name string) benchmarkRow {
	t.Helper()
	v, e := parseBenchmarkSubmission([]byte(body), name, strings.Repeat("a", 40))
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func TestBenchmarkExactSameRunFractionsAndMissingCoverage(t *testing.T) {
	row := benchmarkTestRow(t, benchmarkFixture, "one.json")
	if row.Coding.Numerator != "100" || row.Coding.Denominator != "3" || row.Coding.Decimal != "33.333333" || row.Value.Decimal != "333.333333" || row.Value.Denominator != "0.3" || row.CostCoverage != "unknown" || row.TimeCoverage != "unknown" || row.ReasoningEffort != nil || row.ReportedDuration != "0" {
		t.Fatal(row)
	}
	if got := benchmarkRatio(big.NewRat(1, 1), big.NewRat(2000000, 1)).Decimal; got != "0.000001" {
		t.Fatal("rounding", got)
	}
	zero := benchmarkTestRow(t, strings.Replace(benchmarkFixture, `"total_cost_usd":0.3`, `"total_cost_usd":0`, 1), "zero.json")
	if zero.Value.Status != "unknown" || zero.Value.Denominator != "" {
		t.Fatal("invented infinite/free value")
	}
	missing := benchmarkTestRow(t, strings.Replace(benchmarkFixture, `,"total_cost_usd":0.3`, "", 1), "missing.json")
	if missing.Value.Status != "unknown" || missing.ReportedCost != "" {
		t.Fatal("invented missing cost")
	}
	legacy := benchmarkTestRow(t, strings.Replace(benchmarkFixture, `"total_cost_usd":0.3`, `"total_cost_usd":118.73752448`, 1), "legacy.json")
	if legacy.ReportedCost != "118.73752448" {
		t.Fatal("rounded original source")
	}
}
func TestBenchmarkMalformedAndAmbiguousSubmissions(t *testing.T) {
	for _, body := range []string{`{}`, benchmarkFixture + `{}`, strings.Replace(benchmarkFixture, `"n_trials":3`, `"n_trials":3,"n_trials":3`, 1), strings.Replace(benchmarkFixture, `"successes":1`, `"successes":4`, 1), strings.Replace(benchmarkFixture, `"accuracy":33.33`, `"accuracy":101`, 1), strings.Replace(benchmarkFixture, `"total_cost_usd":0.3`, `"total_cost_usd":1e999`, 1), strings.Replace(benchmarkFixture, `"total_cost_usd":0.3`, `"total_cost_usd":-1`, 1), strings.Replace(benchmarkFixture, `"three"`, `"two"`, 1), strings.Replace(benchmarkFixture, `"date":"2026-01-02"`, `"date":"2026-02-31"`, 1), strings.Replace(benchmarkFixture, `"reasoning_effort":null`, `"reasoning_effort":{}`, 1)} {
		if _, e := parseBenchmarkSubmission([]byte(body), "x.json", strings.Repeat("a", 40)); e == nil {
			t.Fatal("accepted invalid source", body)
		}
	}
}
func TestBenchmarkProjectionRetainsConfigurationsExactOrderAndQuery(t *testing.T) {
	a := benchmarkTestRow(t, benchmarkFixture, "a.json")
	b := benchmarkTestRow(t, strings.Replace(benchmarkFixture, `"total_cost_usd":0.3`, `"total_cost_usd":0.000000000000000001`, 1), "b.json")
	b.AgentVersion = "2.0"
	z := benchmarkTestRow(t, strings.Replace(benchmarkFixture, `,"total_cost_usd":0.3`, "", 1), "z.json")
	snap := registryBenchmarksSnapshot{Rows: []benchmarkRow{a, z, b}}
	out := benchmarkProjection(snap, benchmarkQuery{Profile: "value", Cohort: "terminal_bench_4", Limit: 50})
	if len(out.Rows) != 3 || out.Rows[0].ID != b.ID || out.Rows[2].Value.Status != "unknown" {
		t.Fatal("merged configurations or rounded sort", out.Rows)
	}
	for _, q := range []string{"", "profile=coding", "profile=coding&cohort=other", "profile=coding&cohort=terminal_bench_4&limit=01", "profile=coding&cohort=terminal_bench_4&offset=-1", "profile=coding&cohort=terminal_bench_4&profile=value", "profile=coding&cohort=terminal_bench_4&model_id=%20x", "profile=coding&cohort=terminal_bench_4&source_url=https://evil"} {
		if _, e := parseBenchmarkQuery(httptest.NewRequest("GET", "/?"+q, nil)); e == nil {
			t.Fatal("unsafe query", q)
		}
	}
	q, e := parseBenchmarkQuery(httptest.NewRequest("GET", "/?profile=coding&cohort=terminal_bench_4&model_id=provider%2FModel", nil))
	if e != nil || q.ModelID != "provider/Model" {
		t.Fatal(q, e)
	}
}
func benchmarkWire(t *testing.T, s *Server, corrupt bool) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	rev := strings.Repeat("a", 40)
	blob := sha1.New()
	fmt.Fprintf(blob, "blob %d\x00", len(benchmarkFixture))
	blob.Write([]byte(benchmarkFixture))
	sha := hex.EncodeToString(blob.Sum(nil))
	if corrupt {
		sha = strings.Repeat("b", 40)
	}
	s.catalogClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("traceparent") == "" {
			t.Error("credentials or missing trace")
		}
		var body string
		switch {
		case r.URL.String() == benchmarkAPI+"commits/main":
			body = `{"sha":"` + rev + `"}`
		case strings.Contains(r.URL.String(), "contents/leaderboard/submissions"):
			body = `[{"name":"one.json","type":"file","sha":"` + sha + `"}]`
		case strings.HasSuffix(r.URL.Path, "/hub.py"):
			body = `DATASET = "terminal-bench/terminal-bench"` + "\n" + `DATASET_REF = "` + benchmarkDatasetRef + `"`
		case strings.HasSuffix(r.URL.Path, "/metrics.py"):
			method, e := os.ReadFile("testdata/terminal-bench-metrics.py")
			if e != nil {
				t.Fatal(e)
			}
			body = string(method)
		case strings.HasSuffix(r.URL.Path, "/LICENSE"):
			body = benchmarkLicense
		case strings.HasSuffix(r.URL.Path, "/one.json"):
			body = benchmarkFixture
		default:
			t.Error("unexpected external target", r.URL)
			return nil, errors.New("bad target")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}
	return &calls
}
func TestBenchmarkSourceAtomicIntegrityCacheCopiesAndCancellation(t *testing.T) {
	s := registryGateway(t)
	calls := benchmarkWire(t, s, false)
	ctx := context.Background()
	snap, e := s.cachedRegistryBenchmarks(ctx, ctx, time.Second, time.Hour)
	if e != nil || len(snap.Rows) != 1 || calls.Load() != 6 {
		t.Fatal(e, calls.Load())
	}
	original := snap.Source.DataSHA256
	snap.Rows[0].Warnings[0] = "mutated"
	snap.Source.Warnings[0] = "mutated"
	warm, e := s.cachedRegistryBenchmarks(ctx, ctx, time.Second, time.Hour)
	if e != nil || warm.Rows[0].Warnings[0] == "mutated" || warm.Source.Warnings[0] == "mutated" || calls.Load() != 6 {
		t.Fatal("cache alias")
	}
	benchmarkWire(t, s, true)
	stale, e := s.cachedRegistryBenchmarks(ctx, ctx, time.Second, -time.Hour)
	if e != nil || !stale.Source.Stale || stale.Source.DataSHA256 != original {
		t.Fatal("non-atomic corrupt refresh", e)
	}
	expired, cancel := context.WithCancel(ctx)
	cancel()
	stale, e = s.cachedRegistryBenchmarks(ctx, expired, time.Second, time.Hour)
	if e != nil || !stale.Source.Stale {
		t.Fatal("internal budget lost retained data", e)
	}
	if _, e = s.cachedRegistryBenchmarks(expired, expired, time.Second, time.Hour); !errors.Is(e, context.Canceled) {
		t.Fatal("caller cancellation lost", e)
	}
}
func TestBenchmarkPublicProfilesSeparateFlagsNoPrivateProjection(t *testing.T) {
	s := registryGateway(t)
	calls := benchmarkWire(t, s, false)
	c := s.config.Load()
	c.Features["model_registry_coding_benchmarks"] = true
	c.Features["model_registry_value_benchmarks"] = false
	if got := adminGet(s, "/v1/registry/benchmarks?profile=value&cohort=terminal_bench_4", ""); got.Code != 404 || calls.Load() != 0 {
		t.Fatal(got.Code, "disabled profile fetched")
	}
	got := adminGet(s, "/v1/registry/benchmarks?profile=coding&cohort=terminal_bench_4", "")
	var out benchmarkResponse
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil || out.ValueEnabled || !out.CodingEnabled || len(out.Rows) != 1 || out.Rows[0].Value.Status != "unknown" || out.Rows[0].Value.Denominator != "" || out.Rows[0].Coding == nil || strings.Contains(got.Body.String(), "credential") || got.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(got.Code, got.Body.String())
	}
	c.Features["model_registry_coding_benchmarks"] = false
	c.Features["model_registry_value_benchmarks"] = true
	out = benchmarkResponse{}
	got = adminGet(s, "/v1/registry/benchmarks?profile=value&cohort=terminal_bench_4", "")
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil || out.Rows[0].Coding != nil || out.Rows[0].Value.Status != "available" {
		t.Fatal("independent value projection", got.Code, got.Body.String())
	}
}

func TestBenchmarkDatasetDeclarationCannotBeCommentedOrReassigned(t *testing.T) {
	good := `DATASET = "terminal-bench/terminal-bench"` + "\n" + `DATASET_REF = "` + benchmarkDatasetRef + `"`
	if !validBenchmarkDataset([]byte(good)) {
		t.Fatal("valid original declarations")
	}
	for _, bad := range []string{`# DATASET = "terminal-bench/terminal-bench"` + "\n" + `DATASET_REF = "` + benchmarkDatasetRef + `"`, good + "\n" + `DATASET_REF = "sha256:other"`, strings.Replace(good, benchmarkDatasetRef, "sha256:other", 1) + "\n# " + benchmarkDatasetRef, strings.Replace(good, "DATASET_REF =", "  DATASET_REF =", 1), good + "\nDATASET_REF += \"x\""} {
		if validBenchmarkDataset([]byte(bad)) {
			t.Fatal("false cohort proof", bad)
		}
	}
}

// The actual supported upstream module includes DATASET@DATASET_REF in a
// multiline introductory docstring. Prose is not a candidate declaration.
func TestBenchmarkOriginalDatasetModuleWithDocstring(t *testing.T) {
	original, err := os.ReadFile("testdata/terminal-bench-hub.py")
	if err != nil {
		t.Fatal(err)
	}
	if !validBenchmarkDataset(original) {
		t.Fatal("rejected original supported dataset module")
	}
	for _, key := range []string{"DATASET", "DATASET_REF"} {
		for _, suffix := range []string{"\n" + key + ` = "other"`, "\n" + key + ` += "other"`, "\n" + key + `: str = "other"`} {
			if validBenchmarkDataset(append(append([]byte{}, original...), []byte(suffix)...)) {
				t.Fatal("accepted reassigned declaration", key, suffix)
			}
		}
	}
}
