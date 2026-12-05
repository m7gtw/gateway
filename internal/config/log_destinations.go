package config

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Log destinations: every finished request is delivered, as a
// metadata record (never prompt or answer), to object storage (S3, GCS,
// Azure Blob) as JSON Lines files, or to Langfuse, Datadog or an HTTP
// endpoint, in batches. The block is YAML only; credentials are environment
// variable names or the gateway's cloud identity.
type LogDestination struct {
	metadata     domainOrigins
	ID           string `yaml:"id" json:"id"`
	Type         string `yaml:"type" json:"type"` // s3, gcs, azure_blob, langfuse, datadog, http
	Bucket       string `yaml:"bucket" json:"bucket,omitempty"`
	Region       string `yaml:"region" json:"region,omitempty"`
	Prefix       string `yaml:"prefix" json:"prefix,omitempty"`
	Credential   string `yaml:"credential" json:"credential,omitempty"`
	Profile      string `yaml:"profile" json:"profile,omitempty"`
	AccountURL   string `yaml:"account_url" json:"account_url,omitempty"`
	Container    string `yaml:"container" json:"container,omitempty"`
	Endpoint     string `yaml:"endpoint" json:"endpoint,omitempty"`
	PublicKeyEnv string `yaml:"public_key_env" json:"public_key_env,omitempty"`
	SecretKeyEnv string `yaml:"secret_key_env" json:"secret_key_env,omitempty"`
	APIKeyEnv    string `yaml:"api_key_env" json:"api_key_env,omitempty"`
	Site         string `yaml:"site" json:"site,omitempty"`
	Service      string `yaml:"service" json:"service,omitempty"`
	// AuthHeaderEnv holds a full Authorization header value for type http.
	AuthHeaderEnv     string `yaml:"auth_header_env" json:"auth_header_env,omitempty"`
	FlushSeconds      int    `yaml:"flush_seconds" json:"flush_seconds,omitempty"`
	MaxBatch          int    `yaml:"max_batch" json:"max_batch,omitempty"`
	AllowInsecureHTTP bool   `yaml:"allow_insecure_http" json:"allow_insecure_http,omitempty"`
}

var (
	logDestinationID = lazyregexp.New(`^[a-z][a-z0-9_-]{0,63}$`)
	bucketName       = lazyregexp.New(`^[a-z0-9][a-z0-9._-]{1,61}[a-z0-9]$`)
	logPrefix        = lazyregexp.New(`^[A-Za-z0-9._/-]{0,200}$`)
	envName          = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	datadogSite      = lazyregexp.New(`^(?:[a-z0-9-]+\.)*datadoghq\.(?:com|eu)$|^ddog-gov\.com$`)
)

// Defaults keep a quiet gateway from writing tiny objects.
func (d LogDestination) Flush() int {
	if d.FlushSeconds == 0 {
		return int(applicationPolicies[destinationFlushPolicy].integerDefault)
	}
	return d.FlushSeconds
}

func (d LogDestination) Batch() int {
	if d.MaxBatch == 0 {
		return int(applicationPolicies[destinationBatchPolicy].integerDefault)
	}
	return d.MaxBatch
}

func httpsOrLoopback(raw string, insecure bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return errors.New("must be an absolute URL without credentials")
	}
	if u.Scheme == "https" || (u.Scheme == "http" && insecure && loopbackHost(u.Hostname())) {
		return nil
	}
	return errors.New("must use https (http only on loopback with allow_insecure_http)")
}

func (c *Config) ValidateLogDestinations() error {
	seen := map[string]bool{}
	if len(c.LogDestinations) > 10 {
		return errors.New("log_destinations: at most 10")
	}
	for _, d := range c.LogDestinations {
		where := "log_destinations." + d.ID
		if !logDestinationID.MatchString(d.ID) || seen[d.ID] {
			return fmt.Errorf("log_destinations: invalid or duplicate id %q", d.ID)
		}
		seen[d.ID] = true
		if !validApplicationInteger(destinationFlushPolicy, int64(d.Flush())) {
			return errors.New(where + ".flush_seconds must be 1 to 300")
		}
		if !validApplicationInteger(destinationBatchPolicy, int64(d.Batch())) {
			return errors.New(where + ".max_batch must be 1 to 5000")
		}
		if !logPrefix.MatchString(d.Prefix) || strings.Contains(d.Prefix, "..") || strings.HasPrefix(d.Prefix, "/") {
			return errors.New(where + ".prefix must be a relative path of letters, digits, dot, dash, underscore and slash")
		}
		for _, env := range []string{d.PublicKeyEnv, d.SecretKeyEnv, d.APIKeyEnv, d.AuthHeaderEnv} {
			if env != "" && !envName.MatchString(env) {
				return errors.New(where + ": an *_env field is not an environment variable name")
			}
		}
		if d.Endpoint != "" {
			if err := httpsOrLoopback(d.Endpoint, d.AllowInsecureHTTP); err != nil {
				return errors.New(where + ".endpoint " + err.Error())
			}
		}
		switch d.Type {
		case "s3":
			if !bucketName.MatchString(d.Bucket) || !awsRegion.MatchString(d.Region) {
				return errors.New(where + ": s3 needs bucket and region")
			}
			if d.Credential != "" && !slices.Contains([]string{"auto", "env", "web_identity", "container", "cli"}, d.Credential) {
				return errors.New(where + ".credential is not an AWS credential source")
			}
			if d.Profile != "" && !awsProfile.MatchString(d.Profile) {
				return errors.New(where + ".profile must be a plain AWS profile name")
			}
		case "gcs":
			if !bucketName.MatchString(d.Bucket) {
				return errors.New(where + ": gcs needs bucket")
			}
		case "azure_blob":
			if err := httpsOrLoopback(d.AccountURL, d.AllowInsecureHTTP); err != nil || !bucketName.MatchString(d.Container) {
				return errors.New(where + ": azure_blob needs account_url (https://<account>.blob.core.windows.net) and container")
			}
			if d.Credential != "" && !slices.Contains([]string{"auto", "client_secret", "workload_identity", "managed_identity"}, d.Credential) {
				return errors.New(where + ".credential is not an Entra credential source")
			}
		case "langfuse":
			if d.Endpoint == "" || d.PublicKeyEnv == "" || d.SecretKeyEnv == "" {
				return errors.New(where + ": langfuse needs endpoint, public_key_env and secret_key_env")
			}
		case "datadog":
			if d.APIKeyEnv == "" || (d.Site != "" && !datadogSite.MatchString(d.Site)) {
				return errors.New(where + ": datadog needs api_key_env and a Datadog site")
			}
		case "http":
			if d.Endpoint == "" {
				return errors.New(where + ": http needs endpoint")
			}
		default:
			return errors.New(where + ".type must be s3, gcs, azure_blob, langfuse, datadog or http")
		}
	}
	return nil
}
