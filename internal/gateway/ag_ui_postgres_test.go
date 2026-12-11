package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// An AG-UI agent is managed like an A2A agent: created with its protocol
// from the admin API, probed, switched off and removed; the probe never
// starts a run.
func TestManagedAGUIAgentsLifecyclePostgres(t *testing.T) {
	agent := &fakeAGUIAgent{}
	url := agent.serve(t)
	s, _, admin := ownershipFixture(t, "http://localhost:1/v1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("AGENT_CREDENTIAL_MANAGED_AGUI", "managed-secret")
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		// Only the AG-UI flag: the registry does not depend on A2A.
		c.Features["a2a_agents"], c.Features["ag_ui_agents"] = false, true
		c.Agents = nil
	}
	k := &s.config.Load().Keys[0]
	k.Team, k.Scopes = "platform", append(k.Scopes, "agents:invoke")
	write := func(method, path, body string) string {
		got := adminProviderRequest(s, method, path, admin, csrf, body)
		return strconv.Itoa(got.Code) + " " + got.Body.String()
	}
	v := func() string { return jsonInt(s.version.Load()) }
	const input = `{"threadId":"t1","runId":"r1"}`
	run := func(id string) int { return call(s, "POST", "/ag-ui/"+id, testToken, input).Code }
	put := func(id, fields string) string {
		return write("PUT", "/api/v1/admin/agents/"+id, `{"version":`+v()+`,"agent":{"id":"`+id+`","name":"Agent",`+fields+`,"teams":["platform"],"disabled":false}}`)
	}
	if got := put("chat", `"protocol":"ag_ui","url":"`+url+`/run","auth_header":"Authorization","secret_env":"AGENT_CREDENTIAL_MANAGED_AGUI"`); !strings.HasPrefix(got, "200") {
		t.Fatal("create", got)
	}
	if code := run("chat"); code != 200 {
		t.Fatal("run managed agent", code)
	}
	if seen, body := agent.last(); seen != "POST /run Bearer managed-secret text/event-stream" || body != input {
		t.Fatal("agent call", seen, body)
	}
	var list struct {
		Data []map[string]any `json:"data"`
	}
	raw := adminGet(s, "/api/v1/admin/agents", admin).Body.String()
	if json.Unmarshal([]byte(raw), &list) != nil || len(list.Data) != 1 || list.Data[0]["protocol"] != "ag_ui" || list.Data[0]["protocol_enabled"] != true || list.Data[0]["source"] != "console" || strings.Contains(raw, "managed-secret") {
		t.Fatal("list", raw)
	}
	// The connection test probes without starting a run.
	before := agent.calls()
	probe := write("POST", "/api/v1/admin/agents/chat/test", "")
	if !strings.HasPrefix(probe, "200") || !strings.Contains(probe, `"ok":true`) || !strings.Contains(probe, `"protocol":"ag_ui"`) || !strings.Contains(probe, `"status":405`) {
		t.Fatal("probe", probe)
	}
	if seen, _ := agent.last(); agent.calls() != before+1 || seen != "GET /run Bearer managed-secret text/event-stream" {
		t.Fatal("probe call", seen)
	}
	for name, tc := range map[string][2]string{
		"wrong path":         {`"protocol":"ag_ui","url":"` + url + `/missing"`, "no agent at this URL"},
		"refused credential": {`"protocol":"ag_ui","url":"` + url + `/locked"`, "refused the credential"},
		"unreachable":        {`"protocol":"ag_ui","url":"http://127.0.0.1:1/run"`, "unreachable"},
	} {
		if got := put("probe", tc[0]); !strings.HasPrefix(got, "200") {
			t.Fatal(name, "save", got)
		}
		if got := write("POST", "/api/v1/admin/agents/probe/test", ""); !strings.HasPrefix(got, "200") || !strings.Contains(got, `"ok":false`) || !strings.Contains(got, tc[1]) {
			t.Fatal(name, "probe", got)
		}
	}
	// A thread that cannot be recorded is not run, in single-tenant mode
	// too: left unbound, another team could claim it later.
	before = agent.calls()
	release := lockTables(t, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"), "gateway_a2a_bindings")
	if got := call(s, "POST", "/ag-ui/chat", testToken, input); got.Code != 503 || !strings.Contains(got.Body.String(), "storage_unavailable") || agent.calls() != before {
		t.Fatal("run with thread storage stalled", got.Code, got.Body.String(), agent.calls()-before)
	}
	release()
	if code := run("chat"); code != 200 {
		t.Fatal("run after storage came back", code)
	}
	// The kill switch keeps the protocol.
	if got := write("POST", "/api/v1/admin/agents/chat/kill_switch", `{"version":`+v()+`,"disabled":true}`); !strings.HasPrefix(got, "200") || run("chat") != 404 {
		t.Fatal("kill switch", got)
	}
	if got := write("POST", "/api/v1/admin/agents/chat/kill_switch", `{"version":`+v()+`,"disabled":false}`); !strings.HasPrefix(got, "200") || run("chat") != 200 {
		t.Fatal("re-enable", got)
	}
	// Saving twice records one agent (the write is idempotent).
	for range 2 {
		if got := put("chat", `"protocol":"ag_ui","url":"`+url+`/run","auth_header":"Authorization","secret_env":"AGENT_CREDENTIAL_MANAGED_AGUI"`); !strings.HasPrefix(got, "200") {
			t.Fatal("save again", got)
		}
	}
	if n := strings.Count(adminGet(s, "/api/v1/admin/agents", admin).Body.String(), `"id":"chat"`); n != 1 {
		t.Fatal("agent stored", n, "times")
	}
	for name, fields := range map[string]string{
		"unknown protocol": `"protocol":"acp","url":"` + url + `/run"`,
		"card on AG-UI":    `"protocol":"ag_ui","url":"` + url + `/run","card_url":"` + url + `/.well-known/agent-card.json"`,
	} {
		if got := put("bad", fields); !strings.HasPrefix(got, "422") {
			t.Errorf("%s accepted: %s", name, got)
		}
	}
	// With the flag off the agent stays registered and stops answering.
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Features["a2a_agents"], c.Features["ag_ui_agents"] = true, false
	}
	raw = adminGet(s, "/api/v1/admin/agents", admin).Body.String()
	if run("chat") != 404 || !strings.Contains(raw, `"id":"chat"`) || !strings.Contains(raw, `"protocol_enabled":false`) {
		t.Fatal("flag off", raw)
	}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Features["ag_ui_agents"] = true
	}
	if got := write("DELETE", "/api/v1/admin/agents/chat", `{"version":`+v()+`}`); !strings.HasPrefix(got, "200") || run("chat") != 404 {
		t.Fatal("delete", got)
	}
}

// An AG-UI agent shared by teams of two organizations: a thread belongs to
// the team that first names it, and the other organization's run on it
// answers 404 before reaching the agent. Single-tenant mode forwards every
// run, and a thread started there keeps its team when the mode turns on.
func TestOrganizationIsolationAGUIThreadsPostgres(t *testing.T) {
	up := &recordingUpstream{}
	l := newTenantLab(t, up.serve(t))
	agent := &fakeAGUIAgent{}
	url := agent.serve(t)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["ag_ui_agents"] = true
		c.Agents = []config.Agent{
			{ID: "shared", Name: "Shared", Protocol: "ag_ui", URL: url + "/run", Teams: []string{l.acmeTeam, l.globTeam}},
			{ID: "second", Name: "Second", Protocol: "ag_ui", URL: url + "/run", Teams: []string{l.acmeTeam, l.globTeam}},
		}
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "agents:invoke")
		}
	})
	run := func(token, agentID, body string) (int, string) {
		t.Helper()
		got := l.send(token, "POST", "/ag-ui/"+agentID, "", body)
		return got.Code, got.Body.String()
	}
	if code, body := run(globexToken, "shared", `{"threadId":"globex-plan","runId":"r1"}`); code != 200 || body != aguiEvents {
		t.Fatal("Globex run", code, body)
	}
	if code, _ := run(globexToken, "shared", `{"threadId":"kelvin-k","runId":"r1"}`); code != 200 {
		t.Fatal("Globex's second thread", code)
	}
	before := agent.calls()
	for name, body := range map[string]string{
		"same thread":   `{"threadId":"globex-plan","runId":"r2"}`,
		"snake case":    `{"thread_id":"globex-plan","runId":"r2"}`,
		"with messages": `{"runId":"r2","messages":[{"id":"m","role":"user","content":"show me the plan"}],"threadId":"globex-plan"}`,
		// An agent that keeps threads case-insensitively would resolve
		// this to Globex's thread.
		"another case": `{"threadId":"GLOBEX-Plan","runId":"r2"}`,
	} {
		if code, answer := run(testToken, "shared", body); code != 404 || !strings.Contains(answer, "thread_not_found") {
			t.Fatal("Acme", name, "reached Globex's thread", code, answer)
		}
	}
	// Case is Unicode case, not only ASCII: the Kelvin sign folds to k.
	if code, answer := run(testToken, "shared", `{"threadId":"kelvin-\u212a","runId":"r2"}`); code != 404 || !strings.Contains(answer, "thread_not_found") {
		t.Fatal("Acme reached Globex's thread through a folded letter", code, answer)
	}
	// A thread named ambiguously is refused, not guessed.
	for name, body := range map[string]string{
		"repeated":     `{"threadId":"acme-own","threadId":"globex-plan"}`,
		"two spelling": `{"threadId":"acme-own","thread_id":"globex-plan"}`,
		"other case":   `{"threadId":"acme-own","THREADID":"globex-plan"}`,
		"NUL":          `{"threadId":"globex-plan\u0000"}`,
	} {
		if code, answer := run(testToken, "shared", body); code != 400 || !strings.Contains(answer, "invalid_run_input") {
			t.Fatal("ambiguous thread", name, code, answer)
		}
	}
	if agent.calls() != before {
		t.Fatal("a refused run reached the agent", agent.calls()-before)
	}
	// Globex continues its thread; Acme has threads of its own; the same
	// thread name on another agent is another thread.
	for name, tc := range map[string][3]string{
		"Globex continues":       {globexToken, "shared", "globex-plan"},
		"Acme's own thread":      {testToken, "shared", "acme-own"},
		"Acme continues":         {testToken, "shared", "acme-own"},
		"same name, other agent": {testToken, "second", "globex-plan"},
	} {
		if code, body := run(tc[0], tc[1], `{"threadId":"`+tc[2]+`","runId":"r"}`); code != 200 || body != aguiEvents {
			t.Fatal(name, code, body)
		}
	}
	if code, _ := run(globexToken, "shared", `{"threadId":"acme-own","runId":"r"}`); code != 404 {
		t.Fatal("Globex reached Acme's thread", code)
	}
	// Two teams naming a new thread at the same moment: exactly one owns it.
	for round := range 5 {
		thread := `{"threadId":"race-` + strconv.Itoa(round) + `","runId":"r"}`
		codes := make(chan [2]int, 1)
		go func() {
			code, _ := run(globexToken, "second", thread)
			codes <- [2]int{code, 0}
		}()
		acme, _ := run(testToken, "second", thread)
		globex := (<-codes)[0]
		if !(acme == 200 && globex == 404 || acme == 404 && globex == 200) {
			t.Fatal("concurrent first claim", acme, globex)
		}
	}
	// One binding per thread, however many runs (the write is idempotent).
	if n := l.count(`SELECT count(*) FROM gateway_a2a_bindings WHERE agent_id='shared' AND kind='context'`); n != 3 {
		t.Fatal("thread bindings", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_a2a_bindings WHERE agent_id='shared' AND ref_id='GLOBEX-PLAN' AND team_id=$1`, l.globTeam); n != 1 {
		t.Fatal("Globex's thread is not bound to its team", n)
	}
	// The run is in the request log under the agent, for the caller's
	// team and organization.
	l.waitFor("the AG-UI usage row", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE operation='ag_ui' AND model='agent:shared' AND status=200 AND team=$1`, l.globTeam) == 3
	})
	// Single-tenant mode forwards every run, and still binds new threads.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["organization_admins"] = false })
	if code, _ := run(testToken, "shared", `{"threadId":"globex-plan","runId":"r"}`); code != 200 {
		t.Fatal("single-tenant run", code)
	}
	if code, _ := run(globexToken, "shared", `{"threadId":"started-single","runId":"r"}`); code != 200 {
		t.Fatal("single-tenant new thread", code)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["organization_admins"] = true })
	if code, _ := run(testToken, "shared", `{"threadId":"started-single","runId":"r"}`); code != 404 {
		t.Fatal("a thread started in single-tenant mode lost its team", code)
	}
	if code, _ := run(globexToken, "shared", `{"threadId":"globex-plan","runId":"r"}`); code != 200 {
		t.Fatal("Globex lost its thread", code)
	}
}

// Under plan entitlements each agent protocol is its own right: a plan with
// one serves that protocol's route and lists only its agents.
func TestFeaturePlanAgentProtocolsPostgres(t *testing.T) {
	f := featurePlanFixture(t)
	agui := &fakeAGUIAgent{}
	aguiURL := agui.serve(t)
	var a2aSeen []string
	a2a := fakeAgent(t, &a2aSeen)
	team := f.server.base.Keys[0].Team
	f.server.base.Features["a2a_agents"], f.server.base.Features["ag_ui_agents"] = true, true
	f.server.base.Agents = []config.Agent{
		{ID: "chat", Name: "Chat", Protocol: "ag_ui", URL: aguiURL + "/run", Teams: []string{team}},
		{ID: "echo", Name: "Echo", URL: a2a.URL + "/rpc", Teams: []string{team}},
	}
	f.server.base.Keys[0].Scopes = append(f.server.base.Keys[0].Scopes, "agents:invoke")
	f.server.config.Store(f.server.base)
	if err := f.server.RefreshControl(t.Context()); err != nil {
		t.Fatal(err)
	}
	codes := func() [3]int {
		return [3]int{
			featureInferenceRequest(f.server, "POST", "/ag-ui/chat", testToken, `{"threadId":"t1","runId":"r1"}`).Code,
			featureInferenceRequest(f.server, "POST", "/a2a/echo", testToken, `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{}}`).Code,
			featureInferenceRequest(f.server, "GET", "/v1/agents", testToken, "").Code,
		}
	}
	list := func() string {
		return featureInferenceRequest(f.server, "GET", "/v1/agents", testToken, "").Body.String()
	}
	if got := codes(); got != [3]int{403, 403, 403} || agui.calls() != 0 || len(a2aSeen) != 0 {
		t.Fatal("a plan without agent rights reached an agent", got)
	}
	version := featurePlanGrant(t, f, 0, "ag_ui_agents")
	if got := codes(); got != [3]int{200, 403, 200} || len(a2aSeen) != 0 {
		t.Fatal("AG-UI right", got)
	}
	if got := list(); !strings.Contains(got, `"id":"chat"`) || strings.Contains(got, `"id":"echo"`) {
		t.Fatal("AG-UI right lists", got)
	}
	version = featurePlanGrant(t, f, version, "a2a_agents")
	calls := agui.calls()
	if got := codes(); got != [3]int{403, 200, 200} || agui.calls() != calls {
		t.Fatal("A2A right", got)
	}
	if got := list(); strings.Contains(got, `"id":"chat"`) || !strings.Contains(got, `"id":"echo"`) {
		t.Fatal("A2A right lists", got)
	}
	featurePlanGrant(t, f, version, "a2a_agents", "ag_ui_agents")
	if got := codes(); got != [3]int{200, 200, 200} {
		t.Fatal("both rights", got)
	}
}

// The admin list shows an agent's URL without its query string and
// credentials, and the console edits what the list returned. Saving that
// redacted URL back keeps the stored one, for both protocols; a changed URL
// replaces it, and replace_hidden_url drops the hidden part on purpose.
func TestManagedAgentEditKeepsHiddenURLPartsPostgres(t *testing.T) {
	var mu sync.Mutex
	queries := []string{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		if r.URL.Path == "/run" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Write([]byte(aguiEvents))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"kind":"message","role":"agent","parts":[]}}`))
	}))
	t.Cleanup(upstream.Close)
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		return queries[len(queries)-1]
	}
	s, _, admin := ownershipFixture(t, "http://localhost:1/v1")
	csrf := strings.Split(admin, ".")[1]
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		c.Features["a2a_agents"], c.Features["ag_ui_agents"] = true, true
		c.Agents = nil
	}
	k := &s.config.Load().Keys[0]
	k.Team, k.Scopes = "platform", append(k.Scopes, "agents:invoke")
	v := func() string { return jsonInt(s.version.Load()) }
	put := func(id, protocol, url, extra string) string {
		got := adminProviderRequest(s, "PUT", "/api/v1/admin/agents/"+id, admin, csrf, `{"version":`+v()+extra+`,"agent":{"id":"`+id+`","name":"Edited name","protocol":"`+protocol+`","url":"`+url+`","teams":["platform"],"disabled":false}}`)
		return strconv.Itoa(got.Code) + " " + got.Body.String()
	}
	listed := func(id string) string {
		var list struct {
			Data []struct{ ID, URL string } `json:"data"`
		}
		_ = json.Unmarshal(adminGet(s, "/api/v1/admin/agents", admin).Body.Bytes(), &list)
		for _, a := range list.Data {
			if a.ID == id {
				return a.URL
			}
		}
		return ""
	}
	redacted := func(id string) string {
		var list struct {
			Data []struct {
				ID       string `json:"id"`
				Redacted *bool  `json:"url_redacted"`
			} `json:"data"`
		}
		_ = json.Unmarshal(adminGet(s, "/api/v1/admin/agents", admin).Body.Bytes(), &list)
		for _, a := range list.Data {
			if a.ID == id && a.Redacted != nil {
				return strconv.FormatBool(*a.Redacted)
			}
		}
		return "missing"
	}
	// An agent the YAML declares, overridden from the console for the first
	// time: its hidden part is kept, its card URL's too, and a URL that
	// hides nothing (however it is written) is not reported as redacted.
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Agents = []config.Agent{
			{ID: "declared", Name: "Declared", URL: upstream.URL + "/rpc?from=yaml", CardURL: upstream.URL + "/card?from=yaml", Teams: []string{"platform"}},
			{ID: "plain", Name: "Plain", URL: strings.Replace(upstream.URL, "http://", "HTTP://", 1) + "/rpc", Teams: []string{"platform"}},
		}
	}
	if redacted("declared") != "true" || redacted("plain") != "false" {
		t.Fatal("url_redacted", redacted("declared"), redacted("plain"))
	}
	override := adminProviderRequest(s, "PUT", "/api/v1/admin/agents/declared", admin, csrf, `{"version":`+v()+`,"agent":{"id":"declared","name":"Renamed","url":"`+upstream.URL+`/rpc","card_url":"`+upstream.URL+`/card","teams":["platform"],"disabled":false}}`)
	if override.Code != 200 || strings.Contains(override.Body.String(), "from=yaml") || !strings.Contains(override.Body.String(), `"url_redacted":true`) {
		t.Fatal("first override", override.Code, override.Body.String())
	}
	if got := call(s, "POST", "/a2a/declared", testToken, `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{}}`); got.Code != 200 || last() != "/rpc?from=yaml" {
		t.Fatal("the override dropped the YAML URL's query string", got.Code, last())
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/agents/declared/test", admin, csrf, ""); got.Code != 200 || last() != "/card?from=yaml" {
		t.Fatal("the override dropped the card URL's query string", got.Code, last())
	}
	for _, tc := range []struct{ id, protocol, path, route, body string }{
		{"ui", "ag_ui", "/run", "/ag-ui/ui", `{"threadId":"t1","runId":"r1"}`},
		{"rpc", "a2a", "/rpc", "/a2a/rpc", `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{}}`},
	} {
		stored := upstream.URL + tc.path + "?tenant=acme&sig=hidden-part"
		call := func() string {
			if got := call(s, "POST", tc.route, testToken, tc.body); got.Code != 200 {
				t.Fatal(tc.protocol, "call", got.Code, got.Body.String())
			}
			return last()
		}
		if got := put(tc.id, tc.protocol, stored, ""); !strings.HasPrefix(got, "200") {
			t.Fatal(tc.protocol, "create", got)
		}
		shown := listed(tc.id)
		if shown != upstream.URL+tc.path || call() != tc.path+"?tenant=acme&sig=hidden-part" {
			t.Fatal(tc.protocol, "list or first call", shown, last())
		}
		// The console saves an edit of another field with the URL it was shown.
		if got := put(tc.id, tc.protocol, shown, ""); !strings.HasPrefix(got, "200") || strings.Contains(got, "hidden-part") {
			t.Fatal(tc.protocol, "edit", got)
		}
		if got := call(); got != tc.path+"?tenant=acme&sig=hidden-part" {
			t.Fatal(tc.protocol, "an edit dropped the URL's hidden part:", got)
		}
		// A second identical save changes nothing (idempotent).
		if got := put(tc.id, tc.protocol, shown, ""); !strings.HasPrefix(got, "200") || call() != tc.path+"?tenant=acme&sig=hidden-part" {
			t.Fatal(tc.protocol, "second edit", got, last())
		}
		// A URL the administrator changed replaces the stored one whole.
		if got := put(tc.id, tc.protocol, shown+"?tenant=globex", ""); !strings.HasPrefix(got, "200") || call() != tc.path+"?tenant=globex" {
			t.Fatal(tc.protocol, "changed URL", got, last())
		}
		// Removing the hidden part is an explicit choice.
		if got := put(tc.id, tc.protocol, shown, `,"replace_hidden_url":true`); !strings.HasPrefix(got, "200") || call() != tc.path+"?" {
			t.Fatal(tc.protocol, "explicit removal", got, last())
		}
	}
}
