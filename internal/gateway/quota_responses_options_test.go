package gateway

import "testing"

// OpenAI's prompt cache, access-program and background options under a
// budget, behind responses_cache_options.
func TestQuotaResponsesCacheOptions(t *testing.T) {
	cfg := validatorQuotaConfig()
	base := `{"model":"m","input":"hi","max_output_tokens":64`
	cases := map[string]struct {
		body string
		want string // reason with the flag on
	}{
		"prewarm":           {base + `,"prompt_cache_options":{"prewarm":true}}`, ""},
		"comparison":        {base + `,"prompt_cache_options":{"comparison_response_id":"resp_abc","mode":"explicit"}}`, ""},
		"comparison null":   {base + `,"prompt_cache_options":{"comparison_response_id":null}}`, ""},
		"default ttl":       {base + `,"prompt_cache_options":{"prewarm":false,"ttl":"30m","mode":"implicit"}}`, ""},
		"12h ttl":           {base + `,"prompt_cache_options":{"ttl":"12h"}}`, "unsupported_parameter"},
		"unknown ttl":       {base + `,"prompt_cache_options":{"ttl":"1h"}}`, "unsupported_parameter"},
		"unknown mode":      {base + `,"prompt_cache_options":{"mode":"always"}}`, "unsupported_parameter"},
		"unknown cache key": {base + `,"prompt_cache_options":{"scope":"org"}}`, "unsupported_parameter"},
		"prewarm not bool":  {base + `,"prompt_cache_options":{"prewarm":"yes"}}`, "unsupported_parameter"},
		"access program":    {base + `,"access_programs":{"cyber":"standard"}}`, ""},
		"daybreak blue":     {base + `,"access_programs":{"cyber":"daybreak_blue"}}`, ""},
		"no program chosen": {base + `,"access_programs":{}}`, ""},
		// The shape the check used to require; the real API refuses it
		// ("expected an object, but got an array", 2026-11-29).
		"program list":       {base + `,"access_programs":["daybreak"]}`, "unsupported_parameter"},
		"unknown program":    {base + `,"access_programs":{"cyber":"gold"}}`, "unsupported_parameter"},
		"null program":       {base + `,"access_programs":{"cyber":null}}`, "unsupported_parameter"},
		"other program key":  {base + `,"access_programs":{"daybreak":true}}`, "unsupported_parameter"},
		"background options": {base + `,"background_options":{"completion_window":"soonest"}}`, "unsupported_parameter"},
	}
	for name, tc := range cases {
		cfg.Features["responses_cache_options"] = false
		if _, _, reason := quotaResponsesRequest(cfg, decodeNumbers(t, tc.body)); reason != "unsupported_parameter" {
			t.Errorf("%s with the flag off: reason %q", name, reason)
		}
		cfg.Features["responses_cache_options"] = true
		output, _, reason := quotaResponsesRequest(cfg, decodeNumbers(t, tc.body))
		if reason != tc.want || tc.want == "" && output != 64 {
			t.Errorf("%s: reason %q, output %d", name, reason, output)
		}
	}
	// background_options rides only on an admitted background response.
	cfg.Features["quota_background_responses"], cfg.Features["responses_lifecycle"], cfg.Features["openai_responses"] = true, true, true
	for _, options := range []string{`{"completion_window":"soonest"}`, `{"completion_window":"8h","continuation_id":"batch-7"}`, `{}`} {
		if _, _, reason := quotaResponsesRequest(cfg, decodeNumbers(t, base+`,"background":true,"background_options":`+options+`}`)); reason != "" {
			t.Fatal(options, reason)
		}
	}
	for _, options := range []string{`{"priority":"low"}`, `{"completion_window":"1h"}`, `{"continuation_id":""}`, `{"continuation_id":7}`} {
		if _, _, reason := quotaResponsesRequest(cfg, decodeNumbers(t, base+`,"background":true,"background_options":`+options+`}`)); reason != "unsupported_parameter" {
			t.Fatal(options, reason)
		}
	}
	if _, _, reason := quotaResponsesRequest(cfg, decodeNumbers(t, base+`,"background_options":{"completion_window":"soonest"}}`)); reason != "unsupported_parameter" {
		t.Fatal("background_options without background:", reason)
	}
}
