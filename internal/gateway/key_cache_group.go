package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// A key's cache group (cache_groups): GET and PUT
// /api/v1/admin/keys/{id}/cache-group. The group is read only while the
// flag is on; it can be stored either way, so a stored value survives the
// flag being turned off and on again. A YAML key's value is read here and
// changed in the YAML. Team administrators see and change only keys of the
// teams they administer, as for the key's other policies.
type keyCacheGroupView struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	// CacheGroup is empty when the key has no group of its own.
	CacheGroup string `json:"cache_group"`
	Version    int64  `json:"version"`
	// Enabled says whether the setting is read (cache_groups on).
	Enabled bool `json:"enabled"`
}

func newKeyCacheGroupView(c *config.Config, id, source, group string, version int64) keyCacheGroupView {
	return keyCacheGroupView{ID: id, Source: source, CacheGroup: group, Version: version, Enabled: c.Features[cacheGroupsFlag]}
}

func (s *Server) getKeyCacheGroup(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", false) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Key cache group accepts no query parameters")
		return
	}
	id := r.PathValue("id")
	session, _ := s.readSession(r)
	for _, k := range s.current(r).Keys {
		if k.ID != id {
			continue
		}
		if corekit.ScopedConsoleRole(session.Role) && !slices.Contains(session.TeamIDs, k.Team) {
			problem(w, 404, "key_not_found", "Key not found")
			return
		}
		corekit.WriteJSON(w, 200, newKeyCacheGroupView(s.current(r), k.ID, "yaml", k.CacheGroup, 0))
		return
	}
	if !corekit.SafeIdentityID.MatchString(id) {
		problem(w, 400, "invalid_key", "Invalid key ID")
		return
	}
	var scope []string
	if corekit.ScopedConsoleRole(session.Role) {
		scope = append([]string{}, session.TeamIDs...)
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	// The one scoped read of a managed key the key's policies share.
	k, err := s.store.ManagedKeySourceCIDRs(ctx, id, scope)
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "key_not_found", "Key not found")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Key cache group unavailable", err)
		return
	}
	corekit.WriteJSON(w, 200, newKeyCacheGroupView(s.current(r), k.ID, k.Source, k.CacheGroup, k.CacheGroupVersion))
}

// decodeKeyCacheGroup reads {"cache_group": "<name>", "version": n},
// nothing else. An empty name removes the key's group.
func decodeKeyCacheGroup(raw []byte) (string, int64, error) {
	fields, err := strictManagedCacheFields(raw)
	if err != nil || len(fields) != 2 || fields["version"] == nil || fields["cache_group"] == nil {
		return "", 0, errors.New("expected current version and a value")
	}
	var version int64
	if bytes.HasPrefix(bytes.TrimSpace(fields["version"]), []byte("-")) || json.Unmarshal(fields["version"], &version) != nil || version < 0 {
		return "", 0, errors.New("invalid version")
	}
	// Only a JSON string: null or a number is not a name.
	var group string
	if !bytes.HasPrefix(bytes.TrimSpace(fields["cache_group"]), []byte(`"`)) || json.Unmarshal(fields["cache_group"], &group) != nil || group != "" && !config.ValidCacheGroup(group) {
		return "", 0, errors.New("invalid value")
	}
	return group, version, nil
}

func (s *Server) putKeyCacheGroup(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", true) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Key cache group accepts no query parameters")
		return
	}
	id := r.PathValue("id")
	session, ok := s.readSession(r)
	if !ok {
		s.refuseSession(w, r, "Administrative session required")
		return
	}
	if session.Role != "admin" && session.Role != "team_admin" {
		problem(w, 403, "forbidden", "Key cache group changes require an administrator")
		return
	}
	for _, k := range s.current(r).Keys {
		if k.ID == id {
			if corekit.ScopedConsoleRole(session.Role) && !slices.Contains(session.TeamIDs, k.Team) {
				problem(w, 404, "key_not_found", "Key not found")
				return
			}
			problem(w, 409, "yaml_owned", "A declared key's cache_group must be changed in YAML")
			return
		}
	}
	if !corekit.SafeIdentityID.MatchString(id) {
		problem(w, 400, "invalid_key", "Invalid key ID")
		return
	}
	raw, ok := readAdminJSONObject(w, r, 4<<10)
	if !ok {
		return
	}
	group, version, err := decodeKeyCacheGroup(raw)
	if err != nil {
		problem(w, 400, cacheGroupInvalidCode, "Send the current version and cache_group: "+config.CacheGroupRule+", or empty for none")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	k, err := s.store.SetManagedKeyCacheGroup(ctx, id, group, version, requestIDOf(r), session.UserID)
	// Cached lookups carry the key's previous value; drop them here, and
	// other replicas follow within the key cache's lifetime.
	s.forgetUnknownKeys()
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "key_not_found", "Key not found")
	case errors.Is(err, store.ErrTeamForbidden):
		problem(w, 403, "forbidden", "Key cache group changes require current team administration")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Key cache group changed; reload before saving")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Key cache group could not be saved", err)
	default:
		corekit.WriteJSON(w, 200, newKeyCacheGroupView(s.current(r), k.ID, k.Source, k.CacheGroup, k.CacheGroupVersion))
	}
}
