package gateway

import (
	"context"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// External usage connectors. Reads coding-tool and
// organization usage reports at fixed official origins with an
// administrative key from the environment. Reporting only: data that
// arrives after execution cannot stop traffic that bypassed the gateway.

var usageConnectorOrigins = map[string]string{
	config.UsageSourceClaudeCode:       "https://api.anthropic.com",
	config.UsageSourceOpenAICompletion: "https://api.openai.com",
}

func (s *Server) usageConnectorOrigin(source string) string {
	if s.billingOriginOverride != nil {
		if o, ok := s.billingOriginOverride[source]; ok {
			return o
		}
	}
	return usageConnectorOrigins[source]
}

func (s *Server) usageConnectorRequest(ctx context.Context, c config.UsageConnector, key string, day, from, to time.Time, cursor string) (*http.Request, error) {
	q := url.Values{}
	var path string
	switch c.Source {
	case config.UsageSourceClaudeCode:
		// The Claude Code report returns one day per call.
		path = "/v1/organizations/usage_report/claude_code"
		q.Set("starting_at", day.Format("2006-01-02"))
		q.Set("limit", "1000")
	case config.UsageSourceOpenAICompletion:
		path = "/v1/organization/usage/completions"
		q.Set("start_time", strconv.FormatInt(from.Unix(), 10))
		q.Set("end_time", strconv.FormatInt(to.Unix(), 10))
		q.Set("bucket_width", "1d")
		q.Set("limit", "31")
		q.Add("group_by", "model")
		q.Add("group_by", "api_key_id")
	default:
		return nil, errors.New("unsupported usage source")
	}
	if cursor != "" {
		q.Set("page", cursor)
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, s.usageConnectorOrigin(c.Source)+path+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Accept", "application/json")
	if c.Source == config.UsageSourceClaudeCode {
		r.Header.Set("x-api-key", key)
		r.Header.Set("anthropic-version", "2023-06-01")
	} else {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	return r, nil
}

// fetchUsagePages reads every page of one call sequence.
func (s *Server) fetchUsagePages(ctx context.Context, c config.UsageConnector, key string, day, from, to time.Time, pages *int) ([]config.ExternalUsageRecord, error) {
	cursor := ""
	seen := map[string]bool{}
	var out []config.ExternalUsageRecord
	for {
		if *pages >= 4*config.MaxBillingConnectorPages {
			return nil, &connectorError{status: 422, code: "connector_report_too_large", message: "The usage report has too many pages; sync a shorter period"}
		}
		req, err := s.usageConnectorRequest(ctx, c, key, day, from, to, cursor)
		if err != nil {
			return nil, err
		}
		resp, err := billingConnectorClient.Do(req)
		if err != nil {
			return nil, &connectorError{status: 502, code: "connector_unavailable", message: "The provider usage report could not be reached"}
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, config.MaxBillingConnectorPageBytes+1))
		resp.Body.Close()
		switch {
		case resp.StatusCode == 401 || resp.StatusCode == 403:
			return nil, &connectorError{status: 502, code: "connector_credential_rejected", message: fmt.Sprintf("The provider refused the administrative credential (%d); it needs read access to the usage report", resp.StatusCode)}
		case resp.StatusCode == 429:
			return nil, &connectorError{status: 503, code: "connector_rate_limited", message: "The provider rate limited the usage report; retry later", retryAfter: resp.Header.Get("Retry-After")}
		case resp.StatusCode != 200:
			return nil, &connectorError{status: 502, code: "connector_unavailable", message: fmt.Sprintf("The provider usage report answered %d", resp.StatusCode)}
		}
		if readErr != nil || len(body) > config.MaxBillingConnectorPageBytes {
			return nil, &connectorError{status: 502, code: "connector_invalid_report", message: "The provider usage report page is unreadable or larger than 512 KiB"}
		}
		*pages++
		lo, hi := from, to
		if c.Source == config.UsageSourceClaudeCode {
			lo, hi = day, day.Add(24*time.Hour)
		}
		records, next, more, err := config.ParseUsagePage(c.Source, c.AccountID, body, lo, hi)
		if err != nil {
			return nil, &connectorError{status: 502, code: "connector_invalid_report", message: "The provider usage report does not match its published format: " + err.Error()}
		}
		out = append(out, records...)
		if !more {
			return out, nil
		}
		if seen[next] {
			return nil, &connectorError{status: 502, code: "connector_invalid_report", message: "The provider repeated a page cursor"}
		}
		seen[next] = true
		cursor = next
	}
}

func (s *Server) usageConnectorsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["external_usage_connectors"] {
		problem(w, 404, "feature_disabled", "External usage connectors are disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "External usage requires PostgreSQL", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

func (s *Server) listUsageConnectors(w http.ResponseWriter, r *http.Request) {
	if !s.usageConnectorsReady(w, r, false) {
		return
	}
	items := []map[string]any{}
	for _, c := range s.base.UsageConnectors {
		runs, err := s.store.ExternalUsageRuns(r.Context(), c.ID, 5)
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Usage runs unavailable", err)
			return
		}
		items = append(items, map[string]any{"id": c.ID, "source": c.Source, "account_id": c.AccountID, "provider_id": c.ProviderID, "admin_key_env": c.AdminKeyEnv, "credential_configured": strings.TrimSpace(config.Secret(c.AdminKeyEnv)) != "", "finalization_hours": c.EffectiveFinalizationHours(), "runs": runs})
	}
	adminJSONResponse(w, map[string]any{"usage_connectors": items, "deferred_sources": []string{"github_copilot", "cursor"}})
}

func (s *Server) syncUsageConnector(w http.ResponseWriter, r *http.Request) {
	if !s.usageConnectorsReady(w, r, true) {
		return
	}
	session, _ := s.readSession(r)
	if session.Role != "admin" {
		problem(w, 403, "role_forbidden", "Synchronizing usage requires a global administrator")
		return
	}
	var c *config.UsageConnector
	for i := range s.base.UsageConnectors {
		if s.base.UsageConnectors[i].ID == r.PathValue("id") {
			c = &s.base.UsageConnectors[i]
		}
	}
	if c == nil {
		problem(w, 404, "connector_not_found", "No such usage connector")
		return
	}
	var in struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if !decodeAdminJSON(w, r, &in, 4096) {
		return
	}
	from, okFrom := parseUTCDay(in.From)
	to, okTo := parseUTCDay(in.To)
	clock, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	now, err := s.store.DatabaseNow(clock)
	cancel()
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Database clock unavailable", err)
		return
	}
	tomorrow := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	if !okFrom || !okTo || !to.After(from) || to.Sub(from) > config.MaxUsageConnectorDays*24*time.Hour || to.After(tomorrow) {
		problem(w, 400, "invalid_period", "from/to as UTC dates (to exclusive), at most 31 days, ending no later than tomorrow")
		return
	}
	key := strings.TrimSpace(config.Secret(c.AdminKeyEnv))
	if key == "" {
		// gateway:problem-policy an operator configuration state the connector list already reports; nothing failed to log
		problem(w, 503, "connector_credential_missing", "The connector's administrative credential is not set in its environment variable")
		return
	}
	// timeout-policy:outbound every page of the provider's usage report; the database steps around it have their own bounds
	fetch, cancelFetch := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancelFetch()
	pages := 0
	var records []config.ExternalUsageRecord
	days := []time.Time{from}
	if c.Source == config.UsageSourceClaudeCode {
		days = nil
		for d := from; d.Before(to); d = d.Add(24 * time.Hour) {
			days = append(days, d)
		}
	}
	for _, d := range days {
		got, err := s.fetchUsagePages(fetch, *c, key, d, from, to, &pages)
		var ce *connectorError
		if errors.As(err, &ce) {
			s.log.WarnContext(r.Context(), "usage_connector_fetch_failed", "connector", c.ID, "source", c.Source, "code", ce.code)
			if ce.retryAfter != "" {
				w.Header().Set("Retry-After", ce.retryAfter)
			}
			// gateway:problem-policy the provider's finite refusal is logged just above with its code; the key and body are never logged or returned
			problem(w, ce.status, ce.code, ce.message)
			return
		}
		if err != nil {
			s.fail(w, r, 502, "connector_unavailable", "Usage fetch failed", err)
			return
		}
		records = append(records, got...)
	}
	distinct, err := config.UsageRecordsDistinct(c.Source, records)
	if err != nil {
		s.log.WarnContext(r.Context(), "usage_connector_invalid_report", "connector", c.ID, "source", c.Source)
		// gateway:problem-policy the malformed provider report is logged just above without its content
		problem(w, 502, "connector_invalid_report", "The provider usage report repeats a record")
		return
	}
	final := now.UTC().Add(-time.Duration(c.EffectiveFinalizationHours()) * time.Hour).Truncate(24 * time.Hour)
	ctx, cancel := s.adminStoreContext(r.Context(), 30*time.Second)
	defer cancel()
	run, err := s.store.SyncExternalUsage(ctx, store.ExternalUsageSync{Connector: *c, PeriodStart: from, PeriodEnd: to, FinalThrough: final, FetchedAt: now, Pages: pages, Records: distinct}, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "sync_superseded", "A newer synchronization of an overlapping period committed while this one was fetching; retry")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Usage write failed", err)
		return
	}
	adminJSONResponse(w, run)
}

func (s *Server) externalUsageReport(w http.ResponseWriter, r *http.Request) {
	if !s.usageConnectorsReady(w, r, false) {
		return
	}
	q := r.URL.Query()
	from, okFrom := parseUTCDay(q.Get("from"))
	to, okTo := parseUTCDay(q.Get("to"))
	if !okFrom || !okTo || !to.After(from) || to.Sub(from) > 92*24*time.Hour {
		problem(w, 400, "invalid_period", "from/to as UTC dates spanning at most 92 days are required")
		return
	}
	providers := map[string]string{}
	for _, c := range s.base.UsageConnectors {
		providers[c.ID] = c.ProviderID
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 15*time.Second)
	defer cancel()
	ids := []string{}
	for _, c := range s.base.UsageConnectors {
		ids = append(ids, c.ID)
	}
	report, err := s.store.ExternalUsageReport(ctx, from, to, providers, ids)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "External usage unavailable", err)
		return
	}
	adminJSONResponse(w, map[string]any{"from": from, "to": to, "days": report.Days, "coverage": report.Coverage, "truncated": report.Truncated, "enforcement": "none: usage reported after execution cannot stop traffic that did not pass through the gateway", "estimate_basis": "the source's own estimate where it reports one; not an invoice"})
}
