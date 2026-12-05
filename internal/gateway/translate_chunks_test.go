package gateway

import (
	"bytes"
	"encoding/json"
	"testing"
)

// referenceChunk is how the adapters built a chunk before this change: nested maps
// encoded by json.Marshal.
func referenceChunk(id, model string, created int64, delta map[string]any, finish any, usage any) []byte {
	chunk := map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
	if usage != nil {
		chunk["choices"], chunk["usage"] = []any{}, usage
	}
	b, _ := json.Marshal(chunk)
	return []byte("data: " + string(b) + "\n\n")
}

// checkChunkWriter writes every kind of chunk with the given strings and
// compares each with the reference encoding.
func checkChunkWriter(t *testing.T, id, model, text string, index int, created int64) {
	t.Helper()
	var out bytes.Buffer
	w := newChatChunkWriter(&out, model, created)
	cases := []struct {
		name  string
		write func() error
		want  []byte
	}{
		{"role", func() error { return w.role(id) }, referenceChunk(id, model, created, map[string]any{"role": "assistant", "content": ""}, nil, nil)},
		{"content", func() error { return w.text(id, "content", text) }, referenceChunk(id, model, created, map[string]any{"content": text}, nil, nil)},
		{"reasoning", func() error { return w.text(id, "reasoning_content", text) }, referenceChunk(id, model, created, map[string]any{"reasoning_content": text}, nil, nil)},
		{"refusal", func() error { return w.text(id, "refusal", text) }, referenceChunk(id, model, created, map[string]any{"refusal": text}, nil, nil)},
		{"tool start", func() error { return w.toolStart(id, index, text+"id", text, text+"args") }, referenceChunk(id, model, created, map[string]any{"tool_calls": []any{map[string]any{"index": index, "id": text + "id", "type": "function", "function": map[string]string{"name": text, "arguments": text + "args"}}}}, nil, nil)},
		{"tool arguments", func() error { return w.toolArguments(id, index, text) }, referenceChunk(id, model, created, map[string]any{"tool_calls": []any{map[string]any{"index": index, "function": map[string]string{"arguments": text}}}}, nil, nil)},
		{"finish", func() error { return w.finish(id, text) }, referenceChunk(id, model, created, map[string]any{}, text, nil)},
		{"usage", func() error {
			return w.usage(id, map[string]any{"prompt_tokens": 3, "completion_tokens": index, "note": text})
		}, referenceChunk(id, model, created, nil, nil, map[string]any{"prompt_tokens": 3, "completion_tokens": index, "note": text})},
	}
	for _, c := range cases {
		out.Reset()
		if err := c.write(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(out.Bytes(), c.want) {
			t.Fatalf("%s (id %q model %q text %q):\n got %q\nwant %q", c.name, id, model, text, out.Bytes(), c.want)
		}
	}
}

var chunkStrings = []string{"", "ok ", "plain", `"q" \ /`, "<b>&amp;</b>", "\n\t\r\b\f\x00\x01\x1f\x7f", "é 😀     ‧ ‪", "bad \xff\xfe \xc3", "\xed\xa0\x80", "�", "\xf4\x90\x80\x80", "a\u0085b", "\U0010ffff"}

func TestChatChunkWriterMatchesMapEncoding(t *testing.T) {
	for _, s := range chunkStrings {
		checkChunkWriter(t, "chatcmpl-1", "m", s, 0, 1)
		checkChunkWriter(t, s, s, s, 7, -1)
		checkChunkWriter(t, "msg_"+s, "alias <m>", s, 123456, 1767225600)
	}
	// The id can change after the first chunk; the tail follows it.
	var out bytes.Buffer
	w := newChatChunkWriter(&out, "m", 1)
	_ = w.text("a", "content", "x")
	out.Reset()
	_ = w.text("b", "content", "x")
	if want := referenceChunk("b", "m", 1, map[string]any{"content": "x"}, nil, nil); !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("id change: %q", out.Bytes())
	}
}

func TestAppendJSONStringMatchesMarshal(t *testing.T) {
	for b := 0; b < 256; b++ {
		for _, s := range []string{string(rune(b)), string([]byte{byte(b)}), "a" + string([]byte{byte(b)}) + "z"} {
			want, _ := json.Marshal(s)
			if got := appendJSONString(nil, s); !bytes.Equal(got, want) {
				t.Fatalf("%q: got %s want %s", s, got, want)
			}
		}
	}
	for _, s := range chunkStrings {
		want, _ := json.Marshal(s)
		if got := appendJSONString(nil, s); !bytes.Equal(got, want) {
			t.Fatalf("%q: got %s want %s", s, got, want)
		}
	}
}

func FuzzChatChunkWriter(f *testing.F) {
	for _, s := range chunkStrings {
		f.Add(s, "m", 0, int64(1))
	}
	f.Fuzz(func(t *testing.T, text, model string, index int, created int64) {
		want, _ := json.Marshal(text)
		if got := appendJSONString(nil, text); !bytes.Equal(got, want) {
			t.Fatalf("%q: got %s want %s", text, got, want)
		}
		checkChunkWriter(t, text, model, text, index, created)
	})
}
