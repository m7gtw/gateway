package config

import (
	"encoding/json"
	"strings"
	"testing"
)

// The management_mcp policy: strict whole-object decoding, bounds, the
// allowlist and the write mode, and where each value comes from.
func TestManagementMCPPolicy(t *testing.T) {
	base := ManagementMCPConfig{}.Base()
	if base.Writes != ManagementMCPWritesOff || base.MaxResultBytes != 65536 || base.CallsPerMinute != 60 || base.ProposalTTLSeconds != 900 || strings.Join(base.Tools, ",") != "read,propose" {
		t.Fatalf("defaults: %+v", base)
	}
	if !base.Offers("list_keys") || base.Offers("propose_revoke_key") || base.Offers("drop_database") {
		t.Fatal("defaults offer reads only")
	}
	propose := base
	propose.Writes = ManagementMCPWritesPropose
	if !propose.Offers("propose_revoke_key") {
		t.Fatal("writes: propose offers the proposal tools")
	}
	narrow := propose
	narrow.Tools = []string{"whoami", "propose_create_team"}
	if !narrow.Offers("whoami") || narrow.Offers("list_keys") || !narrow.Offers("propose_create_team") || narrow.Offers("propose_revoke_key") {
		t.Fatal("an allowlist of names")
	}
	for name, raw := range map[string]string{
		"partial":   `{"writes":"propose"}`,
		"null":      `{"tools":null,"writes":"off","max_result_bytes":4096,"calls_per_minute":1,"proposal_ttl_seconds":60}`,
		"unknown":   `{"tools":[],"writes":"off","max_result_bytes":4096,"calls_per_minute":1,"proposal_ttl_seconds":60,"extra":1}`,
		"wrongtype": `{"tools":"read","writes":"off","max_result_bytes":4096,"calls_per_minute":1,"proposal_ttl_seconds":60}`,
	} {
		var p ManagementMCPPolicy
		if json.Unmarshal([]byte(raw), &p) == nil {
			t.Fatalf("%s decoded", name)
		}
	}
	for name, p := range map[string]ManagementMCPPolicy{
		"writes":    {Tools: []string{}, Writes: "always", MaxResultBytes: 4096, CallsPerMinute: 1, ProposalTTLSeconds: 60},
		"small":     {Tools: []string{}, Writes: "off", MaxResultBytes: 4095, CallsPerMinute: 1, ProposalTTLSeconds: 60},
		"calls":     {Tools: []string{}, Writes: "off", MaxResultBytes: 4096, CallsPerMinute: 0, ProposalTTLSeconds: 60},
		"ttl":       {Tools: []string{}, Writes: "off", MaxResultBytes: 4096, CallsPerMinute: 1, ProposalTTLSeconds: 86401},
		"tool":      {Tools: []string{"set_flag"}, Writes: "off", MaxResultBytes: 4096, CallsPerMinute: 1, ProposalTTLSeconds: 60},
		"duplicate": {Tools: []string{"read", "read"}, Writes: "off", MaxResultBytes: 4096, CallsPerMinute: 1, ProposalTTLSeconds: 60},
		"nil":       {Writes: "off", MaxResultBytes: 4096, CallsPerMinute: 1, ProposalTTLSeconds: 60},
	} {
		if p.Validate() == nil {
			t.Fatalf("%s validated", name)
		}
	}
	yaml := ManagementMCPConfig{Writes: "propose", CallsPerMinute: 10}
	if s := yaml.Sources(); s["writes"] != "yaml" || s["tools"] != "default" || s["calls_per_minute"] != "yaml" {
		t.Fatalf("sources: %+v", s)
	}
	over, err := yaml.WithPolicy(&ManagementMCPPolicy{Tools: []string{"read"}, Writes: "off", MaxResultBytes: 4096, CallsPerMinute: 1, ProposalTTLSeconds: 60})
	if err != nil || over.Effective().Writes != "off" || over.Sources()["tools"] != "console" || over.Base().Writes != "propose" {
		t.Fatal(over.Effective(), err)
	}
	if back, _ := over.WithPolicy(nil); back.Override() != nil || back.Effective().Writes != "propose" {
		t.Fatal("revert")
	}
	if (ManagementMCPConfig{MaxResultBytes: 1}).Validate() == nil || (ManagementMCPConfig{Tools: []string{"nope"}}).Validate() == nil {
		t.Fatal("the YAML block is validated with the flag off too")
	}
}

// The flag needs the ingress and named users, and keeps every upstream off
// the reserved server ID.
func TestManagementMCPRequiresAndReserves(t *testing.T) {
	c := &Config{Features: map[string]bool{"management_mcp": true}}
	if err := c.validateManagementMCP(); err == nil || !strings.Contains(err.Error(), "requires") {
		t.Fatal(err)
	}
	for _, f := range []string{"mcp_ingress", "console_users", "identity_ownership"} {
		c.Features[f] = true
	}
	if err := c.validateManagementMCP(); err != nil {
		t.Fatal(err)
	}
	c.MCPExecution.Servers = []MCPExecutionServer{{ID: GatewayMCPServerID}}
	if err := c.validateGatewayServerID(); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatal(err)
	}
	c.Features["management_mcp"] = false
	if err := c.validateGatewayServerID(); err != nil {
		t.Fatal("the ID is free while the flag is off:", err)
	}
	// artifacts serves the same server: the ID is reserved again.
	c.Features["artifacts"] = true
	if err := c.validateGatewayServerID(); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatal("artifacts left the ID free:", err)
	}
	if len(ManagementMCPToolNames()) != 19 || ManagementMCPToolGroup("propose_set_budget") != ManagementMCPGroupPropose || ManagementMCPToolGroup("whoami") != ManagementMCPGroupRead {
		t.Fatal("the catalog")
	}
}
