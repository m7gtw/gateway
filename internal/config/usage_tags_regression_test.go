package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// These boundaries are asserted against the public contract, independently of
// the parser's implementation. Padding is valid JSON whitespace, not a tag.
func TestUsageTagsReviewExactByteAndPairBoundaries(t *testing.T) {
	raw := []byte(`{"env":"prod"}`)
	boundary := append(append([]byte(nil), raw...), []byte(strings.Repeat(" ", 2048-len(raw)))...)
	if tags, err := ParseUsageTags(boundary, 8); err != nil || tags["env"] != "prod" {
		t.Fatalf("exact 2048 bytes rejected: %v", err)
	}
	if _, err := ParseUsageTags(append(boundary, ' '), 8); err == nil {
		t.Fatal("2049 bytes accepted")
	}
	for pairs := 4; pairs <= 9; pairs++ {
		values := map[string]string{}
		for i := 0; i < pairs; i++ {
			values[fmt.Sprintf("key%d", i)] = "value"
		}
		data, _ := json.Marshal(values)
		_, headerErr := ParseUsageTags(data, 8)
		_, filterErr := ParseUsageTags(data, 4)
		if (headerErr == nil) != (pairs <= 8) || (filterErr == nil) != (pairs <= 4) {
			t.Fatalf("pair boundary header=%v filter=%v pairs%d", headerErr, filterErr, pairs)
		}
	}
	for _, raw := range [][]byte{[]byte("{\"env\":\"\xff\"}"), []byte(`{"env":"prod","e\u006ev":"dev"}`), []byte(`{"env":"prod","env":"prod"}`), []byte(`{"env":"prod"}null`), []byte(`{"env":"\ud800"}`)} {
		if _, err := ParseUsageTags(raw, 8); err == nil {
			t.Errorf("ambiguous/invalid encoding accepted %q", raw)
		}
	}
}
func TestUsageTagsReviewTaxonomyBoundsHistoricalFiltersAndNoNormalization(t *testing.T) {
	policy := UsageTagPolicy{AllowedValues: map[string][]string{}}
	for i := 0; i < 16; i++ {
		values := []string{}
		for j := 0; j < 32; j++ {
			values = append(values, fmt.Sprintf("v%d", j))
		}
		policy.AllowedValues[fmt.Sprintf("k%d", i)] = values
	}
	if err := ValidateUsageTagPolicy(policy); err != nil {
		t.Fatalf("16 names,32 values rejected: %v", err)
	}
	policy.AllowedValues["extra"] = []string{"x"}
	if ValidateUsageTagPolicy(policy) == nil {
		t.Fatal("17 names accepted")
	}
	delete(policy.AllowedValues, "extra")
	// Name/value limits alone do not grant a 33 KiB registry: serialized policy
	// has a separate 16 KiB ceiling, including latent configuration.
	for key := range policy.AllowedValues {
		for i := range policy.AllowedValues[key] {
			policy.AllowedValues[key][i] = fmt.Sprintf("%062d%02d", 0, i)
		}
	}
	if ValidateUsageTagPolicy(policy) == nil {
		t.Fatal("oversized finite taxonomy accepted")
	}
	policy = UsageTagPolicy{AllowedValues: map[string][]string{"env": {"prod"}}}
	historic, err := ParseUsageTags([]byte(`{"env":"retired-value"}`), 4)
	if err != nil || historic["env"] != "retired-value" || policy.Accept(historic) {
		t.Fatal("historical filter incorrectly requires current enum")
	}
	for _, value := range []string{"Prod", " prod", "prod ", "PROD"} {
		if policy.Accept(map[string]string{"env": value}) {
			t.Fatalf("value rewritten before allowlist %q", value)
		}
	}
	clone := CloneUsageTags(map[string]string{"env": "prod"})
	source := CloneUsageTags(clone)
	clone["env"] = "dev"
	if source["env"] != "prod" {
		t.Fatal("immutable event snapshot aliases another map")
	}
}
