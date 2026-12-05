package prompts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Real loopback HTTP tests; no provider, database or owner credentials.
const token = "PRIVATE_SYNTHETIC_GATEWAY_KEY"

var digest = strings.Repeat("a", 64)

func value(rendered bool, revision int) map[string]any {
	out := map[string]any{"id": "support", "revision": revision, "content_hash": digest, "messages": []any{map[string]any{"role": "user", "content": "Hello {{input}}"}}}
	if !rendered {
		out["schema_profile"] = "flat_strings_v1"
		out["variables"] = map[string]any{"input": map[string]any{"required": true, "min_length": 1, "max_length": 8192}}
	}
	return out
}

type call struct {
	method, path string
	header       http.Header
	body         string
}

func serve(t *testing.T, respond func(call) (int, http.Header, string)) (string, func() []call) {
	t.Helper()
	var mu sync.Mutex
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		c := call{r.Method, r.URL.RequestURI(), r.Header.Clone(), string(raw)}
		mu.Lock()
		calls = append(calls, c)
		mu.Unlock()
		status, header, body := respond(c)
		for k, v := range header {
			w.Header()[k] = v
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []call { mu.Lock(); defer mu.Unlock(); return append([]call{}, calls...) }
}

func jsonOK(v any) (int, http.Header, string) {
	raw, _ := json.Marshal(v)
	return 200, http.Header{"Content-Type": {"application/json"}}, string(raw)
}

func TestGetRenderAndLiteralVariables(t *testing.T) {
	url, calls := serve(t, func(c call) (int, http.Header, string) {
		if strings.HasSuffix(c.path, "/render") {
			var in struct {
				Variables map[string]string `json:"variables"`
			}
			_ = json.Unmarshal([]byte(c.body), &in)
			out := value(true, 1)
			out["messages"] = []any{map[string]any{"role": "user", "content": in.Variables["input"]}}
			return jsonOK(out)
		}
		return jsonOK(value(false, 1))
	})
	client, err := New(url, token)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	published, err := client.Get(ctx, "support", RequestOptions{Revision: 1})
	if err != nil || published.Revision != 1 || published.SchemaProfile != "flat_strings_v1" || published.Variables["input"].MaxLength != 8192 {
		t.Fatalf("get: %+v %v", published, err)
	}
	trace := "00-" + strings.Repeat("a", 32) + "-" + strings.Repeat("b", 16) + "-01"
	rendered, err := client.Render(ctx, "support", map[string]string{"input": "{{other}} λ"}, RequestOptions{Revision: 1, RequestID: "client-123", Traceparent: trace})
	if err != nil || rendered.AsMessages()[0]["content"] != "{{other}} λ" {
		t.Fatalf("render: %+v %v", rendered, err)
	}
	got := calls()
	if got[0].path != "/v1/prompts/support?revision=1" || got[1].header.Get("X-Request-Id") != "client-123" || got[1].header.Get("traceparent") != trace || got[1].header.Get("Authorization") != "Bearer "+token {
		t.Fatalf("calls %+v", got)
	}
	if strings.Contains(fmt.Sprintf("%v %+v %#v", client, client, client), token) {
		t.Fatal("key printed")
	}
}

func TestTypedPublicationAndRenderJSON(t *testing.T) {
	typed := value(false, 1)
	delete(typed, "variables")
	typed["schema_profile"] = "json_schema_v1"
	typed["input_schema"] = map[string]any{"type": "object", "properties": map[string]any{"count": map[string]any{"type": "integer"}}, "required": []any{"count"}, "additionalProperties": false}
	url, calls := serve(t, func(c call) (int, http.Header, string) {
		if strings.HasSuffix(c.path, "/render") {
			return jsonOK(value(true, 1))
		}
		return jsonOK(typed)
	})
	client, _ := New(url, token)
	ctx := context.Background()
	published, err := client.Get(ctx, "support", RequestOptions{})
	if err != nil || published.SchemaProfile != "json_schema_v1" || published.Variables != nil || published.InputSchema["type"] != "object" {
		t.Fatalf("typed: %+v %v", published, err)
	}
	if _, err := client.RenderJSON(ctx, "support", map[string]any{"count": 3, "nested": map[string]any{"list": []any{1, true, nil}}}, RequestOptions{}); err != nil {
		t.Fatal(err)
	}
	// A nil map is an empty render, never a read.
	if _, err := client.RenderJSON(ctx, "support", nil, RequestOptions{}); err != nil || !strings.HasSuffix(calls()[len(calls())-1].path, "/render") {
		t.Fatalf("nil variables: %v", err)
	}
	for _, bad := range []map[string]any{{"count": int64(1) << 60}, {"deep": []any{[]any{[]any{[]any{[]any{[]any{1}}}}}}}, {"bad-name": 1}, {"f": struct{}{}}} {
		if _, err := client.RenderJSON(ctx, "support", bad, RequestOptions{}); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	if n := len(calls()); n != 3 {
		t.Fatalf("calls %d", n)
	}
}

func TestConstructorRefusesUnsafeSettings(t *testing.T) {
	for _, u := range []string{"ftp://x", "https://user:pw@x", "https://x/?q", "https://x/#f", "http://example.com", "relative", "https://x/ y"} {
		if _, err := New(u, token); err == nil {
			t.Fatalf("accepted %s", u)
		}
	}
	for _, u := range []string{"http://localhost:1", "http://127.0.0.1:1", "http://[::1]:1"} {
		if _, err := New(u, token); err != nil {
			t.Fatalf("refused loopback %s: %v", u, err)
		}
	}
	if _, err := New("http://example.com", token, WithInsecureHTTP()); err != nil {
		t.Fatal(err)
	}
	for _, o := range []Option{WithTimeout(0), WithTimeout(301 * time.Second), WithMaxResponseBytes(0), WithMaxResponseBytes(16<<20 + 1)} {
		if _, err := New("https://x", token, o); err == nil {
			t.Fatal("accepted a bad budget")
		}
	}
	for _, key := range []string{"", "with space", "é"} {
		if _, err := New("https://x", key); err == nil {
			t.Fatalf("accepted key %q", key)
		}
	}
}

func TestBadInputsNeverSend(t *testing.T) {
	url, calls := serve(t, func(call) (int, http.Header, string) { return jsonOK(value(false, 1)) })
	client, _ := New(url, token)
	ctx := context.Background()
	big := map[string]string{}
	for i := range 40 {
		big[fmt.Sprintf("v%d", i)] = strings.Repeat("a", 8192)
	}
	for name, run := range map[string]func() error{
		"id":         func() error { _, e := client.Get(ctx, "../admin", RequestOptions{}); return e },
		"revision":   func() error { _, e := client.Get(ctx, "support", RequestOptions{Revision: 101}); return e },
		"request id": func() error { _, e := client.Get(ctx, "support", RequestOptions{RequestID: "bad id"}); return e },
		"traceparent": func() error {
			_, e := client.Get(ctx, "support", RequestOptions{Traceparent: "00-" + strings.Repeat("0", 32) + "-" + strings.Repeat("b", 16) + "-01"})
			return e
		},
		"name": func() error {
			_, e := client.Render(ctx, "support", map[string]string{"bad-name": "x"}, RequestOptions{})
			return e
		},
		"size": func() error { _, e := client.Render(ctx, "support", big, RequestOptions{}); return e },
	} {
		if err := run(); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if n := len(calls()); n != 0 {
		t.Fatalf("sent %d", n)
	}
}

func TestRedirectsAndSafeErrors(t *testing.T) {
	url, calls := serve(t, func(c call) (int, http.Header, string) {
		switch {
		case strings.Contains(c.path, "redirect"):
			return 307, http.Header{"Location": {"http://127.0.0.1:1/PRIVATE"}}, ""
		case strings.Contains(c.path, "known"):
			return 409, http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"request-123"}}, `{"error":{"code":"prompt_revision_conflict","message":"PRIVATE detail"}}`
		}
		return 503, http.Header{"X-Request-Id": {"has" + token}}, "PRIVATE body " + token
	})
	client, _ := New(url, token)
	ctx := context.Background()
	var e *Error
	if _, err := client.Get(ctx, "redirect", RequestOptions{}); !errors.As(err, &e) || e.Status != 307 || len(calls()) != 1 {
		t.Fatalf("redirect: %v", err)
	}
	if _, err := client.Get(ctx, "known", RequestOptions{}); !errors.As(err, &e) || e.Code != "prompt_revision_conflict" || e.RequestID != "request-123" || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatalf("known: %v", err)
	}
	if _, err := client.Get(ctx, "other", RequestOptions{}); !errors.As(err, &e) || e.Status != 503 || e.Code != "gateway_error" || e.RequestID != "" || strings.Contains(fmt.Sprintf("%+v", e), token) {
		t.Fatalf("other: %+v", e)
	}
}

func TestResponsesFailClosed(t *testing.T) {
	extra := value(false, 1)
	extra["extra"] = 1
	other := value(false, 1)
	other["id"] = "other"
	tool := value(false, 1)
	tool["messages"] = []any{map[string]any{"role": "tool", "content": "x"}}
	bell := value(false, 1)
	bell["messages"] = []any{map[string]any{"role": "user", "content": "bad \a"}}
	future := value(false, 1)
	future["schema_profile"] = "future_v9"
	enc := func(v any) string { raw, _ := json.Marshal(v); return string(raw) }
	cases := []string{
		enc(extra), enc(other), enc(value(false, 2)), enc(tool), enc(bell), enc(future),
		`{"id":"support","id":"support","revision":1,"content_hash":"` + digest + `","messages":[],"schema_profile":"flat_strings_v1","variables":{}}`,
		enc(value(false, 1)) + " trailing",
		"not json PRIVATE",
	}
	for _, raw := range cases {
		url, _ := serve(t, func(call) (int, http.Header, string) {
			return 200, http.Header{"Content-Type": {"application/json"}}, raw
		})
		client, _ := New(url, token)
		if _, err := client.Get(context.Background(), "support", RequestOptions{Revision: 1}); err != ErrProtocol {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	url, _ := serve(t, func(call) (int, http.Header, string) {
		return 200, http.Header{"Content-Type": {"text/plain"}}, enc(value(false, 1))
	})
	client, _ := New(url, token)
	if _, err := client.Get(context.Background(), "support", RequestOptions{}); err != ErrProtocol {
		t.Fatalf("media type: %v", err)
	}
	small, _ := New(url, token, WithMaxResponseBytes(64))
	if _, err := small.Get(context.Background(), "support", RequestOptions{}); err != ErrProtocol {
		t.Fatalf("size: %v", err)
	}
}

func TestPrefixAndSanitizedTransport(t *testing.T) {
	url, calls := serve(t, func(call) (int, http.Header, string) { return jsonOK(value(false, 1)) })
	client, _ := New(url+"/gateway/", token)
	if _, err := client.Get(context.Background(), "support", RequestOptions{}); err != nil || calls()[0].path != "/gateway/v1/prompts/support" {
		t.Fatalf("prefix: %v %+v", err, calls())
	}
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	direct, _ := New(url, token)
	if _, err := direct.Get(context.Background(), "support", RequestOptions{}); err != nil {
		t.Fatalf("ambient proxy used: %v", err)
	}
	dead, _ := New("http://127.0.0.1:1/PRIVATE", token, WithTimeout(2*time.Second))
	if _, err := dead.Get(context.Background(), "support", RequestOptions{}); err != ErrTransport || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatalf("transport: %v", err)
	}
}

// Prompt_labels: the label travels in the query or the body,
// and the answer must name the label it resolved.
func TestGetAndRenderByLabel(t *testing.T) {
	url, calls := serve(t, func(c call) (int, http.Header, string) {
		if strings.HasSuffix(c.path, "/render") {
			var in struct {
				Label string `json:"label"`
			}
			_ = json.Unmarshal([]byte(c.body), &in)
			out := value(true, 3)
			out["label"] = in.Label
			return jsonOK(out)
		}
		out := value(false, 3)
		out["label"] = "staging"
		return jsonOK(out)
	})
	client, err := New(url, token)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if p, err := client.Get(ctx, "support", RequestOptions{Label: "staging"}); err != nil || p.Revision != 3 {
		t.Fatal("get by label", p, err)
	}
	if p, err := client.Render(ctx, "support", map[string]string{"input": "x"}, RequestOptions{Label: "production"}); err != nil || p.Revision != 3 {
		t.Fatal("render by label", p, err)
	}
	got := calls()
	if got[0].path != "/v1/prompts/support?label=staging" || !strings.Contains(got[1].body, `"label":"production"`) {
		t.Fatalf("calls %+v", got)
	}
	if _, err := client.Get(ctx, "support", RequestOptions{Label: "canary"}); err != ErrProtocol {
		t.Fatal("an answer naming another label", err)
	}
	if _, err := client.Get(ctx, "support", RequestOptions{Label: "Prod uction"}); err == nil || err == ErrProtocol {
		t.Fatal("an invalid label was sent", err)
	}
}
