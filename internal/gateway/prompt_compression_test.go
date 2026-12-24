package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/ee/promptcompression"
	"github.com/m7gtw/gateway/internal/config"
)

// preTokens approximates a byte-pair tokenizer's pre-tokenization (words
// with their leading space, numbers, punctuation runs, whitespace runs). It
// is an estimate for comparing before and after, not a provider's count.
var preTokens = regexp.MustCompile(`'(?:s|t|re|ve|m|ll|d)| ?\p{L}+| ?\p{N}+| ?[^\s\p{L}\p{N}]+|\s+`)

type compressionEffect struct {
	Fixture          string  `json:"fixture"`
	Messages         int     `json:"messages"`
	MessagesAfter    int     `json:"messages_after"`
	ChangedMessages  int     `json:"changed_messages"`
	DroppedRepeats   int     `json:"dropped_repeats"`
	Bytes            int     `json:"bytes"`
	BytesAfter       int     `json:"bytes_after"`
	PreTokens        int     `json:"pre_tokens"`
	PreTokensAfter   int     `json:"pre_tokens_after"`
	PreTokenSavedPct float64 `json:"pre_token_saved_percent"`
	// Preserved is the quality check: every kept message's words and
	// punctuation are identical, in order, to its original; only exact
	// consecutive repeats are dropped; protected messages are byte-equal.
	Preserved bool `json:"meaning_preserved"`
}

func countPreTokens(messages []json.RawMessage) int {
	n := 0
	for _, raw := range messages {
		var m struct {
			Content json.RawMessage `json:"content"`
		}
		_ = json.Unmarshal(raw, &m)
		var text string
		if json.Unmarshal(m.Content, &text) == nil {
			n += len(preTokens.FindAllString(text, -1))
		} else {
			n += len(preTokens.FindAllString(string(m.Content), -1))
		}
	}
	return n
}

// referenceMessage is the test's own, independent reading of a message:
// role, string content and whether anything besides role and content is
// present. It does not reuse the implementation's eligibility rules.
type referenceMessage struct {
	role, content string
	plain         bool
}

func readReference(raw json.RawMessage) referenceMessage {
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	role, _ := fields["role"].(string)
	content, isString := fields["content"].(string)
	trimmed := strings.TrimSpace(content)
	jsonValue := (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Valid([]byte(trimmed))
	return referenceMessage{role: role, content: content, plain: len(fields) == 2 && isString && (role == "user" || role == "assistant") && !jsonValue}
}

// referenceCompact is the expected transformation, written independently:
// interior runs of empty lines become one, unless the text holds a fence,
// an indented line or a diff hunk.
var referenceEmptyRun = regexp.MustCompile(`\n(\r?\n){2,}`)

func referenceCompact(s string) string {
	if regexp.MustCompile("```|~~~|(^|\n)@@ |diff --git|(^|\n)(\t|    )").MatchString(s) {
		return s
	}
	return referenceEmptyRun.ReplaceAllStringFunc(s, func(run string) string {
		if strings.Contains(run, "\r") {
			return "\n\r\n"
		}
		return "\n\n"
	})
}

// meaningPreserved verifies the fixture-level quality contract exactly:
// every kept plain message equals the reference transformation of its
// original (no other character changes), the only dropped messages are
// exact repeats of the previous kept message with the same role, and every
// other message is byte-equal.
func meaningPreserved(t *testing.T, before, after []json.RawMessage) bool {
	t.Helper()
	j := 0
	var lastKept *referenceMessage
	for i, raw := range before {
		in := readReference(raw)
		if !in.plain {
			if j >= len(after) || string(after[j]) != string(raw) {
				t.Errorf("protected message %d changed", i)
				return false
			}
			j, lastKept = j+1, nil
			continue
		}
		want := referenceCompact(in.content)
		if lastKept != nil && lastKept.role == in.role && lastKept.content == want {
			// A dropped repeat: the output must not hold it again.
			if j < len(after) {
				if next := readReference(after[j]); next.plain && next.role == in.role && next.content == want {
					t.Errorf("message %d repeat kept", i)
					return false
				}
			}
			continue
		}
		if j >= len(after) {
			return false
		}
		got := readReference(after[j])
		if !got.plain || got.role != in.role || got.content != want {
			t.Errorf("message %d changed beyond the rules: %q -> %q", i, in.content, got.content)
			return false
		}
		kept := got
		j, lastKept = j+1, &kept
	}
	return j == len(after)
}

func TestPromptCompressionFixtureEffects(t *testing.T) {
	files, err := filepath.Glob("testdata/prompt_compression/*.json")
	if err != nil {
		t.Fatal(err)
	}
	effects := []compressionEffect{}
	for _, file := range files {
		if strings.HasSuffix(file, "effects.json") {
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var messages []json.RawMessage
		if err := json.Unmarshal(raw, &messages); err != nil {
			t.Fatal(file, err)
		}
		after, stats, _ := compressChatMessages(messages)
		// Deterministic and idempotent: compressing again changes nothing.
		again, _, changed := compressChatMessages(after)
		if changed || len(again) != len(after) {
			t.Fatalf("%s: second pass changed the output", file)
		}
		before := countPreTokens(messages)
		e := compressionEffect{Fixture: filepath.Base(file), Messages: len(messages), MessagesAfter: len(after), ChangedMessages: stats.ChangedMessages, DroppedRepeats: stats.DroppedRepeats, Bytes: stats.OriginalBytes, BytesAfter: stats.CompressedBytes, PreTokens: before, PreTokensAfter: countPreTokens(after), Preserved: meaningPreserved(t, messages, after)}
		if before > 0 {
			e.PreTokenSavedPct = float64(int(float64(before-e.PreTokensAfter)/float64(before)*1000+0.5)) / 10
		}
		if !e.Preserved {
			t.Fatalf("%s: meaning not preserved", file)
		}
		effects = append(effects, e)
	}
	sort.Slice(effects, func(i, j int) bool { return effects[i].Fixture < effects[j].Fixture })
	got, _ := json.MarshalIndent(effects, "", "  ")
	got = append(got, '\n')
	path := "testdata/prompt_compression/effects.json"
	if os.Getenv("PROMPT_COMPRESSION_RECORD") == "1" {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil || string(want) != string(got) {
		t.Fatalf("recorded effects differ; rerun with PROMPT_COMPRESSION_RECORD=1 and review:\n%s", got)
	}
	// The protected fixture must not change at all.
	for _, e := range effects {
		if e.Fixture == "protected.json" && (e.ChangedMessages != 0 || e.DroppedRepeats != 0 || e.Bytes != e.BytesAfter) {
			t.Fatalf("protected fixture changed: %+v", e)
		}
	}
}

func TestPromptCompressionRules(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		// Interior empty-line runs become one; lines with spaces stay.
		{"a   \n\n\n\nb\t\n", "a   \n\nb\t\n"},
		{"para\n\n\n\nnext", "para\n\nnext"},
		// A single trailing blank line (an assistant prefill) stays.
		{"\n\n\nlead", "\n\nlead"},
		{"Answer:\n\n", "Answer:\n\n"},
		// Markdown hard break and TSV columns are untouched.
		{"red  \nViolets", "red  \nViolets"},
		{"name\tage\tnote\t\nbob\t3\t\t\n", "name\tage\tnote\t\nbob\t3\t\t\n"},
		// Whitespace-significant text is left whole.
		{"x\n```\na\n\n\n\nb\n```", "x\n```\na\n\n\n\nb\n```"},
		{"````md\n```py\n\n\n\n```\n````", "````md\n```py\n\n\n\n```\n````"},
		{"@@ -1,3 +1,3 @@\n a\n\n\n-b\n+c", "@@ -1,3 +1,3 @@\n a\n\n\n-b\n+c"},
		{"key: |\n  line1\n\n\n    line2", "key: |\n  line1\n\n\n    line2"},
		{"crlf\r\n\r\n\r\n\r\nend", "crlf\r\n\r\nend"},
	} {
		if got := promptcompression.CompactText(tc.in); got != tc.want {
			t.Errorf("CompactText(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got := referenceCompact(tc.in); got != tc.want {
			t.Errorf("reference(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// HTML-like text is not escaped and grows no longer.
	in := []json.RawMessage{json.RawMessage(`{"role":"user","content":"<b>a</b>\n\n\n\nz"}`)}
	out, stats, changed := compressChatMessages(in)
	if !changed || string(out[0]) != `{"role":"user","content":"<b>a</b>\n\nz"}` || stats.CompressedBytes >= stats.OriginalBytes {
		t.Fatalf("html content: %s %+v", out[0], stats)
	}
}

// End to end: with the flag and a policy, the provider receives the
// compacted messages and the client sees the byte effect; without either,
// the body is forwarded as sent.
func TestPromptCompressionEndToEnd(t *testing.T) {
	var received []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received, _ = io.ReadAll(r.Body)
		io.WriteString(w, `{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer upstream.Close()
	build := func(flag bool, policy *config.PromptCompressionPolicy) *Server {
		t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
		hash := sha256.Sum256([]byte(testToken))
		c := &config.Config{Version: 1, Features: map[string]bool{"chat_completions": true, "prompt_compression": flag}, Keys: []config.Key{{ID: "test", Team: "platform", Principal: "app", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}}}, Providers: []config.Provider{{ID: "a", Protocol: "openai", BaseURL: upstream.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"}}, Models: []config.Model{{ID: "public", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "upstream-model"}}, PromptCompression: policy}}}
		addTestTextPrices(c, "a", "upstream-model")
		s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
		t.Cleanup(s.CloseIdleConnections)
		return s
	}
	body := `{"model":"public","messages":[{"role":"system","content":"Rules.   \n\n\n"},{"role":"user","content":"hello   \n\n\n\nworld   "},{"role":"user","content":"hello   \n\n\n\nworld   "}]}`
	policy := &config.PromptCompressionPolicy{Mode: "structural"}
	s := build(true, policy)
	got := call(s, "POST", "/v1/chat/completions", testToken, body)
	if got.Code != 200 || got.Header().Get("X-Gateway-Prompt-Compression") == "" {
		t.Fatalf("compressed call %d %v", got.Code, got.Header())
	}
	var sent struct {
		Messages []map[string]string `json:"messages"`
	}
	if err := json.Unmarshal(received, &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.Messages) != 2 || sent.Messages[0]["content"] != "Rules.   \n\n\n" || sent.Messages[1]["content"] != "hello   \n\nworld   " {
		t.Fatalf("provider received %s", received)
	}
	// A threshold above the request size leaves it alone.
	s = build(true, &config.PromptCompressionPolicy{Mode: "structural", MinChars: 100000})
	got = call(s, "POST", "/v1/chat/completions", testToken, body)
	if got.Header().Get("X-Gateway-Prompt-Compression") != "" || !strings.Contains(string(received), `hello   \n\n\n\nworld   `) {
		t.Fatalf("below threshold compressed: %s", received)
	}
	// Flag off: forwarded as sent.
	s = build(false, policy)
	got = call(s, "POST", "/v1/chat/completions", testToken, body)
	if got.Header().Get("X-Gateway-Prompt-Compression") != "" || strings.Count(string(received), `hello   `) != 2 {
		t.Fatalf("flag off compressed: %s", received)
	}
}

// BenchmarkPromptCompression measures the gateway-side cost of the
// compaction on a fixture; it adds no provider call.
func BenchmarkPromptCompression(b *testing.B) {
	raw, err := os.ReadFile("testdata/prompt_compression/agent_loop.json")
	if err != nil {
		b.Fatal(err)
	}
	var messages []json.RawMessage
	if err := json.Unmarshal(raw, &messages); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		compressChatMessages(messages)
	}
}

func TestPromptCompressionValidation(t *testing.T) {
	c := config.Config{Models: []config.Model{{ID: "m", Capabilities: []string{"chat"}, PromptCompression: &config.PromptCompressionPolicy{Mode: "structural"}}}}
	if err := c.ValidatePromptCompression(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []config.PromptCompressionPolicy{{Mode: "semantic"}, {Mode: "structural", MinChars: -1}, {Mode: "structural", MinChars: 10_000_001}} {
		c.Models[0].PromptCompression = &p
		if c.ValidatePromptCompression() == nil {
			t.Fatalf("%+v accepted", p)
		}
	}
	c.Models[0].PromptCompression = &config.PromptCompressionPolicy{Mode: "structural"}
	c.Models[0].Capabilities = []string{"embeddings"}
	if c.ValidatePromptCompression() == nil {
		t.Fatal("non-chat alias accepted")
	}
}
