package config

import (
	"strings"
	"testing"
	"time"
)

var usageDay = time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)

// Fixture in the published Claude Code usage report shape (the report's
// documented fields; no real organization's records).
const claudeCodePage = `{"data":[{"date":"2026-11-13T00:00:00Z","actor":{"type":"user_actor","email_address":"dev@example.test"},"organization_id":"org","customer_type":"api","terminal_type":"vscode","core_metrics":{"num_sessions":3,"lines_of_code":{"added":10,"removed":2},"commits_by_claude_code":1,"pull_requests_by_claude_code":0},"tool_actions":{},"model_breakdown":[{"model":"claude-sonnet","tokens":{"input":100,"output":50,"cache_read":400,"cache_creation":20},"estimated_cost":{"currency":"USD","amount":12.5}},{"model":"claude-haiku","tokens":{"input":10,"output":5,"cache_read":0,"cache_creation":0},"estimated_cost":{"currency":"USD","amount":0.25}}]},{"date":"2026-11-13T00:00:00Z","actor":{"type":"api_actor","api_key_name":"ci-bot"},"organization_id":"org","customer_type":"api","terminal_type":"cli","core_metrics":{"num_sessions":1},"model_breakdown":[{"model":"claude-sonnet","tokens":{"input":7,"output":3,"cache_read":0,"cache_creation":0}}]}],"has_more":false,"next_page":null}`

const openAIUsagePage = `{"object":"page","data":[{"object":"bucket","start_time":1794528000,"end_time":1794614400,"results":[{"object":"organization.usage.completions.result","input_tokens":1000,"output_tokens":200,"input_cached_tokens":300,"input_cache_write_tokens":0,"num_model_requests":4,"project_id":null,"user_id":null,"api_key_id":"key_abc","model":"gpt-mini","batch":null,"service_tier":null,"api_source":null}]}],"has_more":false,"next_page":null}`

func TestUsagePagesNormalizeAndPseudonymize(t *testing.T) {
	rows, next, more, err := ParseUsagePage(UsageSourceClaudeCode, "org-main", []byte(claudeCodePage), usageDay, usageDay.Add(24*time.Hour))
	if err != nil || more || next != "" || len(rows) != 3 {
		t.Fatal(rows, err)
	}
	if strings.Contains(rows[0].Actor, "@") || rows[0].Actor != PseudonymizeActor("org-main", "DEV@example.test ") || rows[0].Tool != "claude_code/vscode" {
		t.Fatal("emails must be pseudonymized", rows[0])
	}
	// 12.5 cents = 0.125 USD; sessions counted once per record.
	if rows[0].EstimatedUnits == nil || *rows[0].EstimatedUnits != 125_000_000_000 || rows[0].Sessions != 3 || rows[1].Sessions != 0 {
		t.Fatal(rows[0], rows[1])
	}
	if rows[2].ActorKind != "api_actor" || rows[2].Actor != "ci-bot" || rows[2].EstimatedUnits != nil {
		t.Fatal("an absent estimate stays absent, never zero", rows[2])
	}
	if rows[0].Key == rows[1].Key {
		t.Fatal("models are distinct records")
	}
	revised := strings.Replace(claudeCodePage, `"input":100`, `"input":120`, 1)
	again, _, _, _ := ParseUsagePage(UsageSourceClaudeCode, "org-main", []byte(revised), usageDay, usageDay.Add(24*time.Hour))
	if again[0].Key != rows[0].Key || again[0].InputTokens != 120 {
		t.Fatal("a revised measure keeps the record identity")
	}
	o, _, _, err := ParseUsagePage(UsageSourceOpenAICompletion, "org-main", []byte(openAIUsagePage), usageDay, usageDay.Add(24*time.Hour))
	if err != nil || len(o) != 1 || o[0].Requests != 4 || o[0].CacheRead != 300 || o[0].Actor != "key_abc" || o[0].Tool != "openai_api" {
		t.Fatal(o, err)
	}
	for name, page := range map[string]string{
		"other day":      strings.Replace(claudeCodePage, `"2026-11-13T00:00:00Z"`, `"2026-11-12T00:00:00Z"`, 1),
		"unknown actor":  strings.Replace(claudeCodePage, `"user_actor"`, `"robot"`, 1),
		"negative":       strings.Replace(claudeCodePage, `"input":100`, `"input":-1`, 1),
		"currency":       strings.Replace(claudeCodePage, `"currency":"USD","amount":12.5`, `"currency":"EUR","amount":12.5`, 1),
		"cursor":         strings.Replace(claudeCodePage, `"has_more":false`, `"has_more":true`, 1),
		"cached > input": strings.Replace(openAIUsagePage, `"input_cached_tokens":300`, `"input_cached_tokens":3000`, 1),
	} {
		source := UsageSourceClaudeCode
		if strings.Contains(page, "organization.usage") {
			source = UsageSourceOpenAICompletion
		}
		if _, _, _, err := ParseUsagePage(source, "org-main", []byte(page), usageDay, usageDay.Add(24*time.Hour)); err == nil {
			t.Fatal("accepted", name)
		}
	}
	merged, err := UsageRecordsDistinct(UsageSourceClaudeCode, append(rows, rows[2]))
	if err != nil || len(merged) != 3 {
		t.Fatal("Claude Code actors with the same key name are summed", err)
	}
	for _, m := range merged {
		if m.Actor == "ci-bot" && m.InputTokens != 14 {
			t.Fatal(m)
		}
	}
	if _, err := UsageRecordsDistinct(UsageSourceOpenAICompletion, append(o, o[0])); err == nil {
		t.Fatal("a repeated OpenAI record must be refused")
	}
	noModels := strings.Replace(claudeCodePage, `"model_breakdown":[{"model":"claude-sonnet","tokens":{"input":7,"output":3,"cache_read":0,"cache_creation":0}}]`, `"model_breakdown":[]`, 1)
	nm, _, _, err := ParseUsagePage(UsageSourceClaudeCode, "org-main", []byte(noModels), usageDay, usageDay.Add(24*time.Hour))
	if err != nil || len(nm) != 3 || nm[2].Model != "[none]" || nm[2].Sessions != 1 {
		t.Fatal("sessions without a model breakdown must be kept", nm, err)
	}
	ok := UsageConnector{ID: "claude-code", Source: UsageSourceClaudeCode, AdminKeyEnv: "ANTHROPIC_ADMIN", AccountID: "org-main"}
	if ValidateUsageConnectors([]UsageConnector{ok}, nil) != nil {
		t.Fatal("valid connector refused")
	}
	for name, c := range map[string]UsageConnector{
		"copilot":  {ID: "copilot", Source: "github_copilot", AdminKeyEnv: "X", AccountID: "a"},
		"secret":   {ID: "x1", Source: UsageSourceClaudeCode, AdminKeyEnv: "sk-ant-admin01 x", AccountID: "a"},
		"provider": {ID: "x2", Source: UsageSourceClaudeCode, AdminKeyEnv: "X", AccountID: "a", ProviderID: "missing"},
	} {
		if ValidateUsageConnectors([]UsageConnector{c}, nil) == nil {
			t.Fatal("accepted", name)
		}
	}
}
