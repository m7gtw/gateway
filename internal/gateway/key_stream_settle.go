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

// A key's settle-on-disconnect override (stream_settle_overrides):
// GET and PUT /api/v1/admin/keys/{id}/stream-settle. The override is read
// only while the flag is on; it can be stored either way, so a stored value
// survives the flag being turned off and on again. A YAML key's value is
// read here and changed in the YAML. Team administrators see and change
// only keys of the teams they administer, as for the key's other policies.
type keyStreamSettleView struct {
	ID                       string `json:"id"`
	Source                   string `json:"source"`
	StreamSettleOnDisconnect string `json:"stream_settle_on_disconnect"`
	Version                  int64  `json:"version"`
	// Enabled says whether overrides are read (stream_settle_overrides and
	// stream_usage on); Global is the global flag an inherit value follows.
	Enabled bool `json:"enabled"`
	Global  bool `json:"global"`
}

func newKeyStreamSettleView(c *config.Config, id, source, value string, version int64) keyStreamSettleView {
	if value == "" {
		value = config.StreamSettleInherit
	}
	return keyStreamSettleView{ID: id, Source: source, StreamSettleOnDisconnect: value, Version: version, Enabled: c.Features[config.StreamSettleOverridesFlag] && c.Features["stream_usage"], Global: c.Features[streamSettleOnDisconnectFlag] && c.Features["stream_usage"]}
}

func (s *Server) getKeyStreamSettle(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", false) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Stream settle override accepts no query parameters")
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
		corekit.WriteJSON(w, 200, newKeyStreamSettleView(s.current(r), k.ID, "yaml", k.StreamSettleOnDisconnect, 0))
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
	k, err := s.store.ManagedKeyStreamSettle(ctx, id, scope)
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "key_not_found", "Key not found")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Key stream settle override unavailable", err)
		return
	}
	corekit.WriteJSON(w, 200, newKeyStreamSettleView(s.current(r), k.ID, k.Source, k.StreamSettleOnDisconnect, k.StreamSettleVersion))
}

// decodeKeyStreamSettle reads {"stream_settle_on_disconnect": inherit|on|off,
// "version": n}, nothing else.
func decodeKeyStreamSettle(raw []byte) (string, int64, error) {
	fields, err := strictManagedCacheFields(raw)
	if err != nil || len(fields) != 2 || fields["version"] == nil || fields["stream_settle_on_disconnect"] == nil {
		return "", 0, errors.New("expected current version and a value")
	}
	var version int64
	if bytes.HasPrefix(bytes.TrimSpace(fields["version"]), []byte("-")) || json.Unmarshal(fields["version"], &version) != nil || bytes.Equal(bytes.TrimSpace(fields["version"]), []byte("null")) || version < 0 {
		return "", 0, errors.New("invalid version")
	}
	var value string
	if json.Unmarshal(fields["stream_settle_on_disconnect"], &value) != nil || value == "" || !config.ValidStreamSettle(value) {
		return "", 0, errors.New("invalid value")
	}
	return value, version, nil
}

func (s *Server) putKeyStreamSettle(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", true) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Stream settle override accepts no query parameters")
		return
	}
	id := r.PathValue("id")
	session, ok := s.readSession(r)
	if !ok {
		problem(w, 401, "unauthorized", "Administrative session required")
		return
	}
	if session.Role != "admin" && session.Role != "team_admin" {
		problem(w, 403, "forbidden", "Key stream settle changes require an administrator")
		return
	}
	for _, k := range s.current(r).Keys {
		if k.ID == id {
			if corekit.ScopedConsoleRole(session.Role) && !slices.Contains(session.TeamIDs, k.Team) {
				problem(w, 404, "key_not_found", "Key not found")
				return
			}
			problem(w, 409, "yaml_owned", "A declared key's stream settle override must be changed in YAML")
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
	value, version, err := decodeKeyStreamSettle(raw)
	if err != nil {
		problem(w, 400, "invalid_stream_settle", "Send the current version and stream_settle_on_disconnect inherit, on or off")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	k, err := s.store.SetManagedKeyStreamSettle(ctx, id, value, version, requestIDOf(r), session.UserID)
	// Cached lookups carry the key's previous value; drop them here, and
	// other replicas follow within the key cache's lifetime.
	s.forgetUnknownKeys()
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "key_not_found", "Key not found")
	case errors.Is(err, store.ErrTeamForbidden):
		problem(w, 403, "forbidden", "Key stream settle changes require current team administration")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Key stream settle override changed; reload before saving")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Key stream settle override could not be saved", err)
	default:
		corekit.WriteJSON(w, 200, newKeyStreamSettleView(s.current(r), k.ID, k.Source, k.StreamSettleOnDisconnect, k.StreamSettleVersion))
	}
}
