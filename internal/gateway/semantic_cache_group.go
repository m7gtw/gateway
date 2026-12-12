package gateway

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
)

// Cache groups (cache_groups). A chat request that sends
// X-Gateway-Cache-Group (or the body field cache.group), or whose key has
// cache_group, stores and replays its answers in that group alone: the
// group is one more part of the cache key, inside the organization and team
// the key already begins with, so it narrows the tenant scope and never
// replaces it. A request in a group never reads the default space or
// another group, and a request without one never reads a group. The name is
// hashed into the key and is never logged; the answer echoes it in
// X-Gateway-Cache-Group.
const (
	cacheGroupsFlag  = "cache_groups"
	cacheGroupHeader = "X-Gateway-Cache-Group"
	// A name outside the rule (config.CacheGroupRule).
	cacheGroupInvalidCode = "invalid_cache_group"
	// A request naming another group than its key's.
	cacheGroupMismatchCode = "cache_group_mismatch"
)

// cacheGroupKey carries the request's group to the calls the gateway makes
// on the request's behalf (a fallback alias): they carry the context, not
// the client's header, and must stay in the client's group.
type cacheGroupKey struct{}

// cacheGroupOf is the group the request was admitted with, or "".
func cacheGroupOf(ctx context.Context) string {
	group, _ := ctx.Value(cacheGroupKey{}).(string)
	return group
}

// requestedCacheGroup reads the client's group: the header, else the body
// field cache.group. Only a string is a name; the body's cache object is
// left for the cache controls to read and remove.
func requestedCacheGroup(r *http.Request, body map[string]json.RawMessage) (string, bool) {
	if values := r.Header.Values(cacheGroupHeader); len(values) > 0 {
		// A repeated header is ambiguous: no value of it is the group.
		return values[0], len(values) == 1
	}
	raw, ok := body["cache"]
	if !ok {
		return "", true
	}
	var opts map[string]json.RawMessage
	if json.Unmarshal(raw, &opts) != nil || opts["group"] == nil {
		return "", true
	}
	var group string
	if json.Unmarshal(opts["group"], &group) != nil {
		return "", false
	}
	return group, true
}

// markCacheGroup decides the request's cache group and returns r carrying
// it. The key's group applies to every request of the key; a request may
// name the same one and is refused when it names another, so a key bound to
// one suite's recordings cannot be pointed at another's. With the flag off
// the header, the body field and the key's setting are not read at all. ok
// is false when the request was refused, with 400.
func (s *Server) markCacheGroup(w http.ResponseWriter, r *http.Request, k *config.Key, body map[string]json.RawMessage) (*http.Request, string, bool) {
	if !s.current(r).Features[cacheGroupsFlag] || k == nil || k.GuardrailCall {
		return r, "", true
	}
	if group := cacheGroupOf(r.Context()); group != "" {
		return r, group, true
	}
	group, readable := requestedCacheGroup(r, body)
	if !readable || group != "" && !config.ValidCacheGroup(group) {
		// gateway:problem-policy a client error in an optional control, refused before any cache lookup
		problem(w, 400, cacheGroupInvalidCode, "A cache group is "+config.CacheGroupRule+"; send one "+cacheGroupHeader+" header or the body field cache.group")
		return r, "", false
	}
	if k.CacheGroup != "" {
		if group != "" && group != k.CacheGroup {
			// gateway:problem-policy the key is bound to its own cache group; the refusal names no group
			problem(w, 400, cacheGroupMismatchCode, "This key has its own cache group; send that group or no "+cacheGroupHeader+" header")
			return r, "", false
		}
		group = k.CacheGroup
	}
	if group == "" {
		return r, "", true
	}
	return r.WithContext(context.WithValue(r.Context(), cacheGroupKey{}, group)), group, true
}

// cacheGroupTag names a team's group without its text: a digest, under the
// cache's own key, of the organization, the team and the group name. It is
// the part of the cache key a group adds, and what a purge by group finds a
// stored answer by. Two teams, or two organizations, that choose the same
// name never share a tag.
func cacheGroupTag(digestKey []byte, organization, team, group string) [32]byte {
	return semanticDigestWith(digestKey, []byte("chat-cache-group-v1"), []byte(organization), []byte(team), []byte(group))
}
