package gateway

import (
	"io"
	"strings"
	"testing"
)

// An embeddings answer puts its usage after every vector. Three 3,072-
// dimension vectors from Vertex AI gemini-embedding-001 already pass the
// 64 KiB prefix the capture keeps, and the real call was recorded without
// tokens (2026-11-29); the usage is now read from the answer's tail.
func TestEmbeddingsUsageReadPastTheCapturedPrefix(t *testing.T) {
	vectors := make([][]float64, 3)
	for i := range vectors {
		vectors[i] = make([]float64, 3072)
		for j := range vectors[i] {
			vectors[i][j] = -0.012345678901234 * float64(j%17+1)
		}
	}
	answer := func(base64 bool) string {
		resp := openAIEmbeddings(vectors, base64, "vx-embed", 6)
		raw, _ := io.ReadAll(resp.Body)
		return string(raw)
	}
	read := func(operation, body string, chunk int) *usageState {
		state := &usageState{operation: operation, skipGenAI: true}
		capture := newUsageCapture(state)
		for start := 0; start < len(body); start += chunk {
			_, _ = capture.Write([]byte(body[start:min(start+chunk, len(body))]))
		}
		capture.parse(state)
		return state
	}
	for _, base64 := range []bool{false, true} {
		body := answer(base64)
		if !base64 && len(body) <= 64<<10 {
			t.Fatalf("the answer fits the prefix (%d bytes): the test proves nothing", len(body))
		}
		for _, chunk := range []int{1, 333, 4096, 70000, len(body)} {
			state := read("embeddings", body, chunk)
			if state.inputTokens == nil || *state.inputTokens != 6 || state.outputTokens == nil || *state.outputTokens != 0 {
				t.Fatalf("base64 %v, chunk %d: tokens %v/%v", base64, chunk, state.inputTokens, state.outputTokens)
			}
		}
	}
	// The capture's skeleton drops the vectors' numbers, so the same
	// answer is read whole under any operation; only embeddings keep a tail,
	// for an answer whose skeleton still passes the bound.
	body := answer(false)
	if state := read("chat", body, 4096); state.inputTokens == nil || *state.inputTokens != 6 {
		t.Fatal("a long answer of another operation was not measured")
	}
	if newUsageCapture(&usageState{operation: "chat"}).tail != nil {
		t.Fatal("a chat answer keeps a tail")
	}
	cut := newUsageCapture(&usageState{operation: "embeddings"})
	_, _ = cut.Write([]byte(body))
	cut.truncated, cut.body = true, cut.body[:100]
	if state := (&usageState{operation: "embeddings", skipGenAI: true}); func() bool { cut.parse(state); return state.inputTokens == nil || *state.inputTokens != 6 }() {
		t.Fatal("an answer past the bound was not measured from its tail")
	}
	// A tail without a usage object proves nothing.
	for _, cut := range []string{
		strings.Replace(body, `"usage"`, `"other"`, 1),
		strings.Replace(body, `"usage":{`, `"usage":[`, 1),
		body[:len(body)-40],
	} {
		if state := read("embeddings", cut, 4096); state.inputTokens != nil {
			t.Fatalf("measured %d from %q", *state.inputTokens, cut[len(cut)-80:])
		}
	}
}
