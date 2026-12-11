package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func argumentCeiling(v float64) *float64 { return &v }

// A call passes only when every conditioned argument is present once, of
// the condition's JSON type and inside its list or ceiling.
func TestMCPArgumentsAllowed(t *testing.T) {
	repo := MCPArgumentCondition{Name: "repo", AllowedValues: []string{"acme/api", "acme/web"}}
	limit := MCPArgumentCondition{Name: "limit", Max: argumentCeiling(100)}
	for _, tc := range []struct {
		name       string
		conditions []MCPArgumentCondition
		arguments  string
		denied     string
	}{
		{"no condition, any arguments", nil, `{"repo":"other/x"}`, ""},
		{"no condition, not an object", nil, `[]`, ""},
		{"a listed value", []MCPArgumentCondition{repo}, `{"repo":"acme/api","title":"x"}`, ""},
		{"another listed value", []MCPArgumentCondition{repo}, `{"title":"x","repo":"acme/web"}`, ""},
		{"an escaped spelling of a listed value", []MCPArgumentCondition{repo}, `{"repo":"acme\/api"}`, ""},
		{"a value outside the list", []MCPArgumentCondition{repo}, `{"repo":"acme/billing"}`, "repo"},
		{"a value differing in case", []MCPArgumentCondition{repo}, `{"repo":"Acme/API"}`, "repo"},
		{"a listed value with a suffix", []MCPArgumentCondition{repo}, `{"repo":"acme/api/../billing"}`, "repo"},
		{"the argument is absent", []MCPArgumentCondition{repo}, `{"title":"x"}`, "repo"},
		{"the argument under another case", []MCPArgumentCondition{repo}, `{"Repo":"acme/api"}`, "repo"},
		{"the argument is null", []MCPArgumentCondition{repo}, `{"repo":null}`, "repo"},
		{"the argument is a list of listed values", []MCPArgumentCondition{repo}, `{"repo":["acme/api"]}`, "repo"},
		{"the argument is an object", []MCPArgumentCondition{repo}, `{"repo":{"name":"acme/api"}}`, "repo"},
		{"the argument is a number", []MCPArgumentCondition{repo}, `{"repo":7}`, "repo"},
		{"the argument twice, listed then not", []MCPArgumentCondition{repo}, `{"repo":"acme/api","repo":"acme/billing"}`, "repo"},
		{"the argument twice, not listed then listed", []MCPArgumentCondition{repo}, `{"repo":"acme/billing","repo":"acme/api"}`, "repo"},
		{"only a nested member has the name", []MCPArgumentCondition{repo}, `{"filter":{"repo":"acme/api"}}`, "repo"},
		{"arguments are not an object", []MCPArgumentCondition{repo}, `["acme/api"]`, "repo"},
		{"arguments are empty", []MCPArgumentCondition{repo}, ``, "repo"},
		{"arguments are two objects", []MCPArgumentCondition{repo}, `{"repo":"acme/api"}{"repo":"acme/api"}`, "repo"},
		{"under the ceiling", []MCPArgumentCondition{limit}, `{"limit":50}`, ""},
		{"at the ceiling", []MCPArgumentCondition{limit}, `{"limit":100}`, ""},
		{"at the ceiling as a decimal", []MCPArgumentCondition{limit}, `{"limit":100.0}`, ""},
		{"a negative number", []MCPArgumentCondition{limit}, `{"limit":-5}`, ""},
		{"above the ceiling", []MCPArgumentCondition{limit}, `{"limit":101}`, "limit"},
		{"just above the ceiling", []MCPArgumentCondition{limit}, `{"limit":100.0001}`, "limit"},
		{"above the ceiling in exponent form", []MCPArgumentCondition{limit}, `{"limit":1e3}`, "limit"},
		{"beyond a float", []MCPArgumentCondition{limit}, `{"limit":1e999}`, "limit"},
		{"a numeric string", []MCPArgumentCondition{limit}, `{"limit":"50"}`, "limit"},
		{"a boolean", []MCPArgumentCondition{limit}, `{"limit":true}`, "limit"},
		{"the number is absent", []MCPArgumentCondition{limit}, `{}`, "limit"},
		{"the ceiling in exponent form", []MCPArgumentCondition{limit}, `{"limit":1e2}`, ""},
		{"a number that only a float rounds onto the ceiling", []MCPArgumentCondition{{Name: "limit", Max: argumentCeiling(9007199254740992)}}, `{"limit":9007199254740993}`, "limit"},
		{"the large ceiling itself", []MCPArgumentCondition{{Name: "limit", Max: argumentCeiling(9007199254740992)}}, `{"limit":9007199254740992}`, ""},
		{"a hair above the ceiling beyond float precision", []MCPArgumentCondition{limit}, `{"limit":100.00000000000000000000001}`, "limit"},
		{"a tie written with a long exponent", []MCPArgumentCondition{{Name: "limit", Max: argumentCeiling(0)}}, `{"limit":0e999999999}`, "limit"},
		{"zero under a ceiling of zero", []MCPArgumentCondition{{Name: "limit", Max: argumentCeiling(0)}}, `{"limit":0}`, ""},
		{"the argument beside a copy in another case", []MCPArgumentCondition{repo}, `{"repo":"acme/api","Repo":"acme/billing"}`, "repo"},
		{"a copy in another case first", []MCPArgumentCondition{repo}, `{"REPO":"acme/billing","repo":"acme/api"}`, "repo"},
		{"the argument twice, once with an escaped name", []MCPArgumentCondition{repo}, `{"repo":"acme/api","repo":"acme/billing"}`, "repo"},
		{"an escaped name alone is the name", []MCPArgumentCondition{repo}, `{"repo":"acme/api"}`, ""},
		{"both hold", []MCPArgumentCondition{repo, limit}, `{"repo":"acme/api","limit":10}`, ""},
		{"the second fails", []MCPArgumentCondition{repo, limit}, `{"repo":"acme/api","limit":1000}`, "limit"},
		{"the first fails", []MCPArgumentCondition{repo, limit}, `{"repo":"x","limit":10}`, "repo"},
	} {
		if got := MCPArgumentsAllowed(tc.conditions, json.RawMessage(tc.arguments)); got != tc.denied {
			t.Errorf("%s: denied %q, want %q", tc.name, got, tc.denied)
		}
	}
}

// Conditions are bounded, typed and never both kinds at once.
func TestValidateMCPArgumentConditions(t *testing.T) {
	many := make([]MCPArgumentCondition, MaxMCPArgumentConditions+1)
	for i := range many {
		many[i] = MCPArgumentCondition{Name: "a" + strings.Repeat("x", i), Max: argumentCeiling(1)}
	}
	values := make([]string, MaxMCPArgumentValues+1)
	for i := range values {
		values[i] = "v" + strings.Repeat("x", i)
	}
	nan := argumentCeiling(0)
	*nan = *nan / *nan
	for name, conditions := range map[string][]MCPArgumentCondition{
		"no name":             {{AllowedValues: []string{"a"}}},
		"a long name":         {{Name: strings.Repeat("n", MaxMCPArgumentNameBytes+1), AllowedValues: []string{"a"}}},
		"a control character": {{Name: "re\npo", AllowedValues: []string{"a"}}},
		"a name twice":        {{Name: "repo", AllowedValues: []string{"a"}}, {Name: "repo", Max: argumentCeiling(1)}},
		"neither kind":        {{Name: "repo"}},
		"both kinds":          {{Name: "repo", AllowedValues: []string{"a"}, Max: argumentCeiling(1)}},
		"an empty value":      {{Name: "repo", AllowedValues: []string{""}}},
		"a long value":        {{Name: "repo", AllowedValues: []string{strings.Repeat("v", MaxMCPArgumentValueBytes+1)}}},
		"a value twice":       {{Name: "repo", AllowedValues: []string{"a", "a"}}},
		"too many values":     {{Name: "repo", AllowedValues: values}},
		"too many conditions": many,
		"a ceiling of NaN":    {{Name: "limit", Max: nan}},
	} {
		if err := ValidateMCPArgumentConditions(conditions); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := ValidateMCPArgumentConditions(nil); err != nil {
		t.Fatal(err)
	}
	// A clone shares nothing with its source.
	source := []MCPArgumentCondition{{Name: "repo", AllowedValues: []string{"a"}}, {Name: "limit", Max: argumentCeiling(5)}}
	clone := CloneMCPArgumentConditions(source)
	clone[0].AllowedValues[0], *clone[1].Max = "b", 9
	if source[0].AllowedValues[0] != "a" || *source[1].Max != 5 || CloneMCPArgumentConditions(nil) != nil {
		t.Fatal("the clone shares its values with the source", source)
	}
	if err := ValidateMCPArgumentConditions(append(many[:MaxMCPArgumentConditions-1:MaxMCPArgumentConditions-1], MCPArgumentCondition{Name: "repo", AllowedValues: values[:MaxMCPArgumentValues]})); err != nil {
		t.Fatal(err)
	}
}
