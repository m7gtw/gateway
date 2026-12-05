// Package cloudauth obtains short-lived provider credentials at request time:
// Microsoft Entra ID tokens for Azure, Google Application Default Credentials
// for Vertex and AWS credentials for SigV4. Tokens are cached per source and
// refreshed before expiry; none of them is ever logged or serialized.
package cloudauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// refreshMargin renews a token before a request could carry it past expiry.
const refreshMargin = 5 * time.Minute

type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

type fetchFunc func(ctx context.Context) (token string, expires time.Time, err error)

// fetchTimeout bounds one credential fetch, whoever started it. The fetch
// runs detached from the caller that triggered it, so a cancelled request
// does not fail every caller waiting on the same refresh.
const fetchTimeout = 15 * time.Second

// Failed fetches are remembered for a short, growing interval, so a down
// metadata server or token endpoint costs one attempt per interval instead
// of one per request.
const (
	failureBackoffMin = time.Second
	failureBackoffMax = 30 * time.Second
)

// cached shares one refresh among concurrent callers. The fetch runs in its
// own goroutine; callers wait on a channel and give up when their own
// context ends, so no caller is stuck behind a lock held across I/O.
type cached struct {
	mu        sync.Mutex
	token     string
	expires   time.Time
	inflight  chan struct{} // closed when the running fetch finishes
	failErr   error
	failUntil time.Time
	failures  int
	fetch     fetchFunc
	now       func() time.Time
}

func (c *cached) Token(ctx context.Context) (string, error) {
	for {
		c.mu.Lock()
		now := c.now()
		if c.token != "" && now.Add(refreshMargin).Before(c.expires) {
			token := c.token
			c.mu.Unlock()
			return token, nil
		}
		if c.failErr != nil && now.Before(c.failUntil) {
			token, err := c.fallback(now)
			c.mu.Unlock()
			return token, err
		}
		done := c.inflight
		if done == nil {
			done = make(chan struct{})
			c.inflight = done
			go c.refresh(context.WithoutCancel(ctx), done)
		}
		c.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// fallback answers during a failure window: the previous token while it is
// still valid, else the remembered error. c.mu must be held.
func (c *cached) fallback(now time.Time) (string, error) {
	if c.token != "" && now.Before(c.expires) {
		return c.token, nil
	}
	return "", c.failErr
}

func (c *cached) refresh(parent context.Context, done chan struct{}) {
	ctx, cancel := context.WithTimeout(parent, fetchTimeout)
	defer cancel()
	token, expires, err := c.fetch(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	defer close(done)
	c.inflight = nil
	now := c.now()
	if err == nil && (token == "" || !expires.After(now)) {
		err = errors.New("credential source returned an empty or expired token")
	}
	if err != nil {
		backoff := failureBackoffMin << min(c.failures, 5)
		c.failures++
		c.failErr, c.failUntil = err, now.Add(min(backoff, failureBackoffMax))
		return
	}
	c.token, c.expires = token, expires
	c.failErr, c.failUntil, c.failures = nil, time.Time{}, 0
}

// Env lets tests substitute the process environment and commands.
type Env struct {
	Getenv   func(string) string
	ReadFile func(string) ([]byte, error)
	Command  func(ctx context.Context, name string, args ...string) ([]byte, error)
	Client   *http.Client
	Now      func() time.Time
	// Endpoints overridable for tests.
	AzureAuthority string
	AzureIMDS      string
	AWSSTS         string
	// AWSIMDS is the EC2 instance metadata service (169.254.169.254).
	AWSIMDS string
	// IBMIAM replaces IBM Cloud's IAM token endpoint in tests.
	IBMIAM string
}

func (e Env) withDefaults() Env {
	if e.Getenv == nil {
		e.Getenv = os.Getenv
	}
	if e.ReadFile == nil {
		e.ReadFile = os.ReadFile
	}
	if e.Command == nil {
		e.Command = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).Output() // #nosec G204 -- credential process command declared by the operator, the AWS credential_process contract
		}
	}
	if e.Client == nil {
		// Token endpoints are fixed Microsoft/Google/AWS hosts; never follow
		// a redirect that could hand a client secret to another host.
		e.Client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	if e.Now == nil {
		e.Now = time.Now
	}
	if e.AWSIMDS == "" {
		e.AWSIMDS = "http://169.254.169.254"
	}
	if e.AzureAuthority == "" {
		e.AzureAuthority = "https://login.microsoftonline.com"
	}
	if e.AzureIMDS == "" {
		e.AzureIMDS = "http://169.254.169.254/metadata/identity/oauth2/token"
	}
	return e
}

// NewAzure returns an Entra ID token source. auto tries, in order, a client
// secret, workload identity (AKS federated token) and the Azure CLI; managed
// identity must be chosen explicitly because probing IMDS off-Azure stalls.
func NewAzure(credential, scope string, env Env) TokenSource {
	env = env.withDefaults()
	if scope == "" {
		scope = "https://cognitiveservices.azure.com/.default"
	}
	return &cached{now: env.Now, fetch: func(ctx context.Context) (string, time.Time, error) {
		tenant, client := env.Getenv("AZURE_TENANT_ID"), env.Getenv("AZURE_CLIENT_ID")
		mode := credential
		if mode == "" || mode == "auto" {
			switch {
			case tenant != "" && client != "" && env.Getenv("AZURE_CLIENT_SECRET") != "":
				mode = "client_secret"
			case tenant != "" && client != "" && env.Getenv("AZURE_FEDERATED_TOKEN_FILE") != "":
				mode = "workload_identity"
			default:
				mode = "cli"
			}
		}
		switch mode {
		case "client_secret", "workload_identity":
			if tenant == "" || client == "" {
				return "", time.Time{}, errors.New("AZURE_TENANT_ID and AZURE_CLIENT_ID are required")
			}
			form := url.Values{"client_id": {client}, "scope": {scope}, "grant_type": {"client_credentials"}}
			if mode == "client_secret" {
				form.Set("client_secret", env.Getenv("AZURE_CLIENT_SECRET"))
			} else {
				assertion, err := env.ReadFile(env.Getenv("AZURE_FEDERATED_TOKEN_FILE"))
				if err != nil {
					return "", time.Time{}, errors.New("cannot read AZURE_FEDERATED_TOKEN_FILE")
				}
				form.Set("client_assertion_type", "urn:ietf:params:oauth:client-assertion-type:jwt-bearer")
				form.Set("client_assertion", strings.TrimSpace(string(assertion)))
			}
			if strings.ContainsAny(tenant, "/?#") {
				return "", time.Time{}, errors.New("invalid AZURE_TENANT_ID")
			}
			return postToken(ctx, env, env.AzureAuthority+"/"+url.PathEscape(tenant)+"/oauth2/v2.0/token", form)
		case "managed_identity":
			resource := strings.TrimSuffix(scope, "/.default")
			q := url.Values{"api-version": {"2018-02-01"}, "resource": {resource}}
			if client != "" {
				q.Set("client_id", client)
			}
			req, _ := http.NewRequestWithContext(ctx, "GET", env.AzureIMDS+"?"+q.Encode(), nil)
			req.Header.Set("Metadata", "true")
			return doToken(env, req)
		case "cli":
			out, err := env.Command(ctx, "az", "account", "get-access-token", "--scope", scope, "--output", "json")
			if err != nil {
				return "", time.Time{}, errors.New("azure CLI token unavailable; run az login on this host or use a workload identity")
			}
			var cli struct {
				AccessToken string `json:"accessToken"`
				ExpiresOn   int64  `json:"expires_on"`
			}
			if json.Unmarshal(out, &cli) != nil || cli.ExpiresOn == 0 {
				return "", time.Time{}, errors.New("unexpected az account get-access-token output")
			}
			return cli.AccessToken, time.Unix(cli.ExpiresOn, 0), nil
		}
		return "", time.Time{}, fmt.Errorf("unknown azure credential %q", mode)
	}}
}

func postToken(ctx context.Context, env Env, endpoint string, form url.Values) (string, time.Time, error) {
	req, _ := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return doToken(env, req)
}

// doToken reads an OAuth token response. Error bodies are not echoed: they
// can quote the request.
func doToken(env Env, req *http.Request) (string, time.Time, error) {
	resp, err := env.Client.Do(req)
	if err != nil {
		return "", time.Time{}, errors.New("token endpoint unreachable")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != 200 {
		return "", time.Time{}, fmt.Errorf("token endpoint answered %d", resp.StatusCode)
	}
	var t struct {
		AccessToken string          `json:"access_token"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
	}
	if json.Unmarshal(body, &t) != nil || t.AccessToken == "" {
		return "", time.Time{}, errors.New("token endpoint returned no access token")
	}
	// IMDS returns expires_in as a string, Entra as a number.
	seconds, err := strconv.ParseInt(strings.Trim(string(t.ExpiresIn), `"`), 10, 64)
	if err != nil || seconds <= 0 {
		return "", time.Time{}, errors.New("token endpoint returned no expiry")
	}
	return t.AccessToken, env.Now().Add(time.Duration(seconds) * time.Second), nil
}

// NewGoogle returns a Vertex AI token source from Application Default
// Credentials: GOOGLE_APPLICATION_CREDENTIALS, gcloud ADC, workload identity
// federation or the metadata server, in Google's documented order.
//
// Discovery is retried on the next fetch after a failure (a transient
// metadata server error at boot must not disable Vertex for the life of the
// process), and every token call goes through env.Client, which has a
// timeout; the library default would be http.DefaultClient, which has none.
func NewGoogle(scope string, env Env) TokenSource {
	env = env.withDefaults()
	if scope == "" {
		scope = "https://www.googleapis.com/auth/cloud-platform"
	}
	var mu sync.Mutex
	var source interface {
		Token() (*tokenValue, error)
	}
	return &cached{now: env.Now, fetch: func(ctx context.Context) (string, time.Time, error) {
		mu.Lock()
		defer mu.Unlock()
		if source == nil {
			// Background, not the request context: the token source keeps the
			// context for every later refresh. It carries only the client.
			base := context.WithValue(context.Background(), oauth2.HTTPClient, env.Client)
			creds, err := findGoogleCredentials(base, scope)
			if err != nil {
				return "", time.Time{}, errors.New("Google Application Default Credentials not found; run gcloud auth application-default login or attach a service account")
			}
			source = googleSource{creds.TokenSource}
		}
		t, err := source.Token()
		if err != nil {
			return "", time.Time{}, errors.New("Google token refresh failed")
		}
		return t.value, t.expires, nil
	}}
}

// findGoogleCredentials is replaced in tests.
var findGoogleCredentials = google.FindDefaultCredentials

type tokenValue struct {
	value   string
	expires time.Time
}

// ibmIAMTokenURL is IBM Cloud's IAM token endpoint.
const ibmIAMTokenURL = "https://iam.cloud.ibm.com/identity/token"

// NewIBMIAM returns a watsonx.ai token source: the IBM Cloud API key that
// apiKey returns is exchanged at IBM Cloud IAM for a bearer token, cached
// until shortly before it expires (IAM tokens last an hour).
func NewIBMIAM(apiKey func() string, env Env) TokenSource {
	env = env.withDefaults()
	endpoint := env.IBMIAM
	if endpoint == "" {
		endpoint = ibmIAMTokenURL
	}
	return &cached{now: env.Now, fetch: func(ctx context.Context) (string, time.Time, error) {
		key := apiKey()
		if key == "" {
			return "", time.Time{}, errors.New("the IBM Cloud API key is not set")
		}
		req, _ := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(url.Values{"grant_type": {"urn:ibm:params:oauth:grant-type:apikey"}, "apikey": {key}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/json")
		return doToken(env, req)
	}}
}

// NewClientCredentials returns an OAuth 2.0 client-credentials token source
// (SAP AI Core): clientID and the secret that secret returns are sent
// to tokenURL in the form body, as the XSUAA service of SAP BTP takes them.
func NewClientCredentials(tokenURL, clientID string, secret func() string, env Env) TokenSource {
	env = env.withDefaults()
	return &cached{now: env.Now, fetch: func(ctx context.Context) (string, time.Time, error) {
		value := secret()
		if value == "" {
			return "", time.Time{}, errors.New("the OAuth client secret is not set")
		}
		return postToken(ctx, env, tokenURL, url.Values{"grant_type": {"client_credentials"}, "client_id": {clientID}, "client_secret": {value}})
	}}
}
