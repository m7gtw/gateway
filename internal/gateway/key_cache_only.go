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

// A key's cache-only setting (cache_only_requests): GET and PUT
// /api/v1/admin/keys/{id}/cache-only. The setting is read only while the
// flag is on; it can be stored either way, so a stored value survives the
// flag being turned off and on again. A YAML key's value is read here and
// changed in the YAML. Team administrators see and change only keys of the
// teams they administer, as for the key's other policies.
type keyCacheOnlyView struct {
	ID        string `json:"id"`
	Source    string `json:"source"`
	CacheOnly bool   `json:"cache_only"`
	Version   int64  `json:"version"`
	// Enabled says whether the setting is read (cache_only_requests on).
	Enabled bool `json:"enabled"`
}

func newKeyCacheOnlyView(c *config.Config, id, source string, value bool, version int64) keyCacheOnlyView {
	return keyCacheOnlyView{ID: id, Source: source, CacheOnly: value, Version: version, Enabled: c.Features[cacheOnlyFlag]}
}

func (s *Server) getKeyCacheOnly(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", false) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Key cache-only setting accepts no query parameters")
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
		corekit.WriteJSON(w, 200, newKeyCacheOnlyView(s.current(r), k.ID, "yaml", k.CacheOnly, 0))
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
		s.fail(w, r, 503, "storage_unavailable", "Key cache-only setting unavailable", err)
		return
	}
	corekit.WriteJSON(w, 200, newKeyCacheOnlyView(s.current(r), k.ID, k.Source, k.CacheOnly, k.CacheOnlyVersion))
}

// decodeKeyCacheOnly reads {"cache_only": true|false, "version": n},
// nothing else.
func decodeKeyCacheOnly(raw []byte) (bool, int64, error) {
	fields, err := strictManagedCacheFields(raw)
	if err != nil || len(fields) != 2 || fields["version"] == nil || fields["cache_only"] == nil {
		return false, 0, errors.New("expected current version and a value")
	}
	var version int64
	if bytes.HasPrefix(bytes.TrimSpace(fields["version"]), []byte("-")) || json.Unmarshal(fields["version"], &version) != nil || version < 0 {
		return false, 0, errors.New("invalid version")
	}
	// Only the two JSON booleans: a string or a number is not a choice.
	switch string(bytes.TrimSpace(fields["cache_only"])) {
	case "true":
		return true, version, nil
	case "false":
		return false, version, nil
	}
	return false, 0, errors.New("invalid value")
}

func (s *Server) putKeyCacheOnly(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", true) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Key cache-only setting accepts no query parameters")
		return
	}
	id := r.PathValue("id")
	session, ok := s.readSession(r)
	if !ok {
		s.refuseSession(w, r, "Administrative session required")
		return
	}
	if session.Role != "admin" && session.Role != "team_admin" {
		problem(w, 403, "forbidden", "Key cache-only changes require an administrator")
		return
	}
	for _, k := range s.current(r).Keys {
		if k.ID == id {
			if corekit.ScopedConsoleRole(session.Role) && !slices.Contains(session.TeamIDs, k.Team) {
				problem(w, 404, "key_not_found", "Key not found")
				return
			}
			problem(w, 409, "yaml_owned", "A declared key's cache_only must be changed in YAML")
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
	value, version, err := decodeKeyCacheOnly(raw)
	if err != nil {
		problem(w, 400, "invalid_cache_only", "Send the current version and cache_only true or false")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	k, err := s.store.SetManagedKeyCacheOnly(ctx, id, value, version, requestIDOf(r), session.UserID)
	// Cached lookups carry the key's previous value; drop them here, and
	// other replicas follow within the key cache's lifetime.
	s.forgetUnknownKeys()
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "key_not_found", "Key not found")
	case errors.Is(err, store.ErrTeamForbidden):
		problem(w, 403, "forbidden", "Key cache-only changes require current team administration")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Key cache-only setting changed; reload before saving")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Key cache-only setting could not be saved", err)
	default:
		corekit.WriteJSON(w, 200, newKeyCacheOnlyView(s.current(r), k.ID, k.Source, k.CacheOnly, k.CacheOnlyVersion))
	}
}
