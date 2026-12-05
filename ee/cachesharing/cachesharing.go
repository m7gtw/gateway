// Package cachesharing is the Enterprise sharing of the chat cache across
// tenants (chat_cache_cross_tenant), under the m7gtw Enterprise License:
// a cache policy's share widens the tenant prefix of its keys from
// the key or the team to the organization, or to every tenant.
package cachesharing

import "github.com/m7gtw/gateway/internal/eehooks"

func init() { eehooks.SharedCacheScope = scope }

// scope is the tenant prefix of a shared key, nil when the share does not
// apply. A key without an organization (organizations off, or a team in
// none) shares no further than its scope: an empty organization is not one
// tenant.
func scope(share, organization string) []string {
	switch {
	case share == "all":
		return []string{"share:all"}
	case share == "organization" && organization != "":
		return []string{"org:" + organization}
	}
	return nil
}
