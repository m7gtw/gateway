package config

import (
	"strings"
	"testing"
	"time"
)

var connectorFrom = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
var connectorTo = time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)

// Synthetic pages shaped like the published reports (field names and
// formats captured from the real APIs, amounts invented).
const anthropicPage = `{"data":[{"starting_at":"2026-11-01T00:00:00Z","ending_at":"2026-11-02T00:00:00Z","results":[{"currency":"USD","amount":"123.456789","workspace_id":null,"description":"Claude Sonnet Usage - Input Tokens","cost_type":"tokens","context_window":"0-200k","model":"claude-sonnet","service_tier":"standard","token_type":"uncached_input_tokens","inference_geo":"not_available","speed":"standard"}]},{"starting_at":"2026-11-02T00:00:00Z","ending_at":"2026-11-03T00:00:00Z","results":[]}],"has_more":false,"next_page":null}`

const openAIPage = `{"object":"page","data":[{"object":"bucket","start_time":1793491200,"end_time":1793577600,"start_time_iso":"2026-11-01T00:00:00+00:00","end_time_iso":"2026-11-02T00:00:00+00:00","results":[{"object":"organization.costs.result","amount":{"value":0.01234500000000000000000000000000000000,"currency":"usd"},"line_item":"gpt-mini, input","project_id":null,"quantity":1234.0,"quantity_unit":"tokens"},{"object":"organization.costs.result","amount":{"value":0E-1234,"currency":"usd"},"line_item":"gpt-mini, cached input","project_id":null,"quantity":0.0,"quantity_unit":"tokens"}]}],"has_more":false,"next_page":null}`

func TestConnectorPagesParseExactAmountsAndStableKeys(t *testing.T) {
	rows, next, more, err := ParseConnectorPage(BillingSourceAnthropicCostReport, []byte(anthropicPage), connectorFrom, connectorTo)
	if err != nil || more || next != "" || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	// Anthropic amounts are cents: 123.456789 cents is 1.23456789 USD.
	if rows[0].AmountUnits != 1_234_567_890_000 || rows[0].Model != "claude-sonnet" {
		t.Fatal(rows[0])
	}
	revised := strings.Replace(anthropicPage, `"123.456789"`, `"200"`, 1)
	again, _, _, err := ParseConnectorPage(BillingSourceAnthropicCostReport, []byte(revised), connectorFrom, connectorTo)
	if err != nil || again[0].Key != rows[0].Key || again[0].AmountUnits != 2_000_000_000_000 {
		t.Fatal("a revised amount must keep the row identity", err)
	}
	other := strings.Replace(anthropicPage, `"uncached_input_tokens"`, `"output_tokens"`, 1)
	moved, _, _, _ := ParseConnectorPage(BillingSourceAnthropicCostReport, []byte(other), connectorFrom, connectorTo)
	if moved[0].Key == rows[0].Key {
		t.Fatal("a different token type is a different row")
	}
	// OpenAI reports long decimal strings and zero with a large exponent;
	// both are exact at 1e-12 USD.
	rows, _, _, err = ParseConnectorPage(BillingSourceOpenAICosts, []byte(openAIPage), connectorFrom, connectorTo)
	if err != nil || len(rows) != 2 || rows[0].AmountUnits != 12_345_000_000 || rows[1].AmountUnits != 0 {
		t.Fatal(rows, err)
	}
	requantified := strings.Replace(openAIPage, `"quantity":1234.0`, `"quantity":2000.0`, 1)
	q, _, _, _ := ParseConnectorPage(BillingSourceOpenAICosts, []byte(requantified), connectorFrom, connectorTo)
	if q[0].Key != rows[0].Key {
		t.Fatal("the quantity is a measurement, not identity")
	}
}

func TestConnectorPagesRefuseWhatTheyCannotProve(t *testing.T) {
	for name, page := range map[string]string{
		"inexact amount":    strings.Replace(openAIPage, `0.01234500000000000000000000000000000000`, `0.0123450000000001`, 1),
		"currency":          strings.Replace(anthropicPage, `"currency":"USD"`, `"currency":"EUR"`, 1),
		"missing amount":    strings.Replace(anthropicPage, `"amount":"123.456789",`, ``, 1),
		"bucket outside":    strings.Replace(anthropicPage, `2026-11-02T00:00:00Z","ending_at":"2026-11-03T00:00:00Z"`, `2026-11-02T00:00:00Z","ending_at":"2026-11-04T00:00:00Z"`, 1),
		"duplicate field":   strings.Replace(anthropicPage, `"currency":"USD",`, `"currency":"USD","Currency":"USD",`, 1),
		"has_more no next":  strings.Replace(anthropicPage, `"has_more":false`, `"has_more":true`, 1),
		"missing has_more":  strings.Replace(anthropicPage, `"has_more":false,`, ``, 1),
		"openai object":     strings.Replace(openAIPage, `"object":"page"`, `"object":"list"`, 1),
		"openai bucket":     strings.Replace(openAIPage, `"object":"bucket"`, `"object":"x"`, 1),
		"trailing data":     anthropicPage + "{}",
		"non-zero exponent": strings.Replace(openAIPage, `0E-1234`, `1E-1234`, 1),
	} {
		source := BillingSourceAnthropicCostReport
		if strings.Contains(page, `"object":`) && strings.Contains(page, "organization.costs") {
			source = BillingSourceOpenAICosts
		}
		if _, _, _, err := ParseConnectorPage(source, []byte(page), connectorFrom, connectorTo); err == nil {
			t.Fatal("accepted", name)
		}
	}
}

func TestBillingConnectorValidation(t *testing.T) {
	providers := []Provider{{ID: "anthropic"}, {ID: "a"}}
	ok := BillingConnector{ID: "anthropic-org", Source: BillingSourceAnthropicCostReport, AdminKeyEnv: "ANTHROPIC_ADMIN_KEY", ProviderID: "anthropic", AccountID: "org-main"}
	if err := ValidateBillingConnectors([]BillingConnector{ok}, providers); err != nil {
		t.Fatal(err)
	}
	if ok.EffectiveFinalizationHours() != 48 || ok.EffectiveMaxDays() != 31 || ok.ImportSource() != "anthropic_cost_connector" {
		t.Fatal("defaults")
	}
	for name, mutate := range map[string]func(*BillingConnector){
		"source":       func(c *BillingConnector) { c.Source = "copilot" },
		"secret value": func(c *BillingConnector) { c.AdminKeyEnv = "sk-ant-admin01-abc def" },
		"provider":     func(c *BillingConnector) { c.ProviderID = "missing" },
		"short id":     func(c *BillingConnector) { c.ProviderID = "a" },
		"account":      func(c *BillingConnector) { c.AccountID = "" },
		"finalization": func(c *BillingConnector) { c.FinalizationHours = 721 },
		"max days":     func(c *BillingConnector) { c.MaxDays = 93 },
		"id":           func(c *BillingConnector) { c.ID = "Bad ID" },
	} {
		c := ok
		mutate(&c)
		if ValidateBillingConnectors([]BillingConnector{c}, providers) == nil {
			t.Fatal("accepted", name)
		}
	}
	providers = append(providers, Provider{ID: "anthropic-b"})
	if ValidateBillingConnectors([]BillingConnector{ok, {ID: "second", Source: ok.Source, AdminKeyEnv: "OTHER", ProviderID: "anthropic-b", AccountID: "org-main"}}, providers) == nil {
		t.Fatal("two connectors on the same source and account would double count")
	}
	if ValidateBillingConnectors([]BillingConnector{ok, {ID: "second", Source: ok.Source, AdminKeyEnv: "OTHER", ProviderID: "anthropic", AccountID: "org-two"}}, providers) == nil {
		t.Fatal("two connectors for one provider would make partial days look complete")
	}
	if ValidateBillingConnectors([]BillingConnector{ok, {ID: "second", Source: ok.Source, AdminKeyEnv: ok.AdminKeyEnv, ProviderID: "anthropic-b", AccountID: "org-two"}}, providers) == nil {
		t.Fatal("one credential under two labels would import one organization twice")
	}
	rows := []ConnectorCostRow{{Key: strings.Repeat("a", 64)}, {Key: strings.Repeat("a", 64)}}
	if _, err := ConnectorRowsDistinct(rows); err == nil {
		t.Fatal("a repeated row must be refused, never summed")
	}
}
