package promptlabels

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// Reading a prompt's labels (GET /api/admin/prompts/{id}/labels) is a
// console step: it had a fixed 5 s and now follows
// storage.database.admin_timeout (AdminStoreContext). With the labels held
// 5.6 s, the fixture's generous admin_timeout (30 s) admits the read; the
// fixed 5 s answered 503.
func TestPromptLabelsStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	s, _, admin := gatewaytest.OwnershipFixture(t, gateway.New, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	gatewaytest.Running(s).Features["prompt_registry"] = true
	gatewaytest.Running(s).Features["prompt_management"] = true
	gatewaytest.Running(s).Features[config.PromptLabelsFlag] = true
	var team struct{ ID string }
	created := gatewaytest.AdminRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Support"}`)
	if created.Code != 201 || json.Unmarshal(created.Body.Bytes(), &team) != nil {
		t.Fatal("team", created.Code, created.Body.String())
	}
	body, _ := json.Marshal(map[string]any{"version": 0, "expected_base_fingerprint": "", "prompt": map[string]any{
		"id": "support", "team": team.ID, "name": "Support", "disabled": false, "schema_profile": "flat_strings_v1",
		"messages":  []map[string]string{{"role": "user", "content": "Question: {{question}}"}},
		"variables": map[string]any{"question": map[string]any{"required": true, "max_length": 200}},
	}})
	if got := gatewaytest.AdminRequest(s, "PUT", "/api/admin/prompts/support", admin, csrf, string(body)); got.Code != 200 {
		t.Fatal("save the prompt", got.Code, got.Body.String())
	}
	if got := gatewaytest.AdminRequest(s, "PUT", "/api/admin/prompts/support/labels/staging", admin, csrf, `{"revision":1}`); got.Code != 200 {
		t.Fatal("deploy staging", got.Code, got.Body.String())
	}
	released := gatewaytest.HoldTables(t, 5600*time.Millisecond, "gateway_prompt_labels")
	start := time.Now()
	got := gatewaytest.AdminRequest(s, "GET", "/api/admin/prompts/support/labels", admin, csrf, "")
	took := time.Since(start)
	<-released
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"staging"`) {
		t.Fatal("the labels held 5.6 s under a 30 s admin_timeout", got.Code, got.Body.String(), took)
	}
	if took < 5*time.Second {
		t.Fatal("the read did not wait for the held labels", took)
	}
}
