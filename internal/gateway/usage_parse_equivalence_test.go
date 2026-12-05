package gateway

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"testing"
)

// twoPassUsage is the usage parse as it was before the single pass: kept
// here as the reference the faster parse must match on every input.
func twoPassUsage(body []byte) (input, output, cached *int64) {
	var response struct {
		Usage struct {
			PromptTokens     *int64 `json:"prompt_tokens"`
			CompletionTokens *int64 `json:"completion_tokens"`
			InputTokens      *int64 `json:"input_tokens"`
			OutputTokens     *int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(body, &response) != nil {
		return nil, nil, nil
	}
	var raw struct {
		Usage json.RawMessage `json:"usage"`
	}
	_ = json.Unmarshal(body, &raw)
	cached = cachedInputTokens(raw.Usage)
	input, output = response.Usage.PromptTokens, response.Usage.CompletionTokens
	if input == nil {
		input = response.Usage.InputTokens
	}
	if output == nil {
		output = response.Usage.OutputTokens
	}
	return input, output, cached
}

func show(v *int64) string {
	if v == nil {
		return "nil"
	}
	return fmt.Sprint(*v)
}

func assertSameUsage(t *testing.T, body string) {
	t.Helper()
	state := &usageState{}
	(&usageCapture{body: []byte(body)}).parse(state)
	in, out, cached := twoPassUsage([]byte(body))
	got := show(state.inputTokens) + "/" + show(state.outputTokens) + "/" + show(state.cachedInput)
	want := show(in) + "/" + show(out) + "/" + show(cached)
	if got != want {
		t.Fatalf("%s\n single pass %s, two passes %s", body, got, want)
	}
}

// The single-pass usage parse reads exactly what the two passes read, on
// the inputs where decoders usually differ: repeated members (merged
// counters, last raw member), case-folded names, nulls, wrong types,
// malformed and truncated answers.
func TestSinglePassUsageMatchesTwoPasses(t *testing.T) {
	for _, body := range []string{
		`{"usage":{"prompt_tokens":10,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":4}}}`,
		`{"usage":{"input_tokens":7,"output_tokens":3,"cache_read_input_tokens":5}}`,
		`{"usage":{"prompt_tokens":5},"usage":{"completion_tokens":3}}`,
		`{"usage":{"prompt_tokens":5,"prompt_tokens_details":{"cached_tokens":2}},"usage":{"completion_tokens":3}}`,
		`{"usage":{"completion_tokens":3},"Usage":{"prompt_tokens":5,"input_tokens_details":{"cached_tokens":1}}}`,
		`{"USAGE":{"PROMPT_TOKENS":9,"Completion_Tokens":1}}`,
		`{"usage":{"prompt_tokens":5,"prompt_tokens":null}}`,
		`{"usage":{"prompt_tokens":5},"usage":null}`,
		`{"usage":null}`,
		`{"usage":"10"}`,
		`{"usage":[1,2]}`,
		`{"usage":{"prompt_tokens":"10"}}`,
		`{"usage":{"prompt_tokens":1.5}}`,
		`{"usage":{"prompt_tokens":1e3}}`,
		`{"usage":{"prompt_tokens":-4,"prompt_tokens_details":{"cached_tokens":-1}}}`,
		`{"usage":{"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":"x"}}}`,
		`{"usage":{"prompt_tokens":10,"prompt_tokens_details":"x"}}`,
		`{"usage":{"prompt_tokens":10}} trailing`,
		`{"usage":{"prompt_tokens":10}`,
		`{"choices":[],"other":{"usage":{"prompt_tokens":1}}}`,
		`{"id":1,"usage":{"prompt_tokens":99999999999999999999}}`,
		`[{"usage":{"prompt_tokens":1}}]`,
		`null`,
		``,
		`{}`,
	} {
		assertSameUsage(t, body)
	}
	// Random structural mutations of a realistic answer: dropped, repeated
	// and retyped bytes.
	base := `{"id":"chatcmpl-x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12,"prompt_tokens_details":{"cached_tokens":3}},"usage":{"completion_tokens":4}}`
	alphabet := []byte(`{}[]",:0123456789-.enulltrue `)
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 20000; i++ {
		b := []byte(base)
		for n := rng.Intn(3) + 1; n > 0; n-- {
			p := rng.Intn(len(b))
			switch rng.Intn(3) {
			case 0:
				b = append(b[:p], b[p+1:]...)
			case 1:
				b[p] = alphabet[rng.Intn(len(alphabet))]
			default:
				b = append(b[:p], append([]byte{alphabet[rng.Intn(len(alphabet))]}, b[p:]...)...)
			}
		}
		assertSameUsage(t, string(b))
	}
}
