package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"net/http/httptest"
	"strings"
	"testing"
)

func reviewPrompt() config.PromptDefinition {
	return config.PromptDefinition{ID: "review-template", Team: "synthetic-team", Name: "Synthetic only", SchemaProfile: config.PromptSchemaProfile, Messages: []config.PromptMessage{{Role: "user", Content: `Hello {{name}}; literal \{{not_a_variable}}`}}, Variables: map[string]config.PromptVariable{"name": {Required: true, MaxLength: 8192}}}
}
func TestPromptReviewVariableContentIsLiteralSinglePass(t *testing.T) {
	p := reviewPrompt()
	value := `{{env "SHOULD_NOT_READ"}} {{name}} $(synthetic) <script>not executable</script>`
	out, err := renderPromptVariables(p, map[string]string{"name": value})
	if err != nil || len(out) != 1 || out[0].Content != "Hello "+value+"; literal {{not_a_variable}}" {
		t.Fatalf("variable was interpreted or escaped incorrectly: output=%v error=%v", out, err)
	}
	for _, bad := range []string{`{{name.foo}}`, `{{env "SECRET"}}`, `{{name`, `{{}}`} {
		invalid := reviewPrompt()
		invalid.Messages[0].Content = bad
		if config.ValidatePrompt(invalid) == nil {
			t.Fatal("non-profile template accepted")
		}
	}
}
func TestPromptReviewUnicodeBoundsAndAmplificationFailClosed(t *testing.T) {
	p := reviewPrompt()
	p.Messages[0].Content = "{{name}}"
	p.Variables["name"] = config.PromptVariable{Required: true, MinLength: 2, MaxLength: 2}
	if _, err := renderPromptVariables(p, map[string]string{"name": "😀😀"}); err != nil {
		t.Fatal("length counts bytes instead of Unicode points", err)
	}
	for _, bad := range []string{"😀", "😀😀😀", "x\x00", "x\x7f", string([]byte{'x', 255})} {
		if _, err := renderPromptVariables(p, map[string]string{"name": bad}); err == nil {
			t.Fatal("invalid variable value accepted")
		}
	}
	large := reviewPrompt()
	large.Messages[0].Content = strings.Repeat("{{name}}", 1000)
	if err := config.ValidatePrompt(large); err != nil {
		t.Fatal("amplification fixture is not valid", err)
	}
	if out, err := renderPromptVariables(large, map[string]string{"name": strings.Repeat("x", 8192)}); err == nil || out != nil {
		t.Fatal("render amplification escaped total byte budget")
	}
}
func TestPromptReviewFingerprintAndSchemaAreUnambiguous(t *testing.T) {
	p := reviewPrompt()
	a, err := config.PromptFingerprint(p)
	if err != nil {
		t.Fatal(err)
	}
	clone := p
	clone.Variables = map[string]config.PromptVariable{"name": p.Variables["name"]}
	b, err := config.PromptFingerprint(clone)
	if err != nil || a != b {
		t.Fatal("equivalent definitions changed fingerprint")
	}
	clone.Team = "foreign-team"
	changed, err := config.PromptFingerprint(clone)
	if err != nil || a == changed {
		t.Fatal("owner identity is not bound to fingerprint")
	}
	p.Disabled = true
	if _, err := renderPromptVariables(p, map[string]string{"name": "synthetic"}); err == nil {
		t.Fatal("disabled template rendered")
	}
	p = reviewPrompt()
	p.SchemaProfile = "unreviewed_generic_schema"
	if config.ValidatePrompt(p) == nil {
		t.Fatal("unknown schema profile accepted")
	}
	p = reviewPrompt()
	p.Variables["unused"] = config.PromptVariable{MaxLength: 5}
	if config.ValidatePrompt(p) == nil {
		t.Fatal("unused schema variable silently accepted")
	}
}

func TestPromptReviewRenderInputDoesNotCoerceNullToString(t *testing.T) {
	var input struct {
		Variables map[string]string `json:"variables"`
	}
	request := httptest.NewRequest("POST", "/api/v1/admin/prompts/synthetic/render", strings.NewReader(`{"variables":{"name":null}}`))
	response := httptest.NewRecorder()
	if decodePromptInput(response, request, &input) {
		t.Fatal("flat string variable contract accepted null by coercing it into empty string")
	}
}
