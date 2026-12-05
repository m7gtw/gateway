package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Credential availability is a local admission outcome, not a failed send.
type providerCredentialsUnavailable struct{ retryAfter int }

func (*providerCredentialsUnavailable) Error() string { return "provider credentials unavailable" }
func (*providerCredentialsUnavailable) Unwrap() error { return errAttemptNotSent }

func credentialUnavailable(err error) *providerCredentialsUnavailable {
	var unavailable *providerCredentialsUnavailable
	if errors.As(err, &unavailable) {
		return unavailable
	}
	return nil
}

type resolvedProviderCredential struct {
	policy config.ProviderCredential
	secret string
}

// Resolution happens once for a send. Missing references are unavailable, not
// an invitation to use an inactive legacy credential or another account.
func resolveProviderCredentials(p *config.Provider) ([]resolvedProviderCredential, [32]byte, error) {
	if len(p.Credentials) > config.MaxProviderCredentials || !p.UsesStaticSecret() {
		return nil, [32]byte{}, &providerCredentialsUnavailable{}
	}
	if _, ok := p.PrimaryCredential(); !ok {
		return nil, [32]byte{}, &providerCredentialsUnavailable{}
	}
	resolved := make([]resolvedProviderCredential, len(p.Credentials))
	seen := make(map[string]bool, len(resolved))
	h := sha256.New()
	metadata, _ := json.Marshal(p)
	_, _ = h.Write(metadata)
	for i, credential := range p.Credentials {
		if !config.ValidProviderCredentialID(credential.ID) || credential.EffectiveWeight() < 1 || credential.EffectiveWeight() > 1000 {
			return nil, [32]byte{}, &providerCredentialsUnavailable{}
		}
		if credential.Cooldown != "" {
			d, err := time.ParseDuration(credential.Cooldown)
			if err != nil || d < 0 || d > time.Hour || d%time.Millisecond != 0 {
				return nil, [32]byte{}, &providerCredentialsUnavailable{}
			}
		}

		secret := credential.APIKey
		if secret == "" && credential.APIKeyEnv != "" {
			secret = config.Secret(credential.APIKeyEnv)
		}
		if credential.Disabled || !config.ValidProviderCredentialSecret(secret) {
			secret = ""
		}
		if secret != "" {
			if seen[secret] {
				return nil, [32]byte{}, &providerCredentialsUnavailable{}
			}
			seen[secret] = true
		}
		resolved[i] = resolvedProviderCredential{credential, secret}
		_, _ = fmt.Fprintf(h, "\x00%d:%s\x00%d:%s", len(credential.ID), credential.ID, len(secret), secret)
	}
	var signature [32]byte
	copy(signature[:], h.Sum(nil))
	return resolved, signature, nil
}

func credentialProvider(p *config.Provider, credential resolvedProviderCredential, identity ...[]byte) *config.Provider {
	copy := *p
	copy.APIKey, copy.APIKeyEnv = credential.secret, ""
	if len(identity) > 0 {
		copy = copy.WithCredentialPoolIdentity(identity[0])
	}
	// A captured handle is deliberately no longer a selectable pool.
	copy.Credentials = nil
	copy.PrimaryCredentialID = ""
	return &copy
}

func primaryCredentialProvider(p *config.Provider) (*config.Provider, error) {
	captured, _, err := primaryCredentialCapture(p)
	return captured, err
}

func primaryCredentialCapture(p *config.Provider) (*config.Provider, []byte, error) {
	if !p.HasCredentialPool() {
		if !p.UsesStaticSecret() {
			return p, nil, nil
		}
		secret := p.APIKey
		if secret == "" {
			secret = config.Secret(p.APIKeyEnv)
		}
		if secret == "" || !config.ValidProviderCredentialHeaderValue(secret) {
			return nil, nil, &providerCredentialsUnavailable{}
		}
		// Already captured pool handles retain pointer identity: the matching
		// per-attempt receipt owns their cooldown observation.
		if p.APIKeyEnv == "" {
			return p, nil, nil
		}
		captured := *p
		captured.APIKey, captured.APIKeyEnv = secret, ""
		return &captured, nil, nil
	}
	resolved, signature, err := resolveProviderCredentials(p)
	if err != nil {
		return nil, nil, err
	}
	for _, credential := range resolved {
		if credential.policy.ID == p.PrimaryCredentialID && !credential.policy.Disabled && credential.secret != "" {
			return credentialProvider(p, credential, signature[:]), signature[:], nil
		}
	}
	return nil, nil, &providerCredentialsUnavailable{}
}

type providerCredentialEntry struct {
	current int
	until   time.Time
}
type providerCredentialGeneration struct {
	signature [32]byte
	entries   []providerCredentialEntry
	// exhaustedUntil is when the soonest cooled credential returns, set
	// when a selection found every credential cooling and cleared by the
	// next successful selection. Adaptive routing reads it as key
	// health; it never changes the selection itself.
	exhaustedUntil time.Time
}

// providerCredentialsExhausted reports a pooled provider whose last
// selection under this configuration found every credential cooling, while
// that cooldown lasts.
func (s *Server) providerCredentialsExhausted(c *config.Config, providerID string, now time.Time) bool {
	state := &s.providerCredentials
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.snapshot != c.Snapshot() {
		return false
	}
	owner := state.providers[providerID]
	return owner != nil && owner.generation != nil && now.Before(owner.generation.exhaustedUntil)
}

type providerCredentialOwner struct {
	admission  chan struct{}
	generation *providerCredentialGeneration
}
type providerCredentialPools struct {
	mu        sync.Mutex
	snapshot  *config.Config
	providers map[string]*providerCredentialOwner
	now       func() time.Time // private deterministic clock seam
}
type providerCredentialReceipt struct {
	handle       *config.Provider
	pool         *providerCredentialGeneration
	index        int
	providerID   string
	credentialID string
	config       *config.Config
	cooldown     time.Duration
	statuses     []int
}

func (p *providerCredentialPools) clock() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

type credentialChatContextKey struct{}
type selectedCredentialContextKey struct{}

// Only the existing Chat execution may opt into final-wire classification.
func credentialChatContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, credentialChatContextKey{}, true)
}

func (s *Server) selectProviderCredential(ctx context.Context, p *config.Provider, payload []byte) (*config.Provider, *providerCredentialReceipt, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if !p.HasCredentialPool() {
		captured, err := primaryCredentialProvider(p)
		return captured, nil, err
	}
	c, _ := ctx.Value(configContextKey{}).(*config.Config)
	if c == nil {
		c = s.config.Load()
	}
	chat, _ := ctx.Value(credentialChatContextKey{}).(bool)
	if c == nil || !c.Features["provider_credential_pools"] || !chat || !credentialChatEligible(p, payload) {
		primary, err := primaryCredentialProvider(p)
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, nil, contextErr
		}
		result := "primary"
		if err != nil {
			result = "unavailable"
		}
		s.log.InfoContext(ctx, "provider_credential_selection", "provider", p.ID, "credential_id", p.PrimaryCredentialID, "result", result)
		return primary, nil, err
	}
	state := &s.providerCredentials
	state.mu.Lock()
	if s.config.Load() != c.Snapshot() {
		state.mu.Unlock()
		return nil, nil, &providerCredentialsUnavailable{}
	}
	if state.snapshot != c.Snapshot() {
		state.snapshot, state.providers = c.Snapshot(), make(map[string]*providerCredentialOwner)
	}
	owner := state.providers[p.ID]
	if owner == nil {
		owner = &providerCredentialOwner{admission: make(chan struct{}, 1)}
		state.providers[p.ID] = owner
	}
	state.mu.Unlock()
	// Resolution is ordered per provider, never under the shared state lock.
	// Waiters retain their own cancellation; no background fill outlives them.
	select {
	case owner.admission <- struct{}{}:
		defer func() { <-owner.admission }()
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	resolved, signature, err := resolveProviderCredentials(p)
	if err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	state.mu.Lock()
	if s.config.Load() != c.Snapshot() || state.snapshot != c.Snapshot() || state.providers[p.ID] != owner {
		state.mu.Unlock()
		return nil, nil, &providerCredentialsUnavailable{}
	}
	generation := owner.generation
	if generation == nil || generation.signature != signature {
		generation = &providerCredentialGeneration{signature: signature, entries: make([]providerCredentialEntry, len(resolved))}
		owner.generation = generation
	}
	now, chosen, total := state.clock(), -1, 0
	var soonest time.Time
	for i, credential := range resolved {
		if credential.policy.Disabled || credential.secret == "" {
			continue
		}
		entry := &generation.entries[i]
		if c.Features["provider_credential_cooldowns"] && now.Before(entry.until) {
			if soonest.IsZero() || entry.until.Before(soonest) {
				soonest = entry.until
			}
			continue
		}
		weight := credential.policy.EffectiveWeight()
		entry.current += weight
		total += weight
		if chosen < 0 || entry.current > generation.entries[chosen].current {
			chosen = i
		}
	}
	if chosen < 0 {
		retry := 0
		if !soonest.IsZero() {
			retry = max(1, min(3600, int((soonest.Sub(now)+time.Second-1)/time.Second)))
		}
		generation.exhaustedUntil = soonest
		state.mu.Unlock()
		s.log.InfoContext(ctx, "provider_credential_selection", "provider", p.ID, "credential_id", "", "result", "unavailable")
		return nil, nil, &providerCredentialsUnavailable{retryAfter: retry}
	}
	generation.entries[chosen].current -= total
	generation.exhaustedUntil = time.Time{}
	handle := credentialProvider(p, resolved[chosen], signature[:])
	receipt := &providerCredentialReceipt{handle: handle, pool: generation, index: chosen, providerID: p.ID, credentialID: resolved[chosen].policy.ID, config: c.Snapshot(), cooldown: resolved[chosen].policy.CooldownDuration(), statuses: p.EffectiveCredentialCooldownStatuses()}
	state.mu.Unlock()
	s.log.InfoContext(ctx, "provider_credential_selection", "provider", p.ID, "credential_id", resolved[chosen].policy.ID, "result", "weighted")
	return handle, receipt, nil
}

func credentialCooldown(header string, limit time.Duration, now time.Time) time.Duration {
	if header == "" || limit <= 0 {
		return limit
	}
	var delay time.Duration
	if seconds, err := strconv.ParseInt(header, 10, 64); err == nil {
		if seconds < 0 || seconds > int64(limit/time.Second)+1 {
			return limit
		}
		delay = time.Duration(seconds) * time.Second
	} else if date, err := http.ParseTime(header); err == nil {
		delay = max(0, date.Sub(now))
	} else {
		return limit
	}
	return min(limit, delay)
}

func (s *Server) observeProviderCredential(ctx context.Context, receipt *providerCredentialReceipt, response *http.Response) {
	if receipt == nil || response == nil || ctx.Err() != nil || !receipt.config.Features["provider_credential_cooldowns"] {
		return
	}
	matched := false
	for _, status := range receipt.statuses {
		matched = matched || response.StatusCode == status
	}
	if !matched {
		return
	}
	state := &s.providerCredentials
	state.mu.Lock()
	if state.snapshot != receipt.config || s.config.Load() != receipt.config || state.providers[receipt.providerID] == nil || state.providers[receipt.providerID].generation != receipt.pool {
		state.mu.Unlock()
		return
	}
	now := state.clock()
	delay := credentialCooldown(response.Header.Get("Retry-After"), receipt.cooldown, now)
	if delay <= 0 {
		state.mu.Unlock()
		return
	}
	until := now.Add(delay)
	entry := &receipt.pool.entries[receipt.index]
	if until.After(entry.until) {
		entry.until = until
	}
	state.mu.Unlock()
	s.log.InfoContext(ctx, "provider_credential_cooldown", "provider", receipt.providerID, "credential_id", receipt.credentialID, "status", response.StatusCode, "duration_ms", delay.Milliseconds())
}

// The result is private cache namespace material, never a diagnostic label.
func providerCredentialIdentity(p *config.Provider) []byte {
	legacy := providerCredentialIdentityWithoutNetwork(p)
	if p.Network == nil {
		return legacy
	}
	stamp, err := p.Network.NetworkCaptureIdentity()
	if err != nil {
		return append(append([]byte(nil), legacy...), []byte("\x00unavailable-provider-network")...)
	}
	hash := sha256.New()
	hash.Write([]byte("provider-network-v1\x00"))
	hash.Write(legacy)
	hash.Write([]byte{0})
	hash.Write(stamp[:])
	return hash.Sum(nil)
}
func providerCredentialIdentityWithoutNetwork(p *config.Provider) []byte {
	if !p.HasCredentialPool() {
		secret := p.APIKey
		if secret == "" {
			secret = config.Secret(p.APIKeyEnv)
		}
		return []byte(secret)
	}
	_, signature, err := resolveProviderCredentials(p)
	if err != nil {
		return []byte("unavailable-credential-pool")
	}
	return signature[:]
}

func modelHasCredentialPool(c *config.Config, model *config.Model) bool {
	for _, target := range model.Targets {
		for i := range c.Providers {
			if c.Providers[i].ID == target.Provider && c.Providers[i].HasCredentialPool() {
				return true
			}
		}
	}
	return false
}
