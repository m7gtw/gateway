package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Catalog review (catalog_review). Public catalogs and provider model
// lists are imported as drafts with a diff against the approved archive.
// Nothing an import reads takes effect by itself: with the flag on, a
// catalog price values usage and feeds cost routing only once approved,
// and a model behind a wildcard alias is served only once approved. The
// archive is append-only with effective dates; the manual price book and
// a provider's documented free tier are operator data and keep their role.

func (s *Server) catalogReviewRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/catalog/drafts", s.listCatalogDrafts)
	mux.HandleFunc("POST /api/admin/catalog/drafts", s.createCatalogDraft)
	mux.HandleFunc("GET /api/admin/catalog/drafts/{id}", s.getCatalogDraft)
	mux.HandleFunc("POST /api/admin/catalog/drafts/{id}/decisions", s.decideCatalogDraft)
	mux.HandleFunc("GET /api/admin/catalog/archive", s.catalogArchive)
}

// catalogReviewOn says imported catalog data needs approval.
func catalogReviewOn(c *config.Config) bool {
	return c.FeatureOn("catalog_review")
}

func (s *Server) catalogReviewReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !catalogReviewOn(s.current(r)) {
		problem(w, 404, "feature_disabled", "Catalog review is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Catalog review storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

var catalogDraftSources = map[string]bool{"modelsdev": true, "cost_map": true, "openrouter": true, "deepinfra": true}

func (s *Server) createCatalogDraft(w http.ResponseWriter, r *http.Request) {
	if !s.catalogReviewReady(w, r, true) {
		return
	}
	var input struct {
		Source string `json:"source"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF {
		problem(w, 400, "invalid_request", "Invalid JSON")
		return
	}
	c := s.current(r)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	latest, err := s.store.LatestCatalogApprovals(ctx)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Catalog archive unavailable", err)
		return
	}
	draft := store.CatalogDraft{ID: newCatalogDraftID(), Source: input.Source}
	var entries []store.CatalogDraftEntry
	switch {
	case catalogDraftSources[input.Source]:
		snapshot, _, err := s.cachedCatalog(ctx, input.Source, input.Source, "", catalogURLs[input.Source], catalogAuth{})
		if err != nil {
			s.failAs(w, r, "catalog_draft_source_failed", 503, "catalog_unavailable", "The catalog could not be read; nothing was imported", errors.New(upstreamCause(err)))
			return
		}
		fetched := snapshot.FetchedAt
		draft.SourceURL, draft.FetchedAt = snapshot.SourceURL, &fetched
		var scoped bool
		entries, scoped = catalogPriceDiff(c, input.Source, snapshot, latest, time.Now())
		if !scoped {
			problem(w, 422, "source_not_used", "No configured connection reads this catalog; turn on its price source first")
			return
		}
	case strings.HasPrefix(input.Source, "provider:"):
		id := strings.TrimPrefix(input.Source, "provider:")
		var provider *config.Provider
		for i := range c.Providers {
			if c.Providers[i].ID == id {
				provider = &c.Providers[i]
			}
		}
		if provider == nil {
			problem(w, 422, "invalid_source", "Unknown provider connection")
			return
		}
		snapshot, _, err := s.discoverConnection(ctx, provider)
		if err != nil {
			s.failAs(w, r, "catalog_draft_source_failed", 503, "catalog_unavailable", "The provider model list could not be read; nothing was imported", errors.New(upstreamCause(err)))
			return
		}
		fetched := snapshot.FetchedAt
		draft.SourceURL, draft.FetchedAt = snapshot.SourceURL, &fetched
		entries = catalogModelDiff(provider.ID, snapshot, latest)
	default:
		problem(w, 400, "invalid_source", "source is modelsdev, cost_map, openrouter, deepinfra or provider:<connection id>")
		return
	}
	if len(entries) > store.CatalogDraftLimit {
		problem(w, 422, "draft_too_large", "The import has more than 5000 changes")
		return
	}
	created, err := s.store.CreateCatalogDraft(ctx, draft, entries, requestIDOf(r))
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Catalog draft could not be stored", err)
		return
	}
	writeCatalogJSON(w, 201, created)
}

// catalogPriceDiff compares a catalog's text rates for every exact target
// that reads it (plus the models approved behind a wildcard) with the
// latest archive row of each target. It reports false when no connection
// reads the source.
func catalogPriceDiff(c *config.Config, source string, snapshot catalogSnapshot, latest []config.CatalogApproval, now time.Time) ([]store.CatalogDraftEntry, bool) {
	previous := map[string]config.CatalogApproval{}
	for _, row := range latest {
		if row.Kind == "price" || row.Kind == "price_retired" {
			previous[row.ProviderID+"\x00"+row.ModelID] = row
		}
	}
	type target struct{ provider, model string }
	refs := map[string][]priceRef{}
	for _, p := range c.Providers {
		for _, ref := range pricingSources(c, p) {
			if ref.Source == source {
				refs[p.ID] = append(refs[p.ID], ref)
			}
		}
	}
	if len(refs) == 0 {
		return nil, false
	}
	targets := map[target]bool{}
	for _, m := range c.Models {
		for _, t := range m.Targets {
			if _, ok := refs[t.Provider]; ok && t.Model != "*" && t.Model != "" {
				targets[target{t.Provider, t.Model}] = true
			}
		}
	}
	for _, row := range c.CatalogArchive {
		if _, ok := refs[row.ProviderID]; ok && row.Kind == "model" && c.CatalogModelApproved(row.ProviderID, row.ModelID, now) {
			targets[target{row.ProviderID, row.ModelID}] = true
		}
	}
	ordered := make([]target, 0, len(targets))
	for t := range targets {
		ordered = append(ordered, t)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].provider != ordered[j].provider {
			return ordered[i].provider < ordered[j].provider
		}
		return ordered[i].model < ordered[j].model
	})
	entries := []store.CatalogDraftEntry{}
	for _, t := range ordered {
		input, output, priced := "", "", false
		for _, ref := range refs[t.provider] {
			if model, ok := findCatalogModel(snapshot, ref, t.model); ok {
				if input, output, priced = textTokenRates(model); priced {
					break
				}
			}
		}
		last, had := previous[t.provider+"\x00"+t.model]
		entry := store.CatalogDraftEntry{Kind: "price", ProviderID: t.provider, ModelID: t.model, PreviousID: last.ID}
		if had && last.Kind == "price" {
			entry.PreviousInput, entry.PreviousOutput = last.InputPerMillion, last.OutputPerMillion
		}
		switch {
		case priced && (!had || last.Kind != "price"):
			entry.Change, entry.InputPerMillion, entry.OutputPerMillion = "new", input, output
		case priced && (!sameRate(input, last.InputPerMillion) || !sameRate(output, last.OutputPerMillion)):
			entry.Change, entry.InputPerMillion, entry.OutputPerMillion = "changed", input, output
		case !priced && had && last.Kind == "price" && last.Source == source:
			// The source that priced it no longer does: unpriced, never free.
			entry.Change = "removed"
		default:
			continue
		}
		entries = append(entries, entry)
	}
	return entries, true
}

// catalogModelDiff compares a provider's model list with the models
// approved for that connection.
func catalogModelDiff(providerID string, snapshot catalogSnapshot, latest []config.CatalogApproval) []store.CatalogDraftEntry {
	previous := map[string]config.CatalogApproval{}
	for _, row := range latest {
		if row.ProviderID == providerID && (row.Kind == "model" || row.Kind == "model_retired") {
			previous[row.ModelID] = row
		}
	}
	listed := map[string]bool{}
	for _, m := range snapshot.Models {
		if (m.Active == nil || *m.Active) && config.ValidWildcardSuffix(m.ID) {
			listed[m.ID] = true
		}
	}
	ids := []string{}
	for id := range listed {
		ids = append(ids, id)
	}
	for id := range previous {
		if !listed[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	entries := []store.CatalogDraftEntry{}
	for _, id := range ids {
		last, had := previous[id]
		entry := store.CatalogDraftEntry{Kind: "model", ProviderID: providerID, ModelID: id, PreviousID: last.ID}
		switch {
		case listed[id] && (!had || last.Kind != "model"):
			entry.Change = "new"
		case !listed[id] && had && last.Kind == "model":
			entry.Change = "removed"
		default:
			continue
		}
		entries = append(entries, entry)
	}
	return entries
}

// sameRate compares two decimal rates exactly.
func sameRate(a, b string) bool {
	x, okX := new(big.Rat).SetString(a)
	y, okY := new(big.Rat).SetString(b)
	return okX && okY && x.Cmp(y) == 0
}

func newCatalogDraftID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "cd_" + hex.EncodeToString(b)
}

func (s *Server) listCatalogDrafts(w http.ResponseWriter, r *http.Request) {
	if !s.catalogReviewReady(w, r, false) {
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			problem(w, 400, "invalid_limit", "limit is 1 to 100")
			return
		}
		limit = n
	}
	before := r.URL.Query().Get("before")
	if len(before) > 64 {
		problem(w, 400, "invalid_cursor", "Invalid cursor")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	items, err := s.store.ListCatalogDrafts(ctx, before, limit)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Catalog drafts unavailable", err)
		return
	}
	writeCatalogJSON(w, 200, map[string]any{"data": items})
}

func (s *Server) getCatalogDraft(w http.ResponseWriter, r *http.Request) {
	if !s.catalogReviewReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	draft, err := s.store.GetCatalogDraft(ctx, r.PathValue("id"))
	if errors.Is(err, store.ErrCatalogDraftNotFound) {
		problem(w, 404, "draft_not_found", "Catalog draft not found")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Catalog draft unavailable", err)
		return
	}
	writeCatalogJSON(w, 200, draft)
}

func (s *Server) decideCatalogDraft(w http.ResponseWriter, r *http.Request) {
	if !s.catalogReviewReady(w, r, true) {
		return
	}
	var input struct {
		Approve       []int  `json:"approve"`
		Reject        []int  `json:"reject"`
		ApproveAll    bool   `json:"approve_all"`
		RejectAll     bool   `json:"reject_all"`
		EffectiveFrom string `json:"effective_from"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF {
		problem(w, 400, "invalid_request", "Invalid JSON")
		return
	}
	if input.ApproveAll && input.RejectAll || (input.ApproveAll || input.RejectAll) && (len(input.Approve) > 0 || len(input.Reject) > 0) {
		problem(w, 400, "invalid_decision", "Use approve_all or reject_all alone, or list entries")
		return
	}
	decision := store.CatalogDecision{Approve: input.Approve, Reject: input.Reject}
	if input.EffectiveFrom != "" {
		at, err := time.Parse(time.RFC3339, input.EffectiveFrom)
		if err != nil {
			problem(w, 422, "invalid_effective_from", "effective_from is an RFC 3339 date")
			return
		}
		decision.EffectiveFrom = at
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	id := r.PathValue("id")
	if input.ApproveAll || input.RejectAll {
		draft, err := s.store.GetCatalogDraft(ctx, id)
		if errors.Is(err, store.ErrCatalogDraftNotFound) {
			problem(w, 404, "draft_not_found", "Catalog draft not found")
			return
		}
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Catalog draft unavailable", err)
			return
		}
		if draft.Status != "open" {
			problem(w, 409, "draft_closed", "This draft is closed or superseded by a newer import; nothing was applied")
			return
		}
		for _, e := range draft.Items {
			if e.Decision != "pending" {
				continue
			}
			if input.ApproveAll {
				decision.Approve = append(decision.Approve, e.Entry)
			} else {
				decision.Reject = append(decision.Reject, e.Entry)
			}
		}
	}
	if len(decision.Approve)+len(decision.Reject) == 0 {
		problem(w, 400, "invalid_decision", "Name at least one pending entry")
		return
	}
	if len(decision.Approve)+len(decision.Reject) > store.CatalogDraftLimit {
		problem(w, 400, "invalid_decision", "Too many entries")
		return
	}
	draft, version, err := s.store.DecideCatalogDraft(ctx, id, decision, requestIDOf(r))
	var entryErr *store.CatalogEntryError
	errors.As(err, &entryErr)
	entry := 0
	if entryErr != nil {
		entry = entryErr.Entry
	}
	switch {
	case errors.Is(err, store.ErrCatalogDraftNotFound):
		problem(w, 404, "draft_not_found", "Catalog draft not found")
	case errors.Is(err, store.ErrCatalogDraftClosed):
		problem(w, 409, "draft_closed", "This draft is closed or superseded by a newer import; nothing was applied")
	case errors.Is(err, store.ErrCatalogEntryStale):
		problem(w, 409, "entry_stale", "Entry "+strconv.Itoa(entry)+" was compared against an archive row that has since changed; import again. Nothing was applied")
	case errors.Is(err, store.ErrCatalogEntryDecided):
		problem(w, 409, "entry_decided", "Entry "+strconv.Itoa(entry)+" is already decided; nothing was applied")
	case errors.Is(err, store.ErrCatalogEntryNotFound):
		problem(w, 422, "entry_not_found", "Entry "+strconv.Itoa(entry)+" is not in this draft; nothing was applied")
	case errors.Is(err, store.ErrCatalogEffectiveDate):
		problem(w, 422, "invalid_effective_from", "effective_from cannot be in the past or before a scheduled row of the same target; nothing was applied")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Catalog decision failed", err)
	default:
		if len(decision.Approve) > 0 {
			if err := s.RefreshControl(ctx); err != nil {
				s.fail(w, r, 503, "configuration_unavailable", "Committed decision awaits configuration refresh", err)
				return
			}
		}
		writeCatalogJSON(w, 200, map[string]any{"version": version, "draft": draft})
	}
}

func (s *Server) catalogArchive(w http.ResponseWriter, r *http.Request) {
	if !s.catalogReviewReady(w, r, false) {
		return
	}
	q := r.URL.Query()
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			problem(w, 400, "invalid_limit", "limit is 1 to 200")
			return
		}
		limit = n
	}
	var before int64
	if raw := q.Get("before"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 1 {
			problem(w, 400, "invalid_cursor", "before is an archive row ID")
			return
		}
		before = n
	}
	provider, model := q.Get("provider_id"), q.Get("model_id")
	if len(provider) > 128 || len(model) > 512 {
		problem(w, 400, "invalid_filter", "Invalid filter")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	rows, err := s.store.CatalogArchiveHistory(ctx, provider, model, before, limit)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Catalog archive unavailable", err)
		return
	}
	writeCatalogJSON(w, 200, map[string]any{"data": rows, "currency": "USD", "unit": "per_million_text_tokens"})
}

func writeCatalogJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, status, body)
}

// approvedCatalogRate applies the archive to a resolved text price while
// catalog_review is on: the approved rate replaces whatever the catalogs
// voted, and without an approved rate the target is unknown (a manual
// price may still fill it, as for any unknown target).
func approvedCatalogRate(c *config.Config, item *resolvedPrice, now time.Time) {
	if item.Status == "available" && item.Source == "provider_docs" {
		// A documented free tier is compiled operator data, not an import.
		return
	}
	item.ServiceTiers, item.unreadableTiers = nil, nil
	item.Votes, item.Confidence, item.SourcesDisagree = nil, "", false
	item.FetchedAt, item.Stale, item.EffectiveFrom = nil, false, ""
	row, ok := c.ApprovedCatalogPrice(item.ProviderID, item.ModelID, now)
	if !ok {
		item.Status, item.Reason, item.Source, item.SourceURL = "unknown", "price_not_approved", "", ""
		item.InputPerMillion, item.OutputPerMillion = "", ""
		return
	}
	item.Status, item.Reason, item.Confidence = "available", "", "approved"
	item.Source, item.SourceURL = "catalog_review", row.SourceURL
	item.InputPerMillion, item.OutputPerMillion = row.InputPerMillion, row.OutputPerMillion
	item.EffectiveFrom = row.EffectiveFrom.UTC().Format(time.RFC3339)
}
