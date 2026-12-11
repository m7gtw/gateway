package config

import (
	"strings"
	"testing"
)

// A per-call rate prices one call (a million unit millionths) at unit_usd,
// a zero rate included, and names the model and variants its unit
// documents; it never prices tokens.
func TestQuotaPerCallUnits(t *testing.T) {
	connection := strings.Repeat("a", 64)
	valid := []QuotaRate{
		{ProviderID: "echo", Model: "agent", Unit: QuotaUnitAgentCall, Variant: AgentProtocolA2A, UnitUSD: "0.25"},
		{ProviderID: "runner", Model: "agent", Unit: QuotaUnitAgentCall, Variant: AgentProtocolAGUI, UnitUSD: "0"},
		{ProviderID: "tools", Model: "github.create_issue", Unit: QuotaUnitToolCall, Variant: "mcp", UnitUSD: "10000"},
		{ProviderID: "openai", Model: "gpt-4o-mini-2024-07-18", Unit: QuotaUnitFineTuningJob, Variant: "dpo", UnitUSD: "25"},
		{ProviderID: "openai", Model: "container", Unit: QuotaUnitContainer, Variant: "64g", UnitUSD: "0.000001"},
	}
	for _, rate := range valid {
		rate.Connection, rate.Revision = connection, "calls-v1"
		if err := ValidateQuotaConfig(QuotaConfig{Rates: []QuotaRate{rate}}); err != nil {
			t.Fatal(rate.Unit, rate.Variant, err)
		}
		want, _ := QuotaDecimalUnits(rate.UnitUSD)
		if got, err := QuotaRateCost(rate, 0, 0, rate.Unit, QuotaCallMeasurement); err != nil || got != want {
			t.Fatal("one call", rate.Unit, got, want, err)
		}
		if got, err := QuotaRateCost(rate, 0, 0, rate.Unit, 0); err != nil || got != 0 {
			t.Fatal("a known zero", rate.Unit, got, err)
		}
		if _, err := QuotaRateCost(rate, 1, 0, rate.Unit, QuotaCallMeasurement); err == nil {
			t.Fatal("a call measured in tokens", rate.Unit)
		}
	}
	for name, bad := range map[string]QuotaRate{
		"agent model":         {Model: "echo", Unit: QuotaUnitAgentCall, Variant: AgentProtocolA2A, UnitUSD: "1"},
		"agent protocol":      {Model: "agent", Unit: QuotaUnitAgentCall, Variant: "grpc", UnitUSD: "1"},
		"tool variant":        {Model: "lookup", Unit: QuotaUnitToolCall, Variant: "a2a", UnitUSD: "1"},
		"fine-tuning method":  {Model: "base", Unit: QuotaUnitFineTuningJob, Variant: "distill", UnitUSD: "1"},
		"container model":     {Model: "gpt-4o", Unit: QuotaUnitContainer, Variant: "1g", UnitUSD: "1"},
		"container memory":    {Model: "container", Unit: QuotaUnitContainer, Variant: "2g", UnitUSD: "1"},
		"token price":         {Model: "agent", Unit: QuotaUnitAgentCall, Variant: AgentProtocolA2A, UnitUSD: "1", InputUSDPerMillion: "1"},
		"price above bound":   {Model: "agent", Unit: QuotaUnitAgentCall, Variant: AgentProtocolA2A, UnitUSD: "10000.000001"},
		"price over decimals": {Model: "agent", Unit: QuotaUnitAgentCall, Variant: AgentProtocolA2A, UnitUSD: "0.0000001"},
		"no price":            {Model: "agent", Unit: QuotaUnitAgentCall, Variant: AgentProtocolA2A},
	} {
		bad.ProviderID, bad.Connection, bad.Revision = "echo", connection, "calls-v1"
		if err := ValidateQuotaConfig(QuotaConfig{Rates: []QuotaRate{bad}}); err == nil {
			t.Fatal(name, "accepted")
		}
	}
	// An agent's or a server's endpoint decides its fingerprint, as a
	// provider's does: moving it voids the approval.
	a := Agent{ID: "echo", URL: "https://agents.example/a2a"}
	moved := a
	moved.URL = "https://elsewhere.example/a2a"
	other := a
	other.Protocol = AgentProtocolAGUI
	if QuotaAgentConnection(a) == QuotaAgentConnection(moved) || QuotaAgentConnection(a) == QuotaAgentConnection(other) || !quotaConnection.MatchString(QuotaAgentConnection(a)) {
		t.Fatal("agent fingerprint")
	}
	server := MCPExecutionServer{ID: "tools", EndpointURL: "https://tools.example/mcp"}
	api := server
	api.Kind = "openapi"
	if QuotaToolConnection(server) == QuotaToolConnection(api) || QuotaToolConnection(server) == QuotaAgentConnection(Agent{URL: server.EndpointURL}) || !quotaConnection.MatchString(QuotaToolConnection(server)) {
		t.Fatal("tool fingerprint")
	}
}

func TestQuotaUnitsExactPhysicalMeasurementAndLegacyBoundaries(t *testing.T) {
	rate := QuotaRate{Unit: "audio_second", Variant: "whisper_duration", UnitUSD: "0.0001"}
	for _, item := range []struct{ count, want int64 }{{1000000, 100000000}, {500000, 50000000}, {333333, 33333300}, {0, 0}} {
		got, err := QuotaRateCost(rate, 0, 0, rate.Unit, item.count)
		if err != nil || got != item.want {
			t.Fatal(got, err, item)
		}
	}
	for _, bad := range []struct {
		unit                 string
		input, output, count int64
	}{{"", 0, 0, 1000000}, {"image", 0, 0, 1000000}, {"audio_second", 1, 0, 1000000}, {"audio_second", 0, 0, -1}, {"audio_second", 0, 0, 1000000000001}} {
		if _, err := QuotaRateCost(rate, bad.input, bad.output, bad.unit, bad.count); err == nil {
			t.Fatal("mixed billing unit accepted", bad)
		}
	}
	if _, err := QuotaCost(rate, 2, 1); err == nil {
		t.Fatal("media rate priced as text tokens")
	}
	rate.UnitUSD = "0.0000001"
	if err := ValidateQuotaRateUnit(rate); err == nil {
		t.Fatal("excess decimal accepted")
	}
	rate.UnitUSD = "1"
	rate.InputUSDPerMillion = "1"
	if err := ValidateQuotaRateUnit(rate); err == nil {
		t.Fatal("double price dimension accepted")
	}
}
