package gateway

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// Ask_ai.model and ask_ai.models from the YAML, changed at run time
// through the admin API (versioned, audited, reverted), enforced by
// POST /ask and projected into GET /config.
func TestAskAISettingsPostgres(t *testing.T) {
	script := &askScript{loop: answerReply("done")}
	s, _, admin, _, _ := askFixture(t, script)
	csrf := strings.Split(admin, ".")[1]
	editLiveConfig(s, func(c *config.Config) {
		second := c.Models[0]
		second.ID = "second"
		embed := c.Models[0]
		embed.ID, embed.Capabilities = "embed", []string{"embeddings"}
		c.Models = append(c.Models, second, embed)
	})
	settings := func() map[string]any {
		t.Helper()
		got := adminProviderRequest(s, "GET", "/api/v1/admin/ask/settings", admin, "", "")
		if got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return out
	}
	put := func(body string) (int, string) {
		got := adminProviderRequest(s, "PUT", "/api/v1/admin/ask/settings", admin, csrf, body)
		return got.Code, got.Body.String()
	}
	askWith := func(model string) (int, map[string]any) {
		body := `{"question":"How many requests?"}`
		if model != "" {
			body = `{"question":"How many requests?","model":` + jsonString(model) + `}`
		}
		got := adminProviderRequest(s, "POST", "/api/v1/admin/ask", admin, csrf, body)
		var out map[string]any
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out
	}

	// Nothing set: every eligible model, the first the default.
	got := settings()
	if got["source"] != "default" || got["default_model"] != "public" || !reflect.DeepEqual(got["allowed_models"], []any{"public", "second"}) || !reflect.DeepEqual(got["eligible_models"], []any{"public", "second"}) || got["override"] != nil {
		t.Fatalf("default settings: %v", got)
	}
	if code, out := askWith(""); code != 200 || out["model"] != "public" {
		t.Fatalf("no model in the request uses the first eligible model: %d %v", code, out)
	}
	version := int64(got["version"].(float64))

	// Ineligible or inconsistent settings are refused with the reason.
	for body, want := range map[string]string{
		`{"version":0,"ask_ai":{"model":"","models":["embed"]}}`:        "does not serve chat",
		`{"version":0,"ask_ai":{"model":"ghost","models":[]}}`:          "is not a declared model",
		`{"version":0,"ask_ai":{"model":"public","models":["second"]}}`: "is not in ask_ai.models",
		`{"version":0,"ask_ai":{"model":"public"},"extra":true}`:        "PUT takes version and ask_ai",
		`{"version":0}`: "complete ask_ai block",
		`{"version":0,"ask_ai":{"model":"public","models":[],"x":true}}`: "Invalid JSON fields",
	} {
		body = strings.Replace(body, `"version":0`, `"version":`+jsonNumber(version), 1)
		if code, text := put(body); code != 400 || !strings.Contains(text, want) {
			t.Fatalf("%s: got %d %s, want 400 %q", body, code, text, want)
		}
	}
	if code, _ := put(`{"version":` + jsonNumber(version+7) + `,"ask_ai":{"model":"second","models":["second"]}}`); code != 409 {
		t.Fatalf("a stale version conflicts, got %d", code)
	}

	// A valid override applies at once, is audited and shows in /config.
	if code, text := put(`{"version":` + jsonNumber(version) + `,"ask_ai":{"model":"second","models":["second"]}}`); code != 204 {
		t.Fatal(code, text)
	}
	got = settings()
	if got["source"] != "console" || got["default_model"] != "second" || !reflect.DeepEqual(got["allowed_models"], []any{"second"}) || !reflect.DeepEqual(got["override"], map[string]any{"model": "second", "models": []any{"second"}}) || !reflect.DeepEqual(got["yaml"], map[string]any{"model": "", "models": []any{}}) {
		t.Fatalf("console settings: %v", got)
	}
	var view struct {
		AskAI map[string]any `json:"ask_ai"`
	}
	_ = json.Unmarshal(adminProviderRequest(s, "GET", "/api/v1/admin/config", admin, "", "").Body.Bytes(), &view)
	if !reflect.DeepEqual(view.AskAI, map[string]any{"model": "second", "models": []any{"second"}}) {
		t.Fatalf("config view: %v", view.AskAI)
	}
	before := len(script.requests())
	if code, out := askWith("public"); code != 400 || !strings.Contains(out["error"].(map[string]any)["code"].(string), "invalid_model") {
		t.Fatalf("a model outside the list is refused: %d %v", code, out)
	}
	if len(script.requests()) != before {
		t.Fatal("a refused model must not reach the provider")
	}
	if code, out := askWith(""); code != 200 || out["model"] != "second" {
		t.Fatalf("no model in the request uses ask_ai.model: %d %v", code, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var actions []string
	rows, err := conn.Query(ctx, `SELECT action FROM gateway_control_audit WHERE target_id='ask_ai' ORDER BY version`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var a string
		_ = rows.Scan(&a)
		actions = append(actions, a)
	}
	rows.Close()
	if !reflect.DeepEqual(actions, []string{"ask_ai.set"}) {
		t.Fatalf("audit: %v", actions)
	}

	// Reverting returns to the YAML; a second revert finds nothing.
	version = int64(settings()["version"].(float64))
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/ask/settings", admin, csrf, `{"version":`+jsonNumber(version)+`}`); got.Code != 204 {
		t.Fatal(got.Code, got.Body.String())
	}
	got = settings()
	if got["source"] != "default" || got["default_model"] != "public" {
		t.Fatalf("reverted settings: %v", got)
	}
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/ask/settings", admin, csrf, `{"version":`+jsonNumber(int64(got["version"].(float64)))+`}`); got.Code != 404 {
		t.Fatal("a revert without an override is 404, got", got.Code)
	}
	if code, out := askWith("public"); code != 200 || out["model"] != "public" {
		t.Fatalf("after the revert every eligible model is allowed again: %d %v", code, out)
	}

	// A model change that would strand m7 ai is refused by the candidate
	// check, naming ask_ai.
	version = int64(settings()["version"].(float64))
	if code, text := put(`{"version":` + jsonNumber(version) + `,"ask_ai":{"model":"","models":["second"]}}`); code != 204 {
		t.Fatal(code, text)
	}
	candidate := testConfigCopy(s.config.Load())
	for i := range candidate.Models {
		if candidate.Models[i].ID == "second" {
			candidate.Models[i].Disabled = true
		}
	}
	if err := candidate.ValidateAskAI(); err == nil || !strings.Contains(err.Error(), `"second" is disabled`) {
		t.Fatalf("disabling an allowed model must be refused, got %v", err)
	}
}

// The /config projection never names a model the view does not list.
func TestAskAIConfigViewFiltersInvisibleModels(t *testing.T) {
	c := &config.Config{Models: []config.Model{{ID: "a"}, {ID: "b"}, {ID: "c"}}, AskAI: config.AskAISettings{Model: "b", Models: []string{"b", "c"}}}
	only := func(ids ...string) func(string) bool {
		return func(id string) bool { return strings.Contains(strings.Join(ids, ","), id) && id != "" }
	}
	if got := askAIConfigView(c, only("a", "b", "c")); !reflect.DeepEqual(got, map[string]any{"model": "b", "models": []string{"b", "c"}}) {
		t.Fatal(got)
	}
	if got := askAIConfigView(c, only("a", "c")); !reflect.DeepEqual(got, map[string]any{"model": "c", "models": []string{"c"}}) {
		t.Fatal("an invisible default gives way to the first visible allowed model:", got)
	}
	if got := askAIConfigView(c, only("a")); !reflect.DeepEqual(got, map[string]any{"model": "", "models": []string{}}) {
		t.Fatal("nothing allowed is visible:", got)
	}
}
