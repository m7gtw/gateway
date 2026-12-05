package config

import (
	"strings"
	"testing"
)

func TestTargetResponseModelsValidation(t *testing.T) {
	m := Model{ID: "chat"}
	for _, c := range []struct {
		models []string
		ok     bool
	}{
		{nil, true},
		{[]string{"gpt-4o-mini-2024-07-18"}, true},
		{[]string{}, false},
		{[]string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}, false},
		{[]string{"gpt-4o-mini-2024-07-18", "gpt-4o-mini-2024-07-18"}, false},
		{[]string{"gpt-4o-mini"}, false},
		{[]string{"gpt-4o-mini-*"}, false},
		{[]string{"has space"}, false},
	} {
		err := validateTargetResponseModels(m, Target{Provider: "openai", Model: "gpt-4o-mini", ResponseModels: c.models})
		if (err == nil) != c.ok {
			t.Fatalf("%v: err=%v", c.models, err)
		}
		if err != nil && !strings.Contains(err.Error(), "response_models") {
			t.Fatalf("error does not name the field: %v", err)
		}
	}
	if r := QuotaResponseModelRate(nil, "m", nil); r != nil {
		t.Fatal("no declaration, no rate")
	}
	rate := &QuotaRate{Model: "m"}
	if r := QuotaResponseModelRate(rate, "m", []string{"m-1"}); r != rate {
		t.Fatal("a budget keeps its own rate")
	}
	if !QuotaResponseModelAllowed("m", "m-1", QuotaResponseModelRate(nil, "m", []string{"m-1"})) || QuotaResponseModelAllowed("m", "m-2", QuotaResponseModelRate(nil, "m", []string{"m-1"})) {
		t.Fatal("declared models decide a token-only reservation")
	}
}
