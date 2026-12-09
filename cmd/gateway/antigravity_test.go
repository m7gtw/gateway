package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The test credentials are built at run time: no credential-shaped literal
// in the tree.
func forwarderTestKey() string   { return "gw" + "_" + strings.Repeat("k", 40) }
func forwarderTestToken() string { return "ya29" + "." + strings.Repeat("t", 60) }

// fakeCodeAssistGateway records what the forwarder sent it and answers as
// the gateway's Code Assist route would.
type fakeCodeAssistGateway struct {
	*httptest.Server
	mu       sync.Mutex
	requests []fakeCodeAssistRequest
	calls    atomic.Int32
}

type fakeCodeAssistRequest struct {
	Method, Path, Query string
	Header              http.Header
	Body                []byte
}

func newFakeCodeAssistGateway(t *testing.T) *fakeCodeAssistGateway {
	t.Helper()
	g := &fakeCodeAssistGateway{}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		g.calls.Add(1)
		g.mu.Lock()
		g.requests = append(g.requests, fakeCodeAssistRequest{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), body})
		g.mu.Unlock()
		switch {
		case r.URL.Path == "/code-assist/v1internal/operations/"+antigravityProbeOperation:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":{"code":"authentication_required","message":"x"}}`))
		case strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("X-Request-Id", "req-1")
			w.Header().Set("Set-Cookie", "session=nope")
			w.WriteHeader(200)
			for i := range 3 {
				fmt.Fprintf(w, "data: {\"response\":{\"n\":%d}}\n\n", i)
				w.(http.Flusher).Flush()
			}
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(429)
			_, _ = w.Write([]byte(`{"error":{"code":429}}`))
		}
	}))
	t.Cleanup(g.Close)
	return g
}

func (g *fakeCodeAssistGateway) last(t *testing.T) fakeCodeAssistRequest {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.requests) == 0 {
		t.Fatal("the gateway received nothing")
	}
	return g.requests[len(g.requests)-1]
}

func startTestForwarder(t *testing.T, gateway, host string) *codeAssistForwarder {
	t.Helper()
	f, err := startCodeAssistForwarder(antigravitySettings{gateway: gateway, key: forwarderTestKey(), host: host})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

// forwarderRequest is what agy sends: its own Google sign-in in
// Authorization, to the address CLOUD_CODE_URL names.
func forwarderRequest(t *testing.T, method, url string, body string) *http.Request {
	t.Helper()
	r, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+forwarderTestToken())
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "antigravity/1.5.26 linux/amd64")
	r.Header.Set("X-Goog-Api-Client", "gl-go/1.27")
	return r
}

// The forwarder relays agy's call whole to the gateway's Code Assist route:
// the body byte for byte, Google's sign-in as sent, the gateway key and the
// Code Assist host added in their headers, and nothing else of agy's; the
// answer streams back event by event.
func TestAntigravityForwarderRelaysTheCallWhole(t *testing.T) {
	g := newFakeCodeAssistGateway(t)
	f := startTestForwarder(t, g.URL, "daily-cloudcode-pa.googleapis.com")
	body := `{"model":"gemini-3-pro","project":"p","request":{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"session_id":"s1"}}`
	r := forwarderRequest(t, "POST", f.URL()+"/v1internal:streamGenerateContent?alt=sse", body)
	r.Header.Set("Accept", "text/event-stream")
	r.Header.Set("Cookie", "SID=x")
	r.Header.Set("X-Goog-User-Project", "quota-project")
	r.Header.Set(config.GatewayKeyHeader, "agy-must-not-choose-the-key")
	r.Header.Set("Proxy-Authorization", "Basic eA==")
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" || resp.Header.Get("X-Request-Id") != "req-1" {
		t.Fatalf("answer = %d %v", resp.StatusCode, resp.Header)
	}
	if resp.Header.Get("Set-Cookie") != "" {
		t.Fatal("a gateway cookie reached agy")
	}
	events := 0
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		if strings.HasPrefix(scanner.Text(), "data: ") {
			events++
		}
	}
	if events != 3 {
		t.Fatalf("events = %d, want 3", events)
	}
	got := g.last(t)
	if got.Method != "POST" || got.Path != "/code-assist/v1internal:streamGenerateContent" || got.Query != "alt=sse" {
		t.Fatalf("sent %s %s?%s", got.Method, got.Path, got.Query)
	}
	if string(got.Body) != body {
		t.Fatalf("body changed: %s", got.Body)
	}
	want := map[string]string{
		"Authorization":              "Bearer " + forwarderTestToken(),
		config.GatewayKeyHeader:      forwarderTestKey(),
		"X-Gateway-Code-Assist-Host": "daily-cloudcode-pa.googleapis.com",
		"User-Agent":                 "antigravity/1.5.26 linux/amd64",
		"Content-Type":               "application/json",
		"Accept":                     "text/event-stream",
		"X-Goog-Api-Client":          "gl-go/1.27",
	}
	for name, value := range want {
		if values := got.Header.Values(name); len(values) != 1 || values[0] != value {
			t.Errorf("%s = %q, want %q", name, values, value)
		}
	}
	for _, name := range []string{"Cookie", "X-Goog-User-Project", "Proxy-Authorization"} {
		if got.Header.Get(name) != "" {
			t.Errorf("%s reached the gateway", name)
		}
	}
}

// Setup calls and the onboarding poll are relayed the same way, and the
// gateway's refusal reaches agy with its status and Retry-After.
func TestAntigravityForwarderRelaysSetupAndPoll(t *testing.T) {
	g := newFakeCodeAssistGateway(t)
	f := startTestForwarder(t, g.URL, "cloudcode-pa.googleapis.com")
	resp, err := http.DefaultClient.Do(forwarderRequest(t, "POST", f.URL()+"/v1internal:loadCodeAssist", `{}`))
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "7" || string(answer) != `{"error":{"code":429}}` {
		t.Fatalf("answer = %d %q %s", resp.StatusCode, resp.Header.Get("Retry-After"), answer)
	}
	if got := g.last(t); got.Path != "/code-assist/v1internal:loadCodeAssist" || got.Header.Get("X-Gateway-Code-Assist-Host") != "cloudcode-pa.googleapis.com" {
		t.Fatalf("sent %s with host %q", got.Path, got.Header.Get("X-Gateway-Code-Assist-Host"))
	}
	resp, err = http.DefaultClient.Do(forwarderRequest(t, "GET", f.URL()+"/v1internal/operations/op-1_a", ""))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := g.last(t); got.Method != "GET" || got.Path != "/code-assist/v1internal/operations/op-1_a" {
		t.Fatalf("sent %s %s", got.Method, got.Path)
	}
}

// Only agy, on this machine, at the forwarder's own random path, with its
// own sign-in, gets through: anything else is refused before anything
// reaches the gateway.
func TestAntigravityForwarderRefusals(t *testing.T) {
	g := newFakeCodeAssistGateway(t)
	f := startTestForwarder(t, g.URL, "daily-cloudcode-pa.googleapis.com")
	base := f.URL()
	root := strings.TrimSuffix(base, f.prefix)
	cases := []struct {
		name   string
		build  func() *http.Request
		status int
	}{
		{"no path prefix", func() *http.Request { return forwarderRequest(t, "POST", root+"/v1internal:loadCodeAssist", "{}") }, 404},
		{"another prefix", func() *http.Request {
			return forwarderRequest(t, "POST", root+"/guess/v1internal:loadCodeAssist", "{}")
		}, 404},
		{"not a Code Assist call", func() *http.Request { return forwarderRequest(t, "POST", base+"/v1/chat/completions", "{}") }, 404},
		{"a key in the URL", func() *http.Request {
			return forwarderRequest(t, "POST", base+"/v1internal:generateContent?key=abc", "{}")
		}, 404},
		{"another query", func() *http.Request {
			return forwarderRequest(t, "POST", base+"/v1internal:streamGenerateContent?alt=json", "{}")
		}, 404},
		{"GET of a method", func() *http.Request { return forwarderRequest(t, "GET", base+"/v1internal:loadCodeAssist", "") }, 404},
		{"POST of an operation", func() *http.Request {
			return forwarderRequest(t, "POST", base+"/v1internal/operations/op", "{}")
		}, 404},
		{"traversal", func() *http.Request {
			return forwarderRequest(t, "GET", base+"/v1internal/operations/..%2f..%2fadmin", "")
		}, 404},
		{"a foreign Host", func() *http.Request {
			r := forwarderRequest(t, "POST", base+"/v1internal:loadCodeAssist", "{}")
			r.Host = "attacker.example:" + f.port()
			return r
		}, 403},
		{"localhost Host", func() *http.Request {
			r := forwarderRequest(t, "POST", base+"/v1internal:loadCodeAssist", "{}")
			r.Host = "localhost:" + f.port()
			return r
		}, 403},
		{"a browser Origin", func() *http.Request {
			r := forwarderRequest(t, "POST", base+"/v1internal:loadCodeAssist", "{}")
			r.Header.Set("Origin", "https://attacker.example")
			return r
		}, 403},
		{"no sign-in", func() *http.Request {
			r := forwarderRequest(t, "POST", base+"/v1internal:loadCodeAssist", "{}")
			r.Header.Del("Authorization")
			return r
		}, 401},
		{"two sign-ins", func() *http.Request {
			r := forwarderRequest(t, "POST", base+"/v1internal:loadCodeAssist", "{}")
			r.Header.Add("Authorization", "Bearer other")
			return r
		}, 401},
		{"not a bearer", func() *http.Request {
			r := forwarderRequest(t, "POST", base+"/v1internal:loadCodeAssist", "{}")
			r.Header.Set("Authorization", "Basic eDp5")
			return r
		}, 401},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := g.calls.Load()
			resp, err := http.DefaultClient.Do(tc.build())
			if err != nil {
				t.Fatal(err)
			}
			answer, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d (%s)", resp.StatusCode, tc.status, answer)
			}
			var problem struct {
				Error struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(answer, &problem) != nil || problem.Error.Code != tc.status || problem.Error.Message == "" {
				t.Fatalf("answer is not a Google-style error: %s", answer)
			}
			if g.calls.Load() != before {
				t.Fatal("a refused call reached the gateway")
			}
		})
	}
}

// A body announced larger than the bound is refused before it is read.
func TestAntigravityForwarderRefusesALargeBody(t *testing.T) {
	g := newFakeCodeAssistGateway(t)
	f := startTestForwarder(t, g.URL, agyDefaultHost)
	conn, err := net.Dial("tcp", "127.0.0.1:"+f.port())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST %s/v1internal:generateContent HTTP/1.1\r\nHost: 127.0.0.1:%s\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n", f.prefix, f.port(), forwarderTestToken(), maxForwardedBody+1)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 413 || g.calls.Load() != 0 {
		t.Fatalf("status = %d, gateway calls = %d", resp.StatusCode, g.calls.Load())
	}
}

// --serve prints the address for an agy started elsewhere and runs until
// a stop signal.
func TestAntigravityServePrintsTheAddress(t *testing.T) {
	g := newFakeCodeAssistGateway(t)
	f := startTestForwarder(t, g.URL, agyDefaultHost)
	stop := make(chan os.Signal, 1)
	stop <- os.Interrupt
	var stdout bytes.Buffer
	if code := serveForwarder(f, &stdout, stop); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if !strings.HasPrefix(stdout.String(), "CLOUD_CODE_URL="+f.URL()+"\n") || strings.Contains(stdout.String(), forwarderTestKey()) {
		t.Fatalf("printed %q", stdout.String())
	}
}

// The default host is one the gateway relays to.
func TestAgyDefaultHostIsAProfileHost(t *testing.T) {
	profile, _ := config.SubscriptionProfileFor("code_assist")
	if !profile.OfficialHost(agyDefaultHost) {
		t.Fatalf("%s is not a host of the code_assist profile", agyDefaultHost)
	}
}

// The gateway out of reach is a 502 for agy, and the gateway's address,
// key and agy's sign-in stay out of what agy and the terminal see.
func TestAntigravityForwarderGatewayDown(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + listener.Addr().String()
	_ = listener.Close()
	var logged bytes.Buffer
	f, err := startCodeAssistForwarder(antigravitySettings{gateway: closed, key: forwarderTestKey(), host: "daily-cloudcode-pa.googleapis.com", log: &logged})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	resp, err := http.DefaultClient.Do(forwarderRequest(t, "POST", f.URL()+"/v1internal:loadCodeAssist", "{}"))
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 502 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	for _, secret := range []string{forwarderTestKey(), forwarderTestToken()} {
		if strings.Contains(string(answer), secret) || strings.Contains(logged.String(), secret) {
			t.Fatal("a credential reached the answer or the log")
		}
	}
	if !strings.Contains(logged.String(), "could not reach the gateway") {
		t.Fatalf("log = %q", logged.String())
	}
}

func writeKeyFile(t *testing.T, home, key string, mode os.FileMode) {
	t.Helper()
	dir := filepath.Join(home, ".config", "m7gtw")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "antigravity-key")
	if err := os.WriteFile(path, []byte(key+"\n"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// The settings come from the environment or the person's own files, never
// from an argument; the Code Assist host follows the CLOUD_CODE_URL agy
// would have used, and only Google's two hosts are accepted.
func TestAntigravitySettings(t *testing.T) {
	home := t.TempDir()
	key := forwarderTestKey()
	writeKeyFile(t, home, key, 0o600)
	if err := os.WriteFile(filepath.Join(home, ".config", "m7gtw", "gateway-url"), []byte("https://gw.example.com/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"HOME": home, "USERPROFILE": home}
	s, err := readAntigravitySettings(envOf(env))
	if err != nil {
		t.Fatal(err)
	}
	if s.gateway != "https://gw.example.com" || s.key != key || s.host != "daily-cloudcode-pa.googleapis.com" {
		t.Fatalf("settings = %+v", s)
	}
	env["M7GTW_GATEWAY_URL"] = "http://127.0.0.1:8080"
	env["M7GTW_ANTIGRAVITY_KEY"] = "gw_" + strings.Repeat("e", 20)
	env["CLOUD_CODE_URL"] = "https://cloudcode-pa.googleapis.com/"
	if s, err = readAntigravitySettings(envOf(env)); err != nil || s.gateway != "http://127.0.0.1:8080" || s.key != env["M7GTW_ANTIGRAVITY_KEY"] || s.host != "cloudcode-pa.googleapis.com" {
		t.Fatalf("settings = %+v, %v", s, err)
	}
	bad := []struct {
		name, variable, value, says string
	}{
		{"plain HTTP elsewhere", "M7GTW_GATEWAY_URL", "http://gw.example.com", "https"},
		{"a URL with a key", "M7GTW_GATEWAY_URL", "https://gw.example.com/?key=x", "query"},
		{"a URL with a user", "M7GTW_GATEWAY_URL", "https://u:p@gw.example.com", "user"},
		{"not a URL", "M7GTW_GATEWAY_URL", "gw.example.com", "https"},
		{"a pre-production host", "CLOUD_CODE_URL", "https://autopush-cloudcode-pa.sandbox.googleapis.com", "CLOUD_CODE_URL"},
		{"another host", "CLOUD_CODE_URL", "https://example.com", "CLOUD_CODE_URL"},
		{"plain HTTP to Google", "CLOUD_CODE_URL", "http://cloudcode-pa.googleapis.com", "CLOUD_CODE_URL"},
		{"a key with a space", "M7GTW_ANTIGRAVITY_KEY", "gw_ key", "key"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			e := map[string]string{"HOME": home, "USERPROFILE": home, "M7GTW_GATEWAY_URL": "https://gw.example.com", tc.variable: tc.value}
			_, err := readAntigravitySettings(envOf(e))
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("err = %v, want one naming %q", err, tc.says)
			}
			if err != nil && strings.Contains(err.Error(), key) {
				t.Fatal("the error holds the key")
			}
		})
	}
	codex := map[string]string{"HOME": home, "USERPROFILE": home, "M7GTW_GATEWAY_KEY": "gw_" + strings.Repeat("c", 20)}
	if s, err = readAntigravitySettings(envOf(codex)); err != nil || s.key != key {
		t.Fatalf("the Codex setup's key was taken for Antigravity's: %+v, %v", s, err)
	}
	empty := t.TempDir()
	if _, err := readAntigravitySettings(envOf(map[string]string{"HOME": empty, "USERPROFILE": empty})); err == nil || !strings.Contains(err.Error(), "M7GTW_GATEWAY_URL") {
		t.Fatalf("no URL: %v", err)
	}
	if _, err := readAntigravitySettings(envOf(map[string]string{"HOME": empty, "USERPROFILE": empty, "M7GTW_GATEWAY_URL": "https://gw.example.com"})); err == nil || !strings.Contains(err.Error(), "M7GTW_ANTIGRAVITY_KEY") {
		t.Fatalf("no key: %v", err)
	}
	if runtime.GOOS != "windows" {
		shared := t.TempDir()
		writeKeyFile(t, shared, key, 0o644)
		_, err := readAntigravitySettings(envOf(map[string]string{"HOME": shared, "M7GTW_GATEWAY_URL": "https://gw.example.com"}))
		if err == nil || !strings.Contains(err.Error(), "chmod 600") || strings.Contains(err.Error(), key) {
			t.Fatalf("a key file other users can read: %v", err)
		}
	}
}

// agy gets CLOUD_CODE_URL pointing at the forwarder and never the gateway
// key, whatever case Windows gives the names.
func TestAgyEnvironment(t *testing.T) {
	key := forwarderTestKey()
	in := []string{"PATH=/bin", "CLOUD_CODE_URL=https://cloudcode-pa.googleapis.com", "M7GTW_ANTIGRAVITY_KEY=" + key, "m7gtw_antigravity_key=" + key, "M7GTW_GATEWAY_KEY=" + key, "HOME=/h"}
	out := agyEnvironment(in, "http://127.0.0.1:1/p")
	if !slices.Equal(out, []string{"PATH=/bin", "HOME=/h", "CLOUD_CODE_URL=http://127.0.0.1:1/p"}) {
		t.Fatalf("environment = %q", out)
	}
}

func TestAntigravityArguments(t *testing.T) {
	for _, args := range [][]string{{"antigravity"}, {"antigravity", "--serve"}, {"antigravity", "--"}, {"antigravity", "--", "-p", "hi"}} {
		var stderr bytes.Buffer
		if refuseArguments(args, &stderr) {
			t.Errorf("%q refused: %s", args, stderr.String())
		}
	}
	for _, args := range [][]string{{"antigravity", "--serve", "x"}, {"antigravity", "-p"}, {"antigravity", "--key", "x"}} {
		var stderr bytes.Buffer
		if !refuseArguments(args, &stderr) || !strings.Contains(stderr.String(), "gateway antigravity") {
			t.Errorf("%q accepted", args)
		}
	}
}

// fakeAgyHelper is the test binary run as agy: it sends one call to the
// CLOUD_CODE_URL it was given, as agy would, and reports its arguments,
// environment and what it got back.
func fakeAgyHelper() {
	report := map[string]any{"args": os.Args[1:], "env": os.Environ()}
	r, _ := http.NewRequest("POST", os.Getenv("CLOUD_CODE_URL")+"/v1internal:loadCodeAssist", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer "+forwarderTestToken())
	if resp, err := http.DefaultClient.Do(r); err != nil {
		report["error"] = err.Error()
	} else {
		report["status"] = resp.StatusCode
		resp.Body.Close()
	}
	raw, _ := json.Marshal(report)
	_ = os.WriteFile(os.Getenv("GATEWAY_FAKE_AGY_REPORT"), raw, 0o600)
	os.Exit(7)
}

// The whole command: it checks the route, starts the forwarder, starts agy
// with the person's arguments and CLOUD_CODE_URL pointing at the forwarder,
// relays agy's call with the key added, and exits with agy's status. The key
// is in no argument and in no environment of agy's.
func TestAntigravityStartsAgyThroughTheForwarder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake agy is a symbolic link to the test binary")
	}
	g := newFakeCodeAssistGateway(t)
	bin := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(bin, "agy")); err != nil {
		t.Fatal(err)
	}
	reportPath := filepath.Join(t.TempDir(), "report.json")
	key := forwarderTestKey()
	t.Setenv("PATH", bin)
	t.Setenv("GATEWAY_FAKE_AGY_HELPER", "1")
	t.Setenv("GATEWAY_FAKE_AGY_REPORT", reportPath)
	t.Setenv("M7GTW_GATEWAY_URL", g.URL)
	t.Setenv("M7GTW_ANTIGRAVITY_KEY", key)
	t.Setenv("CLOUD_CODE_URL", "")
	var stdout, stderr bytes.Buffer
	code := run([]string{"antigravity", "--", "-p", "hello"}, os.Getenv, &stdout, &stderr)
	if code != 7 {
		t.Fatalf("exit = %d, want agy's 7; stderr: %s", code, stderr.String())
	}
	raw, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		Args   []string `json:"args"`
		Env    []string `json:"env"`
		Status int      `json:"status"`
		Error  string   `json:"error"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(report.Args, []string{"-p", "hello"}) || report.Status != 429 {
		t.Fatalf("agy ran with %q and got %d %s", report.Args, report.Status, report.Error)
	}
	local := ""
	for _, entry := range report.Env {
		if strings.Contains(entry, key) {
			t.Fatal("the gateway key reached agy's environment")
		}
		if value, ok := strings.CutPrefix(entry, "CLOUD_CODE_URL="); ok {
			local = value
		}
	}
	if !strings.HasPrefix(local, "http://127.0.0.1:") {
		t.Fatalf("CLOUD_CODE_URL = %q", local)
	}
	got := g.last(t)
	if got.Header.Get(config.GatewayKeyHeader) != key || got.Header.Get("X-Gateway-Code-Assist-Host") != "daily-cloudcode-pa.googleapis.com" {
		t.Fatal("the call reached the gateway without the key or the host")
	}
	for _, text := range []string{stdout.String(), stderr.String()} {
		if strings.Contains(text, key) || strings.Contains(text, forwarderTestToken()) {
			t.Fatal("a credential was printed")
		}
	}
}

// A gateway whose Code Assist route is off is said before agy starts.
func TestAntigravitySaysTheRouteIsOff(t *testing.T) {
	off := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"error":{"code":"feature_disabled","message":"off"}}`))
	}))
	defer off.Close()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("M7GTW_GATEWAY_URL", off.URL)
	t.Setenv("M7GTW_ANTIGRAVITY_KEY", forwarderTestKey())
	t.Setenv("CLOUD_CODE_URL", "")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"antigravity"}, os.Getenv, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "google_code_assist") {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
}

// No agy on the PATH is said plainly.
func TestAntigravityWithoutAgy(t *testing.T) {
	g := newFakeCodeAssistGateway(t)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("M7GTW_GATEWAY_URL", g.URL)
	t.Setenv("M7GTW_ANTIGRAVITY_KEY", forwarderTestKey())
	t.Setenv("CLOUD_CODE_URL", "")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"antigravity"}, os.Getenv, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "Install the Antigravity CLI") {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
}

// A gateway answer cut in the middle reaches agy as a cut, never as a
// complete answer.
func TestAntigravityForwarderPassesACut(t *testing.T) {
	cut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = w.Write([]byte("data: {\"response\":{}}\n\n"))
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	defer cut.Close()
	f := startTestForwarder(t, cut.URL, agyDefaultHost)
	f.settings.log = io.Discard
	resp, err := http.DefaultClient.Do(forwarderRequest(t, "POST", f.URL()+"/v1internal:streamGenerateContent?alt=sse", "{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("a cut answer reached agy as a complete one")
	}
}

// Only the gateway's own answers count as the route being there: anything
// else at the address is said before agy starts.
func TestAntigravityRouteCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		says   string
	}{
		"route on":      {401, `{"error":{"code":"authentication_required","message":"x"}}`, ""},
		"route off":     {404, `{"error":{"code":"feature_disabled","message":"x"}}`, "google_code_assist"},
		"no route":      {404, `404 page not found`, "no Code Assist route"},
		"another site":  {200, `<html></html>`, "answered 200"},
		"a proxy login": {302, ``, "answered 302"},
	} {
		t.Run(name, func(t *testing.T) {
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer site.Close()
			f := startTestForwarder(t, site.URL, agyDefaultHost)
			err := checkCodeAssistRoute(t.Context(), f)
			if tc.says == "" && err != nil || tc.says != "" && (err == nil || !strings.Contains(err.Error(), tc.says)) {
				t.Fatalf("err = %v, want one naming %q", err, tc.says)
			}
		})
	}
}
