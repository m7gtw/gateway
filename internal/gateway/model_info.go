package gateway

import (
	"math/big"
	"net/http"
	"sort"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// modelInfo describes each alias the key may call, for clients (Open WebUI, SDK tooling): mode, capabilities, context and
// advisory prices of the primary target. Providers, URLs and upstream model
// names stay private.
func (s *Server) modelInfo(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	if !c.Features["model_info"] {
		problem(w, 404, "feature_disabled", "Model info is disabled")
		return
	}
	k := s.callerFor(w, r, "route:models")
	if k == nil {
		return
	}
	// The caller may bind the request to its organization's aliases.
	c = s.current(r)
	s.routePrices(c)
	s.routePriceCache.mu.Lock()
	items := s.routePriceCache.items
	s.routePriceCache.mu.Unlock()
	data := []map[string]any{}
	for _, declared := range c.Models {
		// A model alias shows its canonical model's shape.
		m, ok := c.ServedModel(declared)
		if !ok || !modelPlanVisible(r, c, &m) || m.Disabled || !allowed(k, m.ID) || !modelHasActiveCapability(c, m) || !c.FeatureOn("wildcard_aliases") && config.IsWildcardAlias(m.ID) {
			continue
		}
		capabilities := m.Capabilities
		if len(capabilities) == 0 {
			capabilities = []string{"chat"}
		}
		info := map[string]any{"id": m.ID, "mode": capabilities[0], "capabilities": capabilities, "fallbacks": max(0, len(m.Targets)-1)}
		switch {
		case m.AutoRoute != nil:
			info["routing"] = "auto"
		case config.IsWildcardAlias(m.ID):
			info["routing"] = "wildcard"
		case m.RoutingStrategy != "":
			info["routing"] = m.RoutingStrategy
		}
		if len(m.Targets) > 0 && !config.IsWildcardAlias(m.ID) {
			if item, ok := items[priceKey(m.Targets[0].Provider, m.Targets[0].Model)]; ok {
				if item.ContextLength != nil {
					info["max_input_tokens"] = *item.ContextLength
				}
				in, okIn := perToken(item.InputPerMillion)
				out, okOut := perToken(item.OutputPerMillion)
				if okIn && okOut && item.Status == "available" {
					info["input_cost_per_token"], info["output_cost_per_token"] = in, out
					info["price_source"] = item.Source
				}
			}
		}
		data = append(data, map[string]any{"model_name": m.ID, "model_info": info})
	}
	sort.Slice(data, func(i, j int) bool { return data[i]["model_name"].(string) < data[j]["model_name"].(string) })
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": data})
}

// perToken divides an exact decimal per-million rate, so 0.4 per million is
// 4e-07 and not 4.0000000000000003e-07.
func perToken(value string) (float64, bool) {
	r, ok := new(big.Rat).SetString(value)
	if !ok || r.Sign() < 0 {
		return 0, false
	}
	f, _ := r.Quo(r, big.NewRat(1_000_000, 1)).Float64()
	return f, true
}
