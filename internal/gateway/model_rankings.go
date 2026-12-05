package gateway

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/telemetry"
)

const epochRankingsURL = "https://epoch.ai/data/benchmark_data.zip"
const epochRankingsMember = "epoch_capabilities_index/eci_scores.csv"
const rankingsZIPLimit = 16 << 20
const rankingsCSVLimit = 2 << 20
const rankingsRowsLimit = 5000

var rankingDecimal = lazyregexp.New(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?$`)

type modelRanking struct {
	Rank         int    `json:"rank"`
	Model        string `json:"model"`
	Name         string `json:"name"`
	Organization string `json:"organization,omitempty"`
	Score        string `json:"score"`
	CILow        string `json:"ci_low,omitempty"`
	CIHigh       string `json:"ci_high,omitempty"`
	SourceDate   string `json:"source_date"`
}
type modelRankingsSnapshot struct {
	Source      string         `json:"source"`
	SourceURL   string         `json:"source_url"`
	DataURL     string         `json:"data_url"`
	License     string         `json:"license"`
	LicenseURL  string         `json:"license_url"`
	Attribution string         `json:"attribution"`
	Method      string         `json:"method"`
	Window      string         `json:"window"`
	Unit        string         `json:"unit"`
	DataSHA256  string         `json:"data_sha256"`
	FetchedAt   time.Time      `json:"fetched_at"`
	Stale       bool           `json:"stale"`
	Warnings    []string       `json:"warnings"`
	Models      []modelRanking `json:"models"`
}

func (s modelRankingsSnapshot) clone() modelRankingsSnapshot {
	s.Models = slices.Clone(s.Models)
	s.Warnings = slices.Clone(s.Warnings)
	return s
}
func rankingText(s string, required bool) bool {
	return (!required || s != "") && len(s) <= 4096 && utf8.ValidString(s) && strings.TrimSpace(s) == s && !strings.ContainsFunc(s, unicode.IsControl)
}
func rankingNumber(s string) (*big.Rat, bool) {
	if len(s) > 64 || !rankingDecimal.MatchString(s) {
		return nil, false
	}
	n, ok := new(big.Rat).SetString(s)
	return n, ok
}
func parseEpochRankings(raw []byte) ([]modelRanking, error) {
	bad := func() ([]modelRanking, error) { return nil, errors.New("invalid Epoch rankings archive or schema") }
	if len(raw) == 0 || len(raw) > rankingsZIPLimit {
		return bad()
	}
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return bad()
	}
	var member *zip.File
	for _, f := range z.File {
		normalized := strings.ReplaceAll(f.Name, "\\", "/")
		for strings.HasPrefix(normalized, "./") {
			normalized = strings.TrimPrefix(normalized, "./")
		}
		if strings.TrimPrefix(path.Clean(normalized), "/") == epochRankingsMember {
			if f.Name != epochRankingsMember || member != nil || f.UncompressedSize64 > rankingsCSVLimit || !f.Mode().IsRegular() || f.Flags&1 != 0 {
				return bad()
			}
			member = f
		}
	}
	if member == nil {
		return bad()
	}
	rc, err := member.Open()
	if err != nil {
		return bad()
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, rankingsCSVLimit+1))
	if err != nil || len(data) > rankingsCSVLimit || !utf8.Valid(data) {
		return bad()
	}
	cr := csv.NewReader(bytes.NewReader(data))
	header, err := cr.Read()
	expected := []string{"Model", "Display name", "eci", "eci_ci_low", "eci_ci_high", "date", "Organization", "Country (of organization)", "Model accessibility", "Accessibility group", "model_versions"}
	if err != nil || !slices.Equal(header, expected) {
		return bad()
	}
	cr.FieldsPerRecord = len(expected)
	rows := make([]modelRanking, 0)
	scores := map[string]*big.Rat{}
	for {
		r, e := cr.Read()
		if e == io.EOF {
			break
		}
		if e != nil || len(rows) >= rankingsRowsLimit {
			return bad()
		}
		if !rankingText(r[0], true) || !rankingText(r[1], true) || !rankingText(r[6], false) {
			return bad()
		}
		if _, ok := scores[r[0]]; ok {
			return bad()
		}
		score, ok := rankingNumber(r[2])
		if !ok {
			return bad()
		}
		d, e := time.Parse("2006-01-02", r[5])
		if e != nil || d.Format("2006-01-02") != r[5] {
			return bad()
		}
		if (r[3] == "") != (r[4] == "") {
			return bad()
		}
		if r[3] != "" {
			lo, a := rankingNumber(r[3])
			hi, b := rankingNumber(r[4])
			if !a || !b || lo.Cmp(score) > 0 || score.Cmp(hi) > 0 {
				return bad()
			}
		}
		scores[r[0]] = score
		rows = append(rows, modelRanking{Model: r[0], Name: r[1], Score: r[2], CILow: r[3], CIHigh: r[4], SourceDate: r[5], Organization: r[6]})
	}
	if len(rows) == 0 {
		return bad()
	}
	sort.Slice(rows, func(i, j int) bool {
		c := scores[rows[i].Model].Cmp(scores[rows[j].Model])
		return c > 0 || c == 0 && rows[i].Model < rows[j].Model
	})
	for i := range rows {
		rows[i].Rank = i + 1
	}
	return rows, nil
}
func (s *Server) fetchModelRankings(ctx context.Context, timeout time.Duration) (modelRankingsSnapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, epochRankingsURL, nil)
	if err != nil {
		return modelRankingsSnapshot{}, err
	}
	child := telemetry.FromContext(ctx).Child()
	started, status := time.Now(), http.StatusServiceUnavailable
	defer func() {
		s.tracer.Record(telemetry.Span{Context: child, Name: "GET catalog.model_rankings", Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: child.RequestID})
	}()
	req = req.WithContext(telemetry.ContextWithSpan(ctx, child))
	if child.RequestID != "" {
		req.Header.Set("X-Request-Id", child.RequestID)
	}
	req.Header.Set("traceparent", child.Traceparent())
	req.Header.Set("Accept", "application/zip")
	client := *s.catalogClient
	client.Timeout = timeout
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return modelRankingsSnapshot{}, errors.New("Epoch rankings transport failed")
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	if resp.StatusCode != http.StatusOK {
		return modelRankingsSnapshot{}, fmt.Errorf("Epoch rankings returned status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, rankingsZIPLimit+1))
	if err != nil {
		return modelRankingsSnapshot{}, errors.New("Epoch rankings archive read failed")
	}
	rows, err := parseEpochRankings(raw)
	if err != nil {
		return modelRankingsSnapshot{}, err
	}
	sum := sha256.Sum256(raw)
	return modelRankingsSnapshot{Source: "epoch_eci", SourceURL: "https://epoch.ai/eci", DataURL: epochRankingsURL, License: "CC BY 4.0", LicenseURL: "https://creativecommons.org/licenses/by/4.0/", Attribution: "Epoch AI, Epoch Capabilities Index (ECI), licensed under CC BY 4.0. Selected fields are parsed and sorted; no scores are recalculated.", Method: "Epoch Capabilities Index (general capability); descending score with model-ID tie break", Window: "Cumulative source snapshot; source_date is the date published by Epoch for the model", Unit: "eci_points", DataSHA256: hex.EncodeToString(sum[:]), FetchedAt: time.Now().UTC(), Warnings: []string{"general_capability_only", "source_selection_and_coverage_bias", "sample_counts_unpublished", "no_local_usage_or_alias_mapping"}, Models: rows}, nil
}
func (s *Server) cachedModelRankings(ctx context.Context, timeout, ttl time.Duration) (modelRankingsSnapshot, error) {
	operation, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return s.lookupModelRankings(ctx, operation, timeout, ttl)
}

// lookupModelRankings distinguishes caller cancellation from an expired source
// refresh budget; only the latter may return the previous published snapshot.
func (s *Server) lookupModelRankings(caller, ctx context.Context, timeout, ttl time.Duration) (modelRankingsSnapshot, error) {
	if err := caller.Err(); err != nil {
		return modelRankingsSnapshot{}, err
	}
	if err := ctx.Err(); err != nil {
		return s.modelRankingsFallback(caller, err, ttl)
	}
	lock, _ := s.catalogFetchMu.LoadOrStore("rankings:epoch_eci", make(chan struct{}, 1))
	sem := lock.(chan struct{})
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return s.modelRankingsFallback(caller, ctx.Err(), ttl)
	}
	if err := ctx.Err(); err != nil {
		return s.modelRankingsFallback(caller, err, ttl)
	}
	s.catalogMu.Lock()
	var cached *modelRankingsSnapshot
	if s.rankingsCache != nil {
		copy := s.rankingsCache.clone()
		cached = &copy
	}
	s.catalogMu.Unlock()
	if err := caller.Err(); err != nil {
		return modelRankingsSnapshot{}, err
	}
	if cached != nil && time.Since(cached.FetchedAt) < ttl {
		return *cached, nil
	}
	result, err := s.fetchModelRankings(ctx, timeout)
	if err != nil {
		return s.modelRankingsFallback(caller, err, ttl)
	}
	if err := caller.Err(); err != nil {
		return modelRankingsSnapshot{}, err
	}
	s.catalogMu.Lock()
	stored := result.clone()
	s.rankingsCache = &stored
	s.catalogMu.Unlock()
	return result, nil
}
func (s *Server) modelRankingsFallback(caller context.Context, cause error, ttl time.Duration) (modelRankingsSnapshot, error) {
	if err := caller.Err(); err != nil {
		return modelRankingsSnapshot{}, err
	}
	s.catalogMu.Lock()
	var cached *modelRankingsSnapshot
	if s.rankingsCache != nil {
		v := s.rankingsCache.clone()
		cached = &v
	}
	s.catalogMu.Unlock()
	if err := caller.Err(); err != nil {
		return modelRankingsSnapshot{}, err
	}
	if cached == nil {
		return modelRankingsSnapshot{}, cause
	}
	// A snapshot still inside its TTL needed no refresh: answer it as fresh,
	// without claiming a refresh failure that never happened.
	if time.Since(cached.FetchedAt) < ttl {
		return *cached, nil
	}
	cached.Stale = true
	if !slices.Contains(cached.Warnings, "source_refresh_failed") {
		cached.Warnings = append(cached.Warnings, "source_refresh_failed")
	}
	return *cached, nil
}
func (s *Server) getModelRankings(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features["model_rankings"] {
		problem(w, 404, "feature_disabled", "Model rankings are disabled")
		return
	}
	q, err := strictRankingQuery(r)
	if err != nil {
		problem(w, 400, "invalid_rankings_query", "Only one optional source=epoch_eci is supported")
		return
	}
	_ = q
	result, err := s.cachedModelRankings(r.Context(), c.ModelRankings.Timeout(), c.ModelRankings.TTL())
	if err != nil {
		s.fail(w, r, 503, "rankings_unavailable", "Published model rankings unavailable", err)
		return
	}
	if result.Stale {
		w.Header().Set("Warning", `110 - "Response is stale"`)
	}
	corekit.WriteManagedJSON(w, 200, result)
}
func strictRankingQuery(r *http.Request) (string, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", err
	}
	for key, v := range q {
		if key != "source" || len(v) != 1 || v[0] != "epoch_eci" {
			return "", errors.New("invalid query")
		}
	}
	return "epoch_eci", nil
}
