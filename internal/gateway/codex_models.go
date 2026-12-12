package gateway

import (
	_ "embed"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// The Codex CLI reads its model picker from the provider's model_catalog_url:
// GET <url>?client_version=<x.y.z>, expecting its own ModelsResponse
// {"models": [ModelInfo...]} instead of the OpenAI list. Both of its front
// ends send client_version (originator codex_cli_rs for the interactive CLI,
// codex_exec for `codex exec`), so the query parameter selects the shape; a
// request without it, or with codex_model_catalog off, gets the standard list.
// Spoofing the parameter only changes the shape of the same authorized list.
var codexClientVersion = lazyregexp.New(`^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}([-+.][0-9A-Za-z.+-]{1,64})?$`)

func codexCatalogRequest(r *http.Request) bool {
	return codexClientVersion.MatchString(r.URL.Query().Get("client_version"))
}

// The client's own catalog and generic base prompt, vendored unchanged from
// the open-source Codex repository (Apache-2.0; LICENSE, NOTICE and the
// pinned tag, commit and sha256 of each file are in third_party/codex, kept
// in step by go run ./scripts/refresh-codex-catalog). Nothing is fetched at run
// time: the gateway reaches only the origins its operator configured.
var (
	//go:embed third_party/codex/models.json
	codexVendoredModels []byte
	//go:embed third_party/codex/prompt.md
	codexVendoredPrompt string
)

// codexCatalogByteLimit is the largest catalog the client accepts: a larger
// body is dropped whole and the client keeps its bundled list, so entries
// that do not fit are left out (a known entry is 20-65 KB).
const codexCatalogByteLimit = 1 << 20

// codexStockModels indexes the vendored entries by slug, each kept as the
// raw fields the client wrote so a newer schema rides along untouched.
var codexStockModels = sync.OnceValue(func() map[string]map[string]json.RawMessage {
	var file struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	out := map[string]map[string]json.RawMessage{}
	if json.Unmarshal(codexVendoredModels, &file) != nil {
		return out
	}
	for _, m := range file.Models {
		var slug string
		if json.Unmarshal(m["slug"], &slug) == nil && slug != "" {
			out[slug] = m
		}
	}
	return out
})

// codexModel is the entry for a model the client's catalog does not know.
// It carries the fields the client requires (checked against codex-cli
// 0.163.0: without any one of them the whole catalog is rejected) and the
// context window when the operator declared it. Everything the gateway
// cannot know is the value the client itself uses for a model it has no
// metadata for, so the entry claims no reasoning levels, tools or verbosity
// the alias may lack; the base prompt is the client's generic one, as the
// client would use. See https://m7gtw.com/docs/features/providers/#codex-model-picker.
type codexModel struct {
	Slug                       string           `json:"slug"`
	DisplayName                string           `json:"display_name"`
	Description                *string          `json:"description"`
	DefaultReasoningLevel      *string          `json:"default_reasoning_level"`
	SupportedReasoningLevels   []map[string]any `json:"supported_reasoning_levels"`
	ShellType                  string           `json:"shell_type"`
	Visibility                 string           `json:"visibility"`
	SupportedInAPI             bool             `json:"supported_in_api"`
	Priority                   int              `json:"priority"`
	BaseInstructions           string           `json:"base_instructions"`
	SupportVerbosity           bool             `json:"support_verbosity"`
	TruncationPolicy           codexTruncation  `json:"truncation_policy"`
	ExperimentalSupportedTools []string         `json:"experimental_supported_tools"`
	ContextWindow              *int             `json:"context_window,omitempty"`
}

type codexTruncation struct {
	Mode  string `json:"mode"`
	Limit int    `json:"limit"`
}

// writeCodexModels answers the client's catalog from the key's listing: only
// aliases served through the Responses API (the only wire protocol the client
// speaks), only when the key may call that route and the team plan grants
// responses for that model. A declared wildcard pattern is not a callable
// name; the names discovered behind it are listed on their own.
func writeCodexModels(w http.ResponseWriter, r *http.Request, c *config.Config, k *config.Key, listed []listedModel) {
	version := r.URL.Query().Get("client_version")
	models := make([]json.RawMessage, 0, len(listed))
	size, left := len(`{"models":[]}`), 0
	if hasScope(k, "route:responses") || hasScope(k, "route:*") {
		for _, m := range listed {
			if config.IsWildcardAlias(m.id) || !m.model.Supports("responses") || !config.InferenceEnabled(c.Features, "responses") || !modelPlanAllows(r, c, &m.model, "responses") {
				continue
			}
			entry, err := codexEntry(m, len(models), version)
			if err != nil {
				continue
			}
			if size+len(entry)+1 > codexCatalogByteLimit {
				left++
				continue
			}
			size += len(entry) + 1
			models = append(models, entry)
		}
	}
	if left > 0 {
		slog.WarnContext(r.Context(), "codex model catalog left out aliases to stay under the client's size limit", "left_out", left, "limit_bytes", codexCatalogByteLimit)
	}
	corekit.WriteManagedJSON(w, http.StatusOK, map[string]any{"models": models})
}

// codexEntry is the client's own entry for the model the alias serves,
// renamed to the alias, when the vendored catalog knows it and the
// requesting client is new enough to read it; otherwise a translated one.
func codexEntry(m listedModel, priority int, version string) (json.RawMessage, error) {
	override := ""
	if m.model.Codex != nil {
		override = m.model.Codex.BaseInstructions
	}
	if stock, ok := codexStockFor(m); ok && codexReadable(stock, version) {
		return codexKnownEntry(stock, m, priority, override)
	}
	base := codexVendoredPrompt
	if override != "" {
		base = override
	}
	return json.Marshal(codexModel{
		Slug:                       m.id,
		DisplayName:                m.id,
		SupportedReasoningLevels:   []map[string]any{},
		ShellType:                  "default",
		Visibility:                 "list",
		SupportedInAPI:             true,
		Priority:                   priority,
		BaseInstructions:           base,
		TruncationPolicy:           codexTruncation{Mode: "bytes", Limit: 10000},
		ExperimentalSupportedTools: []string{},
		ContextWindow:              declaredInputLimit(m.model),
	})
}

// codexStockFor finds the vendored entry for what the alias calls upstream:
// every target must name the same known model (a name discovered behind a
// wildcard alias is its own upstream name), so an alias that may be served
// by another model never borrows one model's prompt. A provider prefix such
// as "openai/" is ignored. The alias's own ID is not evidence of the model.
func codexStockFor(m listedModel) (map[string]json.RawMessage, bool) {
	stock := codexStockModels()
	known := func(name string) string {
		if _, ok := stock[name]; ok {
			return name
		}
		if i := strings.LastIndex(name, "/"); i >= 0 {
			if _, ok := stock[name[i+1:]]; ok {
				return name[i+1:]
			}
		}
		return ""
	}
	if config.IsWildcardAlias(m.model.ID) {
		slug := known(m.id)
		return stock[slug], slug != ""
	}
	slug := ""
	for _, t := range m.model.Targets {
		name := known(t.Model)
		if name == "" || (slug != "" && name != slug) {
			return nil, false
		}
		slug = name
	}
	return stock[slug], slug != ""
}

// codexReadable is false when the entry asks for a newer client than the one
// asking: such a client may fail to decode it, and one entry it cannot
// decode fails the whole catalog.
func codexReadable(stock map[string]json.RawMessage, version string) bool {
	var minimum string
	if json.Unmarshal(stock["minimal_client_version"], &minimum) != nil || minimum == "" {
		return true
	}
	have, ok1 := codexVersionParts(version)
	need, ok2 := codexVersionParts(minimum)
	if !ok1 || !ok2 {
		return false
	}
	for i := range have {
		if have[i] != need[i] {
			return have[i] > need[i]
		}
	}
	// Same core: a pre-release (0.163.0-alpha.1) ranks below the release,
	// so only a plain version meets a plain minimum.
	return !strings.Contains(version, "-") || strings.Contains(minimum, "-")
}

func codexVersionParts(v string) ([3]int, bool) {
	var out [3]int
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	parts := strings.SplitN(v, ".", 4)
	if len(parts) < 3 {
		return out, false
	}
	for i := range out {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// codexKnownEntry renames the client's entry to the alias and sets only what
// the listing decides: name, order, visibility, no upgrade nudge or
// promotion for a model the gateway may not serve under that name, and the
// operator's declared input window (capped at the most the client lets that
// model grow to). The client builds the model's own base prompt from its
// model_messages; an operator override replaces that template, because the
// template wins over base_instructions in the client.
func codexKnownEntry(stock map[string]json.RawMessage, m listedModel, priority int, override string) (json.RawMessage, error) {
	entry := make(map[string]json.RawMessage, len(stock)+1)
	for k, v := range stock {
		entry[k] = v
	}
	set := func(field string, v any) error {
		raw, err := json.Marshal(v)
		entry[field] = raw
		return err
	}
	for field, v := range map[string]any{"slug": m.id, "display_name": m.id, "priority": priority, "visibility": "list", "supported_in_api": true, "upgrade": nil, "availability_nux": nil} {
		if err := set(field, v); err != nil {
			return nil, err
		}
	}
	if limit := declaredInputLimit(m.model); limit != nil {
		window := *limit
		var ceiling int
		if json.Unmarshal(stock["max_context_window"], &ceiling) == nil && ceiling > 0 && ceiling < window {
			window = ceiling
		}
		if err := set("context_window", window); err != nil {
			return nil, err
		}
	}
	if override != "" {
		if err := set("base_instructions", override); err != nil {
			return nil, err
		}
		var messages map[string]json.RawMessage
		if json.Unmarshal(stock["model_messages"], &messages) == nil && messages != nil {
			delete(messages, "instructions_template")
			if err := set("model_messages", messages); err != nil {
				return nil, err
			}
		}
	}
	return json.Marshal(entry)
}

// declaredInputLimit is the smallest targets[].max_input_tokens when every
// target declares one: the window the alias is sure to have whichever target
// serves. Unknown is omitted, never guessed.
func declaredInputLimit(m config.Model) *int {
	limit := 0
	for _, t := range m.Targets {
		if t.MaxInputTokens <= 0 {
			return nil
		}
		if limit == 0 || t.MaxInputTokens < limit {
			limit = t.MaxInputTokens
		}
	}
	if limit == 0 {
		return nil
	}
	return &limit
}
