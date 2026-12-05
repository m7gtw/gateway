// Package extensions is the sandboxed WebAssembly extension runtime.
//
// A plugin is a WebAssembly module plus a manifest, signed offline with an
// Ed25519 key the operator trusts in the boot configuration. The module runs
// in process on wazero (pure Go, no CGO), with WASI preview 1 but without
// a file system, environment, arguments, sockets or a real clock. The only
// way out of the sandbox is the host functions of the "m7gtw" import module,
// and a module may link only the host functions its manifest was approved
// for. Each call gets a fresh instance, so no memory survives a call or is
// shared between teams.
package extensions

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// ABI is the host interface version a manifest targets.
const ABI = "m7gtw-ext-v1"

// SignatureContext prefixes every signed payload, so an extension signature
// can never be replayed as a skill signature or any other Ed25519 message.
const SignatureContext = "m7gtw extension signature v1\n"

// Kinds of extension and the hooks they serve.
const (
	KindGuardrail = "guardrail"
)

// Runtimes of a plugin payload. A manifest without a runtime is a
// WebAssembly module; "javascript" is JavaScript source run by the pinned
// QuickJS engine inside the same sandbox. The runtime is part of
// the signed manifest, so a signature never moves a payload to the other
// runtime.
const (
	RuntimeWasm       = "wasm"
	RuntimeJavaScript = "javascript"
)

// Host functions a manifest can request. input_len, input_read, output_write
// and result_read are always linked: they only move the call's own bytes.
const (
	HostHTTPCall = "http_call"
)

// GrantableHostFunctions are the host functions that need a manifest grant.
var GrantableHostFunctions = []string{HostHTTPCall}

var (
	idPattern      = lazyregexp.New(`^[a-z][a-z0-9-]{1,63}$`)
	versionPattern = lazyregexp.New(`^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)
	secretPattern  = lazyregexp.New(`^[A-Z][A-Z0-9_]{0,63}$`)
	keyIDPattern   = lazyregexp.New(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// ValidID reports whether id is a valid extension ID.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// ValidVersion reports whether v is a MAJOR.MINOR.PATCH version.
func ValidVersion(v string) bool { return versionPattern.MatchString(v) }

// ValidSecretName reports whether name may name a per-team secret.
func ValidSecretName(name string) bool { return secretPattern.MatchString(name) }

// Limits are what a manifest asks for; the boot ceilings cap them.
type Limits struct {
	MemoryPages    int `json:"memory_pages"`
	TimeoutMS      int `json:"timeout_ms"`
	MaxOutputBytes int `json:"max_output_bytes"`
	MaxHTTPCalls   int `json:"max_http_calls,omitempty"`
}

// Manifest describes a plugin version. Every field is covered by the
// signature, so approving a version can never widen what it was signed for.
type Manifest struct {
	ID          string `json:"id"`
	Version     string `json:"version"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Kind        string `json:"kind"`
	// Runtime is omitted for WebAssembly (the encoding of every manifest
	// signed before JavaScript plugins existed) or "javascript".
	Runtime       string   `json:"runtime,omitempty"`
	ABI           string   `json:"abi"`
	HostFunctions []string `json:"host_functions"`
	// Egress is the most the plugin may reach through http_call: exact
	// origins (scheme://host[:port]). A team binding can only narrow it.
	Egress []string `json:"egress"`
	// Secrets are names a plugin may reference in http_call headers. The
	// value never enters the sandbox.
	Secrets []string `json:"secrets"`
	Limits  Limits   `json:"limits"`
}

// Validate checks shape and normalization: lists must be sorted and unique so
// that a manifest has exactly one canonical encoding.
func (m Manifest) Validate() error {
	switch {
	case !ValidID(m.ID):
		return errors.New("manifest id must be 2-64 lowercase letters, digits or '-' starting with a letter")
	case !ValidVersion(m.Version):
		return errors.New("manifest version must be MAJOR.MINOR.PATCH")
	case strings.TrimSpace(m.Name) == "" || len(m.Name) > 120 || strings.ContainsAny(m.Name, "\x00\r\n"):
		return errors.New("manifest name must be 1-120 characters on one line")
	case len(m.Description) > 500 || strings.ContainsRune(m.Description, 0):
		return errors.New("manifest description is limited to 500 characters")
	case m.Kind != KindGuardrail:
		return errors.New("manifest kind must be guardrail")
	case m.Runtime != "" && m.Runtime != RuntimeJavaScript:
		return errors.New("manifest runtime must be omitted (WebAssembly) or javascript")
	case m.ABI != ABI:
		return fmt.Errorf("manifest abi must be %s", ABI)
	}
	if err := sortedUnique("host_functions", m.HostFunctions, 4, func(v string) bool { return slices.Contains(GrantableHostFunctions, v) }); err != nil {
		return err
	}
	if err := sortedUnique("egress", m.Egress, 16, ValidOrigin); err != nil {
		return err
	}
	if err := sortedUnique("secrets", m.Secrets, 16, ValidSecretName); err != nil {
		return err
	}
	http := slices.Contains(m.HostFunctions, HostHTTPCall)
	if !http && (len(m.Egress) > 0 || len(m.Secrets) > 0 || m.Limits.MaxHTTPCalls > 0) {
		return errors.New("manifest egress, secrets and max_http_calls need the http_call host function")
	}
	if http && len(m.Egress) == 0 {
		return errors.New("manifest with http_call must name at least one egress origin")
	}
	l := m.Limits
	switch {
	case l.MemoryPages < 1 || l.MemoryPages > 65536:
		return errors.New("manifest limits.memory_pages must be 1-65536")
	case l.TimeoutMS < 1 || l.TimeoutMS > 60000:
		return errors.New("manifest limits.timeout_ms must be 1-60000")
	case l.MaxOutputBytes < 1 || l.MaxOutputBytes > 16<<20:
		return errors.New("manifest limits.max_output_bytes must be 1-16777216")
	case l.MaxHTTPCalls < 0 || l.MaxHTTPCalls > 64:
		return errors.New("manifest limits.max_http_calls must be 0-64")
	}
	return nil
}

func sortedUnique(field string, values []string, max int, valid func(string) bool) error {
	if len(values) > max {
		return fmt.Errorf("manifest %s allows at most %d entries", field, max)
	}
	for i, v := range values {
		if !valid(v) {
			return fmt.Errorf("manifest %s has an invalid entry", field)
		}
		if i > 0 && values[i-1] >= v {
			return fmt.Errorf("manifest %s must be sorted and unique", field)
		}
	}
	return nil
}

// RuntimeName is the payload runtime: wasm or javascript.
func (m Manifest) RuntimeName() string {
	if m.Runtime == RuntimeJavaScript {
		return RuntimeJavaScript
	}
	return RuntimeWasm
}

// ValidOrigin accepts scheme://host[:port] with http or https and nothing
// else: no path, user, query or fragment.
func ValidOrigin(v string) bool {
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || u.ForceQuery {
		return false
	}
	return u.Scheme+"://"+u.Host == v && strings.ToLower(v) == v
}

// DecodeManifest parses a manifest strictly: unknown fields are refused and
// the encoding must be canonical after decoding.
func DecodeManifest(raw []byte) (Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, errors.New("manifest is not valid JSON for the extension manifest schema")
	}
	if dec.More() {
		return Manifest{}, errors.New("manifest has trailing data")
	}
	if m.HostFunctions == nil {
		m.HostFunctions = []string{}
	}
	if m.Egress == nil {
		m.Egress = []string{}
	}
	if m.Secrets == nil {
		m.Secrets = []string{}
	}
	return m, m.Validate()
}

// Canonical is the exact encoding that is signed and stored.
func (m Manifest) Canonical() []byte {
	if m.HostFunctions == nil {
		m.HostFunctions = []string{}
	}
	if m.Egress == nil {
		m.Egress = []string{}
	}
	if m.Secrets == nil {
		m.Secrets = []string{}
	}
	out, _ := json.Marshal(m)
	return out
}

// ModuleDigest is the hex SHA-256 of the module bytes.
func ModuleDigest(module []byte) string {
	sum := sha256.Sum256(module)
	return hex.EncodeToString(sum[:])
}

// SigningPayload is the exact byte string a publisher signs: the context line
// and the hex SHA-256 of the canonical manifest joined to the module digest.
func SigningPayload(m Manifest, moduleSHA256 string) []byte {
	doc, _ := json.Marshal(struct {
		Manifest     json.RawMessage `json:"manifest"`
		ModuleSHA256 string          `json:"module_sha256"`
	}{m.Canonical(), moduleSHA256})
	sum := sha256.Sum256(doc)
	return []byte(SignatureContext + hex.EncodeToString(sum[:]))
}

// Signature is a detached Ed25519 signature over SigningPayload.
type Signature struct {
	KeyID string `json:"key_id"`
	Value string `json:"value"`
}

// TrustedKey is one boot-trusted publisher key.
type TrustedKey struct {
	ID        string
	PublicKey string
}

// Signature verdicts.
const (
	SignatureVerified  = "verified"
	SignatureUnsigned  = "unsigned"
	SignatureUntrusted = "untrusted_key"
	SignatureInvalid   = "invalid"
)

// Verify reports the verdict of sig over (m, moduleSHA256) against the
// trusted keys. A key that is no longer trusted makes every signature it
// made untrusted_key, which is how a key is revoked.
func Verify(keys []TrustedKey, m Manifest, moduleSHA256 string, sig *Signature) string {
	if sig == nil || sig.KeyID == "" && sig.Value == "" {
		return SignatureUnsigned
	}
	raw, err := base64.StdEncoding.DecodeString(sig.Value)
	if err != nil || len(raw) != ed25519.SignatureSize || !keyIDPattern.MatchString(sig.KeyID) {
		return SignatureInvalid
	}
	for _, k := range keys {
		if k.ID != sig.KeyID {
			continue
		}
		pub, err := base64.StdEncoding.DecodeString(k.PublicKey)
		if err == nil && len(pub) == ed25519.PublicKeySize && ed25519.Verify(ed25519.PublicKey(pub), SigningPayload(m, moduleSHA256), raw) {
			return SignatureVerified
		}
		return SignatureInvalid
	}
	return SignatureUntrusted
}

// Sign signs (m, module) with private; used by the offline extsign tool and
// tests, never by the server, which holds no private key.
func Sign(m Manifest, module []byte, keyID string, private ed25519.PrivateKey) Signature {
	return Signature{KeyID: keyID, Value: base64.StdEncoding.EncodeToString(ed25519.Sign(private, SigningPayload(m, ModuleDigest(module))))}
}
