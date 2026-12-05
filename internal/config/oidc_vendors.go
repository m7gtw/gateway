package config

import (
	"errors"
	"net/url"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

const GoogleOIDCIssuer = "https://accounts.google.com"
const microsoftOIDCOrigin = "https://login.microsoftonline.com"

var microsoftOIDCTenant = lazyregexp.New(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// NamedOIDCVendor identifies only official public-cloud issuer authorities.
// A vendor with an empty tenant is not necessarily valid: active trust must
// also pass ValidateNamedOIDCVendorTrust. No profile kind or endpoint is inferred.
func NamedOIDCVendor(issuer string) (vendor, tenant string) {
	u, err := url.Parse(issuer)
	if err != nil {
		return "", ""
	}
	host := strings.TrimRight(strings.ToLower(u.Hostname()), ".")
	if host == "accounts.google.com" || strings.HasSuffix(host, ".accounts.google.com") {
		return "google", ""
	}
	if host == "login.microsoftonline.com" || strings.HasSuffix(host, ".login.microsoftonline.com") {
		parts := strings.Split(u.Path, "/")
		if len(parts) == 3 && parts[0] == "" && parts[2] == "v2.0" && microsoftOIDCTenant.MatchString(parts[1]) && parts[1] != "9188040d-6c67-4c5b-b112-36a304b66dad" {
			tenant = parts[1]
		}
		return "microsoft", tenant
	}
	return "", ""
}

// ValidateNamedOIDCVendorTrust narrows active native profiles to their official
// issuer and endpoint origins. Generic and legacy OIDC retain their own contract.
func ValidateNamedOIDCVendorTrust(o OIDC) error {
	vendor, tenant := NamedOIDCVendor(o.IssuerURL)
	if vendor == "" {
		return nil
	}
	bad := errors.New("invalid named vendor OIDC trust")
	allowed := map[string]bool{}
	switch vendor {
	case "google":
		if o.IssuerURL != GoogleOIDCIssuer {
			return bad
		}
		allowed[GoogleOIDCIssuer] = true
		allowed["https://oauth2.googleapis.com"] = true
		allowed["https://www.googleapis.com"] = true
	case "microsoft":
		if tenant == "" || o.IssuerURL != microsoftOIDCOrigin+"/"+tenant+"/v2.0" {
			return bad
		}
		allowed[microsoftOIDCOrigin] = true
	}
	seen := map[string]bool{}
	for _, origin := range o.AllowedEndpointOrigins {
		if !allowed[origin] {
			return bad
		}
		seen[origin] = true
	}
	if vendor == "google" && (!seen["https://oauth2.googleapis.com"] || !seen["https://www.googleapis.com"]) {
		return bad
	}
	return nil
}

// NamedOIDCProviderEnabled is named-only operational admission. Default-aware
// access matters for old feature maps that predate the standby vendor switches.
func NamedOIDCProviderEnabled(p NamedOIDCProvider, features map[string]bool) bool {
	if ValidateNamedOIDCVendorTrust(p.OIDC) != nil {
		return false
	}
	vendor, _ := NamedOIDCVendor(p.IssuerURL)
	if vendor == "" {
		return true
	}
	return (&Config{Features: features}).FeatureOn(vendor + "_oidc_login")
}
