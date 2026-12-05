package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Two ratios that round identically must retain exact server ordering, distinct
// agent configurations and source-owned fields across both metric projections.
func TestIndependentBenchmarkSubDisplayOrderAndProjectionIsolation(t *testing.T) {
	first := benchmarkTestRow(t, benchmarkFixture, "one.json")
	second := benchmarkTestRow(t, strings.Replace(benchmarkFixture, `"total_cost_usd":0.3`, `"total_cost_usd":0.300000000000000001`, 1), "two.json")
	first.ID = "r_z"
	second.ID = "r_a"
	second.AgentVersion = "different-agent-version"
	snap := registryBenchmarksSnapshot{Rows: []benchmarkRow{second, first}}
	value := benchmarkProjection(snap, benchmarkQuery{Profile: "value", Cohort: "terminal_bench_4", Limit: 1})
	if value.Total != 2 || len(value.Rows) != 1 || value.Rows[0].ID != "r_z" {
		t.Fatal("display-rounded tie or model collapse", value)
	}
	if first.Value.Decimal != second.Value.Decimal {
		t.Fatal("test must collide at display precision")
	}
	coding := benchmarkProjection(snap, benchmarkQuery{Profile: "coding", Cohort: "terminal_bench_4", Limit: 2})
	if coding.Rows[0].ID != "r_a" || coding.Rows[0].Coding == nil || coding.Rows[0].Value.Status != "unknown" || coding.Rows[0].Value.Decimal != "" {
		t.Fatal("metric projection or stable tie", coding)
	}
	if snap.Rows[0].Coding == nil || snap.Rows[0].Value.Status != "available" {
		t.Fatal("projection mutated retained source")
	}
	zero := benchmarkTestRow(t, strings.Replace(benchmarkFixture, `"successes":1`, `"successes":0`, 1), "zero.json")
	if zero.Value.Status != "available" || zero.Value.Decimal != "0.000000" || zero.CostCoverage != "unknown" || zero.TimeCoverage != "unknown" || zero.ReasoningEffort != nil {
		t.Fatal("known zero ratio or coverage lost", zero)
	}
}

func TestIndependentBenchmarkPoisonedCohortAtomicStale(t *testing.T) {
	s := registryGateway(t)
	benchmarkWire(t, s, false)
	ctx := context.Background()
	original, err := s.cachedRegistryBenchmarks(ctx, ctx, time.Second, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	base := s.catalogClient.Transport
	for _, attack := range []string{"comment", "duplicate", "method"} {
		s.catalogClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			resp, e := base.RoundTrip(r)
			if e != nil {
				return resp, e
			}
			if strings.HasSuffix(r.URL.Path, "/hub.py") && attack != "method" {
				body := `DATASET = "terminal-bench/terminal-bench"` + "\n" + `DATASET_REF = "` + benchmarkDatasetRef + `"`
				if attack == "comment" {
					body = `DATASET = "terminal-bench/terminal-bench"` + "\n" + `DATASET_REF = "sha256:other"` + "\n# old: " + benchmarkDatasetRef
				} else {
					body += "\n" + `DATASET_REF = "sha256:other"`
				}
				resp.Body.Close()
				resp.Body = io.NopCloser(strings.NewReader(body))
			}
			if strings.HasSuffix(r.URL.Path, "/metrics.py") && attack == "method" {
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				resp.Body = io.NopCloser(strings.NewReader(string(b) + "\n# unsupported generator change"))
			}
			return resp, nil
		})
		failed, err := s.cachedRegistryBenchmarks(ctx, ctx, time.Second, -time.Hour)
		if err != nil || !failed.Source.Stale || failed.Source.DataSHA256 != original.Source.DataSHA256 || !failed.Source.FetchedAt.Equal(original.Source.FetchedAt) || len(failed.Rows) != 1 {
			t.Fatal("poisoned cohort replaced original", attack, err)
		}
	}
}

func TestIndependentBenchmarkDisabledProfilesNeverFetch(t *testing.T) {
	s := registryGateway(t)
	calls := benchmarkWire(t, s, false)
	c := s.config.Load()
	for _, profile := range []string{"coding", "value"} {
		c.Features["model_registry_coding_benchmarks"] = profile == "value"
		c.Features["model_registry_value_benchmarks"] = profile == "coding"
		before := calls.Load()
		r := adminGet(s, "/v1/registry/benchmarks?profile="+profile+"&cohort=terminal_bench_4", "")
		if r.Code != 404 || calls.Load() != before {
			t.Fatal("disabled metric fetched", profile, r.Code)
		}
	}
	c.Features["model_registry_coding_benchmarks"] = true
	c.Features["model_registry_value_benchmarks"] = false
	r := adminGet(s, "/v1/registry/benchmarks?profile=coding&cohort=terminal_bench_4", "")
	var got map[string]json.RawMessage
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &got) != nil {
		t.Fatal(r.Code)
	}
	var rows []map[string]json.RawMessage
	json.Unmarshal(got["rows"], &rows)
	var value map[string]json.RawMessage
	json.Unmarshal(rows[0]["value"], &value)
	if _, present := value["numerator"]; present {
		t.Fatal("disabled derived value leaked")
	}
}
