package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// A synthetic key in the OpenAI project-key shape; never a real one.
const echoTestKey = "sk-proj-SyntheticEchoKey0123456789XyZwVuTsRqPoNmLk7Qa9"

// openAIInvalidKey is the body OpenAI answers with a 401 invalid_api_key: it
// quotes the key's prefix and last four characters.
func openAIInvalidKey(key string) string {
	masked := key[:8] + strings.Repeat("*", len(key)-12) + key[len(key)-4:]
	return `{"error":{"message":"Incorrect API key provided: ` + masked + `. You can find your API key at https://platform.openai.com/account/api-keys.","type":"invalid_request_error","param":null,"code":"invalid_api_key"}}`
}

// The client never sees any piece of the connection's credential in a
// provider error, on any route, streamed or not.
func TestProviderErrorNeverRelaysTheConnectionCredential(t *testing.T) {
	sse := "event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":\"Incorrect API key provided: sk-proj-************************************" + echoTestKey[len(echoTestKey)-4:] + ".\",\"code\":\"invalid_api_key\"}}\n\n"
	// A key with no recognizable shape, echoed unmasked and whole (it is
	// shorter than two blocks, so only the whole key is matched): only the
	// comparison with the credential the call sent catches it.
	const plainKey = "tenant-Q7x9Zr2mLp4Wv8NsKd3"
	plain := `{"error":{"message":"Incorrect API key provided: tenant-Q7x9Zr2mLp4Wv8NsKd3. You can find your API key at https://platform.openai.com/account/api-keys.","type":"invalid_request_error","param":null,"code":"invalid_api_key"}}`
	for name, tc := range map[string]struct {
		key, header, path, body, contentType, answer string
	}{
		"moderations":      {echoTestKey, "", "/v1/moderations", `{"model":"public","input":"synthetic"}`, "application/json", openAIInvalidKey(echoTestKey)},
		"embeddings":       {echoTestKey, "", "/v1/embeddings", `{"model":"public","input":"synthetic"}`, "application/json", openAIInvalidKey(echoTestKey)},
		"chat":             {echoTestKey, "", "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`, "application/json", openAIInvalidKey(echoTestKey)},
		"chat stream":      {echoTestKey, "", "/v1/chat/completions", `{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`, "application/json", openAIInvalidKey(echoTestKey)},
		"error event":      {echoTestKey, "", "/v1/chat/completions", `{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`, "text/event-stream", sse},
		"plain bearer key": {plainKey, "", "/v1/moderations", `{"model":"public","input":"synthetic"}`, "application/json", plain},
		"header auth":      {plainKey, "X-Tenant-Key", "/v1/moderations", `{"model":"public","input":"synthetic"}`, "application/json", plain},
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t, "https://provider.example/v1")
			t.Setenv("TEST_PROVIDER_KEY", tc.key)
			c := s.config.Load()
			c.Models[0].Capabilities = []string{"chat", "embeddings", "moderations"}
			want := "Bearer " + tc.key
			if tc.header != "" {
				c.Providers[0].Auth = &config.ProviderAuth{Type: "header", Header: tc.header}
				want = tc.key
			}
			s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				sent := r.Header.Get("Authorization")
				if tc.header != "" {
					sent = r.Header.Get(tc.header)
				}
				if sent != want {
					t.Error("the provider did not receive the connection's key")
				}
				return &http.Response{StatusCode: 401, Header: http.Header{"Content-Type": []string{tc.contentType}, "Content-Length": []string{"999"}}, Body: io.NopCloser(strings.NewReader(tc.answer)), ContentLength: int64(len(tc.answer)), Request: r}, nil
			})
			r := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer "+testToken)
			got := httptest.NewRecorder()
			s.Handler().ServeHTTP(got, r)
			body := got.Body.String()
			if got.Code != 401 {
				t.Fatalf("status %d %s", got.Code, body)
			}
			if leak := credentialFragment(body, tc.key); leak != "" {
				t.Fatalf("client saw %q of the credential: %s", leak, body)
			}
			if !strings.Contains(body, "Incorrect API key provided: "+credentialRedaction+".") || !strings.Contains(body, "invalid_api_key") {
				t.Fatalf("error lost its shape: %s", body)
			}
			if tc.contentType == "text/event-stream" {
				if !strings.HasPrefix(body, "event: error\ndata: {") || !strings.HasSuffix(body, "}}\n\n") {
					t.Fatalf("event framing changed: %q", body)
				}
				return
			}
			var envelope struct {
				Error struct{ Message, Type, Code string }
			}
			if err := json.Unmarshal([]byte(body), &envelope); err != nil || envelope.Error.Type != "invalid_request_error" || envelope.Error.Code != "invalid_api_key" {
				t.Fatalf("error envelope %v %+v: %s", err, envelope, body)
			}
		})
	}
}

// credentialFragment returns the first piece of key, of four characters,
// that body contains, ignoring the public "sk-proj-" prefix.
func credentialFragment(body, key string) string {
	secret := strings.TrimPrefix(key, "sk-proj-")
	for i := 0; i+4 <= len(secret); i++ {
		if strings.Contains(body, secret[i:i+4]) {
			return secret[i : i+4]
		}
	}
	return ""
}

// The scrubber compares against the credential the request sent, so a
// provider that echoes a long enough piece of a key with no recognizable
// shape is caught too; masked forms are caught by shape whatever the key, and
// an error without an echo or a mask passes byte for byte.
func TestCredentialScrubberMatchesTheSentCredential(t *testing.T) {
	const key = "tenant-Q7x9Zr2mLp4Wv8NsKd3"
	p := &config.Provider{ID: "p", Protocol: "openai", Auth: &config.ProviderAuth{Type: "header", Header: "X-Tenant-Key"}}
	echo := sentCredentials(http.Header{"X-Tenant-Key": []string{key}}, p)
	for name, tc := range map[string]struct{ in, want string }{
		"whole key":        {`{"error":"key ` + key + ` revoked"}`, `{"error":"key [redacted] revoked"}`},
		"leading piece":    {`{"error":"key tenant-Q7x9Zr2m... is not valid"}`, `{"error":"key [redacted]... is not valid"}`},
		"masked suffix":    {`{"error":"key ***Kd3"}`, `{"error":"key [redacted]"}`},
		"masked prefix":    {`{"error":"key te***"}`, `{"error":"key [redacted]"}`},
		"after an escape":  {`{"error":"bad key:\n` + key + `"}`, `{"error":"bad key:\n[redacted]"}`},
		"no echo":          {`{"error":{"message":"Invalid model 'x'. Use a valid model.","type":"invalid_request_error","param":"model","code":"model_not_found"}}`, ""},
		"sk fallback":      {`{"message":"Incorrect API key provided: sk-abc1***************wxyz."}`, `{"message":"Incorrect API key provided: [redacted]."}`},
		"masked fallback":  {`{"message":"Authentication Fails, Your api key: ****wxyz is invalid"}`, `{"message":"Authentication Fails, Your api key: [redacted] is invalid"}`},
		"markdown stars":   {`{"message":"**bold** and *** rule"}`, `{"message":"[redacted] and *** rule"}`},
		"unicode escape":   {`{"m":"\u201csk-proj-****Qa9x\u201d"}`, `{"m":"\u201c[redacted]\u201d"}`},
		"escaped key":      {`{"m":"\u0022` + key + `\u0022"}`, `{"m":"\u0022[redacted]\u0022"}`},
		"literal slash":    {`{"m":"dir \\` + key + `"}`, `{"m":"dir \\[redacted]"}`},
		"dots mask":        {`{"m":"sk-proj-...Kd3x"}`, `{"m":"[redacted]...[redacted]"}`},
		"head and dots":    {`{"m":"tenant-Q7x9Zr2m...v8NsKd3"}`, `{"m":"[redacted]...[redacted]"}`},
		"ellipsis suffix":  {`{"m":"key …8NsKd3"}`, `{"m":"key …[redacted]"}`},
		"escaped ellipsis": {`{"m":"key \u20268NsKd3"}`, `{"m":"key \u2026[redacted]"}`},
		"bullets":          {`{"m":"key ••••wxyz"}`, `{"m":"key ••••[redacted]"}`},
		"escaped stars":    {`{"m":"key \u002a\u002a\u002a\u002awxyz"}`, `{"m":"key [redacted]"}`},
		"url path":         {`{"m":"see /v1/keys/****abcd now"}`, `{"m":"see /v1/keys/[redacted] now"}`},
		"prose dots":       {`{"m":"Loading... done, wait..ok"}`, `{"m":"[redacted]... done, [redacted]..[redacted]"}`},
		"single dots":      {`{"m":"see platform.openai.com/v1.2 now."}`, ""},
		// A key shorter than two blocks is matched only whole.
		"long piece":    {`{"m":"key Q7x9Zr2mLp4Wv8NsKd3"}`, ""},
		"short piece":   {`{"m":"key Q7x9Zr2mLp4Wv8N"}`, ""},
		"public prefix": {`{"param":"sk-proj-model"}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			want := tc.want
			if want == "" {
				want = tc.in
			}
			// One byte per read: a token split across reads is still judged whole.
			for _, reader := range []io.Reader{strings.NewReader(tc.in), iotest.OneByteReader(strings.NewReader(tc.in))} {
				out, err := io.ReadAll(&credentialScrubber{src: io.NopCloser(reader), echo: echo})
				if err != nil || string(out) != want {
					t.Fatalf("got %q %v, want %q", out, err, want)
				}
				if json.Valid([]byte(tc.in)) && !json.Valid(out) {
					t.Fatalf("scrubbing broke the JSON: %s", out)
				}
			}
		})
	}
	// The scheme is not part of the credential, and a signed scheme sends no
	// reusable secret.
	bearer := sentCredentials(http.Header{"Authorization": []string{"Bearer " + key}}, &config.Provider{ID: "p", Protocol: "openai"})
	if len(bearer.groups) != 0 || len(bearer.wholes) != 1 || string(bearer.wholes[0].pattern) != key {
		t.Fatalf("a %d-character bearer credential is not matched whole only, without its scheme: %+v %+v", len(key), bearer.groups, bearer.wholes)
	}
	// The public start of a key is not a piece of it: every block of a
	// prefixed key holds sixteen characters past the prefix.
	random := strings.Repeat(key[7:], 3) // no '-' near the start
	long := sentCredentials(http.Header{"Authorization": []string{"Bearer sk-proj-" + random}}, &config.Provider{ID: "p", Protocol: "openai"})
	if len(long.groups) != 1 || len(long.groups[0].blocks) != 2 {
		t.Fatalf("blocks of a %d-character sk-proj- key: %+v", len("sk-proj-"+random), long.groups)
	}
	for _, g := range long.groups {
		if g.n < len("sk-proj-")+secretBlockMargin || g.n < minSecretBlock {
			t.Fatalf("a block of %d characters for a sk-proj- key", g.n)
		}
	}
	if signed := sentCredentials(http.Header{"Authorization": []string{"AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20250101/us-east-1/bedrock/aws4_request"}}, &config.Provider{ID: "p", Protocol: "bedrock", Auth: &config.ProviderAuth{Type: "aws_sigv4"}}); len(signed.groups) != 0 {
		t.Fatal("signed scheme collected as a secret")
	}
}

// A compressed error cannot be scanned, so its body is withheld; the
// status stays, and the withheld body carries the provider's error dialect.
func TestCompressedProviderErrorIsWithheld(t *testing.T) {
	for protocol, shape := range map[string]func([]byte) bool{
		"openai": func(b []byte) bool { return strings.Contains(string(b), `"code":"provider_error_encoded"`) },
		"anthropic": func(b []byte) bool {
			return strings.Contains(string(b), `"type":"error"`) && strings.Contains(string(b), `"authentication_error"`)
		},
		"gemini": func(b []byte) bool { return strings.Contains(string(b), `"status":"UNAUTHENTICATED"`) },
	} {
		t.Run(protocol, func(t *testing.T) {
			resp := &http.Response{StatusCode: 401, Header: http.Header{"Content-Encoding": []string{"gzip"}, "Content-Type": []string{"application/json"}, "Content-Length": []string{"40"}}, Body: io.NopCloser(strings.NewReader("\x1f\x8b compressed")), ContentLength: 40}
			resp = scrubProviderError(resp, protocol, &credentialEcho{}, nil)
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != 401 || resp.Header.Get("Content-Encoding") != "" || resp.Header.Get("Content-Length") != "" || resp.ContentLength != -1 || !strings.Contains(string(body), "provider_error_encoded") || !json.Valid(body) || !shape(body) {
				t.Fatalf("compressed %s error relayed: %d %v %s", protocol, resp.StatusCode, resp.Header, body)
			}
		})
	}
}

// Tiny reads inside a long run of key characters do not rescan the run.
func TestCredentialScrubberLongTokenWithTinyReads(t *testing.T) {
	in := strings.Repeat("a", 60<<10) + " end"
	started := time.Now()
	out, err := io.ReadAll(&credentialScrubber{src: io.NopCloser(iotest.OneByteReader(strings.NewReader(in))), echo: &credentialEcho{}})
	if err != nil || string(out) != in {
		t.Fatalf("%v, %d bytes", err, len(out))
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("one-byte reads took %v", elapsed)
	}
}

// The scrubber streams: an error event is relayed as soon as it ends, not
// when the body closes.
func TestCredentialScrubberDoesNotHoldACompleteEvent(t *testing.T) {
	reader, writer := io.Pipe()
	scrubber := &credentialScrubber{src: reader, echo: &credentialEcho{}}
	go func() { _, _ = writer.Write([]byte("event: error\ndata: {\"message\":\"sk-proj-****abcd\"}\n\n")) }()
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, 256)
		n, _ := scrubber.Read(buf)
		got <- string(buf[:n])
	}()
	select {
	case out := <-got:
		if out != "event: error\ndata: {\"message\":\"[redacted]\"}\n\n" {
			t.Fatalf("event %q", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a complete event waited for the end of the body")
	}
	_ = writer.Close()
}

// The realtime handshake relays the provider's refusal; the credential
// does not travel with it.
func TestRealtimeRefusalNeverRelaysTheConnectionCredential(t *testing.T) {
	answer := openAIInvalidKey(echoTestKey)
	var gotAcceptEncoding string
	var seen bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAcceptEncoding, seen = r.Header.Get("Accept-Encoding"), true
		w.Header().Set("Content-Type", "application/json")
		// The provider sets a cookie on its refusal; the client must not see it.
		w.Header().Add("Set-Cookie", "__cf_bm=synthetic; path=/; HttpOnly")
		w.WriteHeader(401)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(upstream.Close)
	_, addr := realtimeServer(t, upstream.URL)
	t.Setenv("TEST_PROVIDER_KEY", echoTestKey)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	// The client asks for compression; the gateway must not forward it, or a
	// compressed refusal could not be scrubbed.
	_, _ = conn.Write([]byte("GET /v1/realtime?model=public HTTP/1.1\r\nHost: " + addr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nAccept-Encoding: gzip, br\r\nAuthorization: Bearer " + testToken + "\r\n\r\n"))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 401 {
		t.Fatalf("%d %v", resp.StatusCode, err)
	}
	if leak := credentialFragment(string(body), echoTestKey); leak != "" || !bytes.Contains(body, []byte(credentialRedaction)) || !json.Valid(body) {
		t.Fatalf("realtime refusal %q: %s", leak, body)
	}
	// The client asked for "gzip, br". The handshake must not forward it: the
	// gateway's own transport re-adds and decodes "gzip" by itself, so a
	// value carrying "br" (which the transport would not decode) proves the
	// client's header travelled on.
	if !seen || strings.Contains(gotAcceptEncoding, "br") {
		t.Fatalf("the handshake forwarded the client's Accept-Encoding %q (seen=%v)", gotAcceptEncoding, seen)
	}
	if cookies := resp.Header.Values("Set-Cookie"); len(cookies) != 0 {
		t.Fatalf("the refusal relayed the provider's cookie: %v", cookies)
	}
}

// The 101 upgrade does not carry the provider's Set-Cookie to the client:
// no cookie the provider sets personalizes a session the gateway
// mediates, and a client must not receive the provider's edge cookie.
func TestRealtimeUpgradeDropsTheProviderCookie(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSet-Cookie: __cf_bm=synthetic; path=/\r\n\r\n")
		buf.Flush()
		_, _ = io.Copy(io.Discard, conn)
	}))
	t.Cleanup(upstream.Close)
	_, addr := realtimeServer(t, upstream.URL)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = conn.Write([]byte("GET /v1/realtime?model=public HTTP/1.1\r\nHost: " + addr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nAuthorization: Bearer " + testToken + "\r\n\r\n"))
	r := bufio.NewReader(conn)
	status, _ := r.ReadString('\n')
	if !strings.Contains(status, "101") {
		t.Fatalf("no upgrade: %s", status)
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "set-cookie:") {
			t.Fatalf("the upgrade relayed the provider's cookie: %s", line)
		}
	}
}
