package secretmanager

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// The secret store clients of secret_manager, under the m7gtw
// Enterprise License: HashiCorp Vault (KV v2) and CyberArk Conjur
// here, the cloud stores in sources_cloud.go. Each registers its kind with
// internal/config, whose manager owns the cache, the refresh, the allow list
// and the status; a build without this package has no kind to offer and
// refuses the block at startup.

// secretValueMax bounds one answer of a store.
const secretValueMax = 64 << 10

func init() {
	config.RegisterSecretSource("hashicorp_vault", func(cfg config.SecretManagerConfig, client *http.Client) (config.SecretSource, error) {
		return &vaultSource{cfg: cfg, base: strings.TrimSuffix(cfg.Address, "/"), client: client}, nil
	})
	config.RegisterSecretSource("cyberark_conjur", func(cfg config.SecretManagerConfig, client *http.Client) (config.SecretSource, error) {
		return &conjurSource{cfg: cfg, base: strings.TrimSuffix(cfg.Address, "/"), client: client}, nil
	})
}

func readBounded(r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, secretValueMax+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > secretValueMax {
		return nil, errors.New("secret manager answer exceeds 64 KiB")
	}
	return raw, nil
}

func statusErr(code int) error {
	switch {
	case code == 404:
		return config.ErrSecretNotFound
	case code == 401 || code == 403:
		return config.ErrSecretDenied
	case code >= 500:
		return config.ErrSecretUnavailable
	}
	return fmt.Errorf("secret manager status %d", code)
}

// HashiCorp Vault, KV version 2.
type vaultSource struct {
	cfg     config.SecretManagerConfig
	base    string
	client  *http.Client
	mu      sync.Mutex
	token   string
	expires time.Time
}

func (v *vaultSource) login(ctx context.Context, force bool) (string, error) {
	if v.cfg.Auth == "token" {
		if t := config.LocalSecret(v.cfg.TokenEnv); t != "" {
			return t, nil
		}
		return "", config.ErrSecretDenied
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !force && v.token != "" && time.Now().Before(v.expires) {
		return v.token, nil
	}
	mount := v.cfg.AppRoleMount
	if mount == "" {
		mount = "approle"
	}
	body, _ := json.Marshal(map[string]string{"role_id": config.LocalSecret(v.cfg.RoleIDEnv), "secret_id": config.LocalSecret(v.cfg.SecretIDEnv)})
	req, err := http.NewRequestWithContext(ctx, "POST", v.base+"/v1/auth/"+mount+"/login", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	v.namespace(req)
	resp, err := v.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		if resp.StatusCode == 400 {
			return "", config.ErrSecretDenied // Vault answers 400 to a wrong role or secret ID
		}
		return "", statusErr(resp.StatusCode)
	}
	raw, err := readBounded(resp.Body)
	if err != nil {
		return "", err
	}
	var doc struct {
		Auth struct {
			ClientToken   string `json:"client_token"`
			LeaseDuration int    `json:"lease_duration"`
		} `json:"auth"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Auth.ClientToken == "" {
		return "", errors.New("vault login answer has no token")
	}
	lease := time.Duration(doc.Auth.LeaseDuration) * time.Second
	if lease <= 0 || lease > time.Hour {
		lease = time.Hour
	}
	// Renew well before the lease ends instead of tracking renewals.
	v.token, v.expires = doc.Auth.ClientToken, time.Now().Add(lease*8/10)
	return v.token, nil
}

func (v *vaultSource) namespace(req *http.Request) {
	if v.cfg.Namespace != "" {
		req.Header.Set("X-Vault-Namespace", v.cfg.Namespace)
	}
}

func (v *vaultSource) Fetch(ctx context.Context, name string) (string, error) {
	mount, field := v.cfg.Mount, v.cfg.Field
	if mount == "" {
		mount = "secret"
	}
	if field == "" {
		field = "key" // one secret per name, value in "key"
	}
	path := name
	if v.cfg.PathPrefix != "" {
		path = v.cfg.PathPrefix + "/" + name
	}
	if explicit, explicitField, ok := v.cfg.ExplicitPath(name); ok {
		path = explicit
		if field = explicitField; field == "" {
			field = "key"
		}
	}
	for attempt := 0; ; attempt++ {
		token, err := v.login(ctx, attempt > 0)
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, "GET", v.base+"/v1/"+mount+"/data/"+path, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("X-Vault-Token", token)
		v.namespace(req)
		resp, err := v.client.Do(req)
		if err != nil {
			return "", err
		}
		raw, rerr := readBounded(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == 403 && v.cfg.Auth == "approle" && attempt == 0 {
			continue // an expired or revoked token: log in again once
		}
		if resp.StatusCode != 200 {
			return "", statusErr(resp.StatusCode)
		}
		if rerr != nil {
			return "", rerr
		}
		var doc struct {
			Data struct {
				Data map[string]any `json:"data"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &doc) != nil {
			return "", errors.New("vault answer is not KV v2")
		}
		value, ok := doc.Data.Data[field].(string)
		if !ok || value == "" {
			return "", config.ErrSecretNotFound
		}
		return value, nil
	}
}

// CyberArk Conjur (Secrets Manager, Self-Hosted and the open-source server).
type conjurSource struct {
	cfg     config.SecretManagerConfig
	base    string
	client  *http.Client
	mu      sync.Mutex
	token   string
	expires time.Time
}

func (c *conjurSource) login(ctx context.Context, force bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !force && c.token != "" && time.Now().Before(c.expires) {
		return c.token, nil
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+"/authn/"+url.PathEscape(c.cfg.Account)+"/"+url.PathEscape(c.cfg.Login)+"/authenticate", strings.NewReader(config.LocalSecret(c.cfg.APIKeyEnv)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept-Encoding", "base64")
	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", statusErr(resp.StatusCode)
	}
	raw, err := readBounded(resp.Body)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(raw))
	if _, err := base64.StdEncoding.DecodeString(token); err != nil || token == "" {
		return "", errors.New("conjur login answer is not a base64 token")
	}
	// Conjur access tokens last eight minutes.
	c.token, c.expires = token, time.Now().Add(6*time.Minute)
	return token, nil
}

func (c *conjurSource) Fetch(ctx context.Context, name string) (string, error) {
	id := name
	if c.cfg.PathPrefix != "" {
		id = c.cfg.PathPrefix + "/" + name
	}
	if explicit, _, ok := c.cfg.ExplicitPath(name); ok {
		id = explicit
	}
	for attempt := 0; ; attempt++ {
		token, err := c.login(ctx, attempt > 0)
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, "GET", c.base+"/secrets/"+url.PathEscape(c.cfg.Account)+"/variable/"+url.PathEscape(id), nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", `Token token="`+token+`"`)
		resp, err := c.client.Do(req)
		if err != nil {
			return "", err
		}
		raw, rerr := readBounded(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == 401 && attempt == 0 {
			continue
		}
		if resp.StatusCode != 200 {
			return "", statusErr(resp.StatusCode)
		}
		if rerr != nil {
			return "", rerr
		}
		if len(raw) == 0 {
			return "", config.ErrSecretNotFound
		}
		return string(raw), nil
	}
}
