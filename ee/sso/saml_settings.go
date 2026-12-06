package sso

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

const samlPrefix = "/api/v1/admin/saml"

func (m *module) freshSAMLControl(ctx context.Context) (*config.Config, int64, int64, error) {
	if m.h.Store() == nil || m.h.IdentityRepository() == nil {
		return nil, 0, 0, errNoStorage
	}
	if e := m.h.RefreshControl(ctx); e != nil {
		return nil, 0, 0, e
	}
	c, version := m.h.ControlSnapshot()
	generation, currentVersion, e := m.h.Store().SAMLGeneration(ctx)
	if e != nil {
		return nil, 0, 0, e
	}
	if currentVersion != version {
		return nil, 0, 0, store.ErrConflict
	}
	return c, generation, version, nil
}

// samlControl returns the current configuration and SAML generation with one
// row read. It refreshes the full control snapshot only when this replica is
// behind the committed control version, so anonymous SAML endpoints cannot
// force a full refresh.
func (m *module) samlControl(ctx context.Context, backoff bool) (*config.Config, int64, error) {
	if m.h.Store() == nil || m.h.IdentityRepository() == nil {
		return nil, 0, errNoStorage
	}
	c, version, synced := m.h.SAMLControlSnapshot()
	generation, current, e := m.h.Store().SAMLGeneration(ctx)
	if e != nil {
		return nil, 0, e
	}
	// Until this instance has reconciled its YAML baseline, the generation may
	// still be bumped by that first sync; issuing a flow before it would be
	// revoked at once.
	if synced && current == version {
		return c, generation, nil
	}
	// Concurrent laggers share one refresh, and a failed refresh is not retried
	// for a second by start and metadata (backoff), so anonymous requests cannot
	// multiply full snapshot loads. Callbacks with a sealed flow cookie and signed
	// sessions skip it, so a legitimate login or session recovers as soon as the
	// snapshot does. A version race (ErrConflict) is normal and does not
	// arm the backoff.
	if backoff && time.Now().UnixNano() < m.st().samlRefreshRetryAt.Load() {
		return nil, 0, errSAMLRefreshBackoff
	}
	result := m.st().samlRefresh.DoChan("control", func() (any, error) {
		shared, stop := m.h.AdminStoreContext(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		c, generation, _, e := m.freshSAMLControl(shared)
		if e != nil {
			if !errors.Is(e, store.ErrConflict) {
				m.st().samlRefreshRetryAt.Store(time.Now().Add(time.Second).UnixNano())
			}
			return nil, e
		}
		return samlControlState{c, generation}, nil
	})
	select {
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	case r := <-result:
		if r.Err != nil {
			return nil, 0, r.Err
		}
		state := r.Val.(samlControlState)
		// A shared flight may have read the generation before this caller did;
		// never answer with state older than what the caller already observed.
		if state.generation < generation {
			return nil, 0, store.ErrConflict
		}
		return state.c, state.generation, nil
	}
}

type samlControlState struct {
	c          *config.Config
	generation int64
}

var errSAMLRefreshBackoff = errors.New("SAML control refresh recently failed; retry shortly")

func samlMetadataURL(p *config.SAMLSettings) any {
	if p == nil {
		return nil
	}
	u, e := url.Parse(p.ACSURL)
	if e != nil {
		return nil
	}
	u.Path = samlPrefix + "/metadata"
	return u.String()
}
func (m *module) samlSettingsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !m.h.RequireSession(w, r, write) {
		return false
	}
	if !m.h.Config(r).Features["saml_management"] {
		m.h.Problem(w, 404, "feature_disabled", "SAML management is disabled")
		return false
	}
	if m.h.Store() == nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	return true
}
func (m *module) samlSettings(w http.ResponseWriter, r *http.Request) {
	if !m.samlSettingsReady(w, r, false) {
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	c, _, version, e := m.freshSAMLControl(ctx)
	if e != nil {
		m.h.Fail(w, r, 503, "configuration_unavailable", "SAML configuration unavailable", e)
		return
	}
	if !c.Features["saml_management"] {
		m.h.Problem(w, 404, "feature_disabled", "SAML management is disabled")
		return
	}
	source := "default"
	if m.h.Base().Admin.SAML != nil {
		source = "yaml"
	}
	snapshot, e := m.h.Store().ControlSnapshot(ctx)
	if e != nil {
		m.h.Fail(w, r, 503, "configuration_unavailable", "SAML configuration unavailable", e)
		return
	}
	if snapshot.Version != version {
		m.h.Problem(w, 409, "version_conflict", "Configuration changed; reload")
		return
	}
	if snapshot.SAML != nil {
		source = "console"
	}
	var policy *config.SAMLSettings
	if c.Admin.SAML != nil {
		p := c.Admin.SAML.Effective()
		policy = &p
	}
	d := config.SAMLDefaults()
	m.h.AdminJSON(w, map[string]any{"version": version, "source": source, "saml": policy, "enabled": c.Features["saml_login"], "metadata_url": samlMetadataURL(policy), "defaults": map[string]any{"label": d.Label, "request_ttl": d.RequestTTL, "assertion_max_age": d.AssertionMaxAge, "clock_skew": d.ClockSkew, "max_response_bytes": d.MaxResponseBytes, "max_xml_tokens": d.MaxXMLTokens, "max_concurrent_callbacks": d.MaxConcurrentCallbacks}})
}
func (m *module) putSAMLSettings(w http.ResponseWriter, r *http.Request) {
	m.writeSAMLSettings(w, r, false)
}
func (m *module) deleteSAMLSettings(w http.ResponseWriter, r *http.Request) {
	m.writeSAMLSettings(w, r, true)
}
func (m *module) writeSAMLSettings(w http.ResponseWriter, r *http.Request, revert bool) {
	if !m.samlSettingsReady(w, r, true) {
		return
	}
	raw, ok := m.h.ReadAdminJSON(w, r, 128<<10)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	json.Unmarshal(raw, &fields)
	for k := range fields {
		if k != "version" && (revert || k != "saml") {
			m.h.Problem(w, 400, "invalid_saml_settings", "Only exact version and SAML fields are accepted")
			return
		}
	}
	var input struct {
		Version *int64               `json:"version"`
		SAML    *config.SAMLSettings `json:"saml"`
	}
	if !m.h.DecodeJSONBytes(w, raw, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 || !revert && input.SAML == nil {
		m.h.Problem(w, 400, "invalid_saml_settings", "Version and complete SAML trust required")
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	c, _, version, e := m.freshSAMLControl(ctx)
	if e != nil {
		m.h.Fail(w, r, 503, "configuration_unavailable", "SAML configuration unavailable", e)
		return
	}
	if !c.Features["saml_management"] {
		m.h.Problem(w, 404, "feature_disabled", "SAML management is disabled")
		return
	}
	if version != *input.Version {
		m.h.Problem(w, 409, "version_conflict", "Configuration changed; reload")
		return
	}
	candidate, e := m.h.CloneConfig(c)
	if e != nil {
		m.h.Fail(w, r, 500, "internal_error", "Cannot copy configuration", e)
		return
	}
	candidate.Admin.SAML = config.CloneSAML(input.SAML)
	if revert {
		candidate.Admin.SAML = config.CloneSAML(m.h.Base().Admin.SAML)
	}
	if e = candidate.ValidateCandidate(); e != nil {
		m.h.Problem(w, 400, "invalid_saml_settings", "SAML trust is outside the supported profile")
		return
	}
	if candidate.Admin.SAML != nil {
		for _, userID := range candidate.Admin.SAML.SubjectUsers {
			if _, e = m.h.IdentityRepository().GetActiveConsoleUser(ctx, userID); e != nil {
				if errors.Is(e, store.ErrIdentityNotFound) {
					m.h.Problem(w, 400, "invalid_saml_settings", "Map only existing active local users")
				} else {
					m.h.Fail(w, r, 503, "storage_unavailable", "Local users unavailable", e)
				}
				return
			}
		}
	}
	actor, _, _ := m.h.Session(r)
	_, e = m.h.Store().SetSAMLSettings(store.WithAuditActor(ctx, actor), input.SAML, *input.Version, m.h.RequestID(r))
	switch {
	case errors.Is(e, store.ErrConflict):
		m.h.Problem(w, 409, "version_conflict", "Configuration changed; reload")
		return
	case errors.Is(e, store.ErrSAMLSettingsNotFound):
		m.h.Problem(w, 404, "not_found", "No SAML override exists")
		return
	case e != nil:
		m.h.Fail(w, r, 503, "storage_unavailable", "SAML settings could not be saved", e)
		return
	}
	if e = m.h.RefreshControl(ctx); e != nil {
		m.h.Fail(w, r, 503, "configuration_sync_pending", "SAML settings committed; refresh before retrying", e)
		return
	}
	w.WriteHeader(204)
}
