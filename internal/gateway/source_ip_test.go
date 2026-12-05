package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/telemetry"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func sourceTestServer(t *testing.T, trusted, admin []string, urls ...string) *Server {
	t.Helper()
	seed := fixture(t, urls...)
	c := seed.config.Load()
	c.Features["source_ip_controls"] = true
	c.Server.TrustedProxies = trusted
	c.Admin.AllowedSourceCIDRs = admin
	return New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
}
func TestSourceIPStrictTrustedChainAndUntrustedSpoof(t *testing.T) {
	s := sourceTestServer(t, []string{"10.0.0.0/8", "2001:db8:1::/48"}, nil)
	cases := []struct {
		peer    string
		headers []string
		want    string
		invalid bool
	}{
		{"10.0.0.1:4321", []string{"203.0.113.99, 198.51.100.8, 10.0.0.2"}, "198.51.100.8", false},
		{"198.51.100.8:4321", []string{"10.0.0.1, garbage"}, "198.51.100.8", false},
		{"10.0.0.1:4321", nil, "10.0.0.1", false},
		{"[2001:db8:1::1]:4321", []string{"2001:db8:2::8, 2001:db8:1::2"}, "2001:db8:2::8", false},
		{"[::ffff:10.0.0.1]:4321", []string{"::ffff:198.51.100.8"}, "198.51.100.8", false},
		{"10.0.0.1:4321", []string{"10.0.0.3", "10.0.0.2"}, "10.0.0.3", false},
		{"invalid-peer", nil, "", true},
	}
	for _, tc := range cases {
		r := httptest.NewRequest("GET", "/v1/models", nil)
		r.RemoteAddr = tc.peer
		for _, h := range tc.headers {
			r.Header.Add("X-Forwarded-For", h)
		}
		r.Header.Set("Forwarded", "for=1.2.3.4")
		r.Header.Set("X-Real-IP", "1.2.3.4")
		out, _ := sourceOf(s.withRequestSourceIP(r))
		if out.invalid != tc.invalid || (!tc.invalid && out.addr.String() != tc.want) {
			t.Fatal("source decision", tc.peer, out.addr, out.invalid)
		}
	}
	for _, value := range []string{"", "unknown", "_hidden", "\"198.51.100.8\"", "198.51.100.8:1234", "[2001:db8::8]", "fe80::1%eth0", "198.51.100.8,", "198.51.100.8\n", "198.051.100.8", strings.Repeat("1", 4097), strings.Repeat("10.0.0.2,", 32) + "10.0.0.3"} {
		r := httptest.NewRequest("GET", "/v1/models", nil)
		r.RemoteAddr = "10.0.0.1:4321"
		r.Header.Set("X-Forwarded-For", value)
		source, _ := sourceOf(s.withRequestSourceIP(r))
		if !source.invalid {
			t.Fatal("malformed trusted chain accepted")
		}
	}
}
func TestSourceIPKeyAdminPublicAndInternalBoundaries(t *testing.T) {
	var calls int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		for _, h := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded"} {
			if r.Header.Get(h) != "" {
				t.Error("source header reached provider", h)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"synthetic"}}]}`))
	}))
	defer up.Close()
	s := sourceTestServer(t, []string{"10.0.0.0/8"}, []string{"198.51.100.0/24"}, up.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].AllowedSourceCIDRs = []string{"198.51.100.8/32"} })
	request := func(path, xff string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.RemoteAddr = "10.0.0.1:4321"
		r.Header.Set("X-Forwarded-For", xff)
		r.Header.Set("Authorization", "Bearer "+testToken)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if got := request("/v1/models", "198.51.100.8"); got.Code != 200 {
		t.Fatal("allowed source", got.Code)
	}
	if got := request("/v1/models", "203.0.113.8"); got.Code != 403 || !strings.Contains(got.Body.String(), "source_ip_forbidden") {
		t.Fatal("key denial", got.Code)
	}
	if got := request("/api/v1/admin/auth/oidc/backchannel-logout", "203.0.113.8"); got.Code != 403 {
		t.Fatal("admin callback network gate", got.Code)
	}
	if got := request("/scim/v2/Users", "203.0.113.8"); got.Code != 403 || !strings.Contains(got.Body.String(), "urn:ietf:params:scim:api:messages:2.0:Error") {
		t.Fatal("SCIM envelope", got.Code)
	}
	if got := request("/v1/models", "invalid"); got.Code != 400 {
		t.Fatal("malformed trusted source", got.Code)
	}
	if got := request("/health/live", "invalid"); got.Code != 200 {
		t.Fatal("probe incorrectly denied", got.Code)
	}
	if got := request("/v1/registry/models", "invalid"); got.Code == 400 {
		t.Fatal("public registry incorrectly denied")
	}
	parent := httptest.NewRequest("GET", "/v1/models", nil)
	parent.RemoteAddr = "10.0.0.1:4321"
	parent.Header.Set("X-Forwarded-For", "203.0.113.8")
	parent = s.withRequestSourceIP(parent)
	inherited := s.internalCall(parent.Context(), "GET", "/v1/models", nil, &s.config.Load().Keys[0], "synthetic.internal")
	if inherited.Code != 403 {
		t.Fatal("internal call invented loopback grant", inherited.Code)
	}
	foreign := sourceTestServer(t, []string{"10.0.0.0/8"}, nil)
	foreign.Handler()
	if got := foreign.internalCall(parent.Context(), "GET", "/v1/models", nil, &s.config.Load().Keys[0], "synthetic.foreign"); got.Code != 400 {
		t.Fatal("foreign source became no-source exemption", got.Code)
	}
	background := s.internalCall(context.Background(), "GET", "/v1/models", nil, &s.config.Load().Keys[0], "synthetic.background")
	if background.Code != 200 {
		t.Fatal("existing admitted work broken", background.Code)
	}
	if calls != 0 {
		t.Fatal("non-inference source test reached provider")
	}
}
func TestSourceIPManagedProofAndCacheBypass(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"source_ip_controls": true}}
	if k, e := managedSourceProof(c, &config.Key{}, nil); k != nil || !errors.Is(e, errManagedSourceProof) {
		t.Fatal("unproven managed source accepted")
	}
	proven := &config.Key{ManagedSourceCIDRProof: true}
	if k, e := managedSourceProof(c, proven, nil); k != proven || e != nil {
		t.Fatal("empty proven policy rejected")
	}
	c.Features["managed_key_cache"] = true
	c.Security.ManagedKeyCache = &config.ManagedKeyCachePolicy{TTL: "1s"}
	_, active, reasons, _ := managedKeyCacheProfile(c, c)
	if active || !strings.Contains(strings.Join(reasons, ","), "source_ip_controls") {
		t.Fatal("source policy cache bypass missing")
	}
}

func TestSourceIPActualHTTPPrivacyHeadersAndOTLP(t *testing.T) {
	for _, record := range []bool{false, true} {
		t.Run(map[bool]string{false: "private", true: "recorded"}[record], func(t *testing.T) {
			var mu sync.Mutex
			exported := map[string][]byte{}
			var out bytes.Buffer
			collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
				mu.Lock()
				exported[r.URL.Path] = append(exported[r.URL.Path], raw...)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{}`))
			}))
			defer collector.Close()
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				for _, name := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded"} {
					if r.Header.Get(name) != "" {
						t.Error("source header forwarded", name)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"synthetic"}}]}`))
			}))
			defer upstream.Close()
			base := fixture(t, upstream.URL).config.Load()
			base.Features["source_ip_controls"] = true
			base.Features["client_ip_logging"] = record
			base.Server.TrustedProxies = []string{"127.0.0.1/32"}
			base.Keys[0].AllowedSourceCIDRs = []string{"198.51.100.0/24"}
			// Deliberately bypass config validation: request-time sanitization must
			// still protect credentials and source metadata.
			base.Providers[0].ForwardClientHeaders = []string{"X-Forwarded-For", "X-Real-IP", "Forwarded"}
			base.Providers[0].Headers = map[string]string{"X-Real-IP": "fixed-source-value"}
			h, logs, e := telemetry.NewHandler(slog.NewJSONHandler(&out, nil), collector.URL+"/logs", telemetry.ProtocolJSON)
			if e != nil {
				t.Fatal(e)
			}
			traces, e := telemetry.NewTracer(collector.URL+"/traces", telemetry.ProtocolJSON, slog.New(slog.NewJSONHandler(io.Discard, nil)))
			if e != nil {
				t.Fatal(e)
			}
			s := New(base, slog.New(h))
			s.SetTelemetry(logs, traces)
			done := make(chan struct{}, 1)
			root := s.Handler()
			native := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { root.ServeHTTP(w, r); done <- struct{}{} }))
			defer native.Close()
			defer s.client.CloseIdleConnections()
			defer s.clientHTTP1.CloseIdleConnections()
			client := native.Client()
			defer client.CloseIdleConnections()
			req, _ := http.NewRequest("POST", native.URL+"/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"synthetic"}]}`))
			req.Header.Set("Authorization", "Bearer "+testToken)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Forwarded-For", "203.0.113.66, 198.51.100.8")
			req.Header.Set("X-Real-IP", "203.0.113.99")
			req.Header.Set("Forwarded", "for=203.0.113.99")
			req.Header.Set("X-Request-Id", "synthetic-source-http")
			response, e := client.Do(req)
			if e != nil {
				t.Fatal(e)
			}
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			<-done // all request logs/spans are queued before exporter shutdown.
			if response.StatusCode != 200 || calls.Load() != 1 {
				t.Fatal("actual trusted socket", response.StatusCode, string(body))
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if e = traces.Shutdown(ctx); e != nil {
				t.Fatal(e)
			}
			if e = logs.Shutdown(ctx); e != nil {
				t.Fatal(e)
			}
			hasIP := strings.Contains(out.String(), `"client_ip":"198.51.100.8"`)
			if hasIP != record {
				t.Fatal("stdout IP privacy selection", out.String())
			}
			if strings.Contains(out.String(), "203.0.113.66") || strings.Contains(out.String(), "203.0.113.99") {
				t.Fatal("raw forwarded identity logged")
			}
			mu.Lock()
			defer mu.Unlock()
			for _, signal := range []string{"/logs", "/traces"} {
				raw := exported[signal]
				has := bytes.Contains(raw, []byte(`"client.address"`)) && bytes.Contains(raw, []byte("198.51.100.8"))
				if has != record {
					t.Fatal("OTLP IP privacy mapping", signal, string(raw))
				}
				if bytes.Contains(raw, []byte("203.0.113.66")) || bytes.Contains(raw, []byte("203.0.113.99")) {
					t.Fatal("forwarded chain exported")
				}
			}
		})
	}
}
func TestSourceIPLimiterIdentityAndDiagnosticPrivacy(t *testing.T) {
	var out bytes.Buffer
	s := sourceTestServer(t, []string{"10.0.0.0/8"}, nil)
	s.log = slog.New(telemetry.NewContextHandler(slog.NewJSONHandler(&out, nil)))
	r := httptest.NewRequest("POST", "/api/admin/login", nil)
	r.RemoteAddr = "10.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "2001:db8:abcd:1234::8")
	r = s.withRequestSourceIP(r)
	if bearerClient(r) != "2001:db8:abcd:1234::8" || loginLockoutKey(r) != "2001:db8:abcd:1234::/64" {
		t.Fatal("limiter source identity")
	}
	s.bearerRejected(r, bearerClient(r), "invalid")
	if strings.Contains(out.String(), "2001:db8") || !strings.Contains(out.String(), `"client":"10.0.0.1"`) {
		t.Fatal("limiter introduced IP logging without recording flag")
	}
	out.Reset()
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["client_ip_logging"] = true })
	s.bearerRejected(r, bearerClient(r), "invalid")
	if !strings.Contains(out.String(), "2001:db8:abcd:1234::8") {
		t.Fatal("explicit diagnostic recording flag")
	}
}

type sourceJWTReader struct{ identityReaderFixture }

func (r *sourceJWTReader) LookupJWTIdentity(context.Context, string, string, string) (*config.Key, error) {
	return r.key, r.err
}
func TestSourceIPManagedJWTAndEphemeralAdmission(t *testing.T) {
	s := sourceTestServer(t, []string{"10.0.0.0/8"}, nil)
	reader := &sourceJWTReader{}
	reader.key = &config.Key{ID: "managed", Kind: "service_account", AllowedModels: []string{"public"}, Scopes: []string{"route:*"}, AllowedSourceCIDRs: []string{"198.51.100.0/24"}}
	s.SetIdentityRepository(reader, 2)
	invoke := func(token, source string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/v1/models", nil)
		r.RemoteAddr = "10.0.0.1:1234"
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Forwarded-For", source)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if got := invoke("synthetic-managed-token-12345", "198.51.100.8"); got.Code != 503 {
		t.Fatal("unsupported managed reader weakened source policy", got.Code)
	}
	reader.key.ManagedSourceCIDRProof = true
	if got := invoke("synthetic-managed-token-12345", "198.51.100.8"); got.Code != 200 {
		t.Fatal("proven managed source", got.Code)
	}
	if got := invoke("synthetic-managed-token-12345", "203.0.113.8"); got.Code != 403 {
		t.Fatal("managed source restriction", got.Code)
	}
	verifier, token := jwtReviewVerifier(t, time.Time{})
	s.jwtAuth = verifier
	editLiveConfig(s, func(cfg *liveConfig) { cfg.JWTAuth = verifier.trust })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["jwt_inference"] = true })
	if got := invoke(token, "198.51.100.8"); got.Code != 200 {
		t.Fatal("JWT allowed source", got.Code, got.Body.String())
	}
	if got := invoke(token, "203.0.113.8"); got.Code != 403 {
		t.Fatal("JWT source restriction", got.Code)
	}
	reader.key.ManagedSourceCIDRProof = false
	if got := invoke(token, "198.51.100.8"); got.Code != 503 {
		t.Fatal("JWT source proof missing", got.Code)
	}
	reader.key.ManagedSourceCIDRProof = true
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["realtime_client_secrets"] = true })
	digest := sha256.Sum256([]byte("synthetic-managed-token-12345"))
	ephemeral := s.mintEphemeral(ephemeralClaims{Digest: hex.EncodeToString(digest[:]), Model: "public", Exp: time.Now().Add(time.Minute).Unix()})
	for _, source := range []string{"198.51.100.8", "203.0.113.8"} {
		r := httptest.NewRequest("GET", "/v1/realtime", nil)
		r.RemoteAddr = "10.0.0.1:1234"
		r.Header.Set("Authorization", "Bearer "+ephemeral)
		r.Header.Set("X-Forwarded-For", source)
		r = s.withRequestSourceIP(r)
		w := httptest.NewRecorder()
		k := s.caller(w, r)
		if source == "198.51.100.8" && k == nil {
			t.Fatal("ephemeral issuing policy lost", w.Code)
		}
		if source == "203.0.113.8" && (k != nil || w.Code != 403) {
			t.Fatal("ephemeral source restriction", w.Code)
		}
	}
}

func TestSourceIPActualUntrustedPeerAndDisabledInverse(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		base := fixture(t).config.Load()
		base.Features["source_ip_controls"] = enabled
		base.Server.TrustedProxies = []string{"10.0.0.0/8"}
		base.Keys[0].AllowedSourceCIDRs = []string{"198.51.100.0/24"}
		s := New(base, slog.New(slog.NewTextHandler(io.Discard, nil)))
		native := httptest.NewServer(s.Handler())
		client := native.Client()
		request, _ := http.NewRequest("GET", native.URL+"/v1/models", nil)
		request.Header.Set("Authorization", "Bearer "+testToken)
		request.Header.Set("X-Forwarded-For", "198.51.100.8")
		response, e := client.Do(request)
		if e != nil {
			native.Close()
			t.Fatal(e)
		}
		raw, _ := io.ReadAll(response.Body)
		response.Body.Close()
		client.CloseIdleConnections()
		native.Close()
		if enabled && (response.StatusCode != 403 || !strings.Contains(string(raw), "source_ip_forbidden") || strings.Contains(string(raw), "198.51.100.8")) {
			t.Fatal("real untrusted peer spoof admitted or echoed", response.StatusCode)
		}
		if !enabled && response.StatusCode != 200 {
			t.Fatal("flagoff changed legacy source behavior", response.StatusCode)
		}
	}
}
func TestSourceIPRawCredentialInternalOriginInheritsActualParent(t *testing.T) {
	s := sourceTestServer(t, []string{"10.0.0.0/8"}, nil)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].AllowedSourceCIDRs = []string{"198.51.100.0/24"} })
	for _, address := range []string{"198.51.100.8", "203.0.113.8"} {
		parent := httptest.NewRequest("GET", "/v1/models", nil)
		parent.RemoteAddr = "10.0.0.1:1234"
		parent.Header.Set("X-Forwarded-For", address)
		parent = s.withRequestSourceIP(parent)
		child := httptest.NewRequest("GET", "/v1/models", nil).WithContext(withInternalOrigin(inheritRequestSourceIP(context.Background(), parent)))
		child.RemoteAddr = parent.RemoteAddr
		child.Header.Set("Authorization", "Bearer "+testToken)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, child)
		want := 200
		if address == "203.0.113.8" {
			want = 403
		}
		if w.Code != want {
			t.Fatal("internal-origin source changed or became exemption", address, w.Code)
		}
	}
}

func TestSourceIPProviderAuthCannotReintroduceIdentityHeader(t *testing.T) {
	s := sourceTestServer(t, nil, nil)
	for _, name := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded"} {
		p := &config.Provider{ID: "synthetic", Protocol: "openai", Auth: &config.ProviderAuth{Type: "header", Header: name}, APIKey: "synthetic-auth-secret"}
		request := httptest.NewRequest("POST", "http://127.0.0.1/synthetic", nil)
		if e := s.authorizeUpstream(context.Background(), request, p, nil); !errors.Is(e, errProviderAuth) {
			t.Fatal("unvalidated source-auth header was not refused", name)
		}
		if request.Header.Get(name) != "" {
			t.Fatal("refused source-auth header assigned before refusal", name)
		}
	}
}

type sourceDeniedIdentityReader struct {
	identityReaderFixture
	teamReads int
}

func (r *sourceDeniedIdentityReader) TeamPolicyOverride(context.Context, string) (*config.TeamPolicy, error) {
	r.teamReads++
	return nil, errors.New("unexpected team policy lookup")
}
func TestSourceIPDeniedIdentityAttributionWithoutAdmissionOrIPCollection(t *testing.T) {
	s := sourceTestServer(t, []string{"10.0.0.0/8"}, nil)
	c := s.config.Load()
	c.Features["team_policy_enforcement"] = true
	c.Keys[0].Principal = "synthetic-principal"
	c.Keys[0].Team = "synthetic-team"
	c.Keys[0].AllowedSourceCIDRs = []string{"198.51.100.0/24"}
	reader := &sourceDeniedIdentityReader{}
	s.SetIdentityRepository(reader, 2)
	request := func(token, source string) *http.Request {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"synthetic-private-payload"}]}`))
		r.RemoteAddr = "10.0.0.1:1234"
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Forwarded-For", source)
		return r
	}
	// Inspect the actual caller boundary's state: known identity is retained,
	// while all admission and financial capabilities remain absent.
	direct := s.withRequestSourceIP(request(testToken, "203.0.113.8"))
	u := &usageState{}
	direct = direct.WithContext(context.WithValue(direct.Context(), usageContextKey{}, u))
	w := httptest.NewRecorder()
	if k := s.caller(w, direct); k != nil || w.Code != 403 || u.principal != "synthetic-principal" || u.keyID != "test" || u.team != "synthetic-team" || u.caller != nil || u.operation != "" || u.quota != nil || u.durable != nil || reader.teamReads != 0 {
		t.Fatal("source denial granted admission or lost proved identity")
	}
	var out bytes.Buffer
	s.log = slog.New(telemetry.NewContextHandler(slog.NewJSONHandler(&out, nil)))
	for _, tc := range []struct {
		name, token, source string
		status              int
		known               bool
	}{
		{"known", testToken, "203.0.113.8", 403, true},
		{"malformed", testToken, "invalid-source", 400, false},
		{"unknown", "synthetic-unknown-token", "203.0.113.8", 401, false},
		{"proofless", "synthetic-proofless-token", "203.0.113.8", 503, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			reader.key = nil
			if tc.name == "proofless" {
				reader.key = &config.Key{ID: "unproven-key", Principal: "unproven-principal", Team: "unproven-team", AllowedModels: []string{"public"}, Scopes: []string{"route:*"}}
			}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, request(tc.token, tc.source))
			if w.Code != tc.status {
				t.Fatal("unexpected denial status", w.Code)
			}
			decoder := json.NewDecoder(bytes.NewReader(out.Bytes()))
			found := false
			for decoder.More() {
				var row map[string]any
				if e := decoder.Decode(&row); e != nil {
					t.Fatal(e)
				}
				if row["msg"] != "request" {
					continue
				}
				found = true
				if tc.known {
					if row["principal"] != "synthetic-principal" || row["key_id"] != "test" || row["team"] != "synthetic-team" {
						t.Fatal("proved denial identity missing")
					}
				} else if row["principal"] != "" || row["key_id"] != "" || row["team"] != "" {
					t.Fatal("unproved identity attributed")
				}
				if _, present := row["client_ip"]; present {
					t.Fatal("IP recording enabled by identity attribution")
				}
			}
			if !found || reader.teamReads != 0 || strings.Contains(out.String(), "203.0.113.8") || strings.Contains(out.String(), "synthetic-private-payload") || strings.Contains(out.String(), tc.token) {
				t.Fatal("denial log missing, sensitive, or reached team admission")
			}
		})
	}
}
