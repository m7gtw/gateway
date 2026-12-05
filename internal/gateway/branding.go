package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// brandingView is safe to show before login: presentation only, no
// inventory, identity or configuration source details.
func brandingView(b config.Branding) config.Branding {
	b.Source = ""
	return b
}

func brandingSource(c *config.Config) string {
	switch {
	case c.Branding.Source == "console":
		return "console"
	case c.Branding.IsZero():
		return "default"
	}
	return "yaml"
}

// publicBranding lets the login screen render the configured name before a
// session exists. It is disabled with the flag and never needs a session.
func (s *Server) publicBranding(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	if !c.Features["ui"] {
		problem(w, 404, "feature_disabled", "Console branding is disabled")
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	// The console asks before login, when it cannot know the flag. With
	// console_branding off the answer is the default presentation (an empty
	// product_name), not a 404 that every browser prints as a failed request
	// on each first load.
	if !c.Features["console_branding"] {
		corekit.WriteJSON(w, 200, config.Branding{})
		return
	}
	corekit.WriteJSON(w, 200, brandingView(c.Branding))
}

func (s *Server) brandingReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	c := s.current(r)
	if !c.Features["console_branding"] || !c.Features["branding_management"] {
		problem(w, 404, "feature_disabled", "Branding management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return false
	}
	return true
}

func (s *Server) adminBranding(w http.ResponseWriter, r *http.Request) {
	if !s.brandingReady(w, r, false) {
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	corekit.WriteJSON(w, 200, map[string]any{"version": version, "branding": brandingView(c.Branding), "source": brandingSource(c), "declared": !s.base.Branding.IsZero(), "logo_max_bytes": config.BrandingLogoMaxBytes})
}

var brandingFields = map[string]map[string]bool{"version": nil, "branding": {"product_name": true, "accent_color": true, "logo_data_uri": true, "support_url": true}}

func (s *Server) putBranding(w http.ResponseWriter, r *http.Request) {
	if !s.brandingReady(w, r, true) {
		return
	}
	var input struct {
		Version  *int64          `json:"version"`
		Branding config.Branding `json:"branding"`
	}
	// The logo travels inline as base64, so the body limit is above 64 KiB.
	if !decodeCanonicalLimit(w, r, &input, brandingFields, 96<<10) {
		return
	}
	if input.Version == nil {
		problem(w, 400, "invalid_version", "Version is required")
		return
	}
	if input.Branding.IsZero() {
		problem(w, 422, "invalid_branding", "Use DELETE to return to the declared or default branding")
		return
	}
	input.Branding.Source = ""
	if err := input.Branding.Validate(); err != nil {
		problem(w, 422, "invalid_branding", err.Error())
		return
	}
	s.saveBranding(w, r, &input.Branding, *input.Version)
}

func (s *Server) deleteBranding(w http.ResponseWriter, r *http.Request) {
	if !s.brandingReady(w, r, true) {
		return
	}
	var input struct {
		Version *int64 `json:"version"`
	}
	if !decodeCanonical(w, r, &input, map[string]map[string]bool{"version": nil}) {
		return
	}
	if input.Version == nil {
		problem(w, 400, "invalid_version", "Version is required")
		return
	}
	s.saveBranding(w, r, nil, *input.Version)
}

func (s *Server) saveBranding(w http.ResponseWriter, r *http.Request, b *config.Branding, expected int64) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	version, err := s.store.SetBranding(ctx, b, expected, requestIDOf(r))
	switch {
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	case errors.Is(err, store.ErrBrandingNotFound):
		problem(w, 404, "branding_override_not_found", "No console branding override to remove")
		return
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Branding could not be saved", err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	c := s.config.Load()
	corekit.WriteJSON(w, 200, map[string]any{"version": version, "branding": brandingView(c.Branding), "source": brandingSource(c)})
}
