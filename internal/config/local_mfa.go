package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// LocalMFAConfig is admin.local_mfa. The policy part is mutable
// through the administrative API; WebAuthn relying-party trust is boot-only
// because it decides which browser origins may prove a passkey.
type LocalMFAConfig struct {
	LocalMFAPolicy `yaml:",inline"`
	WebAuthn       LocalMFAWebAuthn `yaml:"webauthn" json:"webauthn"`
}

// LocalMFAPolicy is the mutable native console MFA policy. Zero values mean
// the documented defaults, so an omitted YAML block keeps every protection
// optional and every bound finite.
type LocalMFAPolicy struct {
	RequiredRoles       []string           `yaml:"required_roles" json:"required_roles"`
	ProtectBootstrap    bool               `yaml:"protect_bootstrap" json:"protect_bootstrap"`
	ProtectSharedViewer bool               `yaml:"protect_shared_viewer" json:"protect_shared_viewer"`
	ChallengeTTL        string             `yaml:"challenge_ttl,omitempty" json:"challenge_ttl"`
	FreshProofTTL       string             `yaml:"fresh_proof_ttl,omitempty" json:"fresh_proof_ttl"`
	EnrollmentTicketTTL string             `yaml:"enrollment_ticket_ttl,omitempty" json:"enrollment_ticket_ttl"`
	MaxAttempts         int                `yaml:"max_attempts,omitempty" json:"max_attempts"`
	AttemptWindow       string             `yaml:"attempt_window,omitempty" json:"attempt_window"`
	LockoutDuration     string             `yaml:"lockout_duration,omitempty" json:"lockout_duration"`
	MaxPendingPerUser   int                `yaml:"max_pending_per_principal,omitempty" json:"max_pending_per_principal"`
	MaxPendingTotal     int                `yaml:"max_pending_total,omitempty" json:"max_pending_total"`
	MaxPasskeys         int                `yaml:"max_passkeys,omitempty" json:"max_passkeys"`
	RecoveryCodeCount   int                `yaml:"recovery_code_count,omitempty" json:"recovery_code_count"`
	TOTP                LocalMFATOTPPolicy `yaml:"totp" json:"totp"`
}

// LocalMFATOTPPolicy is captured on each factor at enrollment: changing it
// affects new authenticators only.
type LocalMFATOTPPolicy struct {
	Issuer        string `yaml:"issuer,omitempty" json:"issuer"`
	Algorithm     string `yaml:"algorithm,omitempty" json:"algorithm"`
	Digits        int    `yaml:"digits,omitempty" json:"digits"`
	PeriodSeconds int    `yaml:"period_seconds,omitempty" json:"period_seconds"`
	SkewSteps     *int   `yaml:"skew_steps,omitempty" json:"skew_steps"`
}

// LocalMFAWebAuthn is boot trust. An empty rp_id admits no passkey ceremony.
type LocalMFAWebAuthn struct {
	RPID        string   `yaml:"rp_id" json:"rp_id"`
	Origins     []string `yaml:"origins" json:"origins"`
	DisplayName string   `yaml:"display_name,omitempty" json:"display_name"`
}

// LocalMFAOverride is the stored console policy with the YAML fingerprint
// it was written against.
type LocalMFAOverride struct {
	Policy          LocalMFAPolicy
	BaseFingerprint string
}

// LocalMFARoles are the built-in named-user base roles a policy may require.
var LocalMFARoles = []string{"admin", "viewer", "operator", "user", "team_viewer", "team_admin", "org_admin"}

const (
	LocalMFAPrincipalSharedAdmin  = "shared:admin"
	LocalMFAPrincipalSharedViewer = "shared:viewer"
)

func (p LocalMFAPolicy) Effective() LocalMFAPolicy {
	p.RequiredRoles = append([]string{}, p.RequiredRoles...)
	def := func(v *string, d string) {
		if *v == "" {
			*v = d
		}
		if x, e := time.ParseDuration(*v); e == nil {
			*v = x.String()
		}
	}
	def(&p.ChallengeTTL, "5m")
	def(&p.FreshProofTTL, "5m")
	def(&p.EnrollmentTicketTTL, "1h")
	def(&p.AttemptWindow, "5m")
	def(&p.LockoutDuration, "5m")
	n := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}
	n(&p.MaxAttempts, 5)
	n(&p.MaxPendingPerUser, 3)
	n(&p.MaxPendingTotal, 10000)
	n(&p.MaxPasskeys, 10)
	n(&p.RecoveryCodeCount, 10)
	if p.TOTP.Issuer == "" {
		p.TOTP.Issuer = "m7gtw"
	}
	if p.TOTP.Algorithm == "" {
		p.TOTP.Algorithm = "SHA1"
	}
	n(&p.TOTP.Digits, 6)
	n(&p.TOTP.PeriodSeconds, 30)
	if p.TOTP.SkewSteps == nil {
		one := 1
		p.TOTP.SkewSteps = &one
	} else {
		v := *p.TOTP.SkewSteps
		p.TOTP.SkewSteps = &v
	}
	return p
}

// Clone deep-copies the policy, keeping omitted values omitted.
func (p LocalMFAPolicy) Clone() LocalMFAPolicy {
	if p.RequiredRoles != nil {
		p.RequiredRoles = append([]string{}, p.RequiredRoles...)
	}
	if p.TOTP.SkewSteps != nil {
		v := *p.TOTP.SkewSteps
		p.TOTP.SkewSteps = &v
	}
	return p
}

func (c *LocalMFAConfig) Clone() *LocalMFAConfig {
	if c == nil {
		return nil
	}
	out := *c
	out.LocalMFAPolicy = c.LocalMFAPolicy.Clone()
	out.WebAuthn.Origins = append([]string(nil), c.WebAuthn.Origins...)
	return &out
}

type LocalMFADurations struct {
	Challenge, FreshProof, Ticket, AttemptWindow, Lockout time.Duration
}

func (p LocalMFAPolicy) Durations() LocalMFADurations {
	p = p.Effective()
	d := func(s string) time.Duration { v, _ := time.ParseDuration(s); return v }
	return LocalMFADurations{d(p.ChallengeTTL), d(p.FreshProofTTL), d(p.EnrollmentTicketTTL), d(p.AttemptWindow), d(p.LockoutDuration)}
}

// Requires reports whether the policy requires MFA for a named-user base role
// or a shared principal.
func (p LocalMFAPolicy) Requires(principal, role string) bool {
	switch principal {
	case LocalMFAPrincipalSharedAdmin:
		return p.ProtectBootstrap
	case LocalMFAPrincipalSharedViewer:
		return p.ProtectSharedViewer
	}
	for _, r := range p.RequiredRoles {
		if r == role {
			return true
		}
	}
	return false
}

// LocalMFALimits is the published bound table, shared by API and console.
func LocalMFALimits() map[string]any {
	return map[string]any{
		"required_roles": LocalMFARoles, "challenge_ttl": []string{"30s", "15m"}, "fresh_proof_ttl": []string{"30s", "15m"},
		"enrollment_ticket_ttl": []string{"5m", "72h"}, "max_attempts": []int{1, 10}, "attempt_window": []string{"30s", "1h"},
		"lockout_duration": []string{"30s", "1h"}, "max_pending_per_principal": []int{1, 10}, "max_pending_total": []int{100, 100000},
		"max_passkeys": []int{1, 20}, "recovery_code_count": []int{5, 20}, "totp_algorithm": []string{"SHA1", "SHA256", "SHA512"},
		"totp_digits": []int{6, 8}, "totp_period_seconds": []int{15, 120}, "totp_skew_steps": []int{0, 2}, "totp_issuer_bytes": 80,
	}
}

func validMFAText(s string, max int) bool {
	if s == "" || len(s) > max || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return false
		}
	}
	return true
}

func (p LocalMFAPolicy) Validate() error {
	p = p.Effective()
	if len(p.RequiredRoles) > len(LocalMFARoles) {
		return fmt.Errorf("admin.local_mfa.required_roles allows at most %d roles", len(LocalMFARoles))
	}
	seen := map[string]bool{}
	for _, r := range p.RequiredRoles {
		known := false
		for _, k := range LocalMFARoles {
			known = known || r == k
		}
		if !known || seen[r] {
			return fmt.Errorf("admin.local_mfa.required_roles must list unique built-in roles (%s)", strings.Join(LocalMFARoles, ", "))
		}
		seen[r] = true
	}
	for _, v := range []struct {
		name, value string
		min, max    time.Duration
	}{
		{"challenge_ttl", p.ChallengeTTL, 30 * time.Second, 15 * time.Minute},
		{"fresh_proof_ttl", p.FreshProofTTL, 30 * time.Second, 15 * time.Minute},
		{"enrollment_ticket_ttl", p.EnrollmentTicketTTL, 5 * time.Minute, 72 * time.Hour},
		{"attempt_window", p.AttemptWindow, 30 * time.Second, time.Hour},
		{"lockout_duration", p.LockoutDuration, 30 * time.Second, time.Hour},
	} {
		d, e := time.ParseDuration(v.value)
		if len(v.value) > 32 || e != nil || d < v.min || d > v.max || d%time.Second != 0 {
			return fmt.Errorf("admin.local_mfa.%s must be whole seconds within %s..%s", v.name, v.min, v.max)
		}
	}
	for _, v := range []struct {
		name          string
		value, lo, hi int
	}{
		{"max_attempts", p.MaxAttempts, 1, 10}, {"max_pending_per_principal", p.MaxPendingPerUser, 1, 10},
		{"max_pending_total", p.MaxPendingTotal, 100, 100000}, {"max_passkeys", p.MaxPasskeys, 1, 20},
		{"recovery_code_count", p.RecoveryCodeCount, 5, 20}, {"totp.period_seconds", p.TOTP.PeriodSeconds, 15, 120},
		{"totp.skew_steps", *p.TOTP.SkewSteps, 0, 2},
	} {
		if v.value < v.lo || v.value > v.hi {
			return fmt.Errorf("admin.local_mfa.%s must be within %d..%d", v.name, v.lo, v.hi)
		}
	}
	if p.TOTP.Digits != 6 && p.TOTP.Digits != 8 {
		return errors.New("admin.local_mfa.totp.digits must be 6 or 8")
	}
	if p.TOTP.Algorithm != "SHA1" && p.TOTP.Algorithm != "SHA256" && p.TOTP.Algorithm != "SHA512" {
		return errors.New("admin.local_mfa.totp.algorithm must be SHA1, SHA256 or SHA512")
	}
	if !validMFAText(p.TOTP.Issuer, 80) || strings.Contains(p.TOTP.Issuer, ":") {
		return errors.New("admin.local_mfa.totp.issuer requires 1..80 UTF-8 bytes without controls or ':'")
	}
	return nil
}

// Validate checks the boot relying-party trust. allowHTTP admits an
// http://localhost or loopback origin only when the operator already allows
// plain HTTP for the console.
func (w LocalMFAWebAuthn) Validate(allowHTTP bool) error {
	if w.DisplayName != "" && !validMFAText(w.DisplayName, 80) {
		return errors.New("admin.local_mfa.webauthn.display_name requires 1..80 UTF-8 bytes without controls")
	}
	if w.RPID == "" {
		if len(w.Origins) != 0 {
			return errors.New("admin.local_mfa.webauthn.origins requires rp_id")
		}
		return nil
	}
	rp := w.RPID
	if len(rp) > 253 || strings.ToLower(rp) != rp || strings.HasSuffix(rp, ".") || net.ParseIP(rp) != nil {
		return errors.New("admin.local_mfa.webauthn.rp_id must be a lowercase DNS name or localhost")
	}
	for _, label := range strings.Split(rp, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return errors.New("admin.local_mfa.webauthn.rp_id must be a lowercase DNS name or localhost")
		}
	}
	if len(w.Origins) < 1 || len(w.Origins) > 8 {
		return errors.New("admin.local_mfa.webauthn.origins requires 1..8 exact origins")
	}
	seen := map[string]bool{}
	for _, o := range w.Origins {
		u, e := url.Parse(o)
		if e != nil || seen[o] || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || u.Host == "" || o != u.Scheme+"://"+u.Host {
			return errors.New("admin.local_mfa.webauthn.origins must be unique exact scheme://host[:port] origins")
		}
		seen[o] = true
		host := u.Hostname()
		if host != rp && !strings.HasSuffix(host, "."+rp) {
			return errors.New("admin.local_mfa.webauthn.origins must be the rp_id or one of its subdomains")
		}
		if u.Scheme == "http" {
			if !allowHTTP || host != "localhost" {
				return errors.New("admin.local_mfa.webauthn.origins require https; http only for localhost with admin.allow_insecure_http")
			}
		} else if u.Scheme != "https" {
			return errors.New("admin.local_mfa.webauthn.origins require https")
		}
	}
	return nil
}

func (w LocalMFAWebAuthn) Configured() bool { return w.RPID != "" && len(w.Origins) > 0 }
func (w LocalMFAWebAuthn) Name() string {
	if w.DisplayName == "" {
		return "m7gtw"
	}
	return w.DisplayName
}

// LocalMFABase is the YAML policy (or the defaults when absent).
func (a Admin) LocalMFABase() LocalMFAPolicy {
	if a.LocalMFA == nil {
		return LocalMFAPolicy{}.Effective()
	}
	return a.LocalMFA.LocalMFAPolicy.Effective()
}

func (a Admin) LocalMFAWebAuthnTrust() LocalMFAWebAuthn {
	if a.LocalMFA == nil {
		return LocalMFAWebAuthn{}
	}
	w := a.LocalMFA.WebAuthn
	w.Origins = append([]string(nil), w.Origins...)
	return w
}

func LocalMFAPolicyFingerprint(p LocalMFAPolicy) string {
	raw, _ := json.Marshal(p.Effective())
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// LocalMFAPolicy is the effective policy: the console override when present,
// otherwise the YAML base.
func (c *Config) LocalMFAPolicy() LocalMFAPolicy {
	if c.LocalMFAOverride != nil {
		return c.LocalMFAOverride.Effective()
	}
	return c.Admin.LocalMFABase()
}

func (c *Config) ValidateLocalMFA() error {
	if c.Admin.LocalMFA != nil {
		if err := c.Admin.LocalMFA.LocalMFAPolicy.Validate(); err != nil {
			return err
		}
		if err := c.Admin.LocalMFA.WebAuthn.Validate(c.Admin.AllowInsecureHTTP); err != nil {
			return err
		}
	}
	if c.LocalMFAOverride != nil {
		if err := c.LocalMFAOverride.Validate(); err != nil {
			return err
		}
	}
	// A child switch without local_mfa is inert rather than invalid, so the
	// parent can always be turned off at runtime without editing children.
	return nil
}

// LocalMFAMethodOn reports whether a native method switch is effective.
func (c *Config) LocalMFAMethodOn(flag string) bool {
	return c.Features["local_mfa"] && c.Features[flag]
}

// DecodeLocalMFAPolicyJSON accepts exactly one complete canonical policy
// object: every field present, no duplicates, no nulls, no unknown names.
func DecodeLocalMFAPolicyJSON(raw []byte) (LocalMFAPolicy, error) {
	var out LocalMFAPolicy
	top := []string{"required_roles", "protect_bootstrap", "protect_shared_viewer", "challenge_ttl", "fresh_proof_ttl", "enrollment_ticket_ttl", "max_attempts", "attempt_window", "lockout_duration", "max_pending_per_principal", "max_pending_total", "max_passkeys", "recovery_code_count", "totp"}
	fields, e := strictMFAObject(raw, top)
	if e != nil {
		return out, e
	}
	if _, e = strictMFAObject(fields["totp"], []string{"issuer", "algorithm", "digits", "period_seconds", "skew_steps"}); e != nil {
		return out, e
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if e = d.Decode(&out); e != nil {
		return out, errors.New("invalid local MFA field types")
	}
	if out.RequiredRoles == nil {
		out.RequiredRoles = []string{}
	}
	return out, nil
}

func strictMFAObject(raw []byte, names []string) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	t, e := d.Token()
	if e != nil || t != json.Delim('{') {
		return nil, errors.New("local MFA policy requires an object")
	}
	allowed := map[string]bool{}
	for _, n := range names {
		allowed[n] = true
	}
	out := map[string]json.RawMessage{}
	for d.More() {
		t, e = d.Token()
		name, ok := t.(string)
		if e != nil || !ok || !allowed[name] || out[name] != nil {
			return nil, errors.New("local MFA fields must be unique known names")
		}
		var v json.RawMessage
		if d.Decode(&v) != nil || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return nil, errors.New("local MFA fields cannot be null")
		}
		out[name] = v
	}
	if _, e = d.Token(); e != nil {
		return nil, errors.New("invalid local MFA policy")
	}
	if _, e = d.Token(); e != io.EOF {
		return nil, errors.New("invalid local MFA policy")
	}
	if len(out) != len(names) {
		return nil, errors.New("local MFA policy requires every field")
	}
	return out, nil
}
