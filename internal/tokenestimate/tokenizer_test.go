package tokenestimate

import "testing"

func TestCount(t *testing.T) {
	for _, tc := range []struct {
		model, text string
		want        int64
	}{
		{"gpt-4", "hello world", 2},
		{"gpt-4o", "hello world", 2},
		{"gpt-4", "お誕生日おめでとう", 9},
		{"gpt-4o", "お誕生日おめでとう", 8},
		{"openai/gpt-5", "antidisestablishmentarianism", 6},
		{"gpt-4", "", 0},
	} {
		if got := Count(tc.model, tc.text); got != tc.want {
			t.Errorf("Count(%q, %q) = %d, want %d", tc.model, tc.text, got, tc.want)
		}
	}
}
