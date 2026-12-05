package gateway

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/telemetry"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed model_history_license.txt
var historyLicense string

const historyAPI = "https://api.github.com/repos/BerriAI/litellm/commits"
const historyRaw = "https://raw.githubusercontent.com/BerriAI/litellm/"
const historySourceURL = "https://github.com/BerriAI/litellm/commits/main/model_prices_and_context_window.json"
const historyMethod = "Latest bounded original file commits, each compared with its actual first parent using the same allowlisted source parser and exact listing ID. Canonical published decimals; a catalog recording is not a provider-announced effective price, launch or shutdown. Not lifetime history or a complete first-parent branch walk."

var historyKinds = []string{"listing_added", "listing_removed", "provider_added", "provider_changed", "price_changed", "capability_changed", "lifecycle_changed", "metadata_changed"}

type historyCommit struct {
	SHA, Parent string
	At          time.Time
}
type registryHistoryEvent struct {
	ID              string         `json:"id"`
	Commit          string         `json:"commit"`
	Parent          string         `json:"parent"`
	SourceURL       string         `json:"source_url"`
	SourceTimestamp time.Time      `json:"source_timestamp"`
	OfferID         string         `json:"offer_id"`
	ModelID         string         `json:"model_id"`
	Provider        string         `json:"provider"`
	Kinds           []string       `json:"kinds"`
	ChangedFields   []string       `json:"changed_fields"`
	Before          *registryOffer `json:"before,omitempty"`
	After           *registryOffer `json:"after,omitempty"`
}
type registryHistorySource struct {
	Source        string    `json:"source"`
	SourceURL     string    `json:"source_url"`
	License       string    `json:"license"`
	LicenseURL    string    `json:"license_url"`
	LicenseNotice string    `json:"license_notice"`
	Attribution   string    `json:"attribution"`
	DataSHA256    string    `json:"data_sha256"`
	FetchedAt     time.Time `json:"fetched_at"`
	Stale         bool      `json:"stale"`
	Warnings      []string  `json:"warnings"`
}
type registryHistoryWindow struct {
	Selection       string     `json:"selection"`
	Page            int        `json:"page"`
	CommitLimit     int        `json:"commit_limit"`
	CommitCount     int        `json:"commit_count"`
	HasMore         bool       `json:"has_more"`
	OldestTimestamp *time.Time `json:"oldest_timestamp,omitempty"`
	NewestTimestamp *time.Time `json:"newest_timestamp,omitempty"`
	Commits         []string   `json:"commits"`
	Complete        bool       `json:"complete"`
}
type registryHistorySnapshot struct {
	Source registryHistorySource
	Window registryHistoryWindow
	Events []registryHistoryEvent
}

func cloneHistoryOffer(v *registryOffer) *registryOffer {
	if v == nil {
		return nil
	}
	m := cloneRegistryModels([]registryModel{{Offers: []registryOffer{*v}}})
	o := m[0].Offers[0]
	return &o
}
func (v registryHistorySnapshot) clone() registryHistorySnapshot {
	v.Source.Warnings = slices.Clone(v.Source.Warnings)
	v.Window.Commits = slices.Clone(v.Window.Commits)
	if v.Window.OldestTimestamp != nil {
		x := *v.Window.OldestTimestamp
		v.Window.OldestTimestamp = &x
	}
	if v.Window.NewestTimestamp != nil {
		x := *v.Window.NewestTimestamp
		v.Window.NewestTimestamp = &x
	}
	v.Events = slices.Clone(v.Events)
	for i := range v.Events {
		v.Events[i].Before = cloneHistoryOffer(v.Events[i].Before)
		v.Events[i].After = cloneHistoryOffer(v.Events[i].After)
		v.Events[i].Kinds = slices.Clone(v.Events[i].Kinds)
		v.Events[i].ChangedFields = slices.Clone(v.Events[i].ChangedFields)
	}
	return v
}
func flattenHistoryOffers(models []registryModel) map[string]registryOffer {
	out := map[string]registryOffer{}
	for _, m := range models {
		for _, o := range m.Offers {
			o.InputModalities = slices.Clone(o.InputModalities)
			o.OutputModalities = slices.Clone(o.OutputModalities)
			sort.Strings(o.InputModalities)
			sort.Strings(o.OutputModalities)
			out[o.ID] = o
		}
	}
	return out
}
func historyFieldKind(field string) string {
	switch field {
	case "provider":
		return "provider_changed"
	case "prices":
		return "price_changed"
	case "deprecation_date", "deprecation_url", "successor_model":
		return "lifecycle_changed"
	case "features", "limits", "input_modalities", "output_modalities", "supported_endpoints", "mode":
		return "capability_changed"
	default:
		return "metadata_changed"
	}
}
func diffRegistryHistory(before, after []registryModel, c historyCommit) []registryHistoryEvent {
	a, b := flattenHistoryOffers(before), flattenHistoryOffers(after)
	all := map[string]bool{}
	providers := map[string]bool{}
	for k, o := range a {
		all[k] = true
		providers[o.Provider] = true
	}
	for k := range b {
		all[k] = true
	}
	events := []registryHistoryEvent{}
	for _, id := range slices.Sorted(maps.Keys(all)) {
		old, was := a[id]
		now, is := b[id]
		selected := now
		if !is {
			selected = old
		}
		event := registryHistoryEvent{Commit: c.SHA, Parent: c.Parent, SourceURL: "https://github.com/BerriAI/litellm/commit/" + c.SHA, SourceTimestamp: c.At, OfferID: id, ModelID: selected.ModelID, Provider: selected.Provider, Kinds: []string{}, ChangedFields: []string{}}
		if was {
			x := old
			event.Before = &x
		}
		if is {
			x := now
			event.After = &x
		}
		oldRaw, _ := json.Marshal(event.Before)
		newRaw, _ := json.Marshal(event.After)
		if string(oldRaw) == string(newRaw) {
			continue
		}
		oldFields, newFields := map[string]json.RawMessage{}, map[string]json.RawMessage{}
		if was {
			json.Unmarshal(oldRaw, &oldFields)
		}
		if is {
			json.Unmarshal(newRaw, &newFields)
		}
		fields := map[string]bool{}
		for k := range oldFields {
			fields[k] = true
		}
		for k := range newFields {
			fields[k] = true
		}
		if !was {
			event.Kinds = append(event.Kinds, "listing_added")
		}
		if !is {
			event.Kinds = append(event.Kinds, "listing_removed")
		}
		for _, field := range slices.Sorted(maps.Keys(fields)) {
			if string(oldFields[field]) == string(newFields[field]) {
				continue
			}
			event.ChangedFields = append(event.ChangedFields, field)
			if was && is {
				kind := historyFieldKind(field)
				if !slices.Contains(event.Kinds, kind) {
					event.Kinds = append(event.Kinds, kind)
				}
			}
		}
		if is && !providers[now.Provider] {
			event.Kinds = append(event.Kinds, "provider_added")
		}
		sort.Strings(event.Kinds)
		sum := sha256.Sum256([]byte(c.SHA + "\x00" + id))
		event.ID = "e_" + hex.EncodeToString(sum[:])
		events = append(events, event)
	}
	return events
}
func parseHistoryCommits(raw []byte) ([]historyCommit, error) {
	bad := func() ([]historyCommit, error) { return nil, errors.New("invalid original source commit history") }
	wrapper := append(append([]byte(`{"entries":`), raw...), '}')
	obj, e := registryObject(wrapper)
	if e != nil {
		return bad()
	}
	var rows []struct {
		SHA     string `json:"sha"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
		Commit struct {
			Committer struct {
				Date string `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	}
	if json.Unmarshal(obj["entries"], &rows) != nil || rows == nil || len(rows) > 8 {
		return bad()
	}
	out := []historyCommit{}
	seen := map[string]bool{}
	for _, r := range rows {
		at, e := time.Parse(time.RFC3339, r.Commit.Committer.Date)
		if !benchmarkRevision.MatchString(r.SHA) || seen[r.SHA] || len(r.Parents) == 0 || len(r.Parents) > 8 || !benchmarkRevision.MatchString(r.Parents[0].SHA) || e != nil {
			return bad()
		}
		seen[r.SHA] = true
		out = append(out, historyCommit{r.SHA, r.Parents[0].SHA, at})
	}
	return out, nil
}
func (s *Server) historyGET(ctx context.Context, target string, limit int64, timeout time.Duration) ([]byte, http.Header, error) {
	child := telemetry.FromContext(ctx).Child()
	started, status := time.Now(), 503
	defer func() {
		s.tracer.Record(telemetry.Span{Context: child, Name: "GET catalog.registry_history", Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: child.RequestID})
	}()
	req, e := http.NewRequestWithContext(telemetry.ContextWithSpan(ctx, child), "GET", target, nil)
	if e != nil {
		return nil, nil, e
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
		return nil, nil, errors.New("source history transport failed")
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	if status != 200 {
		return nil, nil, fmt.Errorf("source history status %d", status)
	}
	raw, e := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if e != nil || int64(len(raw)) > limit {
		return nil, nil, errors.New("source history read bounds")
	}
	return raw, resp.Header.Clone(), nil
}
func historyHasMore(header string, page int) (bool, error) {
	next := false
	for _, piece := range strings.Split(header, ",") {
		fields := strings.Split(strings.TrimSpace(piece), ";")
		if len(fields) < 2 {
			if strings.TrimSpace(piece) == "" {
				continue
			}
			return false, errors.New("invalid source pagination")
		}
		if strings.TrimSpace(fields[1]) != `rel="next"` {
			continue
		}
		value := strings.TrimSpace(fields[0])
		if len(value) < 3 || value[0] != '<' || value[len(value)-1] != '>' {
			return false, errors.New("invalid source next link")
		}
		u, e := url.Parse(value[1 : len(value)-1])
		if e != nil || u.Scheme != "https" || u.Host != "api.github.com" || (u.Path != "/repos/BerriAI/litellm/commits" && u.Path != "/repositories/671269505/commits") || u.User != nil || u.Fragment != "" || u.Query().Get("page") != strconv.Itoa(page+1) || u.Query().Get("per_page") != "8" || u.Query().Get("path") != "model_prices_and_context_window.json" {
			return false, errors.New("invalid source next link")
		}
		if next {
			return false, errors.New("duplicate source next link")
		}
		next = true
	}
	return next, nil
}
func (s *Server) fetchRegistryHistory(ctx context.Context, page int, timeout time.Duration) (registryHistorySnapshot, error) {
	target := historyAPI + "?path=model_prices_and_context_window.json&per_page=8&page=" + strconv.Itoa(page)
	raw, headers, e := s.historyGET(ctx, target, 1<<20, timeout)
	if e != nil {
		return registryHistorySnapshot{}, e
	}
	commits, e := parseHistoryCommits(raw)
	if e != nil {
		return registryHistorySnapshot{}, e
	}
	hasMore, e := historyHasMore(headers.Get("Link"), page)
	if e != nil {
		return registryHistorySnapshot{}, e
	}
	if len(commits) == 0 && hasMore {
		return registryHistorySnapshot{}, errors.New("empty source history page has contradictory next link")
	}
	window := registryHistoryWindow{Selection: "latest_file_commits_first_parent_diff", Page: page, CommitLimit: 8, CommitCount: len(commits), HasMore: hasMore, Commits: []string{}}
	licenseURL := "https://github.com/BerriAI/litellm/blob/main/LICENSE"
	if len(commits) > 0 {
		licenseURL = historyRaw + commits[0].SHA + "/LICENSE"
	}
	revisions := map[string]bool{}
	for _, c := range commits {
		revisions[c.SHA] = true
		revisions[c.Parent] = true
	}
	licenseRevisions := slices.Sorted(maps.Keys(revisions))
	licenseNext := 0
	var licenseMu sync.Mutex
	licenseHashes := map[string]string{}
	var licenseError error
	var licenseWorkers sync.WaitGroup
	for range 2 {
		licenseWorkers.Add(1)
		go func() {
			defer licenseWorkers.Done()
			for {
				licenseMu.Lock()
				i := licenseNext
				licenseNext++
				stop := i >= len(licenseRevisions) || licenseError != nil
				licenseMu.Unlock()
				if stop {
					return
				}
				license, _, err := s.historyGET(ctx, historyRaw+licenseRevisions[i]+"/LICENSE", 32<<10, timeout)
				if err == nil && strings.TrimSpace(string(license)) != strings.TrimSpace(historyLicense) && strings.TrimSpace(string(license)) != strings.TrimSpace(registryMITNotices["cost_map"]) {
					err = errors.New("unsupported original historical source license")
				}
				licenseMu.Lock()
				if err != nil {
					if licenseError == nil {
						licenseError = err
					}
				} else {
					sum := sha256.Sum256(license)
					licenseHashes[licenseRevisions[i]] = hex.EncodeToString(sum[:])
				}
				licenseMu.Unlock()
			}
		}()
	}
	licenseWorkers.Wait()
	if licenseError != nil {
		return registryHistorySnapshot{}, licenseError
	}

	type result struct {
		events        []registryHistoryEvent
		before, after string
		err           error
	}
	results := make([]result, len(commits))
	var mu sync.Mutex
	next := 0
	var first error
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				i := next
				next++
				stop := i >= len(commits) || first != nil
				mu.Unlock()
				if stop {
					return
				}
				c := commits[i]
				r := result{}
				before, _, err := s.historyGET(ctx, historyRaw+c.Parent+"/model_prices_and_context_window.json", registryByteLimit, timeout)
				var a, b []registryModel
				if err == nil {
					a, err = parseRegistryCostMap(before)
				}
				if err == nil {
					sum := sha256.Sum256(before)
					r.before = hex.EncodeToString(sum[:])
					before = nil
					var after []byte
					after, _, err = s.historyGET(ctx, historyRaw+c.SHA+"/model_prices_and_context_window.json", registryByteLimit, timeout)
					if err == nil {
						b, err = parseRegistryCostMap(after)
						sum := sha256.Sum256(after)
						r.after = hex.EncodeToString(sum[:])
					}
				}
				if err == nil {
					r.events = diffRegistryHistory(a, b, c)
				}
				r.err = err
				mu.Lock()
				results[i] = r
				if err != nil && first == nil {
					first = err
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if first != nil {
		return registryHistorySnapshot{}, first
	}
	if e := ctx.Err(); e != nil {
		return registryHistorySnapshot{}, e
	}
	hash := sha256.New()
	hash.Write(raw)
	for _, rev := range licenseRevisions {
		fmt.Fprintf(hash, "\nlicense:%s:%s", rev, licenseHashes[rev])
	}
	events := []registryHistoryEvent{}
	for i, c := range commits {
		window.Commits = append(window.Commits, c.SHA)
		if window.OldestTimestamp == nil || c.At.Before(*window.OldestTimestamp) {
			at := c.At
			window.OldestTimestamp = &at
		}
		if window.NewestTimestamp == nil || c.At.After(*window.NewestTimestamp) {
			at := c.At
			window.NewestTimestamp = &at
		}
		fmt.Fprintf(hash, "\n%s:%s:%s:%s", c.SHA, c.Parent, results[i].before, results[i].after)
		events = append(events, results[i].events...)
		if len(events) > 20000 {
			return registryHistorySnapshot{}, errors.New("source history event bounds")
		}
	}
	sort.Slice(events, func(i, j int) bool {
		if !events[i].SourceTimestamp.Equal(events[j].SourceTimestamp) {
			return events[i].SourceTimestamp.After(events[j].SourceTimestamp)
		}
		return events[i].ID < events[j].ID
	})
	source := registryHistorySource{Source: "cost_map_history", SourceURL: historySourceURL, License: "MIT", LicenseURL: licenseURL, LicenseNotice: historyLicense, Attribution: "LiteLLM original public model price catalog; allowlisted source facts compared at immutable original commit and first parent.", DataSHA256: hex.EncodeToString(hash.Sum(nil)), FetchedAt: time.Now().UTC(), Warnings: []string{"bounded_source_file_commit_window_not_lifetime_history", "catalog_recording_not_effective_price_or_launch_date", "listing_removal_not_declared_deprecation", "normalized_allowlisted_fields_only"}}
	snapshot := registryHistorySnapshot{source, window, events}
	encoded, _ := json.Marshal(snapshot)
	if len(encoded) > 16<<20 {
		return registryHistorySnapshot{}, errors.New("projected source history byte bounds")
	}
	return snapshot, nil
}
func (s *Server) historyFallback(caller context.Context, page int, cause error) (registryHistorySnapshot, error) {
	if e := caller.Err(); e != nil {
		return registryHistorySnapshot{}, e
	}
	s.catalogMu.Lock()
	var cached *registryHistorySnapshot
	if s.historyCache != nil && s.historyCache.Window.Page == page {
		x := s.historyCache.clone()
		cached = &x
	}
	s.catalogMu.Unlock()
	if e := caller.Err(); e != nil {
		return registryHistorySnapshot{}, e
	}
	if cached == nil {
		return registryHistorySnapshot{}, cause
	}
	cached.Source.Stale = true
	if !slices.Contains(cached.Source.Warnings, "source_refresh_failed") {
		cached.Source.Warnings = append(cached.Source.Warnings, "source_refresh_failed")
	}
	return *cached, nil
}
func (s *Server) cachedRegistryHistory(caller, ctx context.Context, page int, timeout, ttl time.Duration) (registryHistorySnapshot, error) {
	if e := caller.Err(); e != nil {
		return registryHistorySnapshot{}, e
	}
	if e := ctx.Err(); e != nil {
		return s.historyFallback(caller, page, e)
	}
	lock, _ := s.catalogFetchMu.LoadOrStore("registry:source_history", make(chan struct{}, 1))
	sem := lock.(chan struct{})
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return s.historyFallback(caller, page, ctx.Err())
	}
	if e := ctx.Err(); e != nil {
		return s.historyFallback(caller, page, e)
	}
	s.catalogMu.Lock()
	var cached *registryHistorySnapshot
	if s.historyCache != nil && s.historyCache.Window.Page == page {
		x := s.historyCache.clone()
		cached = &x
	}
	s.catalogMu.Unlock()
	if e := caller.Err(); e != nil {
		return registryHistorySnapshot{}, e
	}
	if cached != nil && time.Since(cached.Source.FetchedAt) < ttl {
		return *cached, nil
	}
	snapshot, e := s.fetchRegistryHistory(ctx, page, timeout)
	if e != nil {
		return s.historyFallback(caller, page, e)
	}
	if e := caller.Err(); e != nil {
		return registryHistorySnapshot{}, e
	}
	s.catalogMu.Lock()
	stored := snapshot.clone()
	s.historyCache = &stored
	s.catalogMu.Unlock()
	return snapshot, nil
}

type registryHistoryQuery struct {
	Kind, State, Provider, OfferID, ModelID, Q string
	Page, Limit, Offset                        int
}

func parseRegistryHistoryQuery(r *http.Request, lifecycle bool) (registryHistoryQuery, error) {
	out := registryHistoryQuery{Kind: "all", State: "all", Page: 1, Limit: 50}
	bad := func() (registryHistoryQuery, error) { return out, errors.New("invalid lifecycle/history query") }
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return bad()
	}
	for key, values := range q {
		if len(values) != 1 {
			return bad()
		}
		v := values[0]
		switch key {
		case "kind":
			if lifecycle || v != "all" && !slices.Contains(historyKinds, v) {
				return bad()
			}
			out.Kind = v
		case "state":
			if !lifecycle || v != "all" && v != "declared" && v != "replacement" {
				return bad()
			}
			out.State = v
		case "provider", "offer_id", "model_id":
			if !rankingText(v, true) {
				return bad()
			}
			switch key {
			case "provider":
				out.Provider = v
			case "offer_id":
				out.OfferID = v
			case "model_id":
				out.ModelID = v
			}
		case "q":
			if len(v) > 256 || !rankingText(v, false) {
				return bad()
			}
			out.Q = v
		case "page", "limit", "offset":
			n, e := strconv.Atoi(v)
			if e != nil || strconv.Itoa(n) != v {
				return bad()
			}
			switch key {
			case "page":
				if lifecycle {
					return bad()
				}
				out.Page = n
			case "limit":
				out.Limit = n
			case "offset":
				out.Offset = n
			}
		default:
			return bad()
		}
	}
	if out.Page < 1 || out.Page > 1000 || out.Limit < 1 || out.Limit > 200 || out.Offset < 0 || out.Offset > 10000 {
		return bad()
	}
	return out, nil
}
func historyOfferMatches(o *registryOffer, q registryHistoryQuery) bool {
	return o != nil && (q.Provider == "" || o.Provider == q.Provider) && (q.OfferID == "" || o.ID == q.OfferID) && (q.ModelID == "" || o.ModelID == q.ModelID) && (q.Q == "" || strings.Contains(strings.ToLower(o.ID+" "+o.ModelID+" "+o.Provider), strings.ToLower(q.Q)))
}

type registryHistoryResponse struct {
	Source                   registryHistorySource  `json:"source"`
	Window                   registryHistoryWindow  `json:"window"`
	Method                   string                 `json:"method"`
	Warnings                 []string               `json:"warnings"`
	HistoryEnabled           bool                   `json:"history_enabled"`
	GeneralBenchmarksEnabled bool                   `json:"general_benchmarks_enabled"`
	DocsEnabled              bool                   `json:"docs_enabled"`
	DocsURL                  string                 `json:"docs_site_url"`
	HubEnabled               bool                   `json:"hub_enabled"`
	LifecycleEnabled         bool                   `json:"lifecycle_enabled"`
	RSSEnabled               bool                   `json:"rss_enabled"`
	Total                    int                    `json:"total"`
	Limit                    int                    `json:"limit"`
	Offset                   int                    `json:"offset"`
	Events                   []registryHistoryEvent `json:"events"`
}

func projectRegistryHistory(snapshot registryHistorySnapshot, q registryHistoryQuery) registryHistoryResponse {
	out := registryHistoryResponse{Source: snapshot.Source, Window: snapshot.Window, Method: historyMethod, Warnings: append([]string{}, snapshot.Source.Warnings...), Limit: q.Limit, Offset: q.Offset, Events: []registryHistoryEvent{}}
	for _, e := range snapshot.Events {
		if q.Kind != "all" && !slices.Contains(e.Kinds, q.Kind) {
			continue
		}
		if !historyOfferMatches(e.Before, q) && !historyOfferMatches(e.After, q) {
			continue
		}
		out.Events = append(out.Events, e)
	}
	out.Total = len(out.Events)
	start := min(q.Offset, out.Total)
	end := min(start+q.Limit, out.Total)
	out.Events = out.Events[start:end]
	return out
}
func (s *Server) registryHistoryResponse(w http.ResponseWriter, r *http.Request, rss bool) (registryHistoryResponse, bool) {
	c := s.current(r)
	if !c.Features["model_registry"] || !c.Features["model_registry_history"] || rss && !c.Features["model_registry_rss"] {
		problem(w, 404, "feature_disabled", "Model source history publication is disabled")
		return registryHistoryResponse{}, false
	}
	q, e := parseRegistryHistoryQuery(r, false)
	if e != nil {
		problem(w, 400, "invalid_history_query", "Invalid source history filters or pagination")
		return registryHistoryResponse{}, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), c.ModelRegistry.Timeout())
	defer cancel()
	if original := r.Context().Err(); original != nil {
		s.fail(w, r, 503, "history_cancelled", "Public history request canceled", original)
		return registryHistoryResponse{}, false
	}
	select {
	case s.heavyLimit <- struct{}{}:
		defer func() { <-s.heavyLimit }()
	case <-ctx.Done():
		s.fail(w, r, 503, "history_unavailable", "History source budget exhausted", ctx.Err())
		return registryHistoryResponse{}, false
	default:
		// gateway:problem-policy bounded operation capacity is exhausted
		problem(w, 503, "busy", "Public history capacity is exhausted")
		return registryHistoryResponse{}, false
	}
	if original := r.Context().Err(); original != nil {
		s.fail(w, r, 503, "history_cancelled", "Public history request canceled", original)
		return registryHistoryResponse{}, false
	}
	if err := ctx.Err(); err != nil {
		s.fail(w, r, 503, "history_unavailable", "History source budget exhausted", err)
		return registryHistoryResponse{}, false
	}
	snapshot, e := s.cachedRegistryHistory(r.Context(), ctx, q.Page, c.ModelRegistry.Timeout(), c.ModelRegistry.TTL())
	if e != nil {
		s.fail(w, r, 503, "history_unavailable", "Original catalog history unavailable", e)
		return registryHistoryResponse{}, false
	}
	out := projectRegistryHistory(snapshot, q)
	out.HistoryEnabled = c.Features["model_registry_history"]
	out.GeneralBenchmarksEnabled = c.Features["model_registry_general_benchmarks"]
	out.DocsURL = c.DocsSite.Base()
	out.DocsEnabled = c.Features["docs_site"] && out.DocsURL != ""
	out.HubEnabled = c.Features["public_model_hub"]
	out.LifecycleEnabled = c.Features["model_registry_lifecycle"]
	out.RSSEnabled = c.Features["model_registry_rss"]
	if e := r.Context().Err(); e != nil {
		s.fail(w, r, 503, "history_unavailable", "Request canceled", e)
		return registryHistoryResponse{}, false
	}
	if snapshot.Source.Stale {
		w.Header().Set("Warning", `110 - "Response is stale"`)
	}
	return out, true
}
func (s *Server) publicRegistryHistory(w http.ResponseWriter, r *http.Request) {
	out, ok := s.registryHistoryResponse(w, r, false)
	if ok {
		corekit.WriteManagedJSON(w, 200, out)
	}
}

type registryRSS struct {
	XMLName xml.Name           `xml:"rss"`
	Version string             `xml:"version,attr"`
	Channel registryRSSChannel `xml:"channel"`
}
type registryRSSChannel struct {
	Title         string            `xml:"title"`
	Link          string            `xml:"link"`
	Description   string            `xml:"description"`
	Copyright     string            `xml:"copyright"`
	LastBuildDate string            `xml:"lastBuildDate"`
	Items         []registryRSSItem `xml:"item"`
}
type registryRSSGUID struct {
	IsPermaLink string `xml:"isPermaLink,attr"`
	Value       string `xml:",chardata"`
}
type registryRSSItem struct {
	Title       string          `xml:"title"`
	Link        string          `xml:"link"`
	GUID        registryRSSGUID `xml:"guid"`
	PubDate     string          `xml:"pubDate"`
	Description string          `xml:"description"`
}

func registryHistoryRSS(out registryHistoryResponse) ([]byte, error) {
	feed := registryRSS{Version: "2.0", Channel: registryRSSChannel{Title: "Original model catalog changes", Copyright: historyLicense, Link: historySourceURL, Description: "Bounded original public catalog changes; catalog recording time is not a launch, shutdown or effective price. MIT source attribution and full license are available in the source repository.", LastBuildDate: out.Source.FetchedAt.Format(time.RFC1123Z), Items: []registryRSSItem{}}}
	for _, e := range out.Events {
		feed.Channel.Items = append(feed.Channel.Items, registryRSSItem{Title: e.OfferID + " — " + strings.Join(e.Kinds, ", "), Link: e.SourceURL, GUID: registryRSSGUID{"false", e.ID}, PubDate: e.SourceTimestamp.Format(time.RFC1123Z), Description: "An allowlisted original catalog listing changed. Open the original immutable commit to inspect the published changes. A source recording is not a provider announcement or effective price."})
	}
	raw, e := xml.Marshal(feed)
	return append([]byte(xml.Header), raw...), e
}
func (s *Server) publicRegistryRSS(w http.ResponseWriter, r *http.Request) {
	out, ok := s.registryHistoryResponse(w, r, true)
	if !ok {
		return
	}
	raw, e := registryHistoryRSS(out)
	if e != nil {
		s.fail(w, r, 500, "rss_failed", "Source change feed unavailable", e)
		return
	}
	w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	w.Write(raw)
}
