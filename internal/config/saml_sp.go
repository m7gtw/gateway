package config

import (
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"strings"
	"time"
)

// SAMLServiceProviderKeys names the service provider's own RSA key pairs.
// They are boot references to secrets, never values in YAML, the
// database or the API: the current pair decrypts EncryptedAssertion, signs
// LogoutRequest and is published in metadata; the previous pair only decrypts,
// so the IdP can move to the new certificate at its own pace.
type SAMLServiceProviderKeys struct {
	KeyEnv                 string `yaml:"key_env" json:"-"`
	CertificateEnv         string `yaml:"certificate_env" json:"-"`
	PreviousKeyEnv         string `yaml:"previous_key_env" json:"-"`
	PreviousCertificateEnv string `yaml:"previous_certificate_env" json:"-"`
}

// SAMLKeyPair is one parsed service provider key pair. The private key never
// leaves the process; only Certificate is published.
type SAMLKeyPair struct {
	Key         *rsa.PrivateKey
	Certificate *x509.Certificate
}

var errSAMLSPKeys = errors.New("SAML service provider keys require environment variable names of an RSA private key of at least 2048 bits and its matching certificate, the previous pair only together and distinct")

func (k SAMLServiceProviderKeys) validNames() bool {
	for _, name := range []string{k.KeyEnv, k.CertificateEnv} {
		if !storageEnvName.MatchString(name) {
			return false
		}
	}
	if (k.PreviousKeyEnv == "") != (k.PreviousCertificateEnv == "") {
		return false
	}
	for _, name := range []string{k.PreviousKeyEnv, k.PreviousCertificateEnv} {
		if name != "" && !storageEnvName.MatchString(name) {
			return false
		}
	}
	return true
}

func parseSAMLKeyPair(keyPEM, certPEM string, now time.Time) (SAMLKeyPair, error) {
	block, rest := pem.Decode([]byte(strings.TrimSpace(keyPEM)))
	if block == nil || len(bytes.TrimSpace(rest)) != 0 {
		return SAMLKeyPair{}, errSAMLSPKeys
	}
	var key *rsa.PrivateKey
	switch block.Type {
	case "RSA PRIVATE KEY":
		k, e := x509.ParsePKCS1PrivateKey(block.Bytes)
		if e != nil {
			return SAMLKeyPair{}, errSAMLSPKeys
		}
		key = k
	case "PRIVATE KEY":
		k, e := x509.ParsePKCS8PrivateKey(block.Bytes)
		rsaKey, ok := k.(*rsa.PrivateKey)
		if e != nil || !ok {
			return SAMLKeyPair{}, errSAMLSPKeys
		}
		key = rsaKey
	default:
		return SAMLKeyPair{}, errSAMLSPKeys
	}
	certBlock, rest := pem.Decode([]byte(strings.TrimSpace(certPEM)))
	if certBlock == nil || certBlock.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return SAMLKeyPair{}, errSAMLSPKeys
	}
	cert, e := x509.ParseCertificate(certBlock.Bytes)
	if e != nil || key.N.BitLen() < 2048 || cert.PublicKeyAlgorithm != x509.RSA {
		return SAMLKeyPair{}, errSAMLSPKeys
	}
	public, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok || !public.Equal(&key.PublicKey) || now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) {
		return SAMLKeyPair{}, errSAMLSPKeys
	}
	return SAMLKeyPair{Key: key, Certificate: cert}, nil
}

// Pairs reads and parses the referenced secrets now. Secret files are re-read
// by Secret, so replacing a mounted file rotates the pair without a restart.
// The current pair comes first.
func (k SAMLServiceProviderKeys) Pairs(now time.Time) ([]SAMLKeyPair, error) {
	if !k.validNames() {
		return nil, errSAMLSPKeys
	}
	current, e := parseSAMLKeyPair(Secret(k.KeyEnv), Secret(k.CertificateEnv), now)
	if e != nil {
		return nil, e
	}
	out := []SAMLKeyPair{current}
	if k.PreviousKeyEnv != "" {
		// The previous pair only helps an IdP that has not moved yet: once it
		// expires or cannot be read it is dropped, never fatal for the
		// current pair.
		previous, e := parseSAMLKeyPair(Secret(k.PreviousKeyEnv), Secret(k.PreviousCertificateEnv), now)
		if e == nil {
			if bytes.Equal(previous.Certificate.Raw, current.Certificate.Raw) || previous.Key.Equal(current.Key) {
				return nil, errSAMLSPKeys
			}
			out = append(out, previous)
		}
	}
	return out, nil
}

// SAMLSPKeyPairs returns the configured pairs, or an error when none are
// configured or they cannot be read.
func (c *Config) SAMLSPKeyPairs(now time.Time) ([]SAMLKeyPair, error) {
	if c.Admin.SAMLServiceProvider == nil {
		return nil, errSAMLSPKeys
	}
	return c.Admin.SAMLServiceProvider.Pairs(now)
}

func (c *Config) validateSAMLServiceProvider() error {
	k := c.Admin.SAMLServiceProvider
	needed := c.Features["saml_encrypted_assertions"] || c.Features["saml_single_logout"]
	if k == nil {
		if needed {
			return errors.New("saml_encrypted_assertions and saml_single_logout require admin.saml_service_provider keys")
		}
		return nil
	}
	if !k.validNames() {
		return errSAMLSPKeys
	}
	if needed {
		if !c.Features["saml_login"] {
			return errors.New("saml_encrypted_assertions and saml_single_logout require saml_login")
		}
		if _, e := k.Pairs(time.Now()); e != nil {
			return e
		}
	}
	return nil
}

func CloneSAMLServiceProvider(k *SAMLServiceProviderKeys) *SAMLServiceProviderKeys {
	if k == nil {
		return nil
	}
	v := *k
	return &v
}
