package config

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Skill signing. A publisher signs a skill's identity, metadata
// and files offline with an Ed25519 key; the operator names the publisher
// public keys it trusts in the boot YAML. Grants, the owner team and the
// published flag are distribution decisions of the gateway administrator and
// are not signed. Runtime configuration (API overrides) cannot add a trusted
// key: the list is boot trust, like the operator keyrings.

const (
	MaxSkillTrustedKeys = 16
	// SkillSignatureContext prefixes every signed payload so a skill signature
	// can never be replayed as another kind of Ed25519 message.
	SkillSignatureContext = "m7gtw skill signature v1\n"
)

var skillKeyID = lazyregexp.New(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// SkillSignature is a detached Ed25519 signature over SkillSigningPayload.
type SkillSignature struct {
	KeyID string `yaml:"key_id" json:"key_id"`
	Value string `yaml:"value" json:"value"`
}

type SkillTrustedKey struct {
	ID        string `yaml:"id" json:"id"`
	PublicKey string `yaml:"public_key" json:"public_key"`
}

type SkillSigningConfig struct {
	TrustedKeys []SkillTrustedKey `yaml:"trusted_keys" json:"trusted_keys"`
}

func (c SkillSigningConfig) Clone() SkillSigningConfig {
	if c.TrustedKeys == nil {
		return SkillSigningConfig{}
	}
	return SkillSigningConfig{TrustedKeys: append([]SkillTrustedKey{}, c.TrustedKeys...)}
}

func (c SkillSigningConfig) Validate() error {
	if len(c.TrustedKeys) > MaxSkillTrustedKeys {
		return errors.New("skill_signing.trusted_keys allows at most 16 keys")
	}
	seen := map[string]bool{}
	for _, k := range c.TrustedKeys {
		if !skillKeyID.MatchString(k.ID) || seen[k.ID] {
			return errors.New("skill_signing.trusted_keys[].id must be unique: 1-64 lowercase letters, digits, '.', '_' or '-'")
		}
		seen[k.ID] = true
		if _, ok := decodeSkillPublicKey(k.PublicKey); !ok {
			return errors.New("skill_signing.trusted_keys[].public_key must be a base64 Ed25519 public key (32 bytes)")
		}
	}
	return nil
}

// Fingerprints are the short public identity shown in views: the first 16
// hex characters of SHA-256 over the raw public key.
func (c SkillSigningConfig) Fingerprints() []map[string]string {
	out := []map[string]string{}
	for _, k := range c.TrustedKeys {
		raw, _ := decodeSkillPublicKey(k.PublicKey)
		sum := sha256.Sum256(raw)
		out = append(out, map[string]string{"id": k.ID, "fingerprint": hex.EncodeToString(sum[:8])})
	}
	return out
}

func decodeSkillPublicKey(v string) (ed25519.PublicKey, bool) {
	raw, err := base64.StdEncoding.DecodeString(v)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, false
	}
	return ed25519.PublicKey(raw), true
}

func validSkillSignatureShape(s SkillSignature) bool {
	raw, err := base64.StdEncoding.DecodeString(s.Value)
	return skillKeyID.MatchString(s.KeyID) && err == nil && len(raw) == ed25519.SignatureSize
}

// SkillSigningPayload is the exact byte string a publisher signs: the context
// line followed by the hex SHA-256 of canonical JSON holding the skill ID,
// name, description and the files hash.
func SkillSigningPayload(v SkillDefinition) []byte {
	doc, _ := json.Marshal(struct {
		Description string `json:"description"`
		FilesSHA256 string `json:"files_sha256"`
		ID          string `json:"id"`
		Name        string `json:"name"`
	}{v.Description, SkillFilesHash(v.Files), v.ID, v.Name})
	sum := sha256.Sum256(doc)
	return []byte(SkillSignatureContext + hex.EncodeToString(sum[:]))
}

// Signature states reported by views and enforced under skill_signing.
const (
	SkillSignatureUnsigned  = "unsigned"
	SkillSignatureVerified  = "verified"
	SkillSignatureUntrusted = "untrusted_key"
	SkillSignatureInvalid   = "invalid"
)

// SkillSignatureState verifies v's signature against the trusted keys. A
// signature whose key is not trusted (never configured, or removed to revoke
// it) is untrusted_key; a bad signature by a trusted key is invalid.
func (c SkillSigningConfig) SkillSignatureState(v SkillDefinition) (string, string) {
	if v.Signature == nil {
		return SkillSignatureUnsigned, ""
	}
	sig, err := base64.StdEncoding.DecodeString(v.Signature.Value)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return SkillSignatureInvalid, v.Signature.KeyID
	}
	for _, k := range c.TrustedKeys {
		if k.ID != v.Signature.KeyID {
			continue
		}
		key, ok := decodeSkillPublicKey(k.PublicKey)
		if ok && ed25519.Verify(key, SkillSigningPayload(v), sig) {
			return SkillSignatureVerified, k.ID
		}
		return SkillSignatureInvalid, k.ID
	}
	return SkillSignatureUntrusted, v.Signature.KeyID
}

// SignSkill returns v with a signature by the given private key; it is used
// by the offline publisher tool and tests, never by the server.
func SignSkill(v SkillDefinition, keyID string, private ed25519.PrivateKey) SkillDefinition {
	v.Signature = &SkillSignature{KeyID: keyID, Value: base64.StdEncoding.EncodeToString(ed25519.Sign(private, SkillSigningPayload(v)))}
	return v
}
