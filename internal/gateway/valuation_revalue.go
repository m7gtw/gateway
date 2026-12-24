package gateway

import (
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

type revalueInput struct {
	From        string `json:"from"`
	To          string `json:"to"`
	Provider    string `json:"provider,omitempty"`
	Model       string `json:"model,omitempty"`
	Team        string `json:"team,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

func (s *Server) adminPreviewUsageRevaluation(w http.ResponseWriter, r *http.Request) {
	s.adminRevalueUsage(w, r, false)
}

func (s *Server) adminApplyUsageRevaluation(w http.ResponseWriter, r *http.Request) {
	s.adminRevalueUsage(w, r, true)
}

func (s *Server) adminRevalueUsage(w http.ResponseWriter, r *http.Request, apply bool) {
	if !s.requireSession(w, r, true) {
		return
	}
	c := s.current(r)
	if !c.Features["usage_revaluation"] || !c.Features["usage_valuation"] {
		problem(w, 404, "feature_disabled", "Usage revaluation is disabled")
		return
	}
	session, _ := s.readSession(r)
	if !effectiveConsolePermissions(session)["valuation:revalue"] {
		problem(w, 403, "role_forbidden", "This session cannot recalculate usage costs")
		return
	}
	var input revalueInput
	if !decodeAdminJSON(w, r, &input, 4096) {
		return
	}
	now := time.Now().UTC()
	from, fromErr := time.Parse(time.RFC3339Nano, input.From)
	to, toErr := time.Parse(time.RFC3339Nano, input.To)
	validFilter := func(value string) bool {
		return len(value) <= 256 && strings.TrimSpace(value) == value && strings.IndexFunc(value, unicode.IsControl) == -1
	}
	if fromErr != nil || toErr != nil || !from.Before(to) ||
		to.Sub(from) > 90*24*time.Hour ||
		!validFilter(input.Provider) || !validFilter(input.Model) ||
		(input.Team != "" && !corekit.SafeIdentityID.MatchString(input.Team)) ||
		(apply && !validRevalueFingerprint(input.Fingerprint)) || (!apply && input.Fingerprint != "") {
		problem(w, 422, "invalid_scope", "Use a range of up to 90 days, exact filters and, on apply, the preview fingerprint")
		return
	}
	access := store.RevalueAccess{Scoped: corekit.ScopedConsoleRole(session.Role), UserID: session.UserID,
		Role: sessionMFARole(session), Organization: session.OrganizationID}
	for _, policy := range eehooks.RevalueAccessPolicies {
		policy(c, &access)
	}
	if access.Scoped {
		if scopedPlanApplies(c, session) {
			plan := c.EntitlementPolicy()
			access.Plan = &plan
		}
		teams := corekit.KeyAdminTeams(c, session)
		if input.Team == "" && len(teams) > 0 {
			input.Team = teams[0]
		}
		if !corekit.ContainsString(teams, input.Team) {
			problem(w, 403, "team_forbidden", "Choose a team this session administers")
			return
		}
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Usage valuation unavailable", errNoStorage)
		return
	}
	version, err := s.resilienceVersion(c)
	if err != nil {
		problem(w, 409, "stale_preview", "Configuration changed. Preview the costs again.")
		return
	}
	key := s.ephemeralKey()
	if len(key) == 0 {
		s.fail(w, r, 503, "revaluation_unavailable", "Usage revaluation unavailable", errors.New("preview signing key unavailable"))
		return
	}
	sign := func(digest string) string { return sessionMAC(key, digest, ":usage-revaluation:v1") }
	ctx, cancel := s.adminStoreContext(r.Context(), 0)
	defer cancel()
	var feeds map[string]pricingFeed
	if c.Features["automatic_price_catalog"] && c.Features["external_model_catalog"] {
		feeds = s.revaluationFeeds(now)
	}
	scope := store.RevalueScope{From: from.UTC(), To: to.UTC(), Provider: input.Provider, Model: input.Model, Team: input.Team}
	result, err := s.store.RevalueUsage(ctx, scope, access, version, input.Fingerprint, requestIDOf(r), sign,
		func(candidate store.RevalueCandidate, history store.RevaluePriceRevision) (store.UsageValuation, string, int64) {
			return resolveRevaluation(c, candidate, history, feeds, now)
		})
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, store.ErrTeamForbidden):
		problem(w, 403, "team_forbidden", "This session can no longer recalculate costs for this team")
	case errors.Is(err, store.ErrRevalueScopeTooLarge):
		if apply {
			problem(w, 409, "stale_preview", "The selection changed. Narrow the scope and preview it again.")
		} else {
			problem(w, 422, "invalid_scope", "More than 500 candidate requests. Use a shorter range or an exact provider or model.")
		}
	case errors.Is(err, store.ErrConflict), errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.Code == "55P03"):
		problem(w, 409, "stale_preview", "Usage, prices or access changed. Preview the costs again.")
	case err != nil:
		s.failAs(w, r, "usage_revaluation_failed", 503, "storage_unavailable", "Usage revaluation temporarily unavailable", err)
	default:
		adminJSONResponse(w, result)
	}
}

func validRevalueFingerprint(value string) bool {
	// sessionMAC returns a SHA-256 digest and its signature.
	digest, signature, ok := strings.Cut(value, ".")
	if !ok || len(digest) != 64 || len(signature) != 64 {
		return false
	}
	_, digestErr := hex.DecodeString(digest)
	_, signatureErr := hex.DecodeString(signature)
	return digestErr == nil && signatureErr == nil
}

func (s *Server) revaluationFeeds(now time.Time) map[string]pricingFeed {
	s.catalogMu.Lock()
	defer s.catalogMu.Unlock()
	feeds := make(map[string]pricingFeed, len(s.catalogCache))
	for source, snapshot := range s.catalogCache {
		if age := now.Sub(snapshot.FetchedAt); age >= 0 && age < 15*time.Minute {
			feeds[source] = pricingFeed{snapshot: snapshot}
		}
	}
	return feeds
}

func resolveRevaluation(c *config.Config, candidate store.RevalueCandidate, history store.RevaluePriceRevision, feeds map[string]pricingFeed, now time.Time) (store.UsageValuation, string, int64) {
	e, proof := candidate.Event, candidate.Proof
	if proof == nil || proof.Connection == "" || !config.ValidQuotaResponseModelID(proof.Model) ||
		!proof.Tokens.Valid() || proof.Tokens.Media.Any() || len(proof.Tokens.ModelParts()) != 0 {
		return store.UsageValuation{}, "", 0
	}
	switch e.Operation {
	case "chat", "responses", "messages", "embeddings":
	default:
		return store.UsageValuation{}, "", 0
	}
	book := *c
	provider, model := e.Provider, proof.Model
	source, version := "automatic_current", int64(0)
	pricingAt := now
	if history.Version != 0 {
		book.PriceBook = history.Prices
		if _, ok := effectiveManualPrice(&book, provider, model, "", e.At); ok {
			source, version, pricingAt = "manual_history", history.Version, e.At
		} else {
			book.PriceBook = c.PriceBook
		}
	}
	rate, reason, _ := resolveValuationRateAt(&book, e.Model, provider, model, e.Operation, feeds, pricingAt)
	if rate != nil && (rate.Connection != proof.Connection || rate.Unit != "per_million_text_tokens" ||
		(rate.CacheReadCounterRequired && !proof.CacheReadReported) || (rate.CacheWriteCounterRequired && !proof.CacheWriteReported) ||
		valuationTierCacheMissing(rate, proof.Tokens.ServiceTier, proof.CacheReadReported, proof.CacheWriteReported)) {
		return store.UsageValuation{}, "", 0
	}
	if rate != nil && rate.Manual && version == 0 {
		source = "manual_current"
	}
	e.Tokens = &proof.Tokens
	value := usagerepo.EvaluateUsageWithEvidence(e, rate, reason, estimateEvidenceFromFeeds(c, provider, model, e.Operation, feeds))
	if value.State == usagerepo.ValuationEstimated {
		source, version = "conservative_estimate", 0
		if value.Rate != nil && value.Rate.Connection == "" {
			value.Rate.Connection = proof.Connection
		}
	}
	return value, source, version
}

// Set the capture only for a price-resolvable outcome from one text send.
// The original valuation and request fingerprint never use the new proof.
func (u *usageState) keepRevaluationProof(e store.UsageEvent, c *config.Config, value *store.UsageValuation) {
	v := u.valuation
	if v == nil || !v.revalueEnabled || u.sends != 1 || v.images || v.media.asked() || len(u.toolModels) != 0 ||
		value.State != usagerepo.ValuationEstimated ||
		e.Provider != v.provider || v.responseModel == "" || v.responseModelConflict {
		return
	}
	tokens := v.tokens
	if v.reason == "response_model_mismatch" {
		tokens = v.revalueTokens
	}
	if v.responseModel != v.model {
		if rest, ok := strings.CutPrefix(v.responseModel, v.model); !ok || !valuationSnapshot.MatchString(rest) {
			return
		}
	}
	if tokens == nil || !tokens.Valid() || tokens.Media.Any() || len(tokens.ModelParts()) != 0 ||
		(tokens.ServiceTier == "" && !config.StandardServiceTier(v.requestedTier)) {
		return
	}
	for _, provider := range c.Providers {
		if provider.ID == v.provider {
			value.RevaluationProof = &store.RevaluationProof{Model: v.responseModel, Connection: config.QuotaConnection(provider),
				Tokens: *tokens, CacheReadReported: v.cacheReadReported, CacheWriteReported: v.cacheWriteReported}
			return
		}
	}
}
