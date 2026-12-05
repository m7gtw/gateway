package gateway

import (
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestRepeatsMember(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"a":1,"b":{"a":2},"c":[{"a":1},{"a":2}]}`: false,
		`{"a":1,"a":2}`: true,
		`{"a":1e400,"b":[-1e400, {"n":1e999999}]}`:            false,
		`{"a":1e400,"A":-1e400}`:                              true,
		`{"m":[{"role":"user","content":"x","content":"y"}]}`: true,
		`{"m":[[{"k":1}],{"k":1,"K":2}]}`:                     true,
		// encoding/json matches names case-insensitively, the Kelvin sign
		// included: a guardrail could read either.
		"{\"kind\":1,\"Kind\":2}":   true,
		`{"x":"{\"a\":1,\"a\":2}"}`: false,
		`{"a\u0062":1,"ab":2}`:      true,
		`[1,{"a":[]},{"a":{}}]`:     false,
		`"text"`:                    false,
		`{"a":`:                     true,
	} {
		if got := repeatsMember([]byte(raw)); got != want {
			t.Fatalf("%s: repeats %v, want %v", raw, got, want)
		}
	}
}

// A body with a repeated member is refused only where the gateway reads it
// to decide something: an input guardrail or a budget/TPM policy. Without
// either it goes out as before.
func TestRepeatedMembersRefusedWhereTheGatewayDecides(t *testing.T) {
	const raw = `{"model":"public","messages":[{"role":"user","content":"a","content":"b"}]}`
	for _, tc := range []struct {
		name   string
		setup  func(*config.Config)
		status int
	}{
		{"no guardrail or quota", func(*config.Config) {}, 200},
		{"input guardrail", func(c *config.Config) {
			c.Features["guardrails"] = true
			c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}}}
		}, 400},
		{"guardrail for another alias", func(c *config.Config) {
			c.Features["guardrails"] = true
			c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Models: []string{"other"}}}
		}, 200},
		{"output guardrail only", func(c *config.Config) {
			c.Features["guardrails"] = true
			c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}}
		}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rec bodyRecorder
			s := fixture(t, rec.server(t, 200))
			samePublicModel(s)
			tc.setup(s.config.Load())
			got := call(s, "POST", "/v1/chat/completions", testToken, raw)
			if got.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", got.Code, tc.status, got.Body.String())
			}
			if tc.status == 400 && (rec.n != 0 || !strings.Contains(got.Body.String(), "repeats a member name")) {
				t.Fatalf("refused body: provider calls %d, %s", rec.n, got.Body.String())
			}
		})
	}
}

// Scanning keys must not narrow the JSON number grammar. An unrelated
// numeric member can exceed float64 without changing what a guardrail
// reads or the upstream receives.
func TestRepeatedMembersGuardrailAcceptsLargeJSONNumbers(t *testing.T) {
	var rec bodyRecorder
	s := fixture(t, rec.server(t, 200))
	samePublicModel(s)
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}}}
	raw := `{"model":"public","messages":[{"role":"user","content":"safe"}],"metadata":{"n":1e400,"m":-1e400}}`
	got := call(s, "POST", "/v1/chat/completions", testToken, raw)
	if got.Code != 200 || string(rec.body()) != raw {
		t.Fatalf("valid large JSON number: status %d, upstream %q", got.Code, rec.body())
	}
}

// Optional byte preservation must not disable inspection of the original
// input. Re-encoding a top-level map still retains nested RawMessages.
func TestRepeatedMembersGuardrailRejectsWithPreservationDisabled(t *testing.T) {
	var rec bodyRecorder
	s := fixture(t, rec.server(t, 200))
	s.config.Load().Models[0].Targets[0].Model = "public"
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}}}
	raw := `{"model":"public","messages":[{"role":"user","content":"uninspected@example.com","content":"safe"}]}`
	got := call(s, "POST", "/v1/chat/completions", testToken, raw)
	if got.Code != 400 || rec.n != 0 || !strings.Contains(got.Body.String(), "repeats a member name") {
		t.Fatalf("default legacy serialization bypassed duplicate guard: status %d, calls %d", got.Code, rec.n)
	}
}
