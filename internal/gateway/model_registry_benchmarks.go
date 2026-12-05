package gateway

import (
	"context"
	"crypto/sha1" // #nosec G505 -- Git blob IDs are SHA-1
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/telemetry"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const benchmarkRepo = "https://raw.githubusercontent.com/harbor-framework/terminal-bench/"
const benchmarkAPI = "https://api.github.com/repos/harbor-framework/terminal-bench/"
const benchmarkDatasetRef = "sha256:39d9f44b40420cde8fdcc087579c0d72a7e14fa3656d603c3f0d22fb35e27732"
const benchmarkMethod = "Original Terminal-Bench 4 submission configurations; successful trials have source reward > 0, with disqualified/errored trials counted as failure. Coding uses successes/trials; value uses those successes and the SAME submission's reported aggregate USD. Different agents, versions and settings are retained, not controlled head-to-head comparisons. Cost/time completeness is unknown; no token-price estimate or local usage is joined."
const benchmarkSettings = "Official default submission policy: unmodified dataset, at least five trials per task, no timeout/resource overrides. Full per-run harness version and settings are not published in the aggregate submission."

//go:embed terminal_bench_license.txt
var benchmarkLicense string
var benchmarkRevision = lazyregexp.New(`^[a-f0-9]{40}$`)
var benchmarkFilename = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,199}\.json$`)

type benchmarkFraction struct {
	Numerator   string `json:"numerator,omitempty"`
	Denominator string `json:"denominator,omitempty"`
	Decimal     string `json:"decimal,omitempty"`
	Rounding    string `json:"rounding,omitempty"`
}
type benchmarkValue struct {
	benchmarkFraction
	Status string `json:"status"`
	Unit   string `json:"unit"`
}
type benchmarkRow struct {
	ID                string             `json:"id"`
	SourceID          string             `json:"source_id"`
	SourceURL         string             `json:"source_url"`
	ModelID           string             `json:"model_id"`
	ModelName         string             `json:"model_name"`
	ModelOrganization string             `json:"model_organization,omitempty"`
	Agent             string             `json:"agent"`
	AgentVersion      string             `json:"agent_version"`
	AgentName         string             `json:"agent_name"`
	ReasoningEffort   *string            `json:"reasoning_effort"`
	ReasoningLabel    string             `json:"reasoning_label"`
	SourceDate        string             `json:"source_date"`
	Trials            int                `json:"trials"`
	Successes         int                `json:"successes"`
	ReportedAccuracy  string             `json:"reported_accuracy_percent"`
	ReportedCI        string             `json:"reported_accuracy_ci95_half_width_percent,omitempty"`
	Coding            *benchmarkFraction `json:"coding,omitempty"`
	ReportedCost      string             `json:"reported_total_cost_usd,omitempty"`
	CostCoverage      string             `json:"cost_coverage"`
	CostRounding      string             `json:"cost_rounding"`
	ReportedDuration  string             `json:"reported_avg_duration_seconds,omitempty"`
	TimeCoverage      string             `json:"time_coverage"`
	Value             benchmarkValue     `json:"value"`
	Warnings          []string           `json:"warnings"`
}
type benchmarkSource struct {
	Source        string    `json:"source"`
	SourceURL     string    `json:"source_url"`
	DataURL       string    `json:"data_url"`
	Revision      string    `json:"revision"`
	License       string    `json:"license"`
	LicenseURL    string    `json:"license_url"`
	LicenseNotice string    `json:"license_notice"`
	Attribution   string    `json:"attribution"`
	DataSHA256    string    `json:"data_sha256"`
	FetchedAt     time.Time `json:"fetched_at"`
	Stale         bool      `json:"stale"`
	Warnings      []string  `json:"warnings"`
}
type benchmarkCohort struct {
	ID             string `json:"id"`
	Dataset        string `json:"dataset"`
	DatasetRef     string `json:"dataset_ref"`
	DatasetVersion string `json:"dataset_version"`
	Harness        string `json:"harness"`
	Settings       string `json:"settings"`
	Method         string `json:"method"`
	SourceURL      string `json:"source_url"`
}
type registryBenchmarksSnapshot struct {
	Source benchmarkSource
	Rows   []benchmarkRow
}

func (v registryBenchmarksSnapshot) clone() registryBenchmarksSnapshot {
	v.Source.Warnings = slices.Clone(v.Source.Warnings)
	v.Rows = slices.Clone(v.Rows)
	for i := range v.Rows {
		v.Rows[i].Warnings = slices.Clone(v.Rows[i].Warnings)
		if v.Rows[i].Coding != nil {
			x := *v.Rows[i].Coding
			v.Rows[i].Coding = &x
		}
		if v.Rows[i].ReasoningEffort != nil {
			x := *v.Rows[i].ReasoningEffort
			v.Rows[i].ReasoningEffort = &x
		}
	}
	return v
}
func benchmarkRatio(num, den *big.Rat) benchmarkFraction {
	ratio := new(big.Rat).Quo(num, den)
	// Source arithmetic stays rational; decimal is explicitly a six-place half-up display.
	scaled := new(big.Rat).Mul(ratio, big.NewRat(1000000, 1))
	q, rem := new(big.Int), new(big.Int)
	q.QuoRem(scaled.Num(), scaled.Denom(), rem)
	if new(big.Int).Lsh(rem, 1).Cmp(scaled.Denom()) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	text := q.String()
	for len(text) < 7 {
		text = "0" + text
	}
	text = text[:len(text)-6] + "." + text[len(text)-6:]
	return benchmarkFraction{exactQuoteDecimal(num), exactQuoteDecimal(den), text, "half_up_6_decimal_places"}
}
func benchmarkNumber(raw json.RawMessage) (string, bool) { return registryAmount(raw) }
func parseBenchmarkSubmission(raw []byte, name, revision string) (benchmarkRow, error) {
	bad := func() (benchmarkRow, error) {
		return benchmarkRow{}, errors.New("invalid Terminal-Bench submission schema")
	}
	obj, e := registryObject(raw)
	if e != nil {
		return bad()
	}
	filter, e := registryObject(obj["source_filter"])
	if e != nil {
		return bad()
	}
	meta, e := registryObject(obj["metadata"])
	if e != nil {
		return bad()
	}
	metrics, e := registryObject(obj["metrics"])
	if e != nil {
		return bad()
	}
	label := func(key string) string {
		o, e := registryObject(meta[key])
		if e != nil {
			return ""
		}
		return registryString(o["label"])
	}
	row := benchmarkRow{SourceID: name, SourceURL: benchmarkRepo + revision + "/leaderboard/submissions/" + name, ModelID: registryString(filter["model_name"]), ModelName: label("model_display"), ModelOrganization: label("model_org"), Agent: registryString(filter["agent"]), AgentVersion: registryString(filter["agent_version"]), AgentName: label("agent_display"), ReasoningLabel: registryString(meta["reasoning_effort"]), SourceDate: registryDate(meta["date"]), CostCoverage: "unknown", TimeCoverage: "unknown", CostRounding: "source_reported_aggregate_precision", Value: benchmarkValue{Status: "unknown", Unit: "successful_trials_per_100_usd"}, Warnings: []string{"cost_completeness_unknown", "duration_completeness_unknown", "different_agents_versions_and_settings_not_controlled_head_to_head", "current_source_generator_rounds_new_cost_totals_to_2_decimals_legacy_precision_may_differ", "evaluation_date_unpublished"}}
	if row.ModelID == "" || row.ModelName == "" || row.Agent == "" || row.AgentVersion == "" || row.AgentName == "" || row.SourceDate == "" {
		return bad()
	}
	if r, exists := filter["reasoning_effort"]; !exists {
		return bad()
	} else if string(r) != "null" {
		s := registryString(r)
		if s == "" {
			return bad()
		}
		row.ReasoningEffort = &s
	}
	parseInt := func(key string) (int, bool) {
		s := string(metrics[key])
		n, e := strconv.Atoi(s)
		return n, e == nil && strconv.Itoa(n) == s && n >= 0 && n <= 1000000
	}
	var ok bool
	row.Trials, ok = parseInt("n_trials")
	if !ok || row.Trials == 0 {
		return bad()
	}
	row.Successes, ok = parseInt("successes")
	if !ok || row.Successes > row.Trials {
		return bad()
	}
	var trialIDs []string
	if json.Unmarshal(obj["trials"], &trialIDs) != nil || len(trialIDs) != row.Trials {
		return bad()
	}
	seen := map[string]bool{}
	for _, id := range trialIDs {
		if !rankingText(id, true) || seen[id] {
			return bad()
		}
		seen[id] = true
	}
	row.ReportedAccuracy, ok = benchmarkNumber(metrics["accuracy"])
	if !ok {
		return bad()
	}
	a, _ := new(big.Rat).SetString(row.ReportedAccuracy)
	if a.Cmp(big.NewRat(100, 1)) > 0 {
		return bad()
	}
	if v, exists := metrics["accuracy_ci95_half_width"]; exists && string(v) != "null" {
		row.ReportedCI, ok = benchmarkNumber(v)
		if !ok {
			return bad()
		}
		x, _ := new(big.Rat).SetString(row.ReportedCI)
		if x.Cmp(big.NewRat(100, 1)) > 0 {
			return bad()
		}
	}
	coding := benchmarkRatio(big.NewRat(int64(row.Successes)*100, 1), big.NewRat(int64(row.Trials), 1))
	row.Coding = &coding
	if v, exists := metrics["total_cost_usd"]; exists && string(v) != "null" {
		row.ReportedCost, ok = benchmarkNumber(v)
		if !ok {
			return bad()
		}
		cost, _ := new(big.Rat).SetString(row.ReportedCost)
		if cost.Sign() > 0 {
			row.Value.Status = "available"
			row.Value.benchmarkFraction = benchmarkRatio(big.NewRat(int64(row.Successes)*100, 1), cost)
		} else {
			row.Warnings = append(row.Warnings, "zero_reported_cost_does_not_prove_free_execution")
		}
	}
	if v, exists := metrics["avg_trial_duration_sec"]; exists && string(v) != "null" {
		row.ReportedDuration, ok = benchmarkNumber(v)
		if !ok {
			return bad()
		}
	}
	sum := sha256.Sum256([]byte("leaderboard/submissions/" + name))
	row.ID = "r_" + hex.EncodeToString(sum[:])
	return row, nil
}
func (s *Server) benchmarkGET(ctx context.Context, target string, limit int64, timeout time.Duration) ([]byte, error) {
	child := telemetry.FromContext(ctx).Child()
	started, status := time.Now(), 503
	defer func() {
		s.tracer.Record(telemetry.Span{Context: child, Name: "GET catalog.registry_benchmarks", Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: child.RequestID})
	}()
	req, e := http.NewRequestWithContext(telemetry.ContextWithSpan(ctx, child), "GET", target, nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "m7gtw-public-research")
	req.Header.Set("traceparent", child.Traceparent())
	if child.RequestID != "" {
		req.Header.Set("X-Request-Id", child.RequestID)
	}
	client := *s.catalogClient
	client.Timeout = timeout
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, e := client.Do(req)
	if e != nil {
		return nil, errors.New("Terminal-Bench source transport failed")
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	if status != 200 {
		return nil, fmt.Errorf("Terminal-Bench source status %d", status)
	}
	raw, e := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if e != nil || int64(len(raw)) > limit {
		return nil, errors.New("Terminal-Bench source exceeds bounds or read failed")
	}
	return raw, nil
}
func validBenchmarkDataset(source []byte) bool {
	// Accept only the fixed profile's simple, unique top-level literal declarations.
	// A digest in a comment or an earlier reassigned value is not cohort evidence.
	assignments := map[string]int{}
	values := map[string]string{}
	for _, line := range strings.Split(string(source), "\n") {
		for _, key := range []string{"DATASET", "DATASET_REF"} {
			if !regexp.MustCompile(`^[ \t]*` + key + `[ \t]*(?:=|:|[+*/%&|^<>-]=)`).MatchString(line) {
				continue
			}
			assignments[key]++
			match := regexp.MustCompile(`^` + key + `[ \t]*=[ \t]*"([^"\\]*)"[ \t]*(?:#.*)?$`).FindStringSubmatch(line)
			if len(match) != 2 {
				return false
			}
			values[key] = match[1]
		}
	}
	return assignments["DATASET"] == 1 && assignments["DATASET_REF"] == 1 && values["DATASET"] == "terminal-bench/terminal-bench" && values["DATASET_REF"] == benchmarkDatasetRef
}
func (s *Server) fetchRegistryBenchmarks(ctx context.Context, timeout time.Duration) (registryBenchmarksSnapshot, error) {
	bad := func() (registryBenchmarksSnapshot, error) {
		return registryBenchmarksSnapshot{}, errors.New("invalid Terminal-Bench source revision, dataset, license or manifest")
	}
	raw, e := s.benchmarkGET(ctx, benchmarkAPI+"commits/main", 1<<20, timeout)
	if e != nil {
		return registryBenchmarksSnapshot{}, e
	}
	obj, e := registryObject(raw)
	if e != nil {
		return bad()
	}
	revision := registryString(obj["sha"])
	if !benchmarkRevision.MatchString(revision) {
		return bad()
	}
	raw, e = s.benchmarkGET(ctx, benchmarkAPI+"contents/leaderboard/submissions?ref="+revision, 1<<20, timeout)
	if e != nil {
		return registryBenchmarksSnapshot{}, e
	}
	// Validate duplicate fields and JSON bounds before unmarshalling the array.
	envelope := append(append([]byte(`{"entries":`), raw...), '}')
	obj, e = registryObject(envelope)
	if e != nil {
		return bad()
	}
	var entries []struct {
		Name string `json:"name"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
	}
	if json.Unmarshal(obj["entries"], &entries) != nil || len(entries) == 0 || len(entries) > 128 {
		return bad()
	}
	names := []string{}
	seen := map[string]bool{}
	blobs := map[string]string{}
	for _, item := range entries {
		if item.Type != "file" || !benchmarkFilename.MatchString(item.Name) || seen[item.Name] || !benchmarkRevision.MatchString(item.SHA) {
			return bad()
		}
		seen[item.Name] = true
		blobs[item.Name] = item.SHA
		names = append(names, item.Name)
	}
	sort.Strings(names)
	hub, e := s.benchmarkGET(ctx, benchmarkRepo+revision+"/leaderboard/src/leaderboard/core/hub.py", 64<<10, timeout)
	if e != nil {
		return registryBenchmarksSnapshot{}, e
	}
	if !validBenchmarkDataset(hub) {
		return bad()
	}
	methodSource, e := s.benchmarkGET(ctx, benchmarkRepo+revision+"/leaderboard/src/leaderboard/core/metrics.py", 64<<10, timeout)
	if e != nil {
		return registryBenchmarksSnapshot{}, e
	}
	methodDigest := sha256.Sum256(methodSource)
	if hex.EncodeToString(methodDigest[:]) != "66369ded26615f54082742ad813509c6f60437743281f46b293b42f5bda13670" {
		return bad()
	}
	license, e := s.benchmarkGET(ctx, benchmarkRepo+revision+"/LICENSE", 32<<10, timeout)
	if e != nil {
		return registryBenchmarksSnapshot{}, e
	}
	if strings.TrimSpace(string(license)) != strings.TrimSpace(benchmarkLicense) {
		return bad()
	}
	raws := make([][]byte, len(names))
	rows := make([]benchmarkRow, len(names))
	var mu sync.Mutex
	var first error
	next := 0
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				i := next
				next++
				stop := first != nil || i >= len(names)
				mu.Unlock()
				if stop {
					return
				}
				data, err := s.benchmarkGET(ctx, benchmarkRepo+revision+"/leaderboard/submissions/"+names[i], 256<<10, timeout)
				var row benchmarkRow
				if err == nil {
					blob := sha1.New() // #nosec G401 -- Git blob IDs are SHA-1: this compares the source's own object ID
					fmt.Fprintf(blob, "blob %d\x00", len(data))
					blob.Write(data)
					if hex.EncodeToString(blob.Sum(nil)) != blobs[names[i]] {
						err = errors.New("Terminal-Bench blob integrity mismatch")
					}
				}
				if err == nil {
					row, err = parseBenchmarkSubmission(data, names[i], revision)
				}
				mu.Lock()
				if err != nil && first == nil {
					first = err
				}
				raws[i], rows[i] = data, row
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if first != nil {
		return registryBenchmarksSnapshot{}, first
	}
	hash := sha256.New()
	hash.Write([]byte(revision))
	hash.Write(hub)
	hash.Write(methodSource)
	hash.Write(license)
	total := 0
	for i, data := range raws {
		total += len(data)
		if total > 8<<20 {
			return bad()
		}
		sum := sha256.Sum256(data)
		fmt.Fprintf(hash, "\n%s:%x", names[i], sum)
	}
	source := benchmarkSource{Source: "terminal_bench_4", SourceURL: "https://www.tbench.ai/?version=4", DataURL: "https://github.com/harbor-framework/terminal-bench/tree/" + revision + "/leaderboard/submissions", Revision: revision, License: "Apache-2.0", LicenseURL: benchmarkRepo + revision + "/LICENSE", LicenseNotice: benchmarkLicense, Attribution: "Terminal-Bench contributors; original submission metrics projected without merging model/agent configurations. Apache License 2.0.", DataSHA256: hex.EncodeToString(hash.Sum(nil)), FetchedAt: time.Now().UTC(), Warnings: []string{"source_reported_same_run_value_not_verified_complete_cost", "cost_and_duration_coverage_unknown", "source_selection_and_harness_bias", "full_per_run_settings_unpublished"}}
	return registryBenchmarksSnapshot{source, rows}, nil
}
func (s *Server) benchmarkFallback(caller context.Context, cause error) (registryBenchmarksSnapshot, error) {
	if e := caller.Err(); e != nil {
		return registryBenchmarksSnapshot{}, e
	}
	s.catalogMu.Lock()
	var cached *registryBenchmarksSnapshot
	if s.benchmarksCache != nil {
		v := s.benchmarksCache.clone()
		cached = &v
	}
	s.catalogMu.Unlock()
	if e := caller.Err(); e != nil {
		return registryBenchmarksSnapshot{}, e
	}
	if cached == nil {
		return registryBenchmarksSnapshot{}, cause
	}
	cached.Source.Stale = true
	cached.Source.Warnings = append(cached.Source.Warnings, "source_refresh_failed")
	return *cached, nil
}
func (s *Server) cachedRegistryBenchmarks(caller, ctx context.Context, timeout, ttl time.Duration) (registryBenchmarksSnapshot, error) {
	if e := caller.Err(); e != nil {
		return registryBenchmarksSnapshot{}, e
	}
	if e := ctx.Err(); e != nil {
		return s.benchmarkFallback(caller, e)
	}
	lock, _ := s.catalogFetchMu.LoadOrStore("registry:terminal_bench_4", make(chan struct{}, 1))
	sem := lock.(chan struct{})
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return s.benchmarkFallback(caller, ctx.Err())
	}
	if e := ctx.Err(); e != nil {
		return s.benchmarkFallback(caller, e)
	}
	s.catalogMu.Lock()
	var cached *registryBenchmarksSnapshot
	if s.benchmarksCache != nil {
		v := s.benchmarksCache.clone()
		cached = &v
	}
	s.catalogMu.Unlock()
	if e := caller.Err(); e != nil {
		return registryBenchmarksSnapshot{}, e
	}
	if cached != nil && time.Since(cached.Source.FetchedAt) < ttl {
		return *cached, nil
	}
	result, e := s.fetchRegistryBenchmarks(ctx, timeout)
	if e != nil {
		return s.benchmarkFallback(caller, e)
	}
	if e := caller.Err(); e != nil {
		return registryBenchmarksSnapshot{}, e
	}
	s.catalogMu.Lock()
	stored := result.clone()
	s.benchmarksCache = &stored
	s.catalogMu.Unlock()
	return result, nil
}

type benchmarkQuery struct {
	Profile, Cohort, ModelID, Q string
	Limit, Offset               int
}

func parseBenchmarkQuery(r *http.Request) (benchmarkQuery, error) {
	out := benchmarkQuery{Limit: 50}
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return out, e
	}
	bad := func() (benchmarkQuery, error) { return out, errors.New("invalid benchmark query") }
	for key, v := range q {
		if len(v) != 1 {
			return bad()
		}
		switch key {
		case "profile":
			out.Profile = v[0]
		case "cohort":
			out.Cohort = v[0]
		case "model_id":
			if !rankingText(v[0], true) {
				return bad()
			}
			out.ModelID = v[0]
		case "q":
			if len(v[0]) > 256 || !rankingText(v[0], false) {
				return bad()
			}
			out.Q = v[0]
		case "limit", "offset":
			n, err := strconv.Atoi(v[0])
			if err != nil || strconv.Itoa(n) != v[0] {
				return bad()
			}
			if key == "limit" {
				out.Limit = n
			} else {
				out.Offset = n
			}
		default:
			return bad()
		}
	}
	if (out.Profile != "coding" && out.Profile != "value") || out.Cohort != "terminal_bench_4" || out.Limit < 1 || out.Limit > 200 || out.Offset < 0 || out.Offset > 10000 {
		return bad()
	}
	return out, nil
}

type benchmarkResponse struct {
	Source                   benchmarkSource   `json:"source"`
	Cohorts                  []benchmarkCohort `json:"cohorts"`
	Profile                  string            `json:"profile"`
	Cohort                   string            `json:"cohort"`
	Method                   string            `json:"method"`
	Warnings                 []string          `json:"warnings"`
	GeneralBenchmarksEnabled bool              `json:"general_benchmarks_enabled"`
	DocsEnabled              bool              `json:"docs_enabled"`
	DocsURL                  string            `json:"docs_site_url"`
	HubEnabled               bool              `json:"hub_enabled"`
	LifecycleEnabled         bool              `json:"lifecycle_enabled"`
	HistoryEnabled           bool              `json:"history_enabled"`
	RSSEnabled               bool              `json:"rss_enabled"`
	CodingEnabled            bool              `json:"coding_enabled"`
	ValueEnabled             bool              `json:"value_enabled"`
	Total                    int               `json:"total"`
	Limit                    int               `json:"limit"`
	Offset                   int               `json:"offset"`
	Rows                     []benchmarkRow    `json:"rows"`
}

func benchmarkProjection(snapshot registryBenchmarksSnapshot, q benchmarkQuery) benchmarkResponse {
	out := benchmarkResponse{Source: snapshot.Source, Profile: q.Profile, Cohort: q.Cohort, Method: benchmarkMethod, Warnings: append([]string{}, snapshot.Source.Warnings...), Limit: q.Limit, Offset: q.Offset, Rows: []benchmarkRow{}, Cohorts: []benchmarkCohort{{"terminal_bench_4", "terminal-bench/terminal-bench", benchmarkDatasetRef, "4.0", "Harbor", benchmarkSettings, benchmarkMethod, benchmarkRepo + snapshot.Source.Revision + "/leaderboard/SUBMIT.md"}}}
	for _, r := range snapshot.Rows {
		if q.ModelID != "" && r.ModelID != q.ModelID {
			continue
		}
		if q.Q != "" && !strings.Contains(strings.ToLower(r.ModelID+" "+r.ModelName+" "+r.Agent+" "+r.AgentVersion+" "+r.ReasoningLabel), strings.ToLower(q.Q)) {
			continue
		}
		out.Rows = append(out.Rows, r)
	}
	sort.Slice(out.Rows, func(i, j int) bool {
		a, b := out.Rows[i], out.Rows[j]
		af, bf := *a.Coding, *b.Coding
		if q.Profile == "value" {
			if (a.Value.Status == "available") != (b.Value.Status == "available") {
				return a.Value.Status == "available"
			}
			af, bf = a.Value.benchmarkFraction, b.Value.benchmarkFraction
		}
		if af.Denominator != "" && bf.Denominator != "" {
			an, _ := new(big.Rat).SetString(af.Numerator)
			ad, _ := new(big.Rat).SetString(af.Denominator)
			bn, _ := new(big.Rat).SetString(bf.Numerator)
			bd, _ := new(big.Rat).SetString(bf.Denominator)
			cmp := new(big.Rat).Quo(an, ad).Cmp(new(big.Rat).Quo(bn, bd))
			if cmp != 0 {
				return cmp > 0
			}
		}
		return a.ID < b.ID
	})
	out.Total = len(out.Rows)
	start := min(q.Offset, out.Total)
	end := min(start+q.Limit, out.Total)
	out.Rows = out.Rows[start:end]
	for i := range out.Rows {
		row := &out.Rows[i]
		row.Warnings = slices.Clone(row.Warnings)
		if q.Profile == "coding" {
			row.Value = benchmarkValue{Status: "unknown", Unit: "successful_trials_per_100_usd"}
			row.Warnings = append(row.Warnings, "value_profile_not_requested")
		} else {
			row.Coding = nil
		}
	}
	return out
}
func (s *Server) publicRegistryBenchmarks(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	if !c.Features["model_registry"] {
		problem(w, 404, "feature_disabled", "Public model registry is disabled")
		return
	}
	q, e := parseBenchmarkQuery(r)
	if e != nil {
		problem(w, 400, "invalid_benchmark_query", "Choose one profile and original Terminal-Bench cohort with bounded query fields")
		return
	}
	flag := "model_registry_coding_benchmarks"
	if q.Profile == "value" {
		flag = "model_registry_value_benchmarks"
	}
	if !c.Features[flag] {
		problem(w, 404, "feature_disabled", "Benchmark profile is disabled")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), c.ModelRegistry.Timeout())
	defer cancel()
	snapshot, e := s.cachedRegistryBenchmarks(r.Context(), ctx, c.ModelRegistry.Timeout(), c.ModelRegistry.TTL())
	if e != nil {
		s.fail(w, r, 503, "benchmarks_unavailable", "Original benchmark source unavailable", e)
		return
	}
	out := benchmarkProjection(snapshot, q)
	out.GeneralBenchmarksEnabled = c.Features["model_registry_general_benchmarks"]
	out.DocsURL = c.DocsSite.Base()
	out.DocsEnabled = c.Features["docs_site"] && out.DocsURL != ""
	out.HubEnabled = c.Features["public_model_hub"]
	out.LifecycleEnabled = c.Features["model_registry_lifecycle"]
	out.HistoryEnabled = c.Features["model_registry_history"]
	out.RSSEnabled = c.Features["model_registry_rss"]
	out.CodingEnabled = c.Features["model_registry_coding_benchmarks"]
	out.ValueEnabled = c.Features["model_registry_value_benchmarks"]
	if e := r.Context().Err(); e != nil {
		s.fail(w, r, 503, "benchmarks_unavailable", "Request canceled", e)
		return
	}
	if snapshot.Source.Stale {
		w.Header().Set("Warning", `110 - "Response is stale"`)
	}
	corekit.WriteManagedJSON(w, 200, out)
}
