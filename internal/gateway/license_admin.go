package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/license"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"time"
)

const licenseAAD = "enterprise-license:v1"

func (s *Server) licenseReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	session, ok := s.readSession(r)
	if !ok || session.Role != "admin" {
		problem(w, 403, "role_forbidden", "Global administrator required")
		return false
	}
	c := s.current(r)
	if !c.Features["enterprise_license"] || !c.Features["license_management"] {
		problem(w, 404, "feature_disabled", "License management disabled")
		return false
	}
	if write && s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "License storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}
func (s *Server) getLicense(w http.ResponseWriter, r *http.Request) {
	if !s.licenseReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if s.store != nil {
		if e := s.RefreshControl(ctx); e != nil {
			s.fail(w, r, 503, "configuration_unavailable", "License refresh unavailable", e)
			return
		}
	}
	s.controlMu.Lock()
	c, v := s.config.Load(), s.version.Load()
	view := c.LicenseView(time.Now())
	s.controlMu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"version": v, "license": view})
}
func (s *Server) putLicense(w http.ResponseWriter, r *http.Request)    { s.changeLicense(w, r, false) }
func (s *Server) revertLicense(w http.ResponseWriter, r *http.Request) { s.changeLicense(w, r, true) }
func (s *Server) changeLicense(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.licenseReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 16<<10)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return
	}
	for k := range fields {
		if k != "version" && (!revert && k != "key" || revert) {
			problem(w, 400, "invalid_license", "Only canonical version and key fields are accepted")
			return
		}
	}
	var input struct {
		Version *int64  `json:"version"`
		Key     *string `json:"key"`
	}
	if json.Unmarshal(raw, &input) != nil || input.Version == nil || *input.Version < 0 || (!revert && input.Key == nil) {
		problem(w, 400, "invalid_license", "Nonnegative version and activation key required")
		return
	}
	var cipher *[]byte
	var claims license.Claims
	if !revert {
		var e error
		claims, e = license.Current(*input.Key, time.Now())
		if e != nil {
			problem(w, 422, "invalid_license", "License signature or activation period is invalid")
			return
		}
		if claims.Kind == "trial" && !s.current(r).Features["enterprise_trial"] {
			problem(w, 422, "trial_disabled", "Trial activation requires enterprise_trial")
			return
		}
		encoded, e := encryptProviderSecret(s.base, licenseAAD, *input.Key)
		if e != nil {
			s.fail(w, r, 503, "encryption_unavailable", "License encryption unavailable", e)
			return
		}
		cipher = &encoded
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	actor, _ := s.readSession(r)
	var version int64
	var e error
	if claims.Kind == "trial" {
		version, e = s.store.SetTrialLicense(store.WithAuditActor(ctx, actor.UserID), cipher, *input.Version, requestIDOf(r), claims, license.Fingerprint(*input.Key))
	} else {
		version, e = s.store.SetLicense(store.WithAuditActor(ctx, actor.UserID), cipher, *input.Version, requestIDOf(r))
	}
	if errors.Is(e, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before retrying")
		return
	}
	if errors.Is(e, store.ErrLicenseNotFound) {
		problem(w, 404, "override_not_found", "No managed license override")
		return
	}
	if errors.Is(e, license.ErrInvalid) {
		problem(w, 422, "invalid_license", "Trial identity or activation period is invalid")
		return
	}
	if e != nil {
		s.fail(w, r, 503, "storage_unavailable", "License activation unavailable", e)
		return
	}
	if e = s.RefreshControl(ctx); e != nil {
		s.fail(w, r, 503, "configuration_unavailable", "License saved; refresh unavailable", e)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"version": version, "license": s.config.Load().LicenseView(time.Now())})
}
func applyLicenseOverride(c *config.Config, cipher *[]byte, base *config.Config) error {
	if cipher == nil {
		return nil
	}
	token, e := decryptProviderSecret(base, licenseAAD, *cipher)
	if e != nil {
		return errors.New("stored license cannot be decrypted")
	}
	if _, e = license.Verify(token); e != nil {
		return license.ErrInvalid
	}
	c.License = config.LicenseConfig{Key: token, Source: "console"}
	return nil
}

func (s *Server) captureTrial(ctx context.Context, c *config.Config) error {
	if !c.Features["enterprise_license"] || !c.Features["enterprise_trial"] || c.License.Token() == "" {
		return nil
	}
	claims, err := license.Verify(c.License.Token())
	if err != nil {
		return err
	}
	if claims.Kind != "trial" {
		return nil
	}
	if s.store == nil {
		return errors.New("trial activation storage unavailable")
	}
	state, err := s.store.ObserveTrial(ctx, claims, license.Fingerprint(c.License.Token()), requestIDFrom(ctx))
	if err != nil {
		return err
	}
	c.License.Trial = state
	return nil
}
