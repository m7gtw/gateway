package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The stream clocks are read from the configuration snapshot when each
// stream starts, so an override applies to the streams that start after
// it and never changes one already open (ADR D7: runtime where safe).
func (s *Server) streamClocksReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["stream_timeout_management"] {
		problem(w, 404, "feature_disabled", "Stream timeout management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

func (s *Server) getStreamClocks(w http.ResponseWriter, r *http.Request) {
	if !s.streamClocksReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	clocks, sources := c.StreamClocks(nil), c.StreamClockSources()
	w.Header().Set("Content-Type", "application/json")
	view := map[string]any{
		"version":  version,
		"override": c.StreamClocksOverride,
		"effective": map[string]string{
			"first_byte": clocks.FirstByte.String(), "idle": clocks.Idle.String(),
			"max_duration": clocks.MaxDuration.String(), "write_stall": clocks.WriteStall.String(),
		},
		"sources": map[string]string{"first_byte": sources[0], "idle": sources[1], "max_duration": sources[2], "write_stall": sources[3]},
	}
	if c.Features["boot_settings_view"] {
		view["defaults"] = config.StreamClockDefaults()
	}
	_ = json.NewEncoder(w).Encode(view)
}

func (s *Server) putStreamClocks(w http.ResponseWriter, r *http.Request) {
	s.writeStreamClocks(w, r, false)
}

func (s *Server) revertStreamClocks(w http.ResponseWriter, r *http.Request) {
	s.writeStreamClocks(w, r, true)
}

func (s *Server) writeStreamClocks(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.streamClocksReady(w, r, true) {
		return
	}
	var input struct {
		Version        *int64                 `json:"version"`
		StreamTimeouts *config.StreamTimeouts `json:"stream_timeouts"`
	}
	raw, ok := readAdminJSONObject(w, r, 4096)
	if !ok {
		return
	}
	// encoding/json otherwise accepts case-fold aliases for struct fields.
	// Keep the shared duplicate/UTF-8/size checks before exact root names;
	// DELETE accepts only version, even when an extra clock block is null.
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for key := range fields {
		if key != "version" && (revert || key != "stream_timeouts") {
			problem(w, 400, "invalid_stream_timeouts", "Stream timeout fields must use exact canonical names for this mutation")
			return
		}
	}
	if !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 || revert && input.StreamTimeouts != nil || !revert && input.StreamTimeouts == nil {
		problem(w, 400, "invalid_stream_timeouts", "Version required; PUT requires stream_timeouts, DELETE accepts version only")
		return
	}

	if !revert {
		if err := config.ValidateStreamClockOverride(input.StreamTimeouts); err != nil {
			problem(w, 400, "invalid_stream_timeouts", err.Error())
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	base, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	if version != *input.Version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	candidate, err := cloneConfig(base)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	candidate.Network = s.base.Network
	if !revert {
		applyStreamClockOverride(candidate, input.StreamTimeouts)
	}
	if err = candidate.Validate(); err != nil {
		problem(w, 400, "invalid_stream_timeouts", "The stream clocks are not valid within the configuration")
		return
	}
	actor, _ := s.readSession(r)
	_, err = s.store.SetStreamClocks(store.WithAuditActor(ctx, actor.UserID), input.StreamTimeouts, *input.Version, telemetry.FromContext(r.Context()).RequestID)
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrStreamClocksNotFound) {
		problem(w, 404, "not_found", "No stream clock override exists")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration update unavailable", err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_sync_pending", "Update committed; refresh configuration before retrying", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// applyStreamClockOverride puts the console's clocks over the network
// block's, field by field: an empty field keeps the YAML value.
func applyStreamClockOverride(c *config.Config, o *config.StreamTimeouts) {
	set := func(dst *string, v string) {
		if v != "" {
			*dst = v
		}
	}
	set(&c.Network.StreamFirstByteTimeout, o.FirstByte)
	set(&c.Network.StreamIdleTimeout, o.Idle)
	set(&c.Network.StreamMaxDuration, o.MaxDuration)
	set(&c.Network.ClientWriteStallTimeout, o.WriteStall)
	c.StreamClocksOverride = o
}
