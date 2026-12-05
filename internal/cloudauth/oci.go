package cloudauth

import (
	"bufio"
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// OCI API signing keys: the identity in an OCI CLI config file
// (~/.oci/config, or OCI_CONFIG_FILE) signs each request with the draft
// HTTP Signatures scheme OCI uses. The private key stays in its file; the
// gateway reads it once and never logs or returns it.

type OCISigner interface {
	Sign(req *http.Request, body []byte, now time.Time) error
	// Tenancy is the root compartment, the default for calls that need one.
	Tenancy() (string, error)
}

type ociIdentity struct {
	keyID, tenancy string
	key            *rsa.PrivateKey
}

type ociCached struct {
	mu      sync.Mutex
	profile string
	env     Env
	id      *ociIdentity
	err     error
	loaded  time.Time
}

// NewOCI returns a signer for the profile (DEFAULT when empty) of the OCI
// config file.
func NewOCI(profile string, env Env) OCISigner {
	if profile == "" {
		profile = "DEFAULT"
	}
	return &ociCached{profile: profile, env: env.withDefaults()}
}

func (c *ociCached) identity() (*ociIdentity, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// A failure is retried after a minute, so a key put in place later is
	// picked up without a restart.
	if c.id == nil && (c.err == nil || c.env.Now().Sub(c.loaded) > time.Minute) {
		c.id, c.err = loadOCIIdentity(c.env, c.profile)
		c.loaded = c.env.Now()
	}
	return c.id, c.err
}

func (c *ociCached) Tenancy() (string, error) {
	id, err := c.identity()
	if err != nil {
		return "", err
	}
	return id.tenancy, nil
}

func (c *ociCached) Sign(req *http.Request, body []byte, now time.Time) error {
	id, err := c.identity()
	if err != nil {
		return err
	}
	return SignOCI(req, body, id.keyID, id.key, now)
}

// SignOCI signs req as OCI expects: date, (request-target) and host always;
// for a body, its length, type and SHA-256 too.
func SignOCI(req *http.Request, body []byte, keyID string, key *rsa.PrivateKey, now time.Time) error {
	req.Header.Set("Date", now.UTC().Format(http.TimeFormat))
	host := req.URL.Host
	if req.Host != "" {
		host = req.Host
	}
	target := strings.ToLower(req.Method) + " " + req.URL.RequestURI()
	lines := []string{"date: " + req.Header.Get("Date"), "(request-target): " + target, "host: " + host}
	headers := "date (request-target) host"
	if req.Method == http.MethodPost || req.Method == http.MethodPut || req.Method == http.MethodPatch {
		sum := sha256.Sum256(body)
		req.Header.Set("x-content-sha256", base64.StdEncoding.EncodeToString(sum[:]))
		req.Header.Set("Content-Length", strconv.Itoa(len(body)))
		if req.Header.Get("Content-Type") == "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.ContentLength = int64(len(body))
		lines = append(lines, "content-length: "+strconv.Itoa(len(body)), "content-type: "+req.Header.Get("Content-Type"), "x-content-sha256: "+req.Header.Get("x-content-sha256"))
		headers += " content-length content-type x-content-sha256"
	}
	digest := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	sig, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, digest[:])
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", fmt.Sprintf(`Signature version="1",keyId="%s",algorithm="rsa-sha256",headers="%s",signature="%s"`, keyID, headers, base64.StdEncoding.EncodeToString(sig)))
	return nil
}

func loadOCIIdentity(env Env, profile string) (*ociIdentity, error) {
	path := env.Getenv("OCI_CONFIG_FILE")
	if path == "" {
		home := env.Getenv("HOME")
		if home == "" {
			return nil, errors.New("oci: HOME is not set")
		}
		path = filepath.Join(home, ".oci", "config")
	}
	raw, err := env.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("oci: read config: %w", err)
	}
	values, err := ociProfile(raw, profile)
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"user", "tenancy", "fingerprint", "key_file"} {
		if values[k] == "" {
			return nil, fmt.Errorf("oci: profile %s has no %s", profile, k)
		}
	}
	if values["pass_phrase"] != "" {
		return nil, errors.New("oci: encrypted API keys are not supported; use an unencrypted key file readable only by the gateway")
	}
	keyFile := values["key_file"]
	if strings.HasPrefix(keyFile, "~/") {
		keyFile = filepath.Join(env.Getenv("HOME"), keyFile[2:])
	}
	pemBytes, err := env.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("oci: read key file: %w", err)
	}
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("oci: key file is not PEM")
	}
	var key *rsa.PrivateKey
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("oci: API keys are RSA")
		}
		key = rk
	} else if key, err = x509.ParsePKCS1PrivateKey(block.Bytes); err != nil {
		return nil, errors.New("oci: key file is not an RSA private key")
	}
	return &ociIdentity{keyID: values["tenancy"] + "/" + values["user"] + "/" + values["fingerprint"], tenancy: values["tenancy"], key: key}, nil
}

// ociProfile reads one [profile] of the INI-style OCI config.
func ociProfile(raw []byte, profile string) (map[string]string, error) {
	values := map[string]string{}
	found, in := false, false
	s := bufio.NewScanner(bytes.NewReader(raw))
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		switch {
		case line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";"):
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			in = strings.TrimSpace(line[1:len(line)-1]) == profile
			found = found || in
		case in:
			if k, v, ok := strings.Cut(line, "="); ok {
				values[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
	}
	if !found {
		return nil, fmt.Errorf("oci: profile %s not found", profile)
	}
	return values, nil
}
