package gateway

import (
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
)

// servedName is the model name the rest of a request uses once the caller
// passed the access check with the name it sent. For an alias_of entry
// ResolveModel returned the canonical model, and from here on the
// request is the canonical model's: guardrails, quotas and budgets, caches,
// prices, evaluation capture and fallbacks all match the canonical name, so
// no policy can be bypassed by calling the other name. Usage keeps the
// client's name as requested_model. Exact and wildcard names resolve to a
// model with the same ID and are returned unchanged.
func servedName(r *http.Request, requested string, model *config.Model) string {
	if model == nil || model.ID == requested {
		return requested
	}
	if u := usageFor(r); u != nil {
		u.requestedModel = requested
	}
	return model.ID
}

// servedByName reports whether name is the canonical model or one of its
// model aliases.
func servedByName(c *config.Config, name, canonical string) bool {
	if name == "" {
		return false
	}
	if name == canonical {
		return true
	}
	for _, m := range c.Models {
		// A moving alias matches only what it resolves to now.
		if m.ID == name && m.IsAlias() && c.CanonicalOf(m) == canonical {
			return true
		}
	}
	return false
}

// clientModel is the model name a gateway-built answer carries (translated
// responses and embeddings): the name the client sent. A key allowed only
// a model alias never learns the canonical name from an answer.
func clientModel(r *http.Request, served string) string {
	if u := usageFor(r); u != nil && u.requestedModel != "" && u.budgetFallback == nil {
		return u.requestedModel
	}
	// A budget tier serves another alias the key may use: the
	// answer names the alias that served it.
	return served
}
