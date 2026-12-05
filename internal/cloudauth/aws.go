package cloudauth

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// AWSSource yields credentials for SigV4.
type AWSSource interface {
	Credentials(ctx context.Context) (AWSCredentials, error)
}

type awsCached struct {
	mu    sync.Mutex
	creds AWSCredentials
	fetch func(ctx context.Context) (AWSCredentials, error)
	now   func() time.Time
}

func (c *awsCached) Credentials(ctx context.Context) (AWSCredentials, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.creds.AccessKeyID != "" && (c.creds.Expires.IsZero() || c.now().Add(refreshMargin).Before(c.creds.Expires)) {
		return c.creds, nil
	}
	creds, err := c.fetch(ctx)
	if err != nil {
		return AWSCredentials{}, err
	}
	if creds.AccessKeyID == "" || creds.SecretAccessKey == "" {
		return AWSCredentials{}, errors.New("AWS credential source returned no keys")
	}
	c.creds = creds
	return creds, nil
}

// NewAWS resolves credentials like the AWS SDKs, minus shared credential
// files with static keys: env, web identity (IRSA), container credentials
// (EKS Pod Identity, ECS), an EC2 instance role ("instance", IMDSv2) and,
// for local development, the AWS CLI through export-credentials, which also
// covers `aws login` sessions.
// CLIProfile is a cloud CLI profile name that cannot pass for an option.
var CLIProfile = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)

func NewAWS(credential, region, profile string, env Env) AWSSource {
	env = env.withDefaults()
	return &awsCached{now: env.Now, fetch: func(ctx context.Context) (AWSCredentials, error) {
		mode := credential
		if mode == "" || mode == "auto" {
			switch {
			case env.Getenv("AWS_ACCESS_KEY_ID") != "":
				mode = "env"
			case env.Getenv("AWS_WEB_IDENTITY_TOKEN_FILE") != "":
				mode = "web_identity"
			case env.Getenv("AWS_CONTAINER_CREDENTIALS_FULL_URI") != "" || env.Getenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI") != "":
				mode = "container"
			default:
				mode = "process"
			}
		}
		switch mode {
		case "env":
			// Long-term keys have no expiry; temporary ones are re-read hourly.
			creds := AWSCredentials{AccessKeyID: env.Getenv("AWS_ACCESS_KEY_ID"), SecretAccessKey: env.Getenv("AWS_SECRET_ACCESS_KEY"), SessionToken: env.Getenv("AWS_SESSION_TOKEN")}
			if creds.SessionToken != "" {
				creds.Expires = env.Now().Add(time.Hour)
			}
			return creds, nil
		case "web_identity":
			token, err := env.ReadFile(env.Getenv("AWS_WEB_IDENTITY_TOKEN_FILE"))
			if err != nil {
				return AWSCredentials{}, errors.New("cannot read AWS_WEB_IDENTITY_TOKEN_FILE")
			}
			name := env.Getenv("AWS_ROLE_SESSION_NAME")
			if name == "" {
				name = "m7gtw"
			}
			form := url.Values{"Action": {"AssumeRoleWithWebIdentity"}, "Version": {"2011-06-15"}, "RoleArn": {env.Getenv("AWS_ROLE_ARN")}, "RoleSessionName": {name}, "WebIdentityToken": {strings.TrimSpace(string(token))}}
			endpoint := "https://sts." + region + ".amazonaws.com/"
			if env.AWSSTS != "" {
				endpoint = env.AWSSTS
			}
			req, _ := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			resp, err := env.Client.Do(req)
			if err != nil {
				return AWSCredentials{}, errors.New("STS unreachable")
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			if resp.StatusCode != 200 {
				return AWSCredentials{}, errors.New("STS refused the web identity")
			}
			var out struct {
				Result struct {
					Credentials struct {
						AccessKeyID     string `xml:"AccessKeyId"`
						SecretAccessKey string `xml:"SecretAccessKey"`
						SessionToken    string `xml:"SessionToken"`
						Expiration      string `xml:"Expiration"`
					} `xml:"Credentials"`
				} `xml:"AssumeRoleWithWebIdentityResult"`
			}
			if xml.Unmarshal(body, &out) != nil {
				return AWSCredentials{}, errors.New("unexpected STS response")
			}
			c := out.Result.Credentials
			expires, _ := time.Parse(time.RFC3339, c.Expiration)
			return AWSCredentials{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken, Expires: expires}, nil
		case "container":
			endpoint := env.Getenv("AWS_CONTAINER_CREDENTIALS_FULL_URI")
			if rel := env.Getenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"); endpoint == "" && rel != "" {
				endpoint = "http://169.254.170.2" + rel
			}
			// The SDKs only trust the link-local agents and loopback here.
			u, err := url.Parse(endpoint)
			if err != nil || !(u.Host == "169.254.170.2" || u.Host == "169.254.170.23" || u.Host == "[fd00:ec2::23]" || strings.HasPrefix(u.Host, "127.0.0.1")) {
				return AWSCredentials{}, errors.New("container credentials endpoint must be the ECS or EKS Pod Identity agent")
			}
			req, _ := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
			auth := env.Getenv("AWS_CONTAINER_AUTHORIZATION_TOKEN")
			if file := env.Getenv("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE"); file != "" {
				b, err := env.ReadFile(file)
				if err != nil {
					return AWSCredentials{}, errors.New("cannot read AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE")
				}
				auth = strings.TrimSpace(string(b))
			}
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			resp, err := env.Client.Do(req)
			if err != nil {
				return AWSCredentials{}, errors.New("container credentials agent unreachable")
			}
			defer resp.Body.Close()
			return decodeProcess(io.LimitReader(resp.Body, 64<<10), resp.StatusCode)
		case "instance":
			return instanceRole(ctx, env)
		// "cli" is the name the log destinations and secret managers use for
		// the AWS CLI (as Azure's "cli"); "process" is the provider auth's.
		case "process", "cli":
			// The profile becomes a CLI argument: a value starting with "-"
			// would be read as another option, so only plain names pass.
			if profile != "" && !CLIProfile.MatchString(profile) {
				return AWSCredentials{}, errors.New("invalid AWS profile name")
			}
			args := []string{"configure", "export-credentials", "--format", "process"}
			if profile != "" {
				args = append(args, "--profile", profile)
			}
			out, err := env.Command(ctx, "aws", args...)
			if err != nil {
				return AWSCredentials{}, errors.New("AWS CLI credentials unavailable; run aws login on this host or use a workload identity")
			}
			return decodeProcess(strings.NewReader(string(out)), 200)
		}
		return AWSCredentials{}, errors.New("unknown aws credential source")
	}}
}

// decodeProcess reads the credential_process / container credentials JSON.
// iamRoleName is what IMDS may name the instance role: a plain IAM name,
// so it can never turn the next metadata URL into another path.
var iamRoleName = lazyregexp.New(`^[A-Za-z0-9+=,.@_-]{1,128}$`)

// instanceRole reads the EC2 instance role through IMDSv2: a session token
// from PUT, then the role name and its credentials with that token. The
// metadata address is fixed (only tests change it), nothing is executed,
// and each call is bounded so a host off EC2 fails fast.
func instanceRole(ctx context.Context, env Env) (AWSCredentials, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	unavailable := errors.New("EC2 instance metadata unavailable; credential instance needs an EC2 instance role with IMDSv2")
	call := func(method, path, token string) ([]byte, int, error) {
		req, err := http.NewRequestWithContext(ctx, method, env.AWSIMDS+path, nil)
		if err != nil {
			return nil, 0, err
		}
		if token == "" {
			req.Header.Set("X-aws-ec2-metadata-token-ttl-seconds", "21600")
		} else {
			req.Header.Set("X-aws-ec2-metadata-token", token)
		}
		resp, err := env.Client.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return body, resp.StatusCode, err
	}
	token, status, err := call(http.MethodPut, "/latest/api/token", "")
	if err != nil || status != 200 || len(token) == 0 {
		return AWSCredentials{}, unavailable
	}
	names, status, err := call(http.MethodGet, "/latest/meta-data/iam/security-credentials/", string(token))
	if err != nil || status != 200 {
		return AWSCredentials{}, errors.New("EC2 instance metadata has no instance role")
	}
	role := strings.TrimSpace(strings.SplitN(string(names), "\n", 2)[0])
	if !iamRoleName.MatchString(role) {
		return AWSCredentials{}, errors.New("EC2 instance metadata returned an invalid role name")
	}
	doc, status, err := call(http.MethodGet, "/latest/meta-data/iam/security-credentials/"+role, string(token))
	if err != nil {
		return AWSCredentials{}, unavailable
	}
	var result struct {
		Code string `json:"Code"`
	}
	if json.Unmarshal(doc, &result) != nil || (result.Code != "" && result.Code != "Success") {
		return AWSCredentials{}, errors.New("EC2 instance role credentials refused")
	}
	return decodeProcess(strings.NewReader(string(doc)), status)
}

func decodeProcess(r io.Reader, status int) (AWSCredentials, error) {
	if status != 200 {
		return AWSCredentials{}, errors.New("AWS credential source refused")
	}
	var c struct {
		AccessKeyID     string `json:"AccessKeyId"`
		SecretAccessKey string `json:"SecretAccessKey"`
		SessionToken    string `json:"SessionToken"`
		Token           string `json:"Token"`
		Expiration      string `json:"Expiration"`
	}
	if json.NewDecoder(r).Decode(&c) != nil {
		return AWSCredentials{}, errors.New("unexpected AWS credentials document")
	}
	if c.SessionToken == "" {
		c.SessionToken = c.Token
	}
	expires, _ := time.Parse(time.RFC3339, c.Expiration)
	return AWSCredentials{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken, Expires: expires}, nil
}
