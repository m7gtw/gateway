package gateway

import "testing"

var usageSeeds = []string{
	`{"usage":{"prompt_tokens":10,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":4,"audio_tokens":1},"completion_tokens_details":{"reasoning_tokens":7,"audio_tokens":2}}}`,
	`{"usage":{"input_tokens":7,"output_tokens":3,"cache_read_input_tokens":5,"cache_creation_input_tokens":2}}`,
	`{"usage":{"input_tokens":7,"input_tokens_details":{"cached_tokens":3},"output_tokens_details":{"reasoning_tokens":1}}}`,
	`{"usage":{"prompt_tokens_details":{"cached_tokens":1},"prompt_tokens_details":{"cached_tokens":2}}}`,
	`{"usage":{"prompt_tokens_details":{"cached_tokens":1}},"usage":{"prompt_tokens_details":null}}`,
	`{"usage":{"prompt_tokens":9223372036854775807,"completion_tokens":-9223372036854775808}}`,
	`{"usage":{"prompt_tokens":9223372036854775808}}`,
	`{"usage":{"prompt_tokens":1},"usage":{"prompt_tokens":2},"usage":{"prompt_tokens":"x"}}`,
	`{"usage":{"prompt_tokens":"x"},"usage":{"prompt_tokens":2}}`,
	`{"usage":{"prompt_tokens":1,"Prompt_Tokens":2,"PROMPT_TOKENS":3}}`,
	`{"usage":{"prompt_tokens":true}}`,
	`{"usage":{"prompt_tokens":{}}}`,
	`{"usage":{"prompt_tokens":[]}}`,
	`{"usage":{"prompt_tokens":0}}`,
	`{"usage":{"prompt_tokens":-0}}`,
	`{"usage":{"prompt_tokens":1E2}}`,
	`{"usage":{"prompt_tokens":10},"choices":[{"usage":{"prompt_tokens":99}}]}`,
	`{"usage":{"prompt_tokens":3}}`,
	"{\"usage\":{\"prompt_tokens\":3}}\n",
	"\xef\xbb\xbf{\"usage\":{\"prompt_tokens\":3}}",
	`{"usage":{"prompt_tokens":3,"x":"\xff"}}`,
	`{"usage":{}}`,
	`{"usage":true}`,
	`{"usage":1e999}`,
}

func FuzzValidatorSinglePassUsage(f *testing.F) {
	for _, s := range usageSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) { assertSameUsage(t, body) })
}

func TestValidatorSinglePassUsageSeeds(t *testing.T) {
	for _, s := range usageSeeds {
		assertSameUsage(t, s)
	}
}
