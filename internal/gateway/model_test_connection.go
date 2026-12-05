package gateway

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Model connection test: one minimal request through this
// gateway, as an in-process caller allowed only the tested alias, so the
// test walks the same path as real traffic and lands in the ledger.

type modelTestResult struct {
	Model       string `json:"model"`
	Capability  string `json:"capability"`
	OK          bool   `json:"ok"`
	Status      int    `json:"status"`
	LatencyMS   int64  `json:"latency_ms"`
	Provider    string `json:"provider,omitempty"`
	Upstream    string `json:"upstream_model,omitempty"`
	InputTokens int64  `json:"input_tokens,omitempty"`
	Output      int64  `json:"output_tokens,omitempty"`
	ErrorCode   string `json:"error_code,omitempty"`
	Error       string `json:"error,omitempty"`
	RequestID   string `json:"request_id"`
}

func (s *Server) testModel(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, true) || !s.featureRoute(w, r, "model_test", "Model connection test") {
		return
	}
	c := s.current(r)
	id := r.PathValue("id")
	model, _ := c.ResolveModel(id)
	if model == nil || model.ID != id {
		problem(w, 404, "model_not_found", "Unknown model")
		return
	}
	if model.Disabled {
		problem(w, 409, "model_disabled", "Enable the model before testing it")
		return
	}
	capability := "chat"
	switch {
	case model.Supports("chat"):
	case model.Supports("embeddings"):
		capability = "embeddings"
	case len(model.Capabilities) > 0:
		capability = model.Capabilities[0]
	}
	var path string
	var body []byte
	switch capability {
	case "chat":
		path = "/v1/chat/completions"
		body, _ = json.Marshal(map[string]any{"model": id, "max_tokens": 5, "messages": []map[string]string{{"role": "user", "content": "Reply with OK."}}})
	case "embeddings":
		path = "/v1/embeddings"
		body, _ = json.Marshal(map[string]any{"model": id, "input": "ping"})
	default:
		problem(w, 422, "not_testable", "Only chat and embedding models are tested here, not "+capability+" models")
		return
	}
	session, _ := s.readSession(r)
	scope := "route:chat"
	if capability == "embeddings" {
		scope = "route:embeddings"
	}
	// An auto-routed alias needs the aliases it routes to as well.
	allowedModels := []string{id}
	if a := model.AutoRoute; a != nil {
		allowedModels = append(allowedModels, a.Default)
		for _, r := range a.Routes {
			allowedModels = append(allowedModels, r.Target)
		}
		for _, alias := range a.Tiers {
			allowedModels = append(allowedModels, alias)
		}
		if a.EmbeddingModel != "" {
			allowedModels = append(allowedModels, a.EmbeddingModel)
			scope += " route:embeddings"
		}
	}
	caller := &config.Key{ID: "console-model-test", Principal: "console-model-test:" + corekit.ConsoleActor(session), Kind: "service_account", AllowedModels: allowedModels, Scopes: strings.Fields(scope)}
	requestID := "mt" + corekit.RandomHex(15)
	started := time.Now()
	// A cached answer would prove nothing about the connection. The header,
	// unlike the body field, never reaches a provider that would reject it.
	// A helper call: an administrator's test, with no team.
	rec := s.internalCall(asHelper(r.Context(), helperModelTest, requestIDOf(r)), "POST", path, body, caller, requestID, "X-Gateway-Cache", "bypass")
	out := modelTestResult{Model: id, Capability: capability, Status: rec.Code, OK: rec.Code == 200, LatencyMS: time.Since(started).Milliseconds(), Provider: rec.Header().Get("X-Gateway-Provider"), RequestID: requestID}
	var resp struct {
		Model string `json:"model"`
		Usage struct {
			Prompt     int64 `json:"prompt_tokens"`
			Completion int64 `json:"completion_tokens"`
		} `json:"usage"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	out.Upstream, out.InputTokens, out.Output = resp.Model, resp.Usage.Prompt, resp.Usage.Completion
	if !out.OK {
		out.ErrorCode, out.Error = resp.Error.Code, redactCredentials(resp.Error.Message)
		if out.ErrorCode == "" {
			// A provider's own error: providers echo part of the key they got.
			out.ErrorCode = "upstream_" + strconv.Itoa(rec.Code)
		}
		if utf8.RuneCountInString(out.Error) > 300 {
			out.Error = string([]rune(out.Error)[:300]) + "…"
		}
	}
	corekit.WriteJSON(w, 200, out)
}

// credentialLike matches API keys and bearer tokens as providers echo them.
// Google keys start with AIza and carry no separator.
var credentialLike = lazyregexp.New(`(?i)\b(sk|pk|rk|gw|key|xai|gsk)[-_][A-Za-z0-9_\-*.]{6,}|\bAIza[0-9A-Za-z_\-]{20,}|Bearer\s+[A-Za-z0-9._\-]{8,}`)

func redactCredentials(text string) string {
	return credentialLike.ReplaceAllString(text, "[redacted]")
}
