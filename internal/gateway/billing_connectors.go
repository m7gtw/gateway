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

// Provider cost-report connectors. The gateway reads an
// official organization cost report with the connector's administrative
// credential (by environment variable, never stored or shown), at fixed
// official origins, one complete period at a time, and hands the complete
// fetch to the store, which imports only what changed since the last read.

var billingConnectorOrigins = map[string]string{
	config.BillingSourceAnthropicCostReport: "https://api.anthropic.com",
	config.BillingSourceOpenAICosts:         "https://api.openai.com",
}

// connectorError is a classified fetch failure. It never carries the
// provider's body or the credential.
type connectorError struct {
	status     int
	code       string
	message    string
	retryAfter string
}

func (e *connectorError) Error() string { return e.code }

func (s *Server) billingConnectorOrigin(source string) string {
	if s.billingOriginOverride != nil {
		if o, ok := s.billingOriginOverride[source]; ok {
			return o
		}
	}
	return billingConnectorOrigins[source]
}

func (s *Server) billingConnectorRequest(ctx context.Context, c config.BillingConnector, key string, from, to time.Time, cursor string) (*http.Request, error) {
	q := url.Values{}
	var path string
	switch c.Source {
	case config.BillingSourceAnthropicCostReport:
		path = "/v1/organizations/cost_report"
		q.Set("starting_at", from.UTC().Format(time.RFC3339))
		q.Set("ending_at", to.UTC().Format(time.RFC3339))
		q.Set("bucket_width", "1d")
		q.Set("limit", "31")
		q.Add("group_by[]", "description")
		if cursor != "" {
			q.Set("page", cursor)
		}
	case config.BillingSourceOpenAICosts:
		path = "/v1/organization/costs"
		q.Set("start_time", strconv.FormatInt(from.Unix(), 10))
		q.Set("end_time", strconv.FormatInt(to.Unix(), 10))
		q.Set("bucket_width", "1d")
		q.Set("limit", "31")
		q.Add("group_by", "line_item")
		if cursor != "" {
			q.Set("page", cursor)
		}
	default:
		return nil, errors.New("unsupported billing connector source")
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, s.billingConnectorOrigin(c.Source)+path+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Accept", "application/json")
	if c.Source == config.BillingSourceAnthropicCostReport {
		r.Header.Set("x-api-key", key)
		r.Header.Set("anthropic-version", "2023-06-01")
	} else {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	return r, nil
}

var billingConnectorClient = &http.Client{
	Timeout: 30 * time.Second, // timeout-policy:outbound one page of the provider's cost report
	// A redirect would leave the fixed official origin.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// fetchBillingConnector reads every page of [from, to).
func (s *Server) fetchBillingConnector(ctx context.Context, c config.BillingConnector, from, to time.Time) ([][]byte, []config.ConnectorCostRow, error) {
	key := strings.TrimSpace(config.Secret(c.AdminKeyEnv))
	if key == "" {
		return nil, nil, &connectorError{status: 503, code: "connector_credential_missing", message: "The connector's administrative credential is not set in its environment variable"}
	}
	var pages [][]byte
	var rows []config.ConnectorCostRow
	cursor := ""
	seen := map[string]bool{}
	buckets := map[string]bool{}
	for {
		if len(pages) == config.MaxBillingConnectorPages {
			return nil, nil, &connectorError{status: 422, code: "connector_report_too_large", message: "The report has more than 32 pages; sync a shorter period"}
		}
		req, err := s.billingConnectorRequest(ctx, c, key, from, to, cursor)
		if err != nil {
			return nil, nil, err
		}
		resp, err := billingConnectorClient.Do(req)
		if err != nil {
			return nil, nil, &connectorError{status: 502, code: "connector_unavailable", message: "The provider cost report could not be reached"}
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, config.MaxBillingConnectorPageBytes+1))
		resp.Body.Close()
		switch {
		case resp.StatusCode == 401 || resp.StatusCode == 403:
			return nil, nil, &connectorError{status: 502, code: "connector_credential_rejected", message: fmt.Sprintf("The provider refused the administrative credential (%d); it needs read access to the organization cost report", resp.StatusCode)}
		case resp.StatusCode == 429:
			return nil, nil, &connectorError{status: 503, code: "connector_rate_limited", message: "The provider rate limited the cost report; retry later", retryAfter: resp.Header.Get("Retry-After")}
		case resp.StatusCode != 200:
			return nil, nil, &connectorError{status: 502, code: "connector_unavailable", message: fmt.Sprintf("The provider cost report answered %d", resp.StatusCode)}
		}
		if readErr != nil || len(body) > config.MaxBillingConnectorPageBytes {
			return nil, nil, &connectorError{status: 502, code: "connector_invalid_report", message: "The provider cost report page is unreadable or larger than 512 KiB"}
		}
		pageRows, next, more, err := config.ParseConnectorPage(c.Source, body, from, to)
		if err != nil {
			return nil, nil, &connectorError{status: 502, code: "connector_invalid_report", message: "The provider cost report does not match its published format: " + err.Error()}
		}
		// A bucket that already appeared on an earlier page is a re-sent
		// bucket, never a continuation.
		pageBuckets := map[string]bool{}
		for _, r := range pageRows {
			b := r.BucketStart.Format(time.RFC3339) + "/" + r.BucketEnd.Format(time.RFC3339)
			if buckets[b] {
				return nil, nil, &connectorError{status: 502, code: "connector_invalid_report", message: "The provider repeated a bucket on a later page"}
			}
			pageBuckets[b] = true
		}
		for b := range pageBuckets {
			buckets[b] = true
		}
		pages = append(pages, body)
		rows = append(rows, pageRows...)
		if len(rows) > config.MaxBillingConnectorRows*4 {
			return nil, nil, &connectorError{status: 422, code: "connector_report_too_large", message: "The report has too many rows; sync a shorter period"}
		}
		if !more {
			break
		}
		if seen[next] {
			return nil, nil, &connectorError{status: 502, code: "connector_invalid_report", message: "The provider repeated a page cursor"}
		}
		seen[next] = true
		cursor = next
	}
	distinct, err := config.ConnectorRowsDistinct(rows)
	if err != nil {
		return nil, nil, &connectorError{status: 502, code: "connector_invalid_report", message: "The provider report repeats a row"}
	}
	return pages, distinct, nil
}

func (s *Server) billingConnectorsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.quotaFinanceReady(w, r, write) {
		return false
	}
	if !s.current(r).Features["billing_connectors"] {
		problem(w, 404, "feature_disabled", "Billing connectors are disabled")
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

func (s *Server) findBillingConnector(id string) (config.BillingConnector, bool) {
	for _, c := range s.base.BillingConnectors {
		if c.ID == id {
			return c, true
		}
	}
	return config.BillingConnector{}, false
}

func (s *Server) listBillingConnectors(w http.ResponseWriter, r *http.Request) {
	if !s.billingConnectorsReady(w, r, false) {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	items := []map[string]any{}
	for _, c := range s.base.BillingConnectors {
		runs, err := s.store.ConnectorRuns(ctx, c.ID, 5)
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Connector runs unavailable", err)
			return
		}
		items = append(items, map[string]any{"id": c.ID, "source": c.Source, "provider_id": c.ProviderID, "account_id": c.AccountID, "admin_key_env": c.AdminKeyEnv, "credential_configured": strings.TrimSpace(config.Secret(c.AdminKeyEnv)) != "", "finalization_hours": c.EffectiveFinalizationHours(), "max_days": c.EffectiveMaxDays(), "documentation": config.BillingConnectorDocURL(c.Source), "runs": runs})
	}
	adminJSONResponse(w, map[string]any{"billing_connectors": items})
}

func parseUTCDay(v string) (time.Time, bool) {
	t, err := time.Parse("2006-01-02", v)
	return t.UTC(), err == nil
}

func (s *Server) syncBillingConnector(w http.ResponseWriter, r *http.Request) {
	if !s.billingConnectorsReady(w, r, true) {
		return
	}
	c, ok := s.findBillingConnector(r.PathValue("id"))
	if !ok {
		problem(w, 404, "connector_not_found", "No such billing connector")
		return
	}
	var in struct {
		Version *int64 `json:"version"`
		From    string `json:"from"`
		To      string `json:"to"`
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
	if in.Version == nil || *in.Version < 0 || !okFrom || !okTo || !to.After(from) || to.Sub(from) > time.Duration(c.EffectiveMaxDays())*24*time.Hour || to.After(tomorrow) {
		problem(w, 400, "invalid_period", fmt.Sprintf("version, and from/to as UTC dates (YYYY-MM-DD, to exclusive) spanning at most %d days and ending no later than tomorrow, are required", c.EffectiveMaxDays()))
		return
	}
	var provider *config.Provider
	cfg := s.current(r)
	for i := range cfg.Providers {
		if cfg.Providers[i].ID == c.ProviderID {
			provider = &cfg.Providers[i]
		}
	}
	if provider == nil {
		problem(w, 422, "connector_provider_missing", "The connector's provider is not configured")
		return
	}
	// timeout-policy:outbound every page of the provider's cost report; the database steps around it have their own bounds
	fetch, cancelFetch := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancelFetch()
	pages, rows, err := s.fetchBillingConnector(fetch, c, from, to)
	var ce *connectorError
	if errors.As(err, &ce) {
		s.log.WarnContext(r.Context(), "billing_connector_fetch_failed", "connector", c.ID, "source", c.Source, "code", ce.code)
		if ce.retryAfter != "" {
			w.Header().Set("Retry-After", ce.retryAfter)
		}
		// gateway:problem-policy the provider's finite refusal is logged just above with its code; the key and body are never logged or returned
		problem(w, ce.status, ce.code, ce.message)
		return
	}
	if err != nil {
		s.fail(w, r, 502, "connector_unavailable", "Connector fetch failed", err)
		return
	}
	finalThrough := now.UTC().Add(-time.Duration(c.EffectiveFinalizationHours()) * time.Hour).Truncate(24 * time.Hour)
	ctx, cancel := s.adminStoreContext(r.Context(), 30*time.Second)
	defer cancel()
	run, err := s.store.SyncBillingConnector(ctx, store.ConnectorSync{Connector: c, Connection: config.QuotaConnection(*provider), PeriodStart: from, PeriodEnd: to, FinalThrough: finalThrough, Pages: len(pages), SourceSHA256: store.ConnectorPagesSHA256(pages), Rows: rows}, *in.Version, requestIDOf(r))
	switch {
	case errors.Is(err, store.ErrConnectorTooManyLines):
		problem(w, 422, "connector_report_too_large", err.Error())
		return
	case err != nil:
		s.quotaFinanceError(w, r, err)
		return
	}
	adminJSONResponse(w, run)
}

func (s *Server) financeReconciliation(w http.ResponseWriter, r *http.Request) {
	if !s.billingConnectorsReady(w, r, false) {
		return
	}
	q := r.URL.Query()
	from, okFrom := parseUTCDay(q.Get("from"))
	to, okTo := parseUTCDay(q.Get("to"))
	provider := q.Get("provider_id")
	if !okFrom || !okTo || !to.After(from) || to.Sub(from) > 92*24*time.Hour || provider == "" || len(provider) > 64 {
		problem(w, 400, "invalid_period", "provider_id, and from/to as UTC dates spanning at most 92 days, are required")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 15*time.Second)
	defer cancel()
	out, err := s.store.FinanceReconciliation(ctx, provider, from, to)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Reconciliation unavailable", err)
		return
	}
	adminJSONResponse(w, out)
}
