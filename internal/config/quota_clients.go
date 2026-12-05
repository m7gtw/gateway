package config

import (
	"fmt"
	"strings"
)

// Budgets per AI coding tool (ai_tool_budgets).
//
// A quota policy with a clients list counts and refuses only the requests
// of the listed clients, as agent_recognition names them: a rule's name
// ("claude-code", "codex", "copilot") or, under
// agent_recognition.unknown_client: user_agent_product, the product token
// of an unrecognized User-Agent written "user-agent:<product>". Each listed
// client has its own counter under the policy's subject, so "team
// engineering, clients [claude-code]" is that team's Claude Code budget and
// never shares a counter with the team's own policy.
//
// The client is a label the caller asserts (a User-Agent can be forged), so
// a clients policy only narrows: a request that names another client, or
// none, leaves this policy and stays under every policy without a clients
// list (the team's, the member's). It never grants spend a policy without
// clients would refuse.

// QuotaClientSubject is the counter subject of every per-client counter.
// Its subject_id names the policy subject and the client, so two subjects
// or two clients never share a counter.
const QuotaClientSubject = "client"

// QuotaMaxPolicyClients bounds the clients list of one policy.
const QuotaMaxPolicyClients = 16

// QuotaClientUserAgentPrefix marks a client named by the product token of
// its User-Agent instead of by a recognition rule.
const QuotaClientUserAgentPrefix = "user-agent:"

// AIToolBudgetsFlag is the feature flag of clients policies.
const AIToolBudgetsFlag = "ai_tool_budgets"

// quotaClientSubjects are the policy subjects a clients list may narrow:
// the ones identified by the key and its financial attribution.
var quotaClientSubjects = map[string]bool{"key": true, "team": true, "user": true, "project": true, "organization": true, MembershipSubject: true, QuotaSubjectListSubject: true}

// ValidQuotaClient accepts a recognition rule name or the
// "user-agent:<product>" form.
func ValidQuotaClient(v string) bool {
	return validAgentName(strings.TrimPrefix(v, QuotaClientUserAgentPrefix))
}

// QuotaClientName is the client name a quota policy lists for a recognized
// request: the rule's name, or "user-agent:<product>" when only the
// User-Agent's product token names it.
func QuotaClientName(name string, userAgentProduct bool) string {
	if name == "" || !userAgentProduct {
		return name
	}
	return QuotaClientUserAgentPrefix + name
}

// QuotaClientCounterID is the counter subject_id of one client of p. A
// client name holds no "/", so the last segment is always the client.
func QuotaClientCounterID(p QuotaPolicy, client string) string {
	return p.Subject + ":" + p.SubjectID + "/" + client
}

// QuotaPolicyHasClient reports whether p lists the client.
func QuotaPolicyHasClient(p QuotaPolicy, client string) bool {
	if client == "" {
		return false
	}
	for _, c := range p.Clients {
		if c == client {
			return true
		}
	}
	return false
}

// validateQuotaClients checks the clients list of one policy.
func validateQuotaClients(p QuotaPolicy) error {
	if len(p.Clients) == 0 {
		return nil
	}
	if len(p.Clients) > QuotaMaxPolicyClients {
		return fmt.Errorf("quota policy %q: clients takes 1-%d client names", p.ID, QuotaMaxPolicyClients)
	}
	if !quotaClientSubjects[p.Subject] {
		return fmt.Errorf("quota policy %q: clients requires subject key, team, user, membership, project, organization or subjects", p.ID)
	}
	if p.Child != nil || len(p.BudgetFallbacks) > 0 || p.TemporaryBudgetIncrease != nil {
		return fmt.Errorf("quota policy %q: clients cannot be combined with a per-child template, budget_fallbacks or temporary_budget_increase", p.ID)
	}
	seen := map[string]bool{}
	for _, c := range p.Clients {
		if !ValidQuotaClient(c) || seen[c] {
			return fmt.Errorf("quota policy %q: clients must be unique client names (lowercase letters, digits, dots, underscores and dashes, at most 64) or user-agent:<product>", p.ID)
		}
		seen[c] = true
	}
	return nil
}

// ExpandQuotaClients replaces each clients policy by one policy per listed
// client, each with one client: the status then shows one row per counter.
// Other policies are returned unchanged.
func ExpandQuotaClients(policies []QuotaPolicy) []QuotaPolicy {
	expand := false
	for _, p := range policies {
		if len(p.Clients) > 1 {
			expand = true
			break
		}
	}
	if !expand {
		return policies
	}
	out := make([]QuotaPolicy, 0, len(policies))
	for _, p := range policies {
		if len(p.Clients) < 2 {
			out = append(out, p)
			continue
		}
		for _, c := range p.Clients {
			one := p
			one.Clients = []string{c}
			out = append(out, one)
		}
	}
	return out
}
