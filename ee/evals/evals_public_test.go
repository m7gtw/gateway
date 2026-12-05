package evals

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRunItemOutputKeepsTextAndCompactsJSON(t *testing.T) {
	for raw, want := range map[string]string{`"Paris"`: "Paris", `{"city":"Paris"}`: `{"city":"Paris"}`, `null`: "", ``: "", `42`: "42"} {
		got, err := runItemOutput(json.RawMessage(raw))
		if err != nil || got != want {
			t.Fatalf("%s: %q %v", raw, got, err)
		}
	}
	if _, err := runItemOutput(json.RawMessage(`"` + strings.Repeat("x", 64<<10+1) + `"`)); err == nil {
		t.Fatal("output over 64 KiB accepted")
	}
	if _, err := runItemOutput(json.RawMessage(`"` + strings.Repeat("x", 64<<10) + `"`)); err != nil {
		t.Fatal("output of exactly 64 KiB refused", err)
	}
}

func TestValidRunFields(t *testing.T) {
	ok := runFields{Name: "v1", Description: strings.Repeat("d", 1000), Metadata: json.RawMessage(`{"commit":"abc"}`), Model: "gpt-4o-mini"}
	if err := validRunFields(ok); err != nil {
		t.Fatal(err)
	}
	for why, f := range map[string]runFields{
		"empty name":       {},
		"padded name":      {Name: " v1"},
		"long name":        {Name: strings.Repeat("n", 121)},
		"long description": {Name: "v1", Description: strings.Repeat("d", 1001)},
		"array metadata":   {Name: "v1", Metadata: json.RawMessage(`[1]`)},
		"big metadata":     {Name: "v1", Metadata: json.RawMessage(`{"a":"` + strings.Repeat("x", 4096) + `"}`)},
		"model newline":    {Name: "v1", Model: "a\nb"},
		"long model":       {Name: "v1", Model: strings.Repeat("m", 121)},
	} {
		if validRunFields(f) == nil {
			t.Fatalf("%s accepted", why)
		}
	}
}
