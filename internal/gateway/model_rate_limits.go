package gateway

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

// One ingress may admit its public auto-route alias, its selected alias and
// a budget tier's alias.
// Internal HTTP children own another usageState; realtime responses use the
// stateless group helper afresh instead of this session-owned dedupe state.
type modelRateAdmissionState struct {
	mu            sync.Mutex
	aliases       [3]string
	count         int
	originalAlias string
}

func modelRatePolicies(c *config.Config, k *config.Key, alias string) []config.RatePolicy {
	var out []config.RatePolicy
	for _, p := range c.RatePolicies {
		if !c.ModelRatePolicyEnabled(p) || p.ModelRateAlias() != alias {
			continue
		}
		if p.Subject == "model" || p.Subject == "key_model" && p.SubjectID == k.ID {
			out = append(out, p)
		}
	}
	return out
}

var errModelRateUnavailable = errors.New("model request rate admission unavailable")

func (s *Server) admitModelRateGroup(ctx context.Context, c *config.Config, k *config.Key, alias string, u *usageState) error {
	policies := modelRatePolicies(c, k, alias)
	if len(policies) == 0 {
		return nil
	}
	if anyObserved(policies) {
		// An observed window counts and reports; it never refuses.
		repository, ok := s.quotaRepository().(quotarepo.ObservingRateLimiter)
		if !ok {
			return errRateObserveUnavailable
		}
		actx, cancel := s.admissionContext(ctx)
		defer cancel()
		observed, err := repository.AdmitModelRatesObserved(actx, policies)
		if err == nil {
			s.reportWouldLimit(ctx, c, u, policies, observed)
		}
		return err
	}
	repository, ok := s.quotaRepository().(quotarepo.ModelRateLimiter)
	if !ok {
		return errModelRateUnavailable
	}
	ctx, cancel := s.admissionContext(ctx)
	defer cancel()
	return repository.AdmitModelRates(ctx, policies)
}

func (s *Server) admitModelRate(w http.ResponseWriter, r *http.Request, k *config.Key, alias string) bool {
	u := usageFor(r)
	if u != nil && guardrailModerationCall(r, u.operation) || shadowCall(r) || providerBatchPass(r) {
		return true
	}
	c := s.current(r)
	if !c.Features["rate_limits"] || (!c.Features["model_rate_limits"] && !c.Features["key_model_rate_limits"]) {
		return true
	}
	model, _ := c.ResolveModel(alias)
	if model == nil || !c.ValidModelRateReference(model.ID) {
		return true
	}
	alias = model.ID
	matching := len(modelRatePolicies(c, k, alias)) > 0
	if u == nil {
		if !matching {
			return true
		}
		s.fail(w, r, 503, "rate_limit_unavailable", "Model request rate admission unavailable", errNoUsageContext)
		return false
	}
	state := &u.modelRates
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.originalAlias == "" {
		state.originalAlias = alias
	}
	if state.originalAlias != alias && u.requestedModel == "" && (matching || state.count > 0) {
		u.requestedModel = state.originalAlias
	}
	if !matching {
		return true
	}
	// Preserve the already-authorized model on a refusal without inventing a
	// provider attempt, and keep the public auto-route name separately.
	u.model = alias
	for i := 0; i < state.count; i++ {
		if state.aliases[i] == alias {
			return true
		}
	}
	if state.count >= len(state.aliases) {
		s.fail(w, r, 503, "rate_limit_unavailable", "Model request rate admission unavailable", errModelRateUnavailable)
		return false
	}
	err := s.admitModelRateGroup(r.Context(), c, k, alias, u)
	if err != nil {
		var exceeded *quotarepo.RateLimitExceeded
		if errors.As(err, &exceeded) {
			w.Header().Set("Retry-After", strconv.Itoa(exceeded.RetryAfter))
			// gateway:problem-policy model request windows refuse without a provider call
			problem(w, 429, "rate_limit_exceeded", rateRefusalMessage(exceeded))
			return false
		}
		s.failAs(w, r, "model_rate_limit_admission_failed", 503, "rate_limit_unavailable", "Model request rate storage unavailable", err)
		return false
	}
	state.aliases[state.count] = alias
	state.count++
	return true
}
