package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"os"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func quotaReleaseSpec(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err = yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	return spec
}

// The administrative cookie is a different trust boundary from an inference
// bearer key. Generated clients must receive the same contract as the handlers.
func TestQuotaReleaseReviewAdministrativeSecurityContract(t *testing.T) {
	spec := quotaReleaseSpec(t)
	count := 0
	for path, raw := range spec["paths"].(map[string]any) {
		if !strings.HasPrefix(path, "/api/v1/admin/quota-") {
			continue
		}
		for method, item := range raw.(map[string]any) {
			if method != "get" && method != "post" && method != "put" && method != "delete" {
				continue
			}
			count++
			op := item.(map[string]any)
			grants, ok := op["security"].([]any)
			if !ok || len(grants) != 1 {
				t.Errorf("%s %s inherits inference bearer security", method, path)
				continue
			}
			if _, ok := grants[0].(map[string]any)["adminSession"]; !ok {
				t.Errorf("%s %s lacks adminSession", method, path)
			}
			if method == "get" {
				continue
			}
			csrf := false
			params, _ := op["parameters"].([]any)
			for _, param := range params {
				if param.(map[string]any)["$ref"] == "#/components/parameters/CSRFToken" {
					csrf = true
				}
			}
			if !csrf {
				t.Errorf("%s %s omits its required CSRF header", method, path)
			}
		}
	}
	if count < 20 {
		t.Fatalf("unexpectedly incomplete quota route inventory: %d", count)
	}
}

func quotaReleaseCheckValue(t *testing.T, all, schema map[string]any, value any, location string) {
	t.Helper()
	if ref, ok := schema["$ref"].(string); ok {
		schema = all[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
	}
	if kind, ok := schema["type"].(string); ok {
		valid := true
		switch kind {
		case "object":
			_, valid = value.(map[string]any)
		case "string":
			_, valid = value.(string)
		case "boolean":
			_, valid = value.(bool)
		case "array":
			_, valid = value.([]any)
		case "integer":
			n, ok := value.(float64)
			valid = ok && n == float64(int64(n))
		}
		if !valid {
			t.Fatalf("%s: %T contradicts schema %s", location, value, kind)
		}
	}
	if values, ok := schema["enum"].([]any); ok {
		found := false
		for _, candidate := range values {
			if candidate == value {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: %v absent from schema enum", location, value)
		}
	}
	if pattern, ok := schema["pattern"].(string); ok {
		if text, ok := value.(string); ok && !regexp.MustCompile(pattern).MatchString(text) {
			t.Errorf("%s: %q rejected by contract pattern", location, text)
		}
	}
	if entries, ok := value.([]any); ok {
		if minimum, ok := schema["minItems"].(int); ok && len(entries) < minimum {
			t.Errorf("%s: array shorter than contract", location)
		}
		if maximum, ok := schema["maxItems"].(int); ok && len(entries) > maximum {
			t.Errorf("%s: array longer than contract", location)
		}
		if child, ok := schema["items"].(map[string]any); ok {
			for _, entry := range entries {
				quotaReleaseCheckValue(t, all, child, entry, location+"[]")
			}
		}
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return
	}
	if required, ok := schema["required"].([]any); ok {
		for _, key := range required {
			if _, exists := obj[key.(string)]; !exists {
				t.Errorf("%s: missing required %s", location, key)
			}
		}
	}
	props, _ := schema["properties"].(map[string]any)
	for key, field := range obj {
		if child, ok := props[key].(map[string]any); ok {
			quotaReleaseCheckValue(t, all, child, field, location+"."+key)
			continue
		}
		if additional, ok := schema["additionalProperties"].(map[string]any); ok {
			quotaReleaseCheckValue(t, all, additional, field, location+"."+key)
		}
		if schema["additionalProperties"] == false {
			t.Errorf("%s: actual DTO field %s is undeclared", location, key)
		}
	}
}

// Marshal real Go DTOs so adding version/boolean attribution fields cannot be
// hidden by fixtures containing strings only. Cases also prove accepted policy
// dimensions and SQL report totals are representable in the public contract.
func TestQuotaReleaseReviewRealDTOShapes(t *testing.T) {
	spec := quotaReleaseSpec(t)
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)
	for _, subject := range []string{"key", "team", "model", "user", "project", "organization"} {
		policy := config.QuotaPolicy{ID: "review_policy", Subject: subject, SubjectID: "review_subject", TPM: 1}
		if subject == "project" {
			policy.SubjectID = "review_team/review_subject"
		}
		if err := config.ValidateQuotaConfig(config.QuotaConfig{Policies: []config.QuotaPolicy{policy}}); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(policy)
		var value any
		_ = json.Unmarshal(raw, &value)
		quotaReleaseCheckValue(t, schemas, schemas["QuotaPolicy"].(map[string]any), value, "policy")
	}
	attr := store.QuotaAttribution{KeyID: "key_review", UserID: "usr_review", Version: 2, Disabled: false}
	raw, _ := json.Marshal(store.QuotaReservation{Attribution: &attr})
	var reservation map[string]any
	_ = json.Unmarshal(raw, &reservation)
	ledger := schemas["QuotaLedger"].(map[string]any)["properties"].(map[string]any)["items"].(map[string]any)["items"].(map[string]any)
	attribution := ledger["properties"].(map[string]any)["attribution"].(map[string]any)
	quotaReleaseCheckValue(t, schemas, attribution, reservation["attribution"], "ledger.attribution")
	report := schemas["QuotaFinanceReport"].(map[string]any)["properties"].(map[string]any)
	for _, key := range []string{"charges_usd", "credits_usd", "taxes_usd", "adjustments_usd", "net_usd", "linked_estimated_usd"} {
		quotaReleaseCheckValue(t, schemas, report[key].(map[string]any), "1000000000.000000000001", "report."+key)
	}
}

// The evidence names the observed revision, while the rate keeps the requested
// upstream identity. The schema must represent both real DTOs independently.
func TestQuotaReleaseReviewApprovedResponseRevisionDTO(t *testing.T) {
	spec := quotaReleaseSpec(t)
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)
	rate := config.QuotaRate{ProviderID: "review", Model: "review-model", Connection: strings.Repeat("a", 64), Revision: "review_v2", InputUSDPerMillion: "1", OutputUSDPerMillion: "2", ResponseModels: []string{"review-model-2026-10-24"}}
	if err := config.ValidateQuotaConfig(config.QuotaConfig{Rates: []config.QuotaRate{rate}}); err != nil {
		t.Fatal(err)
	}
	proof := store.QuotaMeasurement{ID: strings.Repeat("b", 32), ProviderID: rate.ProviderID, UpstreamModel: rate.Model, Connection: rate.Connection, ResponseModel: rate.ResponseModels[0], InputTokens: 2, OutputTokens: 1}
	for name, value := range map[string]any{"QuotaRate": rate, "QuotaMeasurement": proof} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var actual any
		if err = json.Unmarshal(raw, &actual); err != nil {
			t.Fatal(err)
		}
		quotaReleaseCheckValue(t, schemas, schemas[name].(map[string]any), actual, name)
	}
	definition := schemas["QuotaRate"].(map[string]any)["properties"].(map[string]any)["response_models"].(map[string]any)
	if definition["minItems"] != 0 || definition["maxItems"] != 8 || definition["uniqueItems"] != true {
		t.Fatal("response approval bounds missing from contract")
	}
	pattern := regexp.MustCompile(definition["items"].(map[string]any)["pattern"].(string))
	for _, id := range []string{"*", "model-*", "model?", " model", "model name", "model\n", "模型"} {
		if pattern.MatchString(id) {
			t.Errorf("schema admits nonliteral response model %q", id)
		}
	}
}
