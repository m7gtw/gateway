package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSystemPromptModelRawAndV20Metadata(t *testing.T) {
	raw := `{"version":0,"model":{"id":"public","capabilities":["chat"],"targets":[{"provider":"openai","model":"exact"}],"system_prompt":{"prompt_id":"policy.static","owner_team":"platform","revision":1}}}`
	decode := func(v string) bool {
		w := httptest.NewRecorder()
		_, ok := decodeModelWriteInput(w, httptest.NewRequest("PUT", "/", strings.NewReader(v)))
		if !ok && w.Code < 400 {
			t.Fatal("missingproblem")
		}
		return ok
	}
	if !decode(raw) || !decode(strings.Replace(raw, `"revision":1`, `"revision":1,"playground_mcp_servers":["reference"]`, 1)) {
		t.Fatal("validref")
	}
	for _, v := range []string{strings.Replace(raw, `"system_prompt":`, `"System_Prompt":`, 1), strings.Replace(raw, `{"prompt_id":"policy.static","owner_team":"platform","revision":1}`, `null`, 1), strings.Replace(raw, `"revision":1`, `"revision":null`, 1), strings.Replace(raw, `"revision":1`, `"revision":1,"revision":2`, 1), strings.Replace(raw, `"prompt_id":`, `"PROMPT_ID":`, 1), strings.TrimSuffix(raw, "}") + `,"model":{"id":"public","targets":[]}}`, strings.TrimSuffix(raw, "}") + `,"Model":{"id":"public","targets":[]}}`} {
		if decode(v) {
			t.Fatal("ambiguousref")
		}
	}
	s, cookie := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["admin_model_editor"] = true })
	for _, v := range []string{"19", "20"} {
		got := adminGet(s, "/api/v1/admin/config?parameter_catalog_version="+v, cookie)
		var out struct {
			Infrastructure struct {
				Catalog json.RawMessage `json:"parameter_catalog"`
			} `json:"infrastructure"`
			Access map[string]bool `json:"system_prompt_access"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatal(got.Code)
		}
		want, _ := json.Marshal(config.ParameterDefinitionsV19())
		if v == "20" {
			want, _ = json.Marshal(config.ParameterDefinitionsV20())
			if len(out.Access) != 1 || !out.Access["write"] {
				t.Fatal("newcap")
			}
		} else if out.Access != nil {
			t.Fatal("oldcapshape")
		}
		if string(want) != string(out.Infrastructure.Catalog) {
			t.Fatal("catalog")
		}
	}
	r := httptest.NewRequest("GET", "/", nil)
	if s.systemPromptAccessView(r, s.config.Load(), adminSession{Role: "operator"})["write"] {
		t.Fatal("operatorbindingright")
	}
}
func TestSystemPromptEffectiveAliasGuardSnapshots(t *testing.T) {
	p := &config.SystemPromptPolicy{PromptID: "policy.static", OwnerTeam: "platform", Revision: 1}
	c := &config.Config{Models: []config.Model{{ID: "bound", SystemPrompt: p}, {ID: "free"}, {ID: "public", AliasOf: "bound"}}}
	before := modelPolicyPresence(c, "public")
	if !config.EqualSystemPromptPolicy(before.SystemPrompt, p) {
		t.Fatal("inheritance")
	}
	c.Models[2] = config.Model{ID: "public", AliasOf: "free"}
	if config.EqualSystemPromptPolicy(before.SystemPrompt, modelPolicyPresence(c, "public").SystemPrompt) {
		t.Fatal("rebindnotguarded")
	}
	c.Models[2] = config.Model{ID: "public"}
	if config.EqualSystemPromptPolicy(before.SystemPrompt, modelPolicyPresence(c, "public").SystemPrompt) {
		t.Fatal("dealiasnotguarded")
	}
	c.Models[2] = config.Model{ID: "public", AliasOf: "bound", Disabled: true}
	if !config.EqualSystemPromptPolicy(before.SystemPrompt, modelPolicyPresence(c, "public").SystemPrompt) {
		t.Fatal("unchangedstagedalias")
	}
}

func TestSystemPromptConfiguredWildcardShadowGuard(t *testing.T) {
	p := &config.SystemPromptPolicy{PromptID: "policy.static", OwnerTeam: "platform", Revision: 1}
	c := &config.Config{Models: []config.Model{{ID: "prefix/*", SystemPrompt: p}, {ID: "prefix/narrow/*", SystemPrompt: &config.SystemPromptPolicy{PromptID: "narrow", OwnerTeam: "platform", Revision: 2}}}}
	before := modelPolicyPresence(c, "prefix/name")
	if !config.EqualSystemPromptPolicy(before.SystemPrompt, p) {
		t.Fatal("stagedwildcardmissing")
	}
	if modelPolicyPresence(c, "prefix/narrow/name").SystemPrompt.PromptID != "narrow" {
		t.Fatal("longestprefix")
	}
	c.Models = append(c.Models, config.Model{ID: "prefix/name"})
	if modelPolicyPresence(c, "prefix/name").SystemPrompt != nil {
		t.Fatal("exactshadow")
	}
	if modelPolicyPresence(c, "prefix/../name").SystemPrompt != nil {
		t.Fatal("invalidsuffix")
	}
}
