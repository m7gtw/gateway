package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
)

// upstreamAuth keeps one token source per provider and auth configuration,
// so a refresh is shared by every request to that provider and a changed
// configuration starts a fresh source.
//
// A changed configuration leaves the old source behind, and guardrail
// connections build providers that are not in the configuration at all, so
// the map cannot be reconciled against the snapshot. It is bounded instead:
// a source unused for upstreamAuthIdle goes away when the next one is
// created, and past upstreamAuthMax sources the least recently used one is
// dropped. An evicted source that is needed again costs one token fetch.
type upstreamAuth struct {
	mu      sync.Mutex
	sources map[string]*upstreamAuthSource
	env     cloudauth.Env
	now     func() time.Time
}

type upstreamAuthSource struct {
	src  any
	used time.Time
}

const (
	upstreamAuthIdle = time.Hour
	upstreamAuthMax  = 256
)

func (a *upstreamAuth) source(p *config.Provider) any {
	key := p.ID + "\x00" + p.AuthType()
	if p.Auth != nil {
		key += "\x00" + p.Auth.Credential + "\x00" + p.Auth.Scope + "\x00" + p.Auth.Region + "\x00" + p.Auth.Profile + "\x00" + p.Auth.Compartment + "\x00" + p.Auth.TokenURL + "\x00" + p.Auth.ClientID
	}
	// A token minted from a static secret (ibm_iam, oauth_client_credentials)
	// belongs to that secret: a rotated one starts a fresh source.
	secret := ""
	if p.AuthType() == "ibm_iam" || p.AuthType() == "oauth_client_credentials" {
		secret = p.APIKey
		if secret == "" {
			secret = config.Secret(p.APIKeyEnv)
		}
		sum := sha256.Sum256([]byte(secret))
		key += "\x00" + hex.EncodeToString(sum[:])
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if a.now != nil {
		now = a.now()
	}
	if a.sources == nil {
		a.sources = map[string]*upstreamAuthSource{}
	}
	if entry, ok := a.sources[key]; ok {
		entry.used = now
		return entry.src
	}
	a.pruneLocked(now)
	var src any
	switch p.AuthType() {
	case "azure_entra":
		src = cloudauth.NewAzure(p.Auth.Credential, p.Auth.Scope, a.env)
	case "gcp_adc":
		src = cloudauth.NewGoogle(p.Auth.Scope, a.env)
	case "aws_sigv4":
		src = cloudauth.NewAWS(p.Auth.Credential, p.Auth.Region, p.Auth.Profile, a.env)
	case "oci_api_key":
		src = cloudauth.NewOCI(p.Auth.Profile, a.env)
	case "ibm_iam":
		src = cloudauth.NewIBMIAM(func() string { return secret }, a.env)
	case "oauth_client_credentials":
		src = cloudauth.NewClientCredentials(p.Auth.TokenURL, p.Auth.ClientID, func() string { return secret }, a.env)
	}
	a.sources[key] = &upstreamAuthSource{src: src, used: now}
	return src
}

// pruneLocked drops idle sources and, at the bound, the least recently used
// one, so the source about to be created fits. It runs only when a source is
// created, which is rare: every request after the first is a lookup.
func (a *upstreamAuth) pruneLocked(now time.Time) {
	for key, entry := range a.sources {
		if now.Sub(entry.used) >= upstreamAuthIdle {
			delete(a.sources, key)
		}
	}
	for len(a.sources) >= upstreamAuthMax {
		oldest, at := "", now
		for key, entry := range a.sources {
			if oldest == "" || entry.used.Before(at) {
				oldest, at = key, entry.used
			}
		}
		delete(a.sources, oldest)
	}
}

// replicateMaxWait is the longest Prefer: wait Replicate accepts, in seconds.
const replicateMaxWait = 60

// replicateWait is the Prefer: wait, in seconds, that still fits inside the
// upstream response header timeout. Replicate holds the headers until the
// prediction finishes or the wait ends; a wait longer than the timeout (60s
// against the 30s default) turned every slow image into a transport error
// after Replicate had accepted, and billed, the prediction. A margin is left
// for the network. Zero means no wait fits: Replicate then answers at once
// with the prediction still running, which is reported as not ready.
func (s *Server) replicateWait() int {
	timeout := 30 * time.Second
	if s.base != nil {
		timeout = s.base.Network.HeaderTimeout()
	}
	margin := min(5*time.Second, timeout/4)
	return min(replicateMaxWait, int((timeout-margin)/time.Second))
}

// errProviderAuth marks a failure to obtain the provider credential, so the
// caller reports it as such instead of as a network error.
var errProviderAuth = errors.New("provider credential unavailable")

// authorizeUpstream sets the provider credential on req. payload is the final
// body: SigV4 signs its hash, so it must not change afterwards.
func (s *Server) authorizeUpstream(ctx context.Context, req *http.Request, p *config.Provider, payload []byte) error {
	// Direct callers use a stable primary. A forward attempt passes an already
	// captured scalar handle, so its secret is never resolved a second time.
	captured, credentialErr := primaryCredentialProvider(p)
	if credentialErr != nil {
		return credentialErr
	}
	p = captured

	if s.sourceIP != nil && s.sourceIP.enabled && p.AuthType() == "header" && p.Auth != nil && config.SourceIdentityHeader(p.Auth.Header) {
		return errProviderAuth
	}
	// Fixed headers go first: the credential set below always wins, and
	// validation already refuses reserved names.
	for name, value := range p.Headers {
		req.Header.Set(name, value)
	}
	forwardClientHeaders(ctx, req, p)
	if s.sourceIP != nil && s.sourceIP.enabled {
		stripSourceIdentityHeaders(req.Header)
	}
	if p.Protocol == "sap_ai_core" && req.Header.Get("AI-Resource-Group") == "" {
		// SAP AI Core requires the resource group; headers sets another.
		req.Header.Set("AI-Resource-Group", "default")
	}
	if p.Protocol == "replicate" {
		// Finish the prediction in this call; no polling.
		if wait := s.replicateWait(); wait > 0 {
			req.Header.Set("Prefer", "wait="+strconv.Itoa(wait))
		}
	}
	static := func() string {
		if p.APIKey != "" {
			return p.APIKey
		}
		return config.Secret(p.APIKeyEnv)
	}
	switch p.AuthType() {
	case "bearer":
		switch {
		case p.Auth != nil:
			req.Header.Set("Authorization", "Bearer "+static())
		case p.Protocol == "gemini":
			req.Header.Set("x-goog-api-key", static())
		case p.Protocol == "anthropic":
			// Anthropic API keys go in x-api-key; Bearer is for OAuth tokens.
			req.Header.Set("x-api-key", static())
		case p.Protocol == "deepgram":
			// Deepgram API keys use the Token scheme.
			req.Header.Set("Authorization", "Token "+static())
		case p.Protocol == "fal":
			// Fal API keys use the Key scheme.
			req.Header.Set("Authorization", "Key "+static())
		case p.Protocol == "bfl":
			// Black Forest Labs keys go in x-key.
			req.Header.Set("x-key", static())
		default:
			req.Header.Set("Authorization", "Bearer "+static())
		}
		return nil
	case "header":
		req.Header.Set(p.Auth.Header, static())
		return nil
	case "none":
		return nil
	case config.AuthClientSubscription:
		// The credential of the person's own plan, granted to this
		// request only (subscription_passthrough.go).
		return setSubscriptionCredential(ctx, req, p)
	case "azure_entra", "gcp_adc", "ibm_iam", "oauth_client_credentials":
		token, err := s.cloudAuth.source(p).(cloudauth.TokenSource).Token(ctx)
		if err != nil {
			if !quietModelListing(ctx) {
				s.log.ErrorContext(ctx, "provider_auth_failed", "provider", p.ID, "auth", p.AuthType(), "error", err)
			}
			return errProviderAuth
		}
		req.Header.Set("Authorization", "Bearer "+token)
		return nil
	case "oci_api_key":
		if err := s.cloudAuth.source(p).(cloudauth.OCISigner).Sign(req, payload, time.Now()); err != nil {
			if !quietModelListing(ctx) {
				s.log.ErrorContext(ctx, "provider_auth_failed", "provider", p.ID, "auth", p.AuthType(), "error", err)
			}
			return errProviderAuth
		}
		return nil
	case "aws_sigv4":
		creds, err := s.cloudAuth.source(p).(cloudauth.AWSSource).Credentials(ctx)
		if err != nil {
			if !quietModelListing(ctx) {
				s.log.ErrorContext(ctx, "provider_auth_failed", "provider", p.ID, "auth", p.AuthType(), "error", err)
			}
			return errProviderAuth
		}
		service := p.SigningService()
		cloudauth.SignV4(req, payload, creds, p.Auth.Region, service, time.Now())
		return nil
	}
	return errProviderAuth
}

// ociCompartment is the compartment OCI calls run in: the configured one,
// or the tenancy of the signing identity.
func (s *Server) ociCompartment(ctx context.Context, p *config.Provider) (string, error) {
	if p.Auth != nil && p.Auth.Compartment != "" {
		return p.Auth.Compartment, nil
	}
	tenancy, err := s.cloudAuth.source(p).(cloudauth.OCISigner).Tenancy()
	if err != nil {
		s.log.ErrorContext(ctx, "provider_auth_failed", "provider", p.ID, "auth", p.AuthType(), "error", err)
		return "", errors.New("the OCI identity is unavailable; check the OCI config profile")
	}
	return tenancy, nil
}
