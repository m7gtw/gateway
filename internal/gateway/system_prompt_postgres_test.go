package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Run once in the root-owned PostgreSQL cohort. The controlled provider proves
// bytes/admission, not external-provider compatibility or model obedience.
func TestSystemPromptPublicationBeforeGuardrailAndQuotaPostgres(t *testing.T) {
	ctx := context.Background()
	db, url := isolatedPostgresStore(t)
	var sent atomic.Int64
	wireCh := make(chan []byte, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		sentWire, _ := io.ReadAll(r.Body)
		wireCh <- sentWire
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"chat1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`)
	}))
	defer upstream.Close()
	s, _ := adminFixture(t)
	c := s.base
	c.Providers[0].BaseURL = upstream.URL + "/v1"
	c.Models[0].Capabilities = []string{"chat"}
	c.Models[0].SystemPrompt = &config.SystemPromptPolicy{PromptID: "mandatory", OwnerTeam: "platform", Revision: 1}
	for _, flag := range []string{"system_prompt", "prompt_registry", "preserve_chat_body", "tpm_limits", "durable_usage", "guardrails"} {
		c.Features[flag] = true
	}
	c.Storage.DatabaseURLEnv = "TEST_SYS_PROMPT_DATABASE_URL"
	t.Setenv("TEST_SYS_PROMPT_DATABASE_URL", url)
	c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "prompt_tpm", Subject: "team", SubjectID: "platform", TPM: 1000000}}}
	c.Guardrails = []config.Guardrail{{ID: "required_prompt", Name: "Required prompt", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "operator", Regex: "PRIVATE_OPERATOR_MARKER"}}, Models: []string{"public"}}}
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	prompt := config.PromptDefinition{ID: "mandatory", Team: "platform", Name: "Mandatory", SchemaProfile: config.PromptSchemaProfile, Messages: []config.PromptMessage{{Role: "system", Content: "PRIVATE_OPERATOR_MARKER " + strings.Repeat("mandatory ", 2048)}}}
	state, err := db.SavePrompt(ctx, prompt, 0, store.PromptBase{}, "sys-prompt-save")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.PublishPrompt(ctx, prompt.ID, "", state.Version, 1, store.PromptBase{}, "sys-prompt-publish"); err != nil {
		t.Fatal(err)
	}
	if err = s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	s.log = slog.New(telemetry.NewContextHandler(slog.NewJSONHandler(&logs, nil)))
	request := `{"model":"public","messages":[{"role":"system","content":"CLIENT_SYSTEM_TO_REPLACE"},{"role":"developer","content":"CLIENT_DEVELOPER_TO_REPLACE"},{"role":"user","content":"hi"}],"max_tokens":8}`
	blocked := call(s, "POST", "/v1/chat/completions", testToken, request)
	if blocked.Code != 400 || !strings.Contains(blocked.Body.String(), "guardrail_blocked") || sent.Load() != 0 {
		t.Fatal("input guardrail did not inspect mandatory instructions", blocked.Code, blocked.Body.String(), sent.Load())
	}
	ledger, err := db.QuotaLedger(ctx, 10, 0)
	if err != nil || len(ledger) != 0 {
		t.Fatal("blocked instructions reserved quota", len(ledger), err)
	}
	// Keep the same publication and remove only the fixture input blocker.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["guardrails"] = false })
	got := call(s, "POST", "/v1/chat/completions", testToken, request)
	if got.Code != 200 || sent.Load() != 1 {
		t.Fatal("published static prompt did not reach provider", got.Code, got.Body.String(), sent.Load())
	}
	wire := <-wireCh
	var actual map[string]json.RawMessage
	if json.Unmarshal(wire, &actual) != nil {
		t.Fatal("invalid provider wire")
	}
	var messages []config.PromptMessage
	if json.Unmarshal(actual["messages"], &messages) != nil || len(messages) != 2 || messages[0].Content != prompt.Messages[0].Content || messages[1].Content != "hi" || bytes.Contains(wire, []byte("CLIENT_SYSTEM_TO_REPLACE")) || bytes.Contains(wire, []byte("CLIENT_DEVELOPER_TO_REPLACE")) {
		t.Fatal("original-byte path bypassed injection")
	}
	wireProfile, reason := quotaProfile(s.config.Load(), &s.config.Load().Models[0], "chat", wire)
	if reason != "" {
		t.Fatal("wire profile invalid", reason)
	}
	// Admission estimates the injected canonical body before replacing the
	// routing alias with the upstream model. Model-name bytes are not billed
	// prompt text (guardedQuotaPayload); normalize ONLY that field, preserving
	// the exact sent messages and every other member in the replay oracle.
	upstreamModel, _ := json.Marshal(s.config.Load().Models[0].Targets[0].Model)
	publicModel, _ := json.Marshal(s.config.Load().Models[0].ID)
	if !bytes.Equal(actual["model"], upstreamModel) {
		t.Fatal("unexpected provider model rewrite")
	}
	actual["model"] = publicModel
	admittedWire, err := json.Marshal(actual)
	if err != nil {
		t.Fatal(err)
	}
	effective, reason := quotaProfile(s.config.Load(), &s.config.Load().Models[0], "chat", admittedWire)
	if reason != "" {
		t.Fatal("canonical replay profile invalid", reason)
	}
	modelByteDelta := int64(len(upstreamModel) - len(publicModel))
	if modelByteDelta != 8 || int64(len(wire)-len(admittedWire)) != modelByteDelta || wireProfile.InputTokens-effective.InputTokens != modelByteDelta || wireProfile.OutputTokens != effective.OutputTokens {
		t.Fatal("quota oracle changed more than the exact routing-model spelling")
	}
	raw, reason := quotaProfile(s.config.Load(), &s.config.Load().Models[0], "chat", []byte(request))
	if reason != "" || effective.InputTokens <= raw.InputTokens {
		t.Fatal("fixture lacks meaningful token-increase witness", reason, effective.InputTokens, raw.InputTokens)
	}
	reservation := got.Header().Get("X-Gateway-Quota-Reservation")
	if reservation == "" {
		t.Fatal("quota reservation absent")
	}
	conn := reviewQuotaConnection(t, url)
	var held int64
	var status string
	if err = conn.QueryRow(ctx, `SELECT reserved_tokens,state FROM gateway_quota_reservations WHERE id=$1`, reservation).Scan(&held, &status); err != nil {
		t.Fatal(err)
	}
	if held != effective.InputTokens+effective.OutputTokens || status != "settled" {
		t.Fatal("quota payload did not match injected provider text", held, effective.InputTokens+effective.OutputTokens, status)
	}
	if strings.Contains(logs.String(), "PRIVATE_OPERATOR_MARKER") || strings.Contains(logs.String(), "CLIENT_SYSTEM_TO_REPLACE") || strings.Contains(logs.String(), testToken) {
		t.Fatal("prompt/credential entered telemetry")
	}
}
