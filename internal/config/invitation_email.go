package config

import (
	"errors"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// InvitationEmail delivers console invitations over SMTP. The YAML
// block is the base; a global administrator can replace the delivery
// settings from the console, and the network trust (plaintext loopback,
// private networks) stays boot-only. The password comes from password_env
// in YAML and is stored encrypted when set from the console; it is never
// returned by the API.
type InvitationEmail struct {
	Host string `yaml:"host" json:"host"`
	Port int    `yaml:"port" json:"port"`
	// TLS is starttls (default), implicit or plaintext. STARTTLS is then
	// mandatory: a server that does not offer it is refused before any
	// credential is sent. plaintext is accepted only for a loopback host
	// with allow_plaintext_loopback.
	TLS         string `yaml:"tls" json:"tls"`
	Username    string `yaml:"username" json:"username"`
	PasswordEnv string `yaml:"password_env" json:"-"`
	From        string `yaml:"from" json:"from"`
	// ConsoleURL is the absolute origin (and optional path prefix) the
	// invitation link points to. The request Host header is never used.
	ConsoleURL string `yaml:"console_url" json:"console_url"`
	// DefaultExpiryHours applies when an invitation omits expires_in_hours
	// (0 or omitted is 72; 1-168).
	DefaultExpiryHours int `yaml:"default_expiry_hours" json:"default_expiry_hours"`
	// AllowPlaintextLoopback and AllowedPrivateCIDRs are boot-only network
	// trust: the console cannot widen where the gateway connects.
	AllowPlaintextLoopback bool     `yaml:"allow_plaintext_loopback" json:"-"`
	AllowedPrivateCIDRs    []string `yaml:"allowed_private_cidrs" json:"-"`
	// RequireVerifiedEmail (boot-only, default true) refuses an SSO claim
	// of an invitation when the identity provider sends no verified e-mail:
	// possession of the link plus a federated sign-in is then never
	// enough.
	RequireVerifiedEmail *bool `yaml:"require_verified_email,omitempty" json:"-"`
}

// VerifiedEmailRequired reports require_verified_email, true by default.
func (e *InvitationEmail) VerifiedEmailRequired() bool {
	return e == nil || e.RequireVerifiedEmail == nil || *e.RequireVerifiedEmail
}

const DefaultInvitationExpiryHours = 72

var invitationSMTPHost = lazyregexp.New(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

// CloneInvitationEmail copies the block so snapshots never share its list.
func CloneInvitationEmail(e *InvitationEmail) *InvitationEmail {
	if e == nil {
		return nil
	}
	out := *e
	out.AllowedPrivateCIDRs = slices.Clone(e.AllowedPrivateCIDRs)
	if e.RequireVerifiedEmail != nil {
		v := *e.RequireVerifiedEmail
		out.RequireVerifiedEmail = &v
	}
	return &out
}

// EffectiveTLS fills the default TLS mode.
func (e InvitationEmail) EffectiveTLS() string {
	if e.TLS == "" {
		return "starttls"
	}
	return e.TLS
}

// ExpiryHours fills the default expiry.
func (e InvitationEmail) ExpiryHours() int {
	if e.DefaultExpiryHours == 0 {
		return DefaultInvitationExpiryHours
	}
	return e.DefaultExpiryHours
}

// LoopbackHost reports whether host names the local machine.
func LoopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

// ValidateDelivery checks the delivery settings (the part the console may
// edit) against the boot trust of base, which supplies the plaintext and
// private-network allowances.
func (e InvitationEmail) ValidateDelivery(trust InvitationEmail) error {
	host := e.Host
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		host = ip.String()
	} else if len(host) > 253 || !invitationSMTPHost.MatchString(host) {
		return errors.New("invitation_email.host must be a DNS name or an IP address")
	}
	if e.Port < 1 || e.Port > 65535 {
		return errors.New("invitation_email.port must be 1-65535")
	}
	switch e.EffectiveTLS() {
	case "starttls", "implicit":
	case "plaintext":
		if !trust.AllowPlaintextLoopback || !LoopbackHost(host) {
			return errors.New("invitation_email.tls plaintext is accepted only for a loopback host with allow_plaintext_loopback")
		}
	default:
		return errors.New("invitation_email.tls must be starttls, implicit or plaintext")
	}
	if len(e.Username) > 256 || strings.ContainsAny(e.Username, "\x00\r\n") {
		return errors.New("invitation_email.username must be at most 256 characters without control characters")
	}
	if e.PasswordEnv != "" && !mcpEnvName.MatchString(e.PasswordEnv) {
		return errors.New("invitation_email.password_env must be an environment variable name")
	}
	if _, err := mail.ParseAddress(e.From); err != nil || len(e.From) > 320 || strings.ContainsAny(e.From, "\r\n") {
		return errors.New("invitation_email.from must be one e-mail address")
	}
	if err := ValidateInvitationConsoleURL(e.ConsoleURL, trust.AllowPlaintextLoopback); err != nil {
		return err
	}
	if e.DefaultExpiryHours < 0 || e.DefaultExpiryHours > 168 {
		return errors.New("invitation_email.default_expiry_hours must be 1-168 (0 or omitted is 72)")
	}
	return nil
}

// ValidateInvitationConsoleURL accepts an absolute https URL without
// credentials, query or fragment; http only for loopback with the
// plaintext allowance (local testing).
func ValidateInvitationConsoleURL(raw string, allowLoopbackHTTP bool) error {
	bad := errors.New("invitation_email.console_url must be an absolute https URL without credentials, query or fragment")
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 512 || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(raw, " \t\r\n\\#?") {
		return bad
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && allowLoopbackHTTP && LoopbackHost(u.Hostname())) {
		return bad
	}
	return nil
}

func (c *Config) validateInvitationEmail() error {
	e := c.Admin.InvitationEmail
	if e != nil {
		for _, raw := range e.AllowedPrivateCIDRs {
			p, err := netip.ParsePrefix(raw)
			if err != nil || p != p.Masked() || !p.Addr().IsPrivate() {
				return errors.New("invitation_email.allowed_private_cidrs entries must be private canonical prefixes")
			}
		}
		if len(e.AllowedPrivateCIDRs) > 32 {
			return errors.New("invitation_email.allowed_private_cidrs allows at most 32 prefixes")
		}
		// An empty block declares only the boot trust; delivery may then
		// come from the console.
		if e.Host != "" || e.Port != 0 || e.From != "" || e.ConsoleURL != "" || e.Username != "" || e.PasswordEnv != "" || e.TLS != "" || e.DefaultExpiryHours != 0 {
			if err := e.ValidateDelivery(*e); err != nil {
				return err
			}
		}
	}
	if !c.Features["invitation_email"] {
		return nil
	}
	if !c.Features["user_invitations"] {
		return errors.New("invitation_email requires user_invitations")
	}
	if Secret(c.Storage.DatabaseURLEnv) == "" {
		return c.Storage.DatabaseRequired()
	}
	return nil
}
