package gateway

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// oracleKey is a synthetic credential of 26 characters whose "tenant-" start
// counts as public; shorter than two blocks, it is matched only whole. Never
// a real key.
const oracleKey = "tenant-Q7x9Zr2mLp4Wv8NsKd3"

// headerEcho returns the credential echo of a call that sent key on header.
func headerEcho(header, key string) *credentialEcho {
	p := &config.Provider{ID: "p", Protocol: "openai", Auth: &config.ProviderAuth{Type: "header", Header: header}}
	return sentCredentials(http.Header{header: []string{key}}, p)
}

// sameForBothGuesses is the oracle invariant: the client's view of the answer
// to the right guess and to a wrong guess of the same shape is identical once
// each guess is replaced by a placeholder. Any redaction that depends on
// whether the guess matched the credential breaks it.
func sameForBothGuesses(t *testing.T, form string, right, wrong string, answer func(guess string) string) {
	t.Helper()
	a := strings.ReplaceAll(answer(right), right, "<GUESS>")
	b := strings.ReplaceAll(answer(wrong), wrong, "<GUESS>")
	if a != b {
		t.Fatalf("%s: the right guess and a wrong one are told apart, an oracle:\n right: %s\n wrong: %s", form, a, b)
	}
}

// A reflected value shorter than the credential's block (and not the whole
// key) is left exactly as the provider wrote it, whether or not it is a piece
// of the credential: the scrubber has no rule that compares it with the key.
// A probe that starts with a listed prefix stays under 20
// characters, where the shape layer would redact it whatever the key.
func TestReflectedProbeIsNeverRedacted(t *testing.T) {
	for name, key := range map[string]string{
		"public prefix": echoTestKey, // sk-proj-..., blocks of 24
		"bare word key": oracleKey,   // matched whole only
	} {
		t.Run(name, func(t *testing.T) {
			n := secretBlock(key)
			for _, probe := range []string{key[len(key)-10 : len(key)-2], "ZZ00ZZ00", key[8:16], "k-proj-" + string(key[8]), key[2:17], key[:minPrefixedKey-1], key[1:n], key[len(key)-n+1:]} {
				body := `{"error":"Invalid value: '` + probe + `'. Supported values are ..."}`
				if got := scrubKey(t, key, body); got != body {
					t.Fatalf("a probe %q was altered, leaking a bit: %q", probe, got)
				}
			}
		})
	}
}

// The invariant, written for every form a reflected guess can take: the
// answer to the right guess equals the answer to a wrong guess of the same
// shape, mask forms included (they are redacted for both, never for one), and
// provider transformations: concatenation with the provider's own text, case
// changes, and a reflected word longer than maxHeldToken that the scrubber
// cuts.
func TestReflectedGuessAnswersAreIndistinguishable(t *testing.T) {
	key := oracleKey
	same := func(g string) string { return g }
	forms := map[string]struct {
		right, wrong string
		shown        func(guess string) string
	}{
		"window":             {key[7:17], "ZZ00ZZ00ZZ", same},
		"just short":         {key[3:18], "zqzZ00ZZ00ZZ00Z", same},
		"public boundary":    {"k-proj-" + string(echoTestKey[8]), "k-proj-Z", same},
		"stars3 tail":        {"***" + key[len(key)-4:], "***ZZ99", same},
		"stars4 tail":        {"****" + key[len(key)-4:], "****ZZ99", same},
		"sk masked":          {"sk-proj-****" + key[len(key)-4:], "sk-proj-****ZZ99", same},
		"sk dotted":          {"sk-proj-..." + key[len(key)-4:], "sk-proj-...ZZ99", same},
		"ellipsis tail":      {"…" + key[len(key)-6:], "…ZZ99ZZ", same},
		"head dots tail":     {key[:10], "ZZ00ZZ00ZZ", func(g string) string { return g + "..." + key[len(key)-3:] }},
		"short head tail":    {key[:5], "zqzqz", func(g string) string { return g + ".." + key[len(key)-3:] }},
		"masked head":        {key[:2] + "***", "zq***", same},
		"short head cut":     {key[:5], "zqzqz", func(g string) string { return g + "...more" }},
		"long head cut":      {key[:12], "ZZ00ZZ00ZZ00", func(g string) string { return g + "...more" }},
		"head cut by dot":    {key[:6], "zqzqzq", func(g string) string { return g + "..ok" }},
		"concatenation":      {key[7:17], "ZZ00ZZ00ZZ", func(g string) string { return g + "-latest" }},
		"prefix concatenate": {key[9:19], "ZZ00ZZ00ZZ", func(g string) string { return "model-" + g }},
		"upper case":         {key[7:17], "ZZ00ZZ00ZZ", strings.ToUpper},
	}
	reflect := func(value string) string {
		return `{"error":{"message":"Invalid value: '` + value + `'. Supported values are 'system', 'user'.","code":"invalid_value"}}`
	}
	for name, f := range forms {
		t.Run(name, func(t *testing.T) {
			credential := key
			if name == "public boundary" {
				credential = echoTestKey
			}
			sameForBothGuesses(t, name, f.shown(f.right), f.shown(f.wrong), func(shown string) string {
				return scrubKey(t, credential, reflect(shown))
			})
		})
	}
	t.Run("longer than maxHeldToken", func(t *testing.T) {
		// One reflected word of 100 KiB of key characters, with the guess
		// placed at the start, inside, and across the scrubber's cut points.
		for _, at := range []int{0, 40 << 10, maxHeldToken - 3, maxHeldToken + 1, (96 << 10) - 4, 100<<10 - 10} {
			word := func(guess string) string {
				w := []byte(strings.Repeat("a", 100<<10))
				copy(w[at:], guess)
				return string(w)
			}
			sameForBothGuesses(t, "long word", key[7:17], "ZZ00ZZ00ZZ", func(guess string) string {
				return strings.ReplaceAll(scrubKey(t, key, reflect(word(guess))), word(guess), "<WORD>")
			})
		}
	})
}

// A provider may quote the reflected value JSON-escaped. Whatever the form,
// the answer to the right guess equals the answer to a wrong one: a short
// piece stays as written for both, a mask form is redacted for both.
func TestJSONEscapedReflectedProbeIsNeverAnOracle(t *testing.T) {
	key := echoTestKey // sk-proj-...
	jsonEscape := func(s string) string {
		var b strings.Builder
		for _, r := range s {
			b.WriteString("\\u")
			for shift := 12; shift >= 0; shift -= 4 {
				b.WriteByte("0123456789abcdef"[(r>>uint(shift))&0xf])
			}
		}
		return b.String()
	}
	tail := key[len(key)-4:]
	for _, pair := range [][2]string{
		{key[8:16], "ZZ00ZZ00"},
		{"k-proj-" + string(key[8]), "k-proj-Z"},
		{"***" + tail, "***ZZ99"},
		{"****" + tail, "****ZZ99"},
		{"sk-proj-****" + tail, "sk-proj-****ZZ99"},
		{"…" + tail, "…ZZ99"},
	} {
		sameForBothGuesses(t, "escaped "+pair[0], jsonEscape(pair[0]), jsonEscape(pair[1]), func(reflected string) string {
			return scrubKey(t, key, `{"error":"Invalid value: '`+reflected+`'"}`)
		})
	}
	for reflected, want := range map[string]string{
		key[8:16]:             jsonEscape(key[8:16]),
		"****" + tail:         credentialRedaction,
		"sk-proj-****" + tail: credentialRedaction,
		"…" + tail:            jsonEscape("…") + credentialRedaction,
	} {
		body := `{"error":"Invalid value: '` + jsonEscape(reflected) + `'"}`
		if got := scrubKey(t, key, body); got != `{"error":"Invalid value: '`+want+`'"}` {
			t.Fatalf("escaped reflected value %q: got %q, want %q in place", reflected, got, want)
		}
	}
}

// Where a word ends never depends on the credential. A credential's own
// separators ('/', '+', '=' in a Bedrock secret key) once joined words for the
// call, so a fixed probe such as "sk-abc/defghijklmnopqrstu" was redacted
// under a credential with '/' and left alone under one without. The same
// text, matching neither credential, comes out the same under both.
func TestShapeRulesDoNotDependOnTheCredentialAlphabet(t *testing.T) {
	withSeparators := "a0FQ+SUt/K9xLmNoPqRsTuVwXyZ01234567890abc="
	without := "a0FQxSUtxK9xLmNoPqRsTuVwXyZ01234567890abcx"
	for _, probe := range []string{
		`{"m":"sk-abc/defghijklmnopqrstu"}`,
		`{"m":"sk-a+b****cd"}`,
		`{"m":"key ab/cd...wxyz"}`,
		`{"m":"x=sk-proj-****abcd/ef"}`,
		`{"m":"tok/****ab+cd=="}`,
	} {
		if a, b := scrubKey(t, withSeparators, probe), scrubKey(t, without, probe); a != b {
			t.Fatalf("the credential's separators changed a shape redaction of %s:\n with: %s\n without: %s", probe, a, b)
		}
	}
}

// End to end: a provider that reflects the request's text into a 400 cannot be
// turned into an oracle, while a genuine 401 that quotes the key is still
// redacted, even when the client's request carries the key's real tail and
// the exact masked string the provider prints.
func TestRouteReflectionIsNotAnOracle(t *testing.T) {
	s := fixture(t, "https://provider.example/v1")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Capabilities = []string{"chat", "embeddings", "moderations"} })
	t.Setenv("TEST_PROVIDER_KEY", echoTestKey)
	masked := echoTestKey[:8] + strings.Repeat("*", len(echoTestKey)-12) + echoTestKey[len(echoTestKey)-4:]
	const genuine = "trigger-401"
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Messages []struct{ Role, Content string } `json:"messages"`
		}
		_ = json.Unmarshal(raw, &body)
		role := ""
		if len(body.Messages) > 0 {
			role = body.Messages[0].Role
		}
		status, answer := 400, ""
		if role == genuine {
			status, answer = 401, openAIInvalidKey(echoTestKey)
		} else {
			b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": "Invalid value: '" + role + "'. Supported values are 'system', 'user'.", "type": "invalid_request_error", "param": "messages[0].role", "code": "invalid_value"}})
			answer = string(b)
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(answer)), Request: r}, nil
	})
	ask := func(role, content string, want int) string {
		b, _ := json.Marshal(map[string]any{"model": "public", "messages": []map[string]string{{"role": role, "content": content}}})
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(b)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+testToken)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	for _, pair := range [][2]string{
		{echoTestKey[8:16], "ZZ00ZZ00"},
		{echoTestKey[:19], "sk-proj-ZZ00ZZ00ZZ0"},
		{"k-proj-" + string(echoTestKey[8]), "k-proj-Z"},
		{"****" + echoTestKey[len(echoTestKey)-4:], "****ZZ99"},
		{"te***-latest", "zq***-latest"},
	} {
		sameForBothGuesses(t, "route "+pair[0], pair[0], pair[1], func(probe string) string { return ask(probe, "hi", 400) })
	}
	// The genuine 401, with the real tail and the masked echo in the request.
	got := ask(genuine, "tail "+echoTestKey[len(echoTestKey)-4:]+" and "+masked, 401)
	if leak := credentialFragment(got, echoTestKey); leak != "" || !strings.Contains(got, "Incorrect API key provided: "+credentialRedaction+".") {
		t.Fatalf("the genuine 401 was not redacted (%q): %s", leak, got)
	}
}

// The client's X-Request-Id travels to the provider as is (up to 128
// characters of the key alphabet); a provider that quotes it is not an
// oracle either.
func TestRouteReflectedRequestIDIsNotAnOracle(t *testing.T) {
	s := fixture(t, "https://provider.example/v1")
	t.Setenv("TEST_PROVIDER_KEY", oracleKey)
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		answer := `{"error":{"message":"request ` + r.Header.Get("X-Request-Id") + ` rejected","type":"invalid_request_error"}}`
		return &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(answer)), Request: r}, nil
	})
	ask := func(id string) string {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("X-Request-Id", id)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 400 {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	sameForBothGuesses(t, "request id", oracleKey[7:17], "ZZ00ZZ00ZZ", ask)
	sameForBothGuesses(t, "request id just short", oracleKey[1:16], "ZZ00ZZ00ZZ00ZZ0", ask)
}

// A genuine echo of the credential in the realtime refusal is redacted even
// when the client sent the same value in its own handshake: nothing the
// client sends can exempt a quote of the credential. (The key is shorter than
// two blocks, so it is matched whole.)
func TestRealtimeEchoIsRedactedWhateverTheClientSent(t *testing.T) {
	window := oracleKey
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"error":{"message":"key ` + window + ` for account ` + r.Header.Get("X-Account") + ` revoked"}}`))
	}))
	t.Cleanup(upstream.Close)
	s, addr := realtimeServer(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers[0].Headers = map[string]string{"X-Account": window} })
	t.Setenv("TEST_PROVIDER_KEY", oracleKey)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = conn.Write([]byte("GET /v1/realtime?model=public&q=" + window + " HTTP/1.1\r\nHost: " + addr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nX-Account: " + window + "\r\nX-Probe: " + window + "\r\nAuthorization: Bearer " + testToken + "\r\n\r\n"))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 401 || strings.Contains(string(body), window) || !strings.Contains(string(body), credentialRedaction) {
		t.Fatalf("realtime refusal %d relayed a window of the credential: %s", resp.StatusCode, body)
	}
}
