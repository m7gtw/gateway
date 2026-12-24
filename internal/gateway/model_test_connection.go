package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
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
	Model             string             `json:"model"`
	Capability        string             `json:"capability"`
	OK                bool               `json:"ok"`
	Status            int                `json:"status"`
	LatencyMS         int64              `json:"latency_ms"`
	Provider          string             `json:"provider,omitempty"`
	Upstream          string             `json:"upstream_model,omitempty"`
	InputTokens       int64              `json:"input_tokens,omitempty"`
	Output            int64              `json:"output_tokens,omitempty"`
	ErrorCode         string             `json:"error_code,omitempty"`
	Error             string             `json:"error,omitempty"`
	RequestID         string             `json:"request_id"`
	TargetIndex       *int               `json:"target_index,omitempty"`
	Attempts          []modelTestAttempt `json:"attempts,omitempty"`
	AttemptsTruncated bool               `json:"attempts_truncated,omitempty"`
}

const maxModelTestAttempts = 64

type modelTestAttempt struct {
	Number   int    `json:"number"`
	Provider string `json:"provider"`
	Upstream string `json:"upstream_model"`
	Status   int    `json:"status"`
	Failed   bool   `json:"failed"`
}

type modelTestAttemptsKey struct{}

type modelTestAttempts struct {
	caller   *config.Key
	request  string
	attempts []modelTestAttempt
	count    int
}

// Report the same provider attempt outcomes as the trace. Both identities
// must match so a helper or shadow's attempts cannot enter the test result.
func noteModelTestAttempt(ctx context.Context, request, provider, model string, status int, failed bool) {
	test, _ := ctx.Value(modelTestAttemptsKey{}).(*modelTestAttempts)
	if test == nil || request != test.request || ctx.Value(internalCallerKey{}) != test.caller {
		return
	}
	test.count++
	entry := modelTestAttempt{Number: test.count, Provider: provider, Upstream: model, Status: status, Failed: failed}
	if len(test.attempts) == maxModelTestAttempts {
		test.attempts[maxModelTestAttempts-1] = entry
		return
	}
	test.attempts = append(test.attempts, entry)
}

type modelTestTargetKey struct{}

type modelTestTarget struct {
	caller   *config.Key
	snapshot *config.Config
	model    *config.Model
	index    int
	request  string
}

// Bind the selection to one in-process caller. Nested guardrails and other
// helpers have their own caller and use their own unmodified routing.
func modelTestTargetFor(r *http.Request) *modelTestTarget {
	target, _ := r.Context().Value(modelTestTargetKey{}).(*modelTestTarget)
	if target != nil && r.Context().Value(internalCallerKey{}) == target.caller && requestIDOf(r) == target.request {
		return target
	}
	return nil
}

func (s *Server) resolveProbeModel(w http.ResponseWriter, r *http.Request, alias string) (*config.Model, bool) {
	c := s.current(r)
	model, _ := c.ResolveModel(alias)
	if target := modelTestTargetFor(r); target != nil && (c != target.snapshot || model == nil || model.ID != target.model.ID) {
		problem(w, 409, "model_test_target_changed", "The tested route changed. Refresh the catalog and try again.")
		return nil, false
	}
	return model, true
}

func (s *Server) testModel(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, true) || !s.featureRoute(w, r, "model_test", "Model connection test") {
		return
	}
	c := s.current(r)
	id := r.PathValue("id")
	model, _ := c.ResolveModel(id)
	if model == nil {
		problem(w, 404, "model_not_found", "Unknown model")
		return
	}
	if model.Disabled {
		problem(w, 409, "model_disabled", "Enable the model before testing it")
		return
	}
	var targetIndex *int
	if query, err := url.ParseQuery(r.URL.RawQuery); err != nil {
		problem(w, 400, "invalid_request", "Invalid query parameters")
		return
	} else if indexes, present := query["target_index"]; present {
		n, err := strconv.ParseUint(indexes[0], 10, strconv.IntSize-1)
		if len(indexes) != 1 || err != nil {
			problem(w, 400, "invalid_target_index", "target_index must be a non-negative integer")
			return
		}
		index := int(n)
		if config.IsWildcardAlias(id) || model.AutoRoute != nil || index >= len(model.Targets) {
			problem(w, 422, "invalid_target_index", "The alias has no concrete target at that index")
			return
		}
		targetIndex = &index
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
	ctx := asHelper(r.Context(), helperModelTest, requestIDOf(r))
	trace := &modelTestAttempts{caller: caller, request: requestID}
	ctx = context.WithValue(ctx, modelTestAttemptsKey{}, trace)
	if targetIndex != nil {
		ctx = context.WithValue(ctx, modelTestTargetKey{}, &modelTestTarget{caller: caller, snapshot: c, model: model, index: *targetIndex, request: requestID})
	}
	rec := s.internalCall(ctx, "POST", path, body, caller, requestID, "X-Gateway-Cache", "bypass")
	out := modelTestResult{Model: id, Capability: capability, Status: rec.Code, OK: rec.Code == 200, LatencyMS: time.Since(started).Milliseconds(), Provider: rec.Header().Get("X-Gateway-Provider"), RequestID: requestID}
	out.Attempts, out.AttemptsTruncated = trace.attempts, trace.count > maxModelTestAttempts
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
	if targetIndex != nil {
		target := model.Targets[*targetIndex]
		out.TargetIndex, out.Provider, out.Upstream = targetIndex, target.Provider, target.Model
		if !out.OK {
			if provider := providerByID(c, target.Provider); provider != nil {
				if !provider.UsesStaticSecret() && provider.AuthType() != "none" && rec.Header().Get("X-Gateway-Provider") != "" {
					// A cloud identity can mint a credential that is not in config.
					resp.Error.Code = ""
					resp.Error.Message = "The provider rejected the probe."
				}
				// Static credentials need not look like a published API key.
				// Remove the exact configured values before returning an error.
				hide := func(secret, env string) {
					if secret == "" && env != "" {
						secret = config.Secret(env)
					}
					if secret != "" {
						resp.Error.Message = strings.ReplaceAll(resp.Error.Message, secret, "[redacted]")
						resp.Error.Code = strings.ReplaceAll(resp.Error.Code, secret, "[redacted]")
					}
				}
				hide(provider.APIKey, provider.APIKeyEnv)
				for _, credential := range provider.Credentials {
					hide(credential.APIKey, credential.APIKeyEnv)
				}
			}
			resp.Error.Code = redactCredentials(resp.Error.Code)
		}
	}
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
	w.Header().Set("Cache-Control", "no-store")
	corekit.WriteJSON(w, 200, out)
}

// credentialLike matches API keys and bearer tokens as providers echo them.
// Google keys start with AIza and carry no separator.
var credentialLike = lazyregexp.New(`(?i)\b(sk|pk|rk|gw|key|xai|gsk)[-_][A-Za-z0-9_\-*.]{6,}|\bAIza[0-9A-Za-z_\-]{20,}|Bearer\s+[A-Za-z0-9._\-]{8,}`)

func redactCredentials(text string) string {
	return credentialLike.ReplaceAllString(text, "[redacted]")
}
