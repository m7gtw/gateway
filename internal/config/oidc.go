package config

import (
	"errors"
	"net"
	"net/url"
	"regexp"
	"strings"
)

// OIDC binds one trusted issuer's immutable subject to an existing local user.
// Roles and memberships remain in PostgreSQL; claims never grant permissions.
type OIDC struct {
	GroupPolicy            *OIDCGroupPolicy  `yaml:"group_policy,omitempty" json:"-"`
	SessionEpoch           string            `yaml:"session_epoch" json:"-"`
	Label                  string            `yaml:"label" json:"label"`
	IssuerURL              string            `yaml:"issuer_url" json:"-"`
	ClientID               string            `yaml:"client_id" json:"-"`
	ClientSecretEnv        string            `yaml:"client_secret_env" json:"-"`
	RedirectURL            string            `yaml:"redirect_url" json:"-"`
	AllowedEndpointOrigins []string          `yaml:"allowed_endpoint_origins" json:"-"`
	AllowLoopbackHTTP      bool              `yaml:"allow_loopback_http" json:"-"`
	SubjectUsers           map[string]string `yaml:"subject_users" json:"-"`
	// PostLogoutRedirectURL is where the identity provider returns the
	// browser after RP-initiated logout; it must be on the console origin.
	PostLogoutRedirectURL string `yaml:"post_logout_redirect_url" json:"-"`
	// Scopes is the whole scope request of the sign-in (oidc_scopes.go);
	// empty asks for openid, as before the setting existed.
	Scopes []string `yaml:"scopes,omitempty" json:"-"`
}

// OIDCURL validates an absolute trusted URL. HTTP is permitted only for explicit
// loopback development, never for a private network hostname or address.
func OIDCURL(raw string, loopback bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
		return nil, errors.New("OIDC URL must be absolute and have no credentials, query or fragment")
	}
	if u.Scheme != "https" {
		ip := net.ParseIP(u.Hostname())
		if u.Scheme != "http" || !loopback || !(u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())) {
			return nil, errors.New("OIDC requires HTTPS except explicit loopback development")
		}
	}
	return u, nil
}

func (c *Config) validateOIDC() error {
	if c.Features["oidc_login"] && (!c.Features["ui"] || !c.Features["console_users"] || c.Admin.OIDC == nil && len(c.Admin.OIDCProviders) == 0) {
		return errors.New("oidc_login requires ui, console_users and admin.oidc")
	}
	o := c.Admin.OIDC
	if o == nil {
		return nil
	}
	if o.SessionEpoch != "" && !regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`).MatchString(o.SessionEpoch) {
		return errors.New("OIDC session_epoch must be 1–64 ASCII identifier characters")
	}
	if strings.TrimSpace(o.Label) == "" || len(o.Label) > 80 || strings.TrimSpace(o.ClientID) == "" || len(o.ClientID) > 512 || !envName.MatchString(o.ClientSecretEnv) {
		return errors.New("OIDC requires label, client ID and client secret environment variable")
	}
	if secret := Secret(o.ClientSecretEnv); secret != "" && len(secret) < 8 {
		return errors.New("OIDC client secret is too short")
	}
	// The issuer is compared byte for byte with the token's iss, so a trailing
	// slash is kept as the provider publishes it (authentik, Auth0 use one).
	if _, err := OIDCURL(o.IssuerURL, o.AllowLoopbackHTTP); err != nil {
		return err
	}
	redirect, err := OIDCURL(o.RedirectURL, o.AllowLoopbackHTTP)
	if err != nil {
		return err
	}
	if redirect.Path != "/api/v1/admin/auth/oidc/callback" {
		return errors.New("OIDC redirect must use canonical callback path")
	}
	if o.PostLogoutRedirectURL != "" {
		after, err := OIDCURL(o.PostLogoutRedirectURL, o.AllowLoopbackHTTP)
		if err != nil || after.Scheme != redirect.Scheme || after.Host != redirect.Host {
			return errors.New("OIDC post_logout_redirect_url must be an absolute URL on the console origin")
		}
	}
	if o.AllowLoopbackHTTP && !(redirect.Hostname() == "localhost" || (net.ParseIP(redirect.Hostname()) != nil && net.ParseIP(redirect.Hostname()).IsLoopback())) {
		return errors.New("OIDC insecure development requires loopback redirect")
	}
	if o.AllowLoopbackHTTP && !c.Admin.AllowInsecureHTTP {
		return errors.New("OIDC loopback HTTP requires admin.allow_insecure_http")
	}
	if len(o.AllowedEndpointOrigins) > 8 {
		return errors.New("OIDC allows at most 8 additional endpoint origins")
	}
	if err := ValidateOIDCScopes(o.Scopes); err != nil {
		return err
	}
	for _, raw := range o.AllowedEndpointOrigins {
		u, err := OIDCURL(raw, o.AllowLoopbackHTTP)
		if err != nil {
			return err
		}
		if u.Path != "" && u.Path != "/" {
			return errors.New("OIDC endpoint origin must not contain a path")
		}
	}
	// With SCIM the identity provider links subjects through externalId, and
	// with JIT a first login creates the link, so the explicit map
	// may be empty; without either nobody could ever sign in.
	if (c.Features["oidc_login"] && len(o.SubjectUsers) == 0 && !c.Features["scim"] && !c.Features["federated_jit"]) || len(o.SubjectUsers) > 1000 {
		return errors.New("OIDC requires 1–1000 explicit subject mappings (or scim, or federated_jit)")
	}
	for subject, id := range o.SubjectUsers {
		if subject == "" || len(subject) > 255 || !regexp.MustCompile(`^usr_[a-f0-9]{32}$`).MatchString(id) {
			return errors.New("OIDC mapping requires immutable subject and existing usr_ ID")
		}
	}
	return nil
}
