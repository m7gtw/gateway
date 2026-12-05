// Package license verifies vendor signatures locally. It grants neither identity,
// operational flags nor team rights. Host administrators can modify a binary or clock.
package license

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

//go:embed trust-keys.json
var trustJSON []byte
var ErrInvalid = errors.New("invalid enterprise license")
var safeID = lazyregexp.New(`^[A-Za-z0-9_-]{1,128}$`)

const TrialDuration = 14 * 24 * time.Hour

const domain = "m7gtw/enterprise-license/v1\x00"

type Claims struct {
	Version   int    `json:"version"`
	KeyID     string `json:"kid"`
	LicenseID string `json:"license_id"`
	Kind      string `json:"kind"`
	NotBefore int64  `json:"not_before"`
	ExpiresAt int64  `json:"expires_at"`
}
type View struct {
	Status                string  `json:"status"`
	Source                *string `json:"source"`
	Fingerprint           string  `json:"fingerprint,omitempty"`
	LicenseID             string  `json:"license_id,omitempty"`
	ExpiresAt             *int64  `json:"expires_at"`
	EnterpriseAvailable   bool    `json:"enterprise_available"`
	Kind                  string  `json:"kind,omitempty"`
	ActivatedAt           *int64  `json:"activated_at,omitempty"`
	ConfigurationReadOnly bool    `json:"configuration_read_only,omitempty"`
}

func (c Claims) Validate() error {
	if c.Version != 1 || !safeID.MatchString(c.KeyID) || !safeID.MatchString(c.LicenseID) || (c.Kind != "enterprise" && c.Kind != "trial") || (c.Kind == "trial" && c.ExpiresAt != 0) || c.NotBefore < 0 || c.NotBefore > 253402300799 || c.ExpiresAt < 0 || c.ExpiresAt > 253402300799 || (c.ExpiresAt != 0 && c.ExpiresAt <= c.NotBefore) {
		return ErrInvalid
	}
	return nil
}
func ParseTrust(raw []byte) (map[string]ed25519.PublicKey, error) {
	if len(raw) > 64<<10 {
		return nil, ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	t, e := d.Token()
	if e != nil || t != json.Delim('{') {
		return nil, ErrInvalid
	}
	seen := map[string]bool{}
	keys := map[string]ed25519.PublicKey{}
	for d.More() {
		t, e = d.Token()
		k, ok := t.(string)
		if e != nil || !ok || seen[k] {
			return nil, ErrInvalid
		}
		seen[k] = true
		switch k {
		case "version":
			t, e = d.Token()
			if e != nil || t != json.Number("1") {
				return nil, ErrInvalid
			}
		case "keys":
			t, e = d.Token()
			if e != nil || t != json.Delim('{') {
				return nil, ErrInvalid
			}
			for d.More() {
				t, e = d.Token()
				id, ok := t.(string)
				if e != nil || !ok || !safeID.MatchString(id) || keys[id] != nil {
					return nil, ErrInvalid
				}
				t, e = d.Token()
				v, ok := t.(string)
				if e != nil || !ok {
					return nil, ErrInvalid
				}
				b, e := base64.RawURLEncoding.Strict().DecodeString(v)
				if e != nil || len(b) != ed25519.PublicKeySize || base64.RawURLEncoding.EncodeToString(b) != v {
					return nil, ErrInvalid
				}
				keys[id] = ed25519.PublicKey(b)
			}
			t, e = d.Token()
			if e != nil || t != json.Delim('}') {
				return nil, ErrInvalid
			}
		default:
			return nil, ErrInvalid
		}
	}
	t, e = d.Token()
	if e != nil || t != json.Delim('}') || !seen["version"] || !seen["keys"] {
		return nil, ErrInvalid
	}
	if _, e = d.Token(); e != io.EOF {
		return nil, ErrInvalid
	}
	return keys, nil
}
func Sign(c Claims, key ed25519.PrivateKey) (string, error) {
	if c.Validate() != nil || len(key) != ed25519.PrivateKeySize {
		return "", ErrInvalid
	}
	raw, _ := json.Marshal(c)
	sig := ed25519.Sign(key, append([]byte(domain), raw...))
	token := base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(sig)
	if c.Kind == "trial" {
		token = "temp-" + token
	}
	return token, nil
}
func verify(token string, keys map[string]ed25519.PublicKey) (Claims, error) {
	if len(token) == 0 || len(token) > 8192 {
		return Claims{}, ErrInvalid
	}
	trial := strings.HasPrefix(token, "temp-")
	parts := strings.Split(strings.TrimPrefix(token, "temp-"), ".")
	if len(parts) != 2 {
		return Claims{}, ErrInvalid
	}
	raw, e := base64.RawURLEncoding.Strict().DecodeString(parts[0])
	if e != nil {
		return Claims{}, ErrInvalid
	}
	if base64.RawURLEncoding.EncodeToString(raw) != parts[0] {
		return Claims{}, ErrInvalid
	}
	sig, e := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if e != nil || len(sig) != ed25519.SignatureSize || base64.RawURLEncoding.EncodeToString(sig) != parts[1] {
		return Claims{}, ErrInvalid
	}
	var c Claims
	if json.Unmarshal(raw, &c) != nil || c.Validate() != nil || (c.Kind == "trial") != trial {
		return Claims{}, ErrInvalid
	}
	canonical, _ := json.Marshal(c)
	if !bytes.Equal(raw, canonical) {
		return Claims{}, ErrInvalid
	}
	key := keys[c.KeyID]
	if len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, append([]byte(domain), raw...), sig) {
		return Claims{}, ErrInvalid
	}
	return c, nil
}
func Verify(token string) (Claims, error) {
	keys, e := ParseTrust(trustJSON)
	if e != nil {
		return Claims{}, ErrInvalid
	}
	return verify(token, keys)
}
func Current(token string, now time.Time) (Claims, error) {
	c, e := Verify(token)
	if e != nil {
		return Claims{}, e
	}
	if now.Unix() < c.NotBefore || (c.ExpiresAt != 0 && now.Unix() >= c.ExpiresAt) {
		return Claims{}, ErrInvalid
	}
	return c, nil
}
func Inspect(token, source string, enabled bool, now time.Time) View {
	v := View{Status: "disabled"}
	if !enabled {
		return v
	}
	v.Status = "absent"
	def := "default"
	v.Source = &def
	if token == "" {
		return v
	}
	c, e := Verify(token)
	if e != nil {
		v.Status = "unavailable"
		return v
	}
	if source != "console" && source != "yaml" {
		source = "yaml"
	}
	v.Source = &source
	v.LicenseID = c.LicenseID
	if c.Kind == "trial" {
		v.Kind = "trial"
	}
	h := sha256.Sum256([]byte(token))
	v.Fingerprint = hex.EncodeToString(h[:])
	if c.ExpiresAt != 0 {
		x := c.ExpiresAt
		v.ExpiresAt = &x
	}
	v.Status = "valid"
	if now.Unix() < c.NotBefore {
		v.Status = "not_yet_valid"
	} else if c.ExpiresAt != 0 && now.Unix() >= c.ExpiresAt {
		v.Status = "expired"
	}
	if c.Kind == "trial" && v.Status == "valid" {
		v.Status = "activation_required"
	}
	v.EnterpriseAvailable = v.Status == "valid"
	return v
}

// TrialState is an immutable safe capture of the durable activation ledger.
// The ledger, not a token replay or a process restart, owns the trial period.
type TrialState struct {
	LicenseID   string
	Fingerprint string
	ActivatedAt int64
	ExpiresAt   int64
	LastSeenAt  int64
	Status      string
}

func Fingerprint(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func InspectTrial(token, source string, enabled bool, now time.Time, state TrialState) View {
	v := Inspect(token, source, enabled, now)
	if !enabled || v.Kind != "trial" {
		return v
	}
	if state.LicenseID != v.LicenseID || state.Fingerprint != v.Fingerprint || state.ActivatedAt <= 0 || state.ExpiresAt != state.ActivatedAt+int64(TrialDuration/time.Second) {
		return v
	}
	v.ActivatedAt = &state.ActivatedAt
	v.ExpiresAt = &state.ExpiresAt
	v.Status = state.Status
	if v.Status != "valid" && v.Status != "expired" && v.Status != "clock_rollback" {
		v.Status = "unavailable"
	}
	// Local time can shorten availability, never revive durable terminal state.
	if v.Status == "valid" && now.Unix() >= state.ExpiresAt {
		v.Status = "expired"
	}
	v.EnterpriseAvailable = v.Status == "valid"
	v.ConfigurationReadOnly = !v.EnterpriseAvailable
	return v
}

// TrustConfigured says this build carries at least one vendor public key, so
// a licence or a trial can be verified. A source build ships the empty
// catalog: no key can be checked, and the editions are not enforced there;
// the m7gtw Enterprise License still governs production use.
func TrustConfigured() bool {
	keys, err := ParseTrust(trustJSON)
	return err == nil && len(keys) > 0
}

// UseTrustForTest replaces the trust catalog for a test in another package
// and returns the function that restores it. Production code never calls it.
func UseTrustForTest(raw []byte) (restore func()) {
	old := trustJSON
	trustJSON = raw
	return func() { trustJSON = old }
}
