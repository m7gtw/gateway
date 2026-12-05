package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestPromptLabelsPostgres(t *testing.T)           { runPromptLabels(t, false) }
func TestPromptLabelsPostgresClickHouse(t *testing.T) { runPromptLabels(t, true) }

// Prompt labels and Deploy to, on PostgreSQL 16 and with the analytics store: a label points
// at one revision of the team's prompt; Deploy to moves it (from a
// revision or another label), audited, with prompt_label_deployed; the
// prompt API reads and renders by label, an unpublished revision too; a
// request rendered by label records it on the usage row and the request
// span (prompt.label); nothing of another organization is read, moved or
// rendered, and a member without the delegated publish right moves
// nothing.
func runPromptLabels(t *testing.T, analyticsStore bool) {
	l := newPromptLab(t, analyticsStore)
	ctx := context.Background()
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features[config.PromptTrackingFlag] = true
		c.Features[config.PromptEventsFlag] = true
		c.Features["prompt_scoped_read"] = true
		c.Features["prompt_scoped_write"] = true
		c.Alerting.Channels[0].Events = append(c.Alerting.Channels[0].Events, config.PromptLabelDeployedEvent)
	})
	v := l.savePrompt("support", l.acmeTeam, "Question: {{question}}", 0)
	v = l.publishPrompt("support", v, 1)
	l.savePrompt("support", l.acmeTeam, "Q: {{question}}", v) // revision 2, a draft
	gv := l.savePrompt("gsupport", l.globTeam, "Globex: {{question}}", 0)
	l.publishPrompt("gsupport", gv, 1)

	deploy := func(cookie, csrf, id, label, body string) *httptest.ResponseRecorder {
		return l.do(cookie, csrf, "PUT", "/api/v1/admin/prompts/"+id+"/labels/"+label, body)
	}
	renderBy := func(token, id, label string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]any{"variables": map[string]string{"question": "Where is my order?", "context": "Orders ship in 2 days."}, "label": label})
		r := httptest.NewRequest("POST", "/v1/prompts/"+id+"/render", strings.NewReader(string(raw)))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		return w
	}
	// The flag off: 404 for the admin routes and the label of the API.
	if got := deploy(l.admin, l.csrf, "support", "production", `{"revision":1}`); got.Code != 404 {
		t.Fatal("deploy with the flag off", got.Code, got.Body.String())
	}
	if got := renderBy(testToken, "support", "production"); got.Code != 404 {
		t.Fatal("render by label with the flag off", got.Code)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[config.PromptLabelsFlag] = true })

	// Deploy to: production at the published revision, staging at the draft.
	if got := deploy(l.admin, l.csrf, "support", "production", `{"revision":1,"expected_revision":0}`); got.Code != 200 {
		t.Fatal("deploy production", got.Code, got.Body.String())
	}
	if got := deploy(l.admin, l.csrf, "support", "staging", `{"revision":2}`); got.Code != 200 {
		t.Fatal("deploy staging", got.Code, got.Body.String())
	}
	// A stale expectation, a missing revision, both a revision and a
	// label, an invalid label name.
	if got := deploy(l.admin, l.csrf, "support", "production", `{"revision":2,"expected_revision":2}`); got.Code != 409 {
		t.Fatal("stale expectation", got.Code)
	}
	if got := deploy(l.admin, l.csrf, "support", "production", `{"revision":9}`); got.Code != 404 {
		t.Fatal("a revision that does not exist", got.Code)
	}
	if got := deploy(l.admin, l.csrf, "support", "production", `{"revision":2,"from_label":"staging"}`); got.Code != 400 {
		t.Fatal("revision and label", got.Code)
	}
	if got := deploy(l.admin, l.csrf, "support", "Prod", `{"revision":1}`); got.Code != 400 {
		t.Fatal("invalid label", got.Code)
	}
	// Promote staging to production.
	got := deploy(l.admin, l.csrf, "support", "production", `{"from_label":"staging","expected_revision":1}`)
	var moved struct {
		Label    store.PromptLabel `json:"label"`
		Previous int               `json:"previous_revision"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &moved)
	if got.Code != 200 || moved.Label.Revision != 2 || moved.Previous != 1 || moved.Label.Version != 2 {
		t.Fatalf("promote staging to production: %d %s", got.Code, got.Body.String())
	}
	// Audited, and reported with the label for the channels and rules.
	if n := l.count(`SELECT count(*) FROM gateway_identity_audit WHERE action='prompt_label.deploy' AND target_id LIKE 'prompt:support label:%'`); n != 3 {
		t.Fatal("audited moves", n)
	}
	var detail map[string]string
	var raw []byte
	if err := l.sql.QueryRow(ctx, `SELECT detail FROM gateway_alert_events WHERE event=$1 AND subject='support' ORDER BY created_at DESC LIMIT 1`, config.PromptLabelDeployedEvent).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(raw, &detail)
	if detail["label"] != "production" || detail["revision"] != "2" || detail["previous_revision"] != "1" || detail["team"] != l.acmeTeam || detail["organization"] != l.acme {
		t.Fatalf("the event %v", detail)
	}
	labelEvents := func() int {
		return l.count(`SELECT count(*) FROM gateway_alert_events WHERE event=$1 AND subject='support'`, config.PromptLabelDeployedEvent)
	}
	if n := labelEvents(); n != 3 {
		t.Fatal("one event per move", n)
	}
	// Deploying a label where it already is changes and reports nothing.
	if got := deploy(l.admin, l.csrf, "support", "production", `{"revision":2}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"previous_revision":2`) || labelEvents() != 3 {
		t.Fatal("a move to the same revision", got.Code, got.Body.String(), labelEvents())
	}
	// expected_version catches a move away and back.
	if got := deploy(l.admin, l.csrf, "support", "production", `{"revision":1,"expected_version":1}`); got.Code != 409 {
		t.Fatal("a stale label version", got.Code)
	}
	// A label removed and deployed again is reported again.
	if got := deploy(l.admin, l.csrf, "support", "canary", `{"revision":1}`); got.Code != 200 {
		t.Fatal("canary", got.Code, got.Body.String())
	}
	if got := l.do(l.admin, l.csrf, "DELETE", "/api/v1/admin/prompts/support/labels/canary", ""); got.Code != 204 {
		t.Fatal("remove canary", got.Code)
	}
	if got := deploy(l.admin, l.csrf, "support", "canary", `{"revision":1}`); got.Code != 200 || labelEvents() != 5 {
		t.Fatal("canary again", got.Code, labelEvents())
	}
	if got := l.do(l.admin, l.csrf, "DELETE", "/api/v1/admin/prompts/support/labels/canary", ""); got.Code != 204 {
		t.Fatal("remove canary again", got.Code)
	}
	// The labels, read by the owner team's reader; Globex reads nothing.
	list := func(cookie string) (int, []store.PromptLabel) {
		got := adminGet(l.s, "/api/v1/admin/prompts/support/labels", cookie)
		var out struct {
			Labels []store.PromptLabel `json:"labels"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out.Labels
	}
	if code, labels := list(l.acmeUser); code != 200 || len(labels) != 2 || labels[0].Label != "production" || labels[0].Revision != 2 || labels[1].Label != "staging" {
		t.Fatalf("Acme reads its labels: %d %+v", code, labels)
	}
	if code, labels := list(l.globexUser); code != 404 || len(labels) != 0 {
		t.Fatal("Globex reads Acme's labels", code, labels)
	}
	// Neither Globex nor an Acme member without the delegated publish
	// right moves a label.
	if got := deploy(l.globexUser, l.globexUserCSRF, "support", "production", `{"revision":1}`); got.Code != 404 && got.Code != 403 {
		t.Fatal("Globex moves Acme's label", got.Code, got.Body.String())
	}
	if got := deploy(l.acmeUser, l.acmeUserCSRF, "support", "production", `{"revision":1}`); got.Code != 403 {
		t.Fatal("a member without the publish right moves a label", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT revision FROM gateway_prompt_labels WHERE prompt_id='support' AND label='production'`); n != 2 {
		t.Fatal("the refused moves changed the label", n)
	}

	// The prompt API by label: the draft revision behind staging renders.
	got = renderBy(testToken, "support", "staging")
	var rendered struct {
		Revision int                 `json:"revision"`
		Label    string              `json:"label"`
		Messages []map[string]string `json:"messages"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &rendered)
	token := got.Header().Get(promptRenderHeader)
	if got.Code != 200 || rendered.Revision != 2 || rendered.Label != "staging" || !strings.HasPrefix(token, promptRenderPrefix) || !strings.Contains(rendered.Messages[1]["content"], "Q: Where is my order?") {
		t.Fatalf("render by label: %d %s", got.Code, got.Body.String())
	}
	r := httptest.NewRequest("GET", "/v1/prompts/support?label=production", nil)
	r.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"label":"production"`) || !strings.Contains(w.Body.String(), `"revision":2`) {
		t.Fatal("read by label", w.Code, w.Body.String())
	}
	// Globex's key renders none of Acme's labels; an unknown label is 404.
	if got := renderBy(globexToken, "support", "staging"); got.Code != 404 {
		t.Fatal("Globex renders Acme's label", got.Code)
	}
	if got := renderBy(testToken, "support", "canary"); got.Code != 404 {
		t.Fatal("an unknown label", got.Code)
	}
	if got := renderBy(testToken, "support", "Staging"); got.Code != 400 {
		t.Fatal("an invalid label", got.Code)
	}
	// A request rendered by label records the label it resolved.
	if got := l.chatWith(testToken, "pl-staging", rendered.Messages, map[string]string{promptRenderHeader: token}); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.waitFor("the usage row and the request span", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='pl-staging' AND prompt_label='staging' AND prompt_revision=2 AND prompt_source='rendered'`) == 1 &&
			(analyticsStore || l.count(`SELECT count(*) FROM gateway_spans WHERE kind='request' AND request_id='pl-staging' AND attributes->>'prompt_label'='staging'`) == 1)
	})
	// The query field, in the request log and over the spans.
	from := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	logs := adminGet(l.s, "/api/admin/logs?from="+from+"&q="+urlQuery("prompt.label:staging"), l.admin)
	if logs.Code != 200 || !strings.Contains(logs.Body.String(), "pl-staging") {
		t.Fatal("prompt.label in the request log", logs.Code, logs.Body.String())
	}
	seen := 0
	deadline := time.Now().Add(15 * time.Second)
	for seen != 1 && time.Now().Before(deadline) {
		a, _, _ := l.explore(l.admin, "spans", "span.kind:request prompt.label:staging")
		seen = len(a.Data)
		time.Sleep(100 * time.Millisecond)
	}
	if seen != 1 {
		t.Fatal("prompt.label over the spans", seen)
	}
	if !analyticsStore {
		a := (&qualityLab{resultsLab: l}).query(l.admin, "group_by=prompt_label&metrics=requests&from="+from)
		found := false
		for _, row := range a.Rows {
			if len(row) > 1 && row[0] == "staging" {
				found = true
			}
		}
		if !found {
			t.Fatalf("the analytics dimension prompt_label: %+v", a.Rows)
		}
	}
	// Removing a label: audited, then the label renders nothing.
	if got := l.do(l.admin, l.csrf, "DELETE", "/api/v1/admin/prompts/support/labels/staging", ""); got.Code != 204 {
		t.Fatal("remove", got.Code, got.Body.String())
	}
	if got := l.do(l.admin, l.csrf, "DELETE", "/api/v1/admin/prompts/support/labels/staging", ""); got.Code != 404 {
		t.Fatal("remove again", got.Code)
	}
	if got := renderBy(testToken, "support", "staging"); got.Code != 404 {
		t.Fatal("a removed label renders", got.Code)
	}
	if n := l.count(`SELECT count(*) FROM gateway_identity_audit WHERE action='prompt_label.remove' AND target_id='prompt:support label:staging revision:2'`); n != 1 {
		t.Fatal("audited removal", n)
	}
	// Deleting the prompt takes its labels with it: a later prompt of the
	// same ID does not come back live through them.
	st := adminGet(l.s, "/api/admin/prompts/support", l.admin)
	var current struct {
		Entry promptEntry `json:"entry"`
	}
	_ = json.Unmarshal(st.Body.Bytes(), &current)
	if got := l.asAdmin("DELETE", "/api/admin/prompts/support", `{"version":`+strconv.FormatInt(current.Entry.Version, 10)+`,"expected_base_fingerprint":""}`); got.Code != 200 {
		t.Fatal("delete", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_prompt_labels WHERE prompt_id='support'`); n != 0 {
		t.Fatal("labels outlived their prompt", n)
	}
}
