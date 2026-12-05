package gateway

import (
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
)

// Budgets per AI coding tool (ai_tool_budgets): the client name the
// quota admission matches clients policies against and the usage event
// records.

// requestClient names the request's client as agent recognition does: the
// rule that matched, or "user-agent:<product>" under
// agent_recognition.unknown_client: user_agent_product. Empty with the flag
// off, for traffic that is not a caller's own (a judge, a helper, a replay,
// a Playground call) and when nothing names a client.
//
// The run agent recognition already read wins, so the budget and the Agent
// runs screen name the same client. Before that run is read (the quota
// precheck) and on routes that read no run, the rules are matched on the
// headers alone; a rule that names its client only by system prompt text
// needs the run.
//
// The name is a label the caller asserts. It only selects clients policies,
// which add a ceiling; it never lifts one.
func requestClient(c *config.Config, r *http.Request, u *usageState) string {
	if c == nil || u == nil || r == nil || !c.Features[config.AIToolBudgetsFlag] || !agentRecognitionOn(c) {
		return ""
	}
	if u.agentRun != nil {
		return config.QuotaClientName(u.agentRun.client, u.agentRun.clientBasis == "user_agent_product")
	}
	if u.keyID == "" || requestOrigin(r, u) != "app" {
		return ""
	}
	if rule, _ := matchAgentRule(c.AgentRecognition.Rules(), r.Header, func() string { return "" }); rule != nil {
		return rule.Name
	}
	if c.AgentRecognition.UnknownClientMode() != config.AgentUnknownClientUserAgent {
		return ""
	}
	return config.QuotaClientName(userAgentProduct(r.Header.Get("User-Agent")), true)
}
