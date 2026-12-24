package gateway

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
)

// The shared provider contract: every preset of the registry, and every
// wire protocol no preset names, sends one request through the gateway. The
// request must reach the preset's own base URL, carry the credential where
// the preset and the protocol say it goes, and come back to the client as
// the protocol's answer. A protocol with no case here and no recording
// fails TestEveryProviderHasARecordingOrAContract.

// providerContract is one wire protocol's case.
type providerContract struct {
	capability string
	flags      []string
	model      string
	// path and body are the client's call; a transcription sends a form.
	path string
	body func(t *testing.T) []byte
	// keyHeader and keyPrefix place a static key: the protocol's own
	// header and scheme, unless the preset declares a header of its own.
	keyHeader, keyPrefix string
	// answer is the provider's answer to a call of the protocol; nil uses
	// the dialect stand-in (chat in the six chat dialects).
	answer func(r *http.Request, body []byte) (int, http.Header, []byte)
	// want is in the client's answer, with status (default 200).
	want   string
	status int
	// paths are the target's routes of a protocol that needs them.
	paths map[string]string
	// durable cases need the database (a video job's usage is durable);
	// TestProviderRegistryContractPostgres runs them.
	durable bool
	// provider completes a provider the case needs more of (a project, a
	// token endpoint); base is the base URL of a protocol no preset names.
	provider func(p *config.Provider)
	base     string
	auth     *config.ProviderAuth
	// request completes the client's call (a plan client's own headers).
	request func(r *http.Request)
}

func contractChatBody(*testing.T) []byte {
	return []byte(`{"model":"public","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
}

func jsonAnswer(body string) func(*http.Request, []byte) (int, http.Header, []byte) {
	return func(*http.Request, []byte) (int, http.Header, []byte) {
		return 200, http.Header{"Content-Type": {"application/json"}}, []byte(body)
	}
}

func mediaAnswer(contentType, body string) func(*http.Request, []byte) (int, http.Header, []byte) {
	return func(*http.Request, []byte) (int, http.Header, []byte) {
		return 200, http.Header{"Content-Type": {contentType}}, []byte(body)
	}
}

func speechBody(voice, format string) func(*testing.T) []byte {
	return func(*testing.T) []byte {
		return []byte(`{"model":"public","input":"Hi.","voice":"` + voice + `","response_format":"` + format + `"}`)
	}
}

func imageBody(*testing.T) []byte {
	return []byte(`{"model":"public","prompt":"a lighthouse","size":"1024x1024"}`)
}

var chatContract = providerContract{capability: "chat", path: "/v1/chat/completions", body: contractChatBody, keyHeader: "Authorization", keyPrefix: "Bearer ", want: `"content":"Hello"`}

func withContract(c providerContract, change func(*providerContract)) providerContract {
	change(&c)
	return c
}

// providerContracts holds one case per wire protocol.
var providerContracts = map[string]providerContract{
	// Code Assist exists only as subscription passthrough: the Antigravity
	// client's call, through its local forwarder, with Google's sign-in.
	"code_assist": {capability: "code_assist", flags: []string{config.SubscriptionPassthroughFlag}, model: "gemini-plan", path: "/code-assist/v1internal:generateContent",
		body: func(*testing.T) []byte {
			return []byte(strings.Replace(codeAssistBody, `"gemini-plan"`, `"public"`, 1))
		},
		base:    "https://cloudcode-pa.googleapis.com",
		auth:    &config.ProviderAuth{Type: config.AuthClientSubscription},
		request: func(r *http.Request) { codeAssistClientHeaders(r) },
		answer: func(*http.Request, []byte) (int, http.Header, []byte) {
			return 200, http.Header{"Content-Type": {"application/json"}}, []byte(codeAssistJSON)
		},
		want: "trace-made-up"},
	"openai":    chatContract,
	"anthropic": withContract(chatContract, func(c *providerContract) { c.keyHeader, c.keyPrefix, c.model = "x-api-key", "", "claude-haiku-4-5" }),
	"gemini": withContract(chatContract, func(c *providerContract) {
		c.keyHeader, c.keyPrefix, c.model = "x-goog-api-key", "", "gemini-3.5-flash-lite"
	}),
	"cohere":  withContract(chatContract, func(c *providerContract) { c.model = "command-a-03-2025" }),
	"bedrock": withContract(chatContract, func(c *providerContract) { c.model = "amazon.nova-micro-v1:0" }),
	"systemone": {capability: "systemone", flags: []string{"systemone_decisions"}, model: "jev", path: "/v1/systemone", body: func(*testing.T) []byte { return []byte(systemOneRequest) },
		keyHeader: "Authorization", keyPrefix: "Bearer ", answer: jsonAnswer(`{"model":"jev","answers":{"refund":true,"priority":"high"},"usage":{"input_tokens":8,"output_tokens":2}}`), want: `"refund":true`},
	"cloudflare_ai": {capability: "systemone", flags: []string{"systemone_decisions"}, model: "clef", path: "/v1/systemone", body: func(*testing.T) []byte { return []byte(systemOneRequest) },
		keyHeader: "Authorization", keyPrefix: "Bearer ", base: "https://api.cloudflare.com/client/v4/accounts/contract-account",
		answer: jsonAnswer(`{"success":true,"result":{"model":"clef","answers":{"refund":true,"priority":"high"},"usage":{"input_tokens":9,"output_tokens":3}},"errors":[],"messages":[]}`), want: `"refund":true`},
	"elevenlabs": {capability: "audio_speech", model: "eleven_multilingual_v2", path: "/v1/audio/speech", body: speechBody("21m00Tcm4TlvDq8ikWAM", "mp3"),
		answer: mediaAnswer("audio/mpeg", "ID3-contract-audio"), want: "ID3-contract-audio"},
	"polly": {capability: "audio_speech", flags: []string{"speech_polly"}, model: "neural", path: "/v1/audio/speech", body: speechBody("Joanna", "opus"),
		answer: mediaAnswer("audio/ogg", "OggS-contract-audio"), want: "OggS-contract-audio"},
	"azure_speech": {capability: "audio_speech", flags: []string{"speech_azure"}, model: "neural", path: "/v1/audio/speech", body: speechBody("en-US-JennyNeural", "wav"),
		answer: mediaAnswer("audio/x-wav", "RIFF-contract-audio"), want: "RIFF-contract-audio"},
	"deepgram": {capability: "audio_transcriptions", model: "nova-3", path: "/v1/audio/transcriptions", keyHeader: "Authorization", keyPrefix: "Token ",
		answer: jsonAnswer(`{"metadata":{"duration":2.5},"results":{"channels":[{"alternatives":[{"transcript":"Hello contract."}]}]}}`), want: "Hello contract."},
	"stability": {capability: "images", model: "core", path: "/v1/images/generations", body: imageBody, keyHeader: "Authorization", keyPrefix: "Bearer ",
		answer: mediaAnswer("image/png", "\x89PNG-contract"), want: `"b64_json"`},
	"replicate": {capability: "images", model: "black-forest-labs/flux-schnell", path: "/v1/images/generations", body: imageBody, keyHeader: "Authorization", keyPrefix: "Bearer ",
		answer: func(*http.Request, []byte) (int, http.Header, []byte) {
			return 201, http.Header{"Content-Type": {"application/json"}}, []byte(`{"status":"succeeded","output":["https://replicate.delivery/contract.png"]}`)
		}, want: "replicate.delivery/contract.png"},
	"fal": {capability: "images", model: "fal-ai/flux/schnell", path: "/v1/images/generations", body: imageBody, keyHeader: "Authorization", keyPrefix: "Key ",
		answer: jsonAnswer(`{"images":[{"url":"https://v3.fal.media/files/contract.png","width":1024,"height":1024}],"seed":1}`), want: "fal.media/files/contract.png"},
	"bfl": {capability: "images", model: "flux-pro-1.1", path: "/v1/images/generations", body: imageBody, keyHeader: "x-key",
		answer: func(r *http.Request, _ []byte) (int, http.Header, []byte) {
			if r.Method == "POST" {
				return 200, http.Header{"Content-Type": {"application/json"}}, []byte(`{"id":"task-1","polling_url":"` + r.URL.Scheme + "://" + r.URL.Host + `/v1/get_result?id=task-1"}`)
			}
			return 200, http.Header{"Content-Type": {"application/json"}}, []byte(`{"id":"task-1","status":"Ready","result":{"sample":"https://delivery-eu1.bfl.ai/results/contract.png"}}`)
		}, want: "bfl.ai/results/contract.png"},
	"watsonx": withContract(chatContract, func(c *providerContract) {
		c.model, c.want = "ibm/granite-3-8b-instruct", `"content":"Lima."`
		c.answer = jsonAnswer(`{"id":"chat-1","model_id":"ibm/granite-3-8b-instruct","created":1,"choices":[{"index":0,"message":{"role":"assistant","content":"Lima."},"finish_reason":"stop"}],"usage":{"completion_tokens":3,"prompt_tokens":20,"total_tokens":23}}`)
		c.provider = func(p *config.Provider) { p.Auth.Project = "00000000-0000-4000-8000-000000000000" }
	}),
	"sap_ai_core": withContract(chatContract, func(c *providerContract) {
		c.model, c.want = "gpt-4o", `"content":"Lima."`
		c.answer = jsonAnswer(`{"request_id":"r","final_result":{"id":"c1","object":"chat.completion","created":1,"model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"Lima."},"finish_reason":"stop"}],"usage":{"completion_tokens":3,"prompt_tokens":12,"total_tokens":15}}}`)
		c.provider = func(p *config.Provider) {
			p.Auth.ClientID, p.Auth.TokenURL = "sb-contract", "https://contract.authentication.eu10.hana.ondemand.com/oauth/token"
		}
	}),
	"triton": withContract(chatContract, func(c *providerContract) {
		c.model, c.want = "tiny", `"content":"Lima."`
		c.answer = func(r *http.Request, _ []byte) (int, http.Header, []byte) {
			if r.Method == "GET" {
				return 200, http.Header{"Content-Type": {"application/json"}}, []byte(`{"name":"tiny","versions":["1"],"platform":"python","inputs":[{"name":"text_input","datatype":"BYTES","shape":[1]},{"name":"max_tokens","datatype":"INT32","shape":[1]}],"outputs":[{"name":"text_output","datatype":"BYTES","shape":[-1]}]}`)
			}
			return 200, http.Header{"Content-Type": {"application/json"}}, []byte(`{"model_name":"tiny","model_version":"1","text_output":"Lima."}`)
		}
	}),
	"runway": {capability: "video", flags: []string{"quota_video", "quota_media", "durable_usage", "budget_limits", "usage_analytics"}, durable: true, model: "gen4.5", path: "/v1/videos/generations", status: http.StatusAccepted, paths: map[string]string{"video": "/text_to_video"},
		body: func(*testing.T) []byte { return []byte(videoAuthorBody) }, keyHeader: "Authorization", keyPrefix: "Bearer ", base: "https://api.dev.runwayml.com/v1",
		provider: func(p *config.Provider) { p.APIVersion = "2024-11-06" },
		answer:   jsonAnswer(`{"id":"` + videoAuthorProviderID + `"}`), want: `"id"`},
	"sagemaker": withContract(chatContract, func(c *providerContract) {
		c.model, c.want, c.base = "contract-endpoint", `"content":"Lima"`, "https://runtime.sagemaker.us-east-1.amazonaws.com"
		c.auth = &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1", Credential: "env"}
		c.answer = jsonAnswer(`{"id":"c1","object":"chat.completion","model":"/opt/ml/model","choices":[{"index":0,"message":{"role":"assistant","content":"Lima"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":2,"total_tokens":11}}`)
	}),
	"oci": withContract(chatContract, func(c *providerContract) {
		c.model, c.want, c.base = "meta.llama-3.3-70b-instruct", `"content":"Lima."`, "https://inference.generativeai.us-chicago-1.oci.oraclecloud.com"
		c.auth = &config.ProviderAuth{Type: "oci_api_key"}
		c.answer = jsonAnswer(`{"modelId":"meta.llama-3.3-70b-instruct","chatResponse":{"apiFormat":"GENERIC","choices":[{"index":0,"message":{"role":"ASSISTANT","content":[{"type":"TEXT","text":"Lima."}]},"finishReason":"stop"}],"usage":{"promptTokens":44,"completionTokens":4,"totalTokens":48}}}`)
	}),
}

// contractKey is the stand-in key of a preset, built at run time.
func contractKey(id string) string { return "contract-" + strings.ReplaceAll(id, "_", "-") + "-key" }

// fillTemplate gives a template preset's placeholders plausible values.
func fillTemplate(base string) string {
	region := "us-east-1"
	switch {
	case strings.Contains(base, "aiplatform"):
		region = "us-central1"
	case strings.Contains(base, "ml.cloud.ibm.com"):
		region = "us-south"
	case strings.Contains(base, "hana.ondemand"):
		region = "eu10"
	case strings.Contains(base, "speech.microsoft"):
		region = "eastus"
	}
	return strings.NewReplacer("{resource}", "contract", "{region}", region, "{project}", "contract-project", "{account}", "contract-account", "{workspace}", "contract", "{deployment}", "d1234").Replace(base)
}

// contractUpstream answers every call the gateway makes: token endpoints
// with a stand-in token, the provider with the case's answer.
type contractUpstream struct {
	t       *testing.T
	answer  func(*http.Request, []byte) (int, http.Header, []byte)
	dialect *dialectUpstream
	mu      sync.Mutex
	calls   []contractCall
}

type contractCall struct {
	url    string
	header http.Header
}

func (u *contractUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	// The test's own servers (the Google token stand-in) listen on
	// 127.0.0.1; a local preset's "localhost" is the provider.
	if r.URL.Hostname() == "127.0.0.1" {
		return http.DefaultTransport.RoundTrip(r)
	}
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	answer := func(status int, header http.Header, b []byte) (*http.Response, error) {
		return &http.Response{StatusCode: status, Status: http.StatusText(status), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: header, Body: io.NopCloser(bytes.NewReader(b)), ContentLength: int64(len(b)), Request: r}, nil
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/identity/token"), strings.HasSuffix(r.URL.Path, "/oauth/token"), strings.HasSuffix(r.URL.Path, "/oauth2/v2.0/token"):
		return answer(200, http.Header{"Content-Type": {"application/json"}}, []byte(`{"access_token":"contract-token","token_type":"Bearer","expires_in":3600,"expiration":4102444800}`))
	}
	u.mu.Lock()
	u.calls = append(u.calls, contractCall{url: r.URL.String(), header: r.Header.Clone()})
	u.mu.Unlock()
	if u.answer != nil {
		return answer(u.answer(r, body))
	}
	// The chat dialects: the stand-in that speaks them by path.
	path := r.URL.Path
	switch {
	case strings.HasSuffix(path, "/chat/completions"):
		path = "/v1/chat/completions"
	case strings.HasSuffix(path, "/messages"):
		path = "/v1/messages"
	case strings.Contains(path, ":generateContent"):
		path = "/v1beta/models/" + path[strings.LastIndex(path, "/")+1:]
	case strings.HasSuffix(path, "/chat"):
		path = "/v2/chat"
	case strings.Contains(path, "/model/"):
		path = path[strings.Index(path, "/model/"):]
	}
	req := httptest.NewRequest(r.Method, path, bytes.NewReader(body))
	req.Header = r.Header.Clone()
	// The stand-in checks its own key; the contract checks the one sent.
	req.Header.Set("Authorization", "Bearer upstream-secret")
	w := httptest.NewRecorder()
	u.dialect.serve(w, req)
	return answer(w.Code, w.Header(), w.Body.Bytes())
}

// providerCall is the first call that reached the provider's base URL.
func (u *contractUpstream) providerCall(base string) (contractCall, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, c := range u.calls {
		if strings.HasPrefix(c.url, base) {
			return c, true
		}
	}
	return contractCall{}, false
}

// contractEnv is the cloud identity every non-static auth needs: AWS keys,
// an Azure application, Google credentials and an OCI key, all stand-ins
// that the contract upstream accepts.
func contractEnv(t *testing.T, client *http.Client) cloudauth.Env {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	files := map[string][]byte{
		"/home/gw/.oci/config":  []byte("[DEFAULT]\nuser=ocid1.user.oc1..u\nfingerprint=aa:bb\ntenancy=ocid1.tenancy.oc1..root\nkey_file=/home/gw/.oci/key.pem\n"),
		"/home/gw/.oci/key.pem": pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}),
	}
	env := map[string]string{"HOME": "/home/gw", "AWS_ACCESS_KEY_ID": "AKIDCONTRACT", "AWS_SECRET_ACCESS_KEY": "contract-aws-secret",
		"AZURE_TENANT_ID": "tenant-1", "AZURE_CLIENT_ID": "app", "AZURE_CLIENT_SECRET": "contract-azure-secret"}
	return cloudauth.Env{Getenv: func(k string) string { return env[k] }, Client: client, AzureAuthority: "https://login.contract.invalid", IBMIAM: "https://iam.contract.invalid/identity/token",
		ReadFile: func(path string) ([]byte, error) {
			if b, ok := files[path]; ok {
				return b, nil
			}
			return os.ReadFile(path)
		}}
}

// wantCredential checks where the credential of p went.
func wantCredential(p config.Provider, key string, c providerContract, h http.Header) string {
	switch auth := p.AuthType(); auth {
	case "none":
		if h.Get("Authorization") != "" {
			return "a local preset sent Authorization"
		}
	case "header":
		if h.Get(p.Auth.Header) != key || h.Get("Authorization") != "" {
			return "the key is not in " + p.Auth.Header + " alone"
		}
	case "aws_sigv4":
		if !strings.HasPrefix(h.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIDCONTRACT/") {
			return "not signed with SigV4"
		}
	case "oci_api_key":
		if !strings.Contains(h.Get("Authorization"), `keyId="ocid1.tenancy.oc1..root/ocid1.user.oc1..u/aa:bb"`) {
			return "not signed with the OCI key"
		}
	case "gcp_adc":
		if h.Get("Authorization") != "Bearer vertex-token" {
			return "not the Google token"
		}
	case config.AuthClientSubscription:
		// The client's own sign-in, as sent, and nothing of the gateway's.
		if h.Get("Authorization") != "Bearer "+codeAssistToken("CONTRACT") || h.Get(config.GatewayKeyHeader) != "" || strings.Contains(strings.Join(flatten(h), "\n"), testToken) {
			return "not the client's own sign-in alone"
		}
	case "azure_entra", "ibm_iam", "oauth_client_credentials":
		if h.Get("Authorization") != "Bearer contract-token" {
			return "not the " + auth + " token"
		}
	default:
		if c.keyHeader == "" {
			if !strings.Contains(strings.Join(flatten(h), "\n"), key) {
				return "the key is not sent"
			}
			return ""
		}
		if h.Get(c.keyHeader) != c.keyPrefix+key {
			return "the key is not in " + c.keyHeader + " as " + strings.TrimSpace(c.keyPrefix+"<key>")
		}
	}
	return ""
}

func flatten(h http.Header) []string {
	var out []string
	for k, values := range h {
		for _, v := range values {
			out = append(out, k+": "+v)
		}
	}
	return out
}

// runProviderContract sends the case's request through a gateway whose one
// provider is p.
func runProviderContract(t *testing.T, p config.Provider, c providerContract) {
	if c.model == "" {
		c.model = "contract-model"
	}
	if p.Auth != nil {
		// A copy: the preset's own auth is shared by the whole registry.
		auth := *p.Auth
		p.Auth = &auth
		if auth.Type == "aws_sigv4" && (auth.Region == "" || strings.HasPrefix(auth.Region, "{")) {
			p.Auth.Region = "us-east-1"
		}
	}
	if c.provider != nil {
		c.provider(&p)
	}
	key := contractKey(p.ID)
	if p.APIKeyEnv != "" {
		t.Setenv(p.APIKeyEnv, key)
	}
	if p.AuthType() == "gcp_adc" {
		googleADC(t)
	}
	old, oldFor := bflPollEvery, bflPollFor
	bflPollEvery, bflPollFor = time.Millisecond, time.Second
	t.Cleanup(func() { bflPollEvery, bflPollFor = old, oldFor })
	s := fixture(t, "https://unused.invalid")
	cfg := s.config.Load()
	p.ID = "contract"
	cfg.Providers[0] = p
	cfg.Models[0].Capabilities = []string{c.capability}
	cfg.Models[0].Targets = []config.Target{{Provider: p.ID, Model: c.model, Paths: c.paths}}
	if media, ok := mediaRates[c.capability]; ok && !tokenPricedSpeech(p, c.capability) {
		addTestMediaPrices(cfg, p.ID, media.unit, c.model)
	} else {
		addTestTextPrices(cfg, p.ID, c.model)
	}
	for _, f := range append([]string{config.InferenceCapabilityFlags[c.capability]}, c.flags...) {
		if f != "" {
			cfg.Features[f] = true
		}
	}
	if c.durable {
		// A video job is admitted against an approved rate of its team.
		db, dsn := isolatedPostgresStore(t)
		cfg.Keys[0].Team = "contract"
		cfg.Storage.DatabaseURLEnv = "TEST_CONTRACT_DB"
		t.Setenv("TEST_CONTRACT_DB", dsn)
		cfg.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "contract", Subject: "team", SubjectID: "contract", BudgetUSD: "10", BudgetPeriod: "day"}},
			Rates: []config.QuotaRate{{ProviderID: p.ID, Model: c.model, Connection: config.QuotaConnection(p), Revision: "contract_1", Unit: "video_second", Variant: "runway_gen45_mp4", UnitUSD: "0.12"}}}
		s.SetStore(db, 0)
		if err := db.EnsureDeclaredTeams(t.Context(), cfg.Keys); err != nil {
			t.Fatal(err)
		}
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("the preset does not validate: %v", err)
	}
	if c.durable {
		if err := s.RefreshControl(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	up := &contractUpstream{t: t, answer: c.answer, dialect: &dialectUpstream{}}
	throughContract(s, up)
	var body []byte
	contentType := "application/json"
	if c.capability == "audio_transcriptions" {
		form, ct := transcriptionForm(t, map[string]string{"model": "public"}, []byte("RIFF-audio"))
		body, contentType = form.Bytes(), ct
	} else {
		body = c.body(t)
	}
	r := httptest.NewRequest("POST", c.path, bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", contentType)
	// A video job is created once per key.
	r.Header.Set("Idempotency-Key", "contract-"+strings.ReplaceAll(t.Name(), "/", "-"))
	if c.request != nil {
		c.request(r)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if c.status == 0 {
		c.status = http.StatusOK
	}
	if w.Code != c.status || !strings.Contains(w.Body.String(), c.want) {
		t.Fatalf("answer %d %.300s", w.Code, w.Body.String())
	}
	call, ok := up.providerCall(p.BaseURL)
	if !ok {
		t.Fatalf("no call reached the base URL %s (calls %v)", p.BaseURL, up.calls)
	}
	if problem := wantCredential(p, key, c, call.header); problem != "" {
		t.Fatalf("%s: %s", call.url, problem)
	}
}

// throughContract sends every provider and token call of s to up.
func throughContract(s *Server, up *contractUpstream) {
	client := &http.Client{Transport: up}
	s.client, s.clientHTTP1 = client, client
	s.cloudAuth = upstreamAuth{env: contractEnv(up.t, client)}
}

// TestProviderRegistryContract runs the shared contract over every preset
// and over every protocol no preset names; the cases that need the database
// run in TestProviderRegistryContractPostgres.
func TestProviderRegistryContract(t *testing.T) { providerRegistryContract(t, false) }

func TestProviderRegistryContractPostgres(t *testing.T) { providerRegistryContract(t, true) }

func providerRegistryContract(t *testing.T, durable bool) {
	named := map[string]bool{}
	for _, preset := range config.ProviderPresets() {
		named[preset.Protocol] = true
		c, ok := providerContracts[preset.Protocol]
		if !ok || c.durable != durable {
			continue
		}
		t.Run("preset/"+preset.ID, func(t *testing.T) {
			p := config.Provider{ID: preset.ID, Preset: preset.ID}
			if preset.Template {
				p.BaseURL = fillTemplate(preset.BaseURL)
			}
			if err := config.ApplyPreset(&p); err != nil {
				t.Fatal(err)
			}
			runProviderContract(t, p, c)
		})
	}
	for _, protocol := range config.SupportedProviderProtocols() {
		c, ok := providerContracts[protocol]
		if named[protocol] || !ok || c.durable != durable {
			continue
		}
		t.Run("protocol/"+protocol, func(t *testing.T) {
			p := config.Provider{ID: protocol, Protocol: protocol, BaseURL: c.base, Auth: c.auth}
			if c.auth == nil {
				p.APIKeyEnv = "CONTRACT_" + strings.ToUpper(protocol) + "_KEY"
			}
			runProviderContract(t, p, c)
		})
	}
}

// registryCoverage is what covers the registry: the shared contract's
// cases and the recordings of real calls.
type registryCoverage struct {
	presets   []config.ProviderPreset
	protocols []string
	contracts map[string]bool
	// recordings maps a recording file to the presets it claims and the
	// URLs it called.
	recordings map[string]struct {
		covers []string
		urls   []string
	}
}

// gaps lists every preset and protocol without coverage, and every claim
// of a recording that its calls do not back.
func (r registryCoverage) gaps() []string {
	var out []string
	presets := map[string]config.ProviderPreset{}
	for _, p := range r.presets {
		presets[p.ID] = p
	}
	recorded := map[string]bool{}
	files := make([]string, 0, len(r.recordings))
	for file := range r.recordings {
		files = append(files, file)
	}
	sort.Strings(files)
	for _, file := range files {
		rec := r.recordings[file]
		for _, id := range rec.covers {
			p, ok := presets[id]
			if !ok {
				out = append(out, file+": covers "+id+", which is not a preset")
				continue
			}
			reached := false
			for _, u := range rec.urls {
				reached = reached || !p.Template && strings.HasPrefix(u, p.BaseURL+"/")
			}
			if !reached {
				out = append(out, file+": covers "+id+" but calls nothing under "+p.BaseURL)
				continue
			}
			recorded[id], recorded["protocol:"+p.Protocol] = true, true
		}
	}
	for _, p := range r.presets {
		if !recorded[p.ID] && !r.contracts[p.Protocol] {
			out = append(out, "preset "+p.ID+" ("+p.Protocol+") has neither a recording nor a contract case")
		}
	}
	for _, protocol := range r.protocols {
		if !recorded["protocol:"+protocol] && !r.contracts[protocol] {
			out = append(out, "protocol "+protocol+" has neither a recording nor a contract case")
		}
	}
	return out
}

func readRecordingClaims(t *testing.T) map[string]struct {
	covers []string
	urls   []string
} {
	paths, _ := filepath.Glob(filepath.Join("testdata", "recordings", "*.json"))
	out := map[string]struct {
		covers []string
		urls   []string
	}{}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		var rec struct {
			Covers       []string `json:"covers"`
			Interactions []struct {
				Request []string `json:"request"`
			} `json:"interactions"`
		}
		if err != nil || json.Unmarshal(raw, &rec) != nil {
			t.Fatalf("%s unreadable", path)
		}
		entry := out[path]
		entry.covers = rec.Covers
		for _, in := range rec.Interactions {
			if len(in.Request) > 0 {
				_, target, _ := strings.Cut(in.Request[0], " ")
				entry.urls = append(entry.urls, target)
			}
		}
		out[path] = entry
	}
	return out
}

// Every preset and every wire protocol of the registry is covered by a
// recording of real calls or by the shared contract; a new entry without
// either fails here.
func TestEveryProviderHasARecordingOrAContract(t *testing.T) {
	contracts := map[string]bool{}
	for protocol := range providerContracts {
		contracts[protocol] = true
	}
	coverage := registryCoverage{presets: config.ProviderPresets(), protocols: config.SupportedProviderProtocols(), contracts: contracts, recordings: readRecordingClaims(t)}
	if gaps := coverage.gaps(); len(gaps) > 0 {
		t.Fatalf("registry entries without coverage:\n%s", strings.Join(gaps, "\n"))
	}
	// Every case is for a protocol of the registry: a case left by a
	// removed protocol is not coverage.
	for protocol := range providerContracts {
		if !config.KnownProviderProtocol(protocol) {
			t.Errorf("contract case for unknown protocol %s", protocol)
		}
	}
}

func TestRegistryGapsAreFound(t *testing.T) {
	coverage := registryCoverage{
		presets: []config.ProviderPreset{
			{ID: "recorded", Protocol: "native", BaseURL: "https://recorded.invalid/v1"},
			{ID: "shared", Protocol: "openai", BaseURL: "https://shared.invalid/v1"},
			{ID: "bare", Protocol: "native", BaseURL: "https://bare.invalid/v1"},
			{ID: "unbacked", Protocol: "other", BaseURL: "https://unbacked.invalid/v1"},
		},
		protocols: []string{"openai", "native", "other", "lonely"},
		contracts: map[string]bool{"openai": true},
		recordings: map[string]struct {
			covers []string
			urls   []string
		}{
			"a.json": {covers: []string{"recorded", "unbacked", "missing"}, urls: []string{"https://recorded.invalid/v1/chat", "https://elsewhere.invalid/v1/chat"}},
		},
	}
	want := []string{
		"a.json: covers unbacked but calls nothing under https://unbacked.invalid/v1",
		"a.json: covers missing, which is not a preset",
		"preset bare (native) has neither a recording nor a contract case",
		"preset unbacked (other) has neither a recording nor a contract case",
		"protocol other has neither a recording nor a contract case",
		"protocol lonely has neither a recording nor a contract case",
	}
	if got := coverage.gaps(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("gaps:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// codeAssistClientHeaders makes a contract call the forwarder's: the gateway
// key in X-Gateway-Key, Google's sign-in in Authorization.
func codeAssistClientHeaders(r *http.Request) {
	r.Header.Set(config.GatewayKeyHeader, testToken)
	r.Header.Set("Authorization", "Bearer "+codeAssistToken("CONTRACT"))
	r.Header.Set("User-Agent", codeAssistUA)
}
