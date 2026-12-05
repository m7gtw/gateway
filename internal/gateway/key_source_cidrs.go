package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

type keySourceCIDRsView struct {
	ID                 string   `json:"id"`
	Source             string   `json:"source"`
	AllowedSourceCIDRs []string `json:"allowed_source_cidrs"`
	Version            int64    `json:"version"`
	Enabled            bool     `json:"enabled"`
}

func keySourceView(c *config.Config, k store.ManagedKey) keySourceCIDRsView {
	return keySourceCIDRsView{ID: k.ID, Source: k.Source, AllowedSourceCIDRs: append([]string{}, k.AllowedSourceCIDRs...), Version: k.SourceCIDRVersion, Enabled: c.Features["source_ip_controls"]}
}

func (s *Server) getKeySourceCIDRs(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", false) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Source policy accepts no query parameters")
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
		corekit.WriteJSON(w, 200, keySourceView(s.current(r), store.ManagedKey{ID: k.ID, Source: "yaml", AllowedSourceCIDRs: k.AllowedSourceCIDRs}))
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
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	k, err := s.store.ManagedKeySourceCIDRs(ctx, id, scope)
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "key_not_found", "Key not found")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Key source policy unavailable", err)
		return
	}
	corekit.WriteJSON(w, 200, keySourceView(s.current(r), k))
}

func decodeKeySourceCIDRs(raw []byte) ([]string, int64, error) {
	fields, err := strictManagedCacheFields(raw)
	if err != nil || len(fields) != 2 || fields["version"] == nil || fields["allowed_source_cidrs"] == nil {
		return nil, 0, errors.New("expected current version and complete source CIDRs")
	}
	var version int64
	if bytes.HasPrefix(bytes.TrimSpace(fields["version"]), []byte("-")) || json.Unmarshal(fields["version"], &version) != nil || bytes.Equal(bytes.TrimSpace(fields["version"]), []byte("null")) || version < 0 {
		return nil, 0, errors.New("invalid key source version")
	}
	values, err := decodeSourceCIDRArray(fields["allowed_source_cidrs"])
	return values, version, err
}

func decodeSourceCIDRArray(raw []byte) ([]string, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, errors.New("source CIDRs require an array")
	}
	var values []string
	if json.Unmarshal(raw, &values) != nil {
		return nil, errors.New("source CIDRs require string entries")
	}
	return config.NormalizeSourceCIDRs(values)
}

func (s *Server) putKeySourceCIDRs(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", true) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Source policy accepts no query parameters")
		return
	}
	id := r.PathValue("id")
	session, ok := s.readSession(r)
	if !ok {
		problem(w, 401, "unauthorized", "Administrative session required")
		return
	}
	if session.Role != "admin" && session.Role != "team_admin" {
		problem(w, 403, "forbidden", "Key source changes require an administrator")
		return
	}
	for _, k := range s.current(r).Keys {
		if k.ID == id {
			if corekit.ScopedConsoleRole(session.Role) && !slices.Contains(session.TeamIDs, k.Team) {
				problem(w, 404, "key_not_found", "Key not found")
				return
			}
			problem(w, 409, "yaml_owned", "Declared key source policy must be changed in YAML")
			return
		}
	}
	if !corekit.SafeIdentityID.MatchString(id) {
		problem(w, 400, "invalid_key", "Invalid key ID")
		return
	}
	raw, ok := readAdminJSONObject(w, r, 16<<10)
	if !ok {
		return
	}
	values, version, err := decodeKeySourceCIDRs(raw)
	if err != nil {
		problem(w, 400, "invalid_source_cidrs", "Send a current version and up to 64 valid unique CIDRs")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	k, err := s.store.SetManagedKeySourceCIDRs(ctx, id, values, version, requestIDOf(r), session.UserID)
	// A response timeout can follow a committed tightening. Fence all local fills.
	s.forgetUnknownKeys()
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "key_not_found", "Key not found")
	case errors.Is(err, store.ErrTeamForbidden):
		problem(w, 403, "forbidden", "Key source changes require current team administration")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Key source policy changed; reload before saving")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Key source policy could not be saved", err)
	default:
		corekit.WriteJSON(w, 200, keySourceView(s.current(r), k))
	}
}
