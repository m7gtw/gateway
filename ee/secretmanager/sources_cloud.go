package secretmanager

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
)

// Cloud secret managers: AWS Secrets Manager, Google Secret
// Manager and Azure Key Vault, with the same name lookup, cache and failure
// rules as Vault and Conjur. The cloud credential comes from the gateway's
// workload identity (IRSA, Pod Identity, GKE/Azure workload identity, the
// metadata server) or the developer's CLI session, never from the store.

func init() {
	// AWS and Google derive their endpoint; an address overrides it (a VPC
	// endpoint, or a local stand-in for tests).
	config.RegisterSecretSource("aws_secrets_manager", func(cfg config.SecretManagerConfig, client *http.Client) (config.SecretSource, error) {
		base := strings.TrimSuffix(cfg.Address, "/")
		if base == "" {
			base = "https://secretsmanager." + cfg.Region + ".amazonaws.com"
		}
		return &awsSecretsSource{cfg: cfg, endpoint: base, client: client, creds: newAWSCredentials(cfg.Credential, cfg.Region, cfg.Profile)}, nil
	})
	config.RegisterSecretSource("gcp_secret_manager", func(cfg config.SecretManagerConfig, client *http.Client) (config.SecretSource, error) {
		base := strings.TrimSuffix(cfg.Address, "/")
		if base == "" {
			base = "https://secretmanager.googleapis.com"
		}
		return &gcpSecretsSource{cfg: cfg, endpoint: base, client: client, tokens: newGoogleTokens()}, nil
	})
	config.RegisterSecretSource("azure_key_vault", func(cfg config.SecretManagerConfig, client *http.Client) (config.SecretSource, error) {
		return &azureSecretsSource{cfg: cfg, base: strings.TrimSuffix(cfg.Address, "/"), client: client, tokens: newAzureTokens(cfg.Credential)}, nil
	})
}

// Token sources are variables so tests can stand in for the clouds.
var (
	newGoogleTokens = func() cloudauth.TokenSource { return cloudauth.NewGoogle("", cloudauth.Env{}) }
	newAzureTokens  = func(credential string) cloudauth.TokenSource {
		return cloudauth.NewAzure(credential, "https://vault.azure.net/.default", cloudauth.Env{})
	}
	newAWSCredentials = func(credential, region, profile string) cloudauth.AWSSource {
		return cloudauth.NewAWS(credential, region, profile, cloudauth.Env{})
	}
)

// credentialErr marks a failure to obtain the gateway's own cloud credential
// (metadata endpoint, token exchange, CLI session). It is transient and not
// a refusal by the secret manager: reporting it as denied sent operators to
// the store's access policy. The fetch is retried like any outage and the
// last good value is kept meanwhile.
func credentialErr(err error) error {
	return fmt.Errorf("%w: %w", config.ErrSecretCredential, err)
}

// jsonField picks one key from a JSON object secret, the common layout of a
// cloud secret that holds several values.
func jsonField(value, field string) (string, error) {
	if field == "" {
		return value, nil
	}
	var obj map[string]any
	if json.Unmarshal([]byte(value), &obj) != nil {
		return "", config.ErrSecretNotFound
	}
	v, ok := obj[field].(string)
	if !ok || v == "" {
		return "", config.ErrSecretNotFound
	}
	return v, nil
}

// AWS Secrets Manager, GetSecretValue over the JSON 1.1 protocol.
type awsSecretsSource struct {
	cfg      config.SecretManagerConfig
	endpoint string
	client   *http.Client
	creds    cloudauth.AWSSource
}

func (a *awsSecretsSource) Fetch(ctx context.Context, name string) (string, error) {
	id, field := name, a.cfg.Field
	if a.cfg.PathPrefix != "" {
		id = a.cfg.PathPrefix + "/" + name
	}
	if explicit, explicitField, ok := a.cfg.ExplicitPath(name); ok {
		id, field = explicit, explicitField
	}
	creds, err := a.creds.Credentials(ctx)
	if err != nil {
		return "", credentialErr(err)
	}
	body, _ := json.Marshal(map[string]string{"SecretId": id})
	req, err := http.NewRequestWithContext(ctx, "POST", a.endpoint+"/", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "secretsmanager.GetSecretValue")
	cloudauth.SignV4(req, body, creds, a.cfg.Region, "secretsmanager", time.Now())
	resp, err := a.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := readBounded(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != 200 {
		// Secrets Manager answers 400 with the exception in __type.
		var e struct {
			Type string `json:"__type"`
		}
		_ = json.Unmarshal(raw, &e)
		t := e.Type[strings.LastIndex(e.Type, "#")+1:]
		switch {
		case t == "ResourceNotFoundException":
			return "", config.ErrSecretNotFound
		case t == "AccessDeniedException" || t == "UnrecognizedClientException" || t == "ExpiredTokenException" || t == "InvalidSignatureException" || t == "DecryptionFailure":
			return "", config.ErrSecretDenied
		}
		return "", statusErr(resp.StatusCode)
	}
	var doc struct {
		SecretString *string `json:"SecretString"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.SecretString == nil || *doc.SecretString == "" {
		// A binary-only secret is not a credential string.
		return "", config.ErrSecretNotFound
	}
	return jsonField(*doc.SecretString, field)
}

// Google Secret Manager, the latest enabled version.
type gcpSecretsSource struct {
	cfg      config.SecretManagerConfig
	endpoint string
	client   *http.Client
	tokens   cloudauth.TokenSource
}

func (g *gcpSecretsSource) Fetch(ctx context.Context, name string) (string, error) {
	id, field := name, g.cfg.Field
	if g.cfg.PathPrefix != "" {
		id = g.cfg.PathPrefix + "_" + name
	}
	if explicit, explicitField, ok := g.cfg.ExplicitPath(name); ok {
		id, field = explicit, explicitField
	}
	token, err := g.tokens.Token(ctx)
	if err != nil {
		return "", credentialErr(err)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", g.endpoint+"/v1/projects/"+g.cfg.Project+"/secrets/"+url.PathEscape(id)+"/versions/latest:access", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := g.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := readBounded(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode == 400 && bytes.Contains(raw, []byte(`"FAILED_PRECONDITION"`)) {
		// Every version is disabled or destroyed (seen against the real API):
		// the secret exists but holds nothing usable, as a disabled Azure one.
		return "", config.ErrSecretNotFound
	}
	if resp.StatusCode != 200 {
		return "", statusErr(resp.StatusCode)
	}
	var doc struct {
		Payload struct {
			Data string `json:"data"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return "", errors.New("google secret manager answer is not a version")
	}
	value, err := base64.StdEncoding.DecodeString(doc.Payload.Data)
	if err != nil || len(value) == 0 {
		return "", config.ErrSecretNotFound
	}
	return jsonField(string(value), field)
}

// Azure Key Vault. Secret names allow only letters, digits and dashes, so an
// environment-style name maps underscores to dashes: OPENAI_API_KEY is read
// as OPENAI-API-KEY.
type azureSecretsSource struct {
	cfg    config.SecretManagerConfig
	base   string
	client *http.Client
	tokens cloudauth.TokenSource
}

func azureSecretName(prefix, name string) string {
	id := name
	if prefix != "" {
		id = prefix + "-" + name
	}
	return strings.ReplaceAll(strings.ReplaceAll(id, "_", "-"), ".", "-")
}

func (a *azureSecretsSource) Fetch(ctx context.Context, name string) (string, error) {
	secretName, field := azureSecretName(a.cfg.PathPrefix, name), a.cfg.Field
	if explicit, explicitField, ok := a.cfg.ExplicitPath(name); ok {
		secretName, field = explicit, explicitField
	}
	token, err := a.tokens.Token(ctx)
	if err != nil {
		return "", credentialErr(err)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", a.base+"/secrets/"+url.PathEscape(secretName)+"?api-version=7.4", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := a.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := readBounded(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode == 403 && bytes.Contains(raw, []byte(`"SecretDisabled"`)) {
		// A disabled secret answers 403 (seen against a real vault): it holds
		// nothing usable, as a Google secret without enabled versions.
		return "", config.ErrSecretNotFound
	}
	if resp.StatusCode != 200 {
		return "", statusErr(resp.StatusCode)
	}
	var doc struct {
		Value      string `json:"value"`
		Attributes struct {
			Enabled *bool `json:"enabled"`
		} `json:"attributes"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return "", errors.New("azure key vault answer is not a secret bundle")
	}
	if doc.Value == "" || doc.Attributes.Enabled != nil && !*doc.Attributes.Enabled {
		return "", config.ErrSecretNotFound
	}
	return jsonField(doc.Value, field)
}
