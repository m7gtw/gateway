package evals

import (
	"testing"
)

func TestImportIsJSON(t *testing.T) {
	for _, c := range []struct {
		contentType, body string
		json              bool
	}{
		{"application/json", `[{"input":"x"}]`, true},
		{"", "\uFEFF \n[{}]", true},
		{"application/json", "id,input\na,b\n", false},
		{"text/csv", `[{"input":"x"}]`, false},
		{"application/json", `{"input":"x"}`, true},
		{"", `{"input":"x"}`, false},
		{"text/csv; charset=utf-8", "input\nx\n", false},
		{"", "input\nx\n", false},
	} {
		if got := importIsJSON(c.contentType, []byte(c.body)); got != c.json {
			t.Errorf("importIsJSON(%q, %q) = %v", c.contentType, c.body, got)
		}
	}
}
