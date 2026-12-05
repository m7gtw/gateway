package gateway

import (
	"context"

	"github.com/m7gtw/gateway/internal/config"
)

// requestRoot holds the values the root handler attaches to every request in
// one context node: the configuration and provider-network snapshot the
// request runs on, the two empty feature-admission markers and the usage
// state. It answers exactly what the five context.WithValue layers it
// replaces answered (same keys, same dynamic types, nil pointers included),
// so every reader is unchanged; a value a handler attaches later still
// shadows it, as before. Any other key goes on to the parent. One node
// instead of five keeps every later lookup of an unrelated key four steps
// shorter and saves four copies of the request.
type requestRoot struct {
	context.Context
	config  *config.Config
	network *providerNetworkBundle
	usage   *usageState
}

func (v *requestRoot) Value(key any) any {
	switch key.(type) {
	case configContextKey:
		return v.config
	case usageContextKey:
		return v.usage
	case providerNetworkContextKey:
		return v.network
	case featureAdmissionKey:
		return (*featureAdmission)(nil)
	case scopedFeatureKey:
		return (*scopedFeatureRights)(nil)
	}
	return v.Context.Value(key)
}

// providerNetworkSnapshot is the configuration and provider-network bundle a
// new request runs on (see withProviderNetworkSnapshot).
func (s *Server) providerNetworkSnapshot() (*config.Config, *providerNetworkBundle) {
	b := s.providerNetworks.Load()
	c := s.config.Load()
	if b != nil {
		// Preserve legacy direct no-profile fixture publication. A configured
		// profile always uses the paired publication, never an unpaired client.
		legacy := false
		if c != b.config && len(b.pairs) == 0 {
			legacy = true
			for _, p := range c.Providers {
				if p.Network != nil {
					legacy = false
					break
				}
			}
		}
		if !legacy {
			c = b.config
		}
	}
	return c, b
}
