package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// The vendored copy is exactly what SOURCE.json records (the same check as
// go run ./scripts/refresh-codex-catalog --check), with its license notices.
func TestCodexVendoredCatalogMatchesRecordedSource(t *testing.T) {
	raw, err := os.ReadFile("third_party/codex/SOURCE.json")
	if err != nil {
		t.Fatal(err)
	}
	var source struct {
		Repository, License, Tag, Commit string
		Files                            map[string]struct{ Path, URL, SHA256 string }
	}
	if err := json.Unmarshal(raw, &source); err != nil {
		t.Fatal(err)
	}
	if source.Repository != "https://github.com/openai/codex" || source.License != "Apache-2.0" || !strings.HasPrefix(source.Tag, "rust-v") || len(source.Commit) != 40 {
		t.Fatal("source record", source.Repository, source.License, source.Tag, source.Commit)
	}
	for _, name := range []string{"models.json", "prompt.md", "LICENSE", "NOTICE"} {
		f, ok := source.Files[name]
		if !ok || !strings.Contains(f.URL, source.Commit) {
			t.Fatal("unrecorded or unpinned", name, f.URL)
		}
		data, err := os.ReadFile("third_party/codex/" + name)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != f.SHA256 {
			t.Fatal(name, "does not match its recorded sha256")
		}
	}
	if sum := sha256.Sum256(codexVendoredModels); hex.EncodeToString(sum[:]) != source.Files["models.json"].SHA256 {
		t.Fatal("embedded catalog differs from the vendored file")
	}
	if len(codexStockModels()) == 0 || !strings.HasPrefix(codexVendoredPrompt, "You are") {
		t.Fatal("vendored catalog or prompt did not load")
	}
}

// knownSlug is a vendored entry the test client is new enough to read.
func knownSlug(t *testing.T) (string, map[string]json.RawMessage) {
	t.Helper()
	for slug, m := range codexStockModels() {
		if _, ok := m["model_messages"]; ok && codexReadable(m, "0.163.0") {
			return slug, m
		}
	}
	t.Fatal("no readable vendored entry")
	return "", nil
}

func codexEntries(t *testing.T, c *config.Config, k *config.Key, version string, listed []listedModel) []map[string]json.RawMessage {
	t.Helper()
	r := httptest.NewRequest("GET", "/v1/models?client_version="+version, nil)
	w := httptest.NewRecorder()
	writeCodexModels(w, r, c, k, listed)
	var out struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err, w.Body.String())
	}
	return out.Models
}

func codexField(t *testing.T, m map[string]json.RawMessage, field string) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(m[field], &s); err != nil {
		t.Fatal(field, string(m[field]))
	}
	return s
}

// An alias whose every target is a model the client knows gets the client's
// own entry under the alias slug: its model_messages (from which the client
// builds that model's base prompt), reasoning levels and tiers, with only
// the listing fields rewritten. Anything else is translated with the
// client's generic prompt; an operator override wins in both.
func TestCodexCatalogKnownModelUsesClientEntry(t *testing.T) {
	slug, stock := knownSlug(t)
	c := &config.Config{Features: map[string]bool{"openai_responses": true}}
	k := &config.Key{Scopes: []string{"route:responses"}}
	caps := []string{"responses"}
	known := config.Model{ID: "team-coder", Capabilities: caps, Targets: []config.Target{{Provider: "a", Model: slug}, {Provider: "b", Model: "openai/" + slug, MaxInputTokens: 50000}}}
	mixed := config.Model{ID: "mixed", Capabilities: caps, Targets: []config.Target{{Provider: "a", Model: slug}, {Provider: "b", Model: "other-model"}}}
	named := config.Model{ID: slug, Capabilities: caps, Targets: []config.Target{{Provider: "a", Model: "local-llm"}}}
	override := config.Model{ID: "tuned", Capabilities: caps, Targets: []config.Target{{Provider: "a", Model: slug}}, Codex: &config.CodexModelSettings{BaseInstructions: "Operator prompt."}}
	unknownOverride := config.Model{ID: "tuned-local", Capabilities: caps, Targets: []config.Target{{Provider: "a", Model: "local-llm"}}, Codex: &config.CodexModelSettings{BaseInstructions: "Local prompt."}}
	wildcard := config.Model{ID: "openai/*", Capabilities: caps, Targets: []config.Target{{Provider: "a", Model: "*"}}}
	listed := []listedModel{{id: "team-coder", model: known}, {id: "mixed", model: mixed}, {id: slug, model: named}, {id: "tuned", model: override}, {id: "tuned-local", model: unknownOverride}, {id: "openai/" + slug, model: wildcard}}
	got := codexEntries(t, c, k, "0.163.0", listed)
	if len(got) != 6 {
		t.Fatal(len(got))
	}
	first := got[0]
	if codexField(t, first, "slug") != "team-coder" || codexField(t, first, "display_name") != "team-coder" || string(first["priority"]) != "0" || string(first["upgrade"]) != "null" || string(first["availability_nux"]) != "null" {
		t.Fatal("listing fields", string(first["slug"]), string(first["priority"]), string(first["upgrade"]))
	}
	for _, field := range []string{"model_messages", "supported_reasoning_levels", "service_tiers", "shell_type", "truncation_policy"} {
		if compactJSON(first[field]) != compactJSON(stock[field]) {
			t.Fatal("client field changed", field)
		}
	}
	if _, ok := first["base_instructions"]; ok {
		t.Fatal("a known entry keeps the client's own prompt, built from model_messages")
	}
	// One target lacks max_input_tokens: the window is the client's own.
	if compactJSON(first["context_window"]) != compactJSON(stock["context_window"]) {
		t.Fatal("context window", string(first["context_window"]))
	}
	for i, slugWant := range map[int]string{1: "mixed", 2: slug} {
		if _, ok := got[i]["model_messages"]; ok || codexField(t, got[i], "slug") != slugWant || codexField(t, got[i], "base_instructions") != codexVendoredPrompt || codexField(t, got[i], "shell_type") != "default" {
			t.Fatal("translated entry", i, string(got[i]["slug"]))
		}
	}
	tuned := got[3]
	var messages map[string]json.RawMessage
	if codexField(t, tuned, "base_instructions") != "Operator prompt." || json.Unmarshal(tuned["model_messages"], &messages) != nil {
		t.Fatal("override on a known model", string(tuned["base_instructions"]))
	}
	if _, ok := messages["instructions_template"]; ok || len(messages) == 0 {
		t.Fatal("the template must give way to the override, the rest kept", len(messages))
	}
	if codexField(t, got[4], "base_instructions") != "Local prompt." {
		t.Fatal("override on an unknown model")
	}
	if _, ok := got[5]["model_messages"]; !ok || codexField(t, got[5], "slug") != "openai/"+slug {
		t.Fatal("a name discovered behind a wildcard is its own upstream model")
	}
	// The vendored file itself is never modified by a listing.
	if _, ok := codexStockModels()[slug]["base_instructions"]; ok || codexField(t, codexStockModels()[slug], "slug") != slug {
		t.Fatal("stock entry mutated")
	}
	// A declared window on every target replaces the client's, capped at its
	// max_context_window.
	known.Targets[0].MaxInputTokens = 40000
	got = codexEntries(t, c, k, "0.163.0", []listedModel{{id: "team-coder", model: known}})
	if string(got[0]["context_window"]) != "40000" {
		t.Fatal("declared window", string(got[0]["context_window"]))
	}
	// A client older than the entry's minimal_client_version gets a
	// translated entry it can decode.
	got = codexEntries(t, c, k, "0.1.0", []listedModel{{id: "team-coder", model: known}})
	if _, ok := got[0]["model_messages"]; ok || codexField(t, got[0], "base_instructions") != codexVendoredPrompt {
		t.Fatal("old client received an entry it may not decode")
	}
}

func TestCodexCatalogStaysUnderClientByteLimit(t *testing.T) {
	slug, _ := knownSlug(t)
	c := &config.Config{Features: map[string]bool{"openai_responses": true}}
	k := &config.Key{Scopes: []string{"route:responses"}}
	var listed []listedModel
	for i := 0; i < 80; i++ {
		id := "coder-" + strings.Repeat("x", i%3) + string(rune('a'+i%26)) + string(rune('a'+i/26))
		listed = append(listed, listedModel{id: id, model: config.Model{ID: id, Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "a", Model: slug}}}})
	}
	r := httptest.NewRequest("GET", "/v1/models?client_version=0.163.0", nil)
	w := httptest.NewRecorder()
	writeCodexModels(w, r, c, k, listed)
	var out struct {
		Models []json.RawMessage `json:"models"`
	}
	if w.Body.Len() > codexCatalogByteLimit || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Models) == 0 || len(out.Models) == len(listed) {
		t.Fatal(w.Body.Len(), len(out.Models))
	}
}

// compactJSON is a canonical form: the listing re-encodes the client's
// fields (HTML-safe escapes, no indentation), which changes bytes, not values.
func compactJSON(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return "invalid:" + string(raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func TestCodexModelSettingsValidation(t *testing.T) {
	base := func(codex *config.CodexModelSettings, aliasOf string) *config.Config {
		c := fixture(t, "http://localhost:1/v1").config.Load()
		c.Features["model_aliases"] = true
		if aliasOf != "" {
			c.Models = append(c.Models, config.Model{ID: "alias", AliasOf: aliasOf, Codex: codex})
		} else {
			c.Models[0].Codex = codex
		}
		return c
	}
	for name, tc := range map[string]struct {
		codex *config.CodexModelSettings
		alias string
		ok    bool
	}{
		"set":       {&config.CodexModelSettings{BaseInstructions: "Be brief."}, "", true},
		"empty":     {&config.CodexModelSettings{BaseInstructions: "  "}, "", false},
		"too long":  {&config.CodexModelSettings{BaseInstructions: strings.Repeat("a", config.MaxCodexBaseInstructionsBytes+1)}, "", false},
		"nul":       {&config.CodexModelSettings{BaseInstructions: "a\x00b"}, "", false},
		"bad utf-8": {&config.CodexModelSettings{BaseInstructions: "a\xffb"}, "", false},
		"alias_of":  {&config.CodexModelSettings{BaseInstructions: "Be brief."}, "public", false},
	} {
		err := base(tc.codex, tc.alias).Validate()
		if (err == nil) != tc.ok {
			t.Fatal(name, err)
		}
	}
}

// The admin model API takes the largest valid override, even when JSON
// escaping doubles it, and the model view returns it so a console save of
// another field keeps it.
func TestCodexOverrideThroughAdminModelAPIWithPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.base.Features["admin_model_editor"] = true
	t.Setenv("CODEX_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "CODEX_DATABASE_URL"
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	model := s.config.Load().Models[0]
	prompt := strings.Repeat("line\n", config.MaxCodexBaseInstructionsBytes/5)
	model.Codex = &config.CodexModelSettings{BaseInstructions: prompt}
	payload, _ := json.Marshal(map[string]any{"version": s.version.Load(), "model": model})
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/models/"+model.ID, cookie, strings.Split(cookie, ".")[1], string(payload)); got.Code != 200 {
		t.Fatalf("write %d %s", got.Code, got.Body.String())
	}
	if got := s.config.Load().Models[0].Codex; got == nil || got.BaseInstructions != prompt {
		t.Fatal("override not applied")
	}
	view := adminGet(s, "/api/v1/admin/config", cookie)
	if view.Code != 200 || !strings.Contains(view.Body.String(), `"codex":{"base_instructions":"line\nline`) {
		t.Fatal("model view lacks codex", view.Code)
	}
}

// A pre-release ranks below its release, so it cannot meet that minimum.
func TestCodexReadableVersionOrder(t *testing.T) {
	entry := map[string]json.RawMessage{"minimal_client_version": json.RawMessage(`"0.163.0"`)}
	for version, want := range map[string]bool{"0.163.0": true, "0.163.1": true, "1.0.0-alpha.1": true, "0.163.0-alpha.1": false, "0.162.9": false, "garbage": false} {
		if codexReadable(entry, version) != want {
			t.Fatal(version)
		}
	}
	if !codexReadable(map[string]json.RawMessage{}, "0.1.0") {
		t.Fatal("no minimum")
	}
}
