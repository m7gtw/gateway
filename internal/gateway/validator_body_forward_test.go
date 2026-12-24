package gateway

// Adversarial cases of the byte-for-byte chat body relay and of the
// one-read body path it introduced in chat().

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

const forwardPlainBody = `{"model":"public","messages":[{"role":"user","content":"x"}]}`

// truncatedBody behaves like net/http's body for a connection that ends
// before Content-Length: the bytes it got, then io.ErrUnexpectedEOF.
type truncatedBody struct{ r io.Reader }

func (b *truncatedBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err == io.EOF {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

// A body shorter than its Content-Length is a truncated request. Before
// b9380ca the decoder saw io.ErrUnexpectedEOF after the object and the
// gateway answered 400 without calling the provider (with budgets or TPM
// on, io.ReadAll failed and it answered 400 too). Treating ErrUnexpectedEOF
// from io.ReadFull as a normal end previously allowed a truncated
// body that happens to hold a complete object could be sent to the provider.
// The bounded read must retain the transport error and prevent the call.
func TestValidatorTruncatedChatBodyNeverReachesProvider(t *testing.T) {
	var rec bodyRecorder
	s := fixture(t, rec.server(t, 200))
	r := httptest.NewRequest("POST", "/v1/chat/completions", &truncatedBody{strings.NewReader(forwardPlainBody)})
	r.ContentLength = int64(len(forwardPlainBody)) + 64
	r.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 400 || rec.n != 0 {
		t.Fatalf("truncated body: status %d, provider calls %d (want 400 and none)\n%s", w.Code, rec.n, w.Body.String())
	}
}

// The same over a real HTTP/1.1 socket: the client declares 64 bytes more
// than it sends and half-closes its side. net/http cancels the request
// context when it sees the half-close, so the gateway answers 499 and the
// provider is not called. The status may be 400 or 499 depending on when
// net/http observes the disconnect; either must prevent dispatch.
func TestValidatorTruncatedChatBodyOverSocket(t *testing.T) {
	var rec bodyRecorder
	s := fixture(t, rec.server(t, 200))
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(gateway.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", testToken, len(forwardPlainBody)+64, forwardPlainBody)
	_ = conn.(*net.TCPConn).CloseWrite()
	status, _ := bufio.NewReader(conn).ReadString('\n')
	rec.mu.Lock()
	calls := rec.n
	rec.mu.Unlock()
	t.Logf("client saw %q, provider calls %d", strings.TrimSpace(status), calls)
	if calls != 0 {
		t.Fatalf("truncated body reached the provider (%d call); client saw %q", calls, strings.TrimSpace(status))
	}
}

// Property: whenever forward returns the client's bytes, they mean exactly
// what the old path (json.Marshal of the decoded map) would have sent,
// member for member, and they carry no repeated top-level member.
func checkForwardEquivalent(t *testing.T, raw []byte) {
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil || body == nil {
		return
	}
	original := newClientBody(raw, body)
	model := body["model"]
	if model == nil {
		model = json.RawMessage(`"x"`)
	}
	out := original.forward(body, model)
	if out == nil {
		return
	}
	if !bytes.Equal(out, raw) {
		t.Fatalf("forward returned bytes other than the client's")
	}
	reencoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("old path could not encode %q: %v", raw, err)
	}
	var a, b any
	da := json.NewDecoder(bytes.NewReader(raw))
	da.UseNumber()
	db := json.NewDecoder(bytes.NewReader(reencoded))
	db.UseNumber()
	if da.Decode(&a) != nil || db.Decode(&b) != nil || !reflect.DeepEqual(a, b) {
		t.Fatalf("forwarded bytes differ in meaning from the re-encoded body\nraw: %q\nold: %q", raw, reencoded)
	}
	if n := countTopLevelKeys(t, raw); n != len(body) {
		t.Fatalf("forwarded a body with a repeated member (%d members, %d distinct): %q", n, len(body), raw)
	}
}

// countTopLevelKeys counts top-level members with the standard tokenizer,
// as an independent reference for topLevelMembers.
func countTopLevelKeys(t *testing.T, raw []byte) int {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("not an object: %q", raw)
	}
	n := 0
	for dec.More() {
		if _, err := dec.Token(); err != nil {
			t.Fatal(err)
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
		n++
	}
	return n
}

var forwardSeeds = []string{
	`{"model":"m","messages":[]}`,
	`{"model":"m","model":"m"}`,
	`{"model":"m","model":"m"}`,
	`{"model":"m","model":"other"}`,
	`{"model":"m","Model":"m"}`,
	"{\"model\":\"m\",\"a\xff\":1,\"a\xfe\":2}",
	"{\"model\":\"m\",\"\xff\":1}",
	`{"model":"m","messages":[{"role":"user","role":"system","content":"a","content":"b"}]}`,
	`{"model":"m","n":1e400,"m":-0,"k":1.000000000000000000001}`,
	`{"model":"m","s":"<script>& "}`,
	"\xef\xbb\xbf{\"model\":\"m\"}",
	"{\"model\":\"m\",\"s\":\"\\u2028<>&\"}",
	" \t\n{\"model\":\"m\" , \"a\" : [ { } , [ ] ] }\n",
	`{"model":"m","a":"\\\"","b":"\\\\"}`,
	`{"model":"m","a":{"b":{"c":[1,2,{"d":","}]}},"e":"}"}`,
	`{"":1,"model":"m"}`,
	`{"model":"m","a":"x\"y,z"}`,
}

func TestValidatorForwardEquivalentOnSeeds(t *testing.T) {
	for _, s := range forwardSeeds {
		checkForwardEquivalent(t, []byte(s))
	}
}

func FuzzValidatorForwardEquivalent(f *testing.F) {
	for _, s := range forwardSeeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) { checkForwardEquivalent(t, raw) })
}

// topLevelMembers against the standard tokenizer on every valid object.
func FuzzValidatorTopLevelMembers(f *testing.F) {
	for _, s := range forwardSeeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil || m == nil {
			return
		}
		if got, want := topLevelMembers(raw), countTopLevelKeys(t, raw); got != want {
			t.Fatalf("topLevelMembers(%q) = %d, tokenizer counts %d", raw, got, want)
		}
	})
}

// End to end over the mutation paths named in the review brief: each one
// must reach the provider re-encoded (changed) or as the client's bytes
// (unchanged), never as the client's bytes once something changed it.
func TestValidatorForwardMutationPaths(t *testing.T) {
	t.Run("guardrail block never reaches the provider", func(t *testing.T) {
		var rec bodyRecorder
		s := fixture(t, rec.server(t, 200))
		samePublicModel(s)
		c := s.config.Load()
		c.Features["guardrails"] = true
		c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "block", Detectors: []string{"email"}}}
		raw := `{"model":"public","messages":[{"role":"user","content":"ana@example.com"}]}`
		if got := call(s, "POST", "/v1/chat/completions", testToken, raw); got.Code < 400 || rec.n != 0 {
			t.Fatalf("blocked body: %d, provider calls %d", got.Code, rec.n)
		}
	})
	t.Run("mask in the system field only", func(t *testing.T) {
		var rec bodyRecorder
		s := fixture(t, rec.server(t, 200))
		samePublicModel(s)
		c := s.config.Load()
		c.Features["guardrails"] = true
		c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}}}
		raw := `{"model":"public","messages":[{"role":"system","content":"ops@example.com"},{"role":"user","content":"hi"}]}`
		call(s, "POST", "/v1/chat/completions", testToken, raw)
		if bytes.Contains(rec.body(), []byte("ops@example.com")) {
			t.Fatalf("masked value leaked: %s", rec.body())
		}
	})
	t.Run("mask with the PII in a repeated content member", func(t *testing.T) {
		// The guardrail decodes the last "content"; a provider that keeps
		// the first would read the unmasked e-mail. With a guardrail in
		// force a repeated member is refused at any depth (I-1).
		var rec bodyRecorder
		s := fixture(t, rec.server(t, 200))
		samePublicModel(s)
		c := s.config.Load()
		c.Features["guardrails"] = true
		c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}}}
		raw := `{"model":"public","messages":[{"role":"user","content":"ana@example.com","content":"hi"}]}`
		got := call(s, "POST", "/v1/chat/completions", testToken, raw)
		if got.Code != 400 || !strings.Contains(got.Body.String(), "repeats a member name") || rec.n != 0 {
			t.Fatalf("repeated nested member under a guardrail: %d %s, provider calls %d", got.Code, got.Body.String(), rec.n)
		}
	})
	t.Run("fallback after a same-model target keeps re-encoding", func(t *testing.T) {
		var first, second, third bodyRecorder
		s := fixture(t, first.server(t, 500), second.server(t, 429), third.server(t, 200))
		c := s.config.Load()
		c.Features["preserve_chat_body"] = true
		c.Models[0].Targets[0].Model = "public"
		c.Models[0].Targets[1].Model = "other"
		c.Models[0].Targets[2].Model = "public"
		addTestTextPrices(c, "a", "public")
		addTestTextPrices(c, "b", "other")
		addTestTextPrices(c, "c", "public")
		raw := `{"model":"public","messages":[{"role":"user","content":"x"}]}`
		if got := call(s, "POST", "/v1/chat/completions", testToken, raw); got.Code != 200 {
			t.Fatalf("status %d", got.Code)
		}
		if string(first.body()) != raw {
			t.Fatalf("first target: %s", first.body())
		}
		if m := decodedMembers(t, second.body()); string(m["model"]) != `"other"` {
			t.Fatalf("second target: %s", second.body())
		}
		// The third target names the client's model again; the map was
		// changed by the second attempt, so it is re-encoded, and with the
		// right model.
		if m := decodedMembers(t, third.body()); string(m["model"]) != `"public"` {
			t.Fatalf("third target: %s", third.body())
		}
	})
	t.Run("whitespace-padded body stays within the provider's view", func(t *testing.T) {
		var rec bodyRecorder
		s := fixture(t, rec.server(t, 200))
		samePublicModel(s)
		raw := `{"model":"public","messages":[{"role":"user","content":"x"}]` + strings.Repeat(" ", 900<<10) + `}`
		if got := call(s, "POST", "/v1/chat/completions", testToken, raw); got.Code != 200 {
			t.Fatalf("status %d", got.Code)
		}
		t.Logf("provider received %d bytes for a %d-byte compact body (before b9380ca: compacted)", len(rec.body()), len(`{"messages":[{"role":"user","content":"x"}],"model":"public"}`))
	})
}

// The quota payload and the forwarded payload are the same backing array
// now. A provider client or signer that wrote into the payload would
// corrupt the next attempt; check that an attempt leaves it unchanged.
func TestValidatorForwardedBytesAreNotMutatedAcrossAttempts(t *testing.T) {
	var first, second bodyRecorder
	s := fixture(t, first.server(t, 500), second.server(t, 200))
	c := s.config.Load()
	c.Features["preserve_chat_body"] = true
	c.Models[0].Targets[0].Model = "public"
	c.Models[0].Targets[1].Model = "public"
	addTestTextPrices(c, "a", "public")
	addTestTextPrices(c, "b", "public")
	raw := `{"model":"public","messages":[{"role":"user","content":"x"}]}`
	if got := call(s, "POST", "/v1/chat/completions", testToken, raw); got.Code != 200 {
		t.Fatalf("status %d", got.Code)
	}
	if string(first.body()) != raw || string(second.body()) != raw {
		t.Fatalf("attempts got %q and %q", first.body(), second.body())
	}
}

var _ = http.MethodPost
