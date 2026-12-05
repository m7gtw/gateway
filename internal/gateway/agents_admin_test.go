package gateway

import (
	"strconv"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestManagedAgentsLifecyclePostgres(t *testing.T) {
	var seen []string
	agent := fakeAgent(t, &seen)
	s, _, admin := ownershipFixture(t, "http://localhost:1/v1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("MANAGED_AGENT_TOKEN", "managed-secret")
	yamlAgent := config.Agent{ID: "declared", Name: "Declared", URL: agent.URL + "/rpc", Teams: []string{"platform"}}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		c.Features["a2a_agents"] = true
		c.Agents = []config.Agent{yamlAgent}
	}
	k := &s.config.Load().Keys[0]
	k.Team, k.Scopes = "platform", append(k.Scopes, "agents:invoke")
	write := func(method, path, body string) string {
		got := adminProviderRequest(s, method, path, admin, csrf, body)
		return strconv.Itoa(got.Code) + " " + got.Body.String()
	}
	v := func() string { return jsonInt(s.version.Load()) }
	invoke := func(id string) int {
		return call(s, "POST", "/a2a/"+id, testToken, `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{}}`).Code
	}
	body := `{"id":"helper","name":"Helper","url":"` + agent.URL + `/rpc","auth_header":"Authorization","secret_env":"MANAGED_AGENT_TOKEN","teams":["platform"],"disabled":false}`
	if got := write("PUT", "/api/v1/admin/agents/helper", `{"version":`+v()+`,"agent":`+body+`}`); !strings.HasPrefix(got, "200") {
		t.Fatal("create", got)
	}
	if code := invoke("helper"); code != 200 || seen[len(seen)-1] != "POST /rpc Bearer managed-secret" {
		t.Fatal("invoke managed agent", code, seen)
	}
	list := adminGet(s, "/api/v1/admin/agents", admin).Body.String()
	if !strings.Contains(list, `"source":"console"`) || !strings.Contains(list, `"secret_env":"MANAGED_AGENT_TOKEN"`) || strings.Contains(list, "managed-secret") {
		t.Fatal("list", list)
	}
	// Kill switch: the agent stops answering at once, then comes back.
	if got := write("POST", "/api/v1/admin/agents/helper/kill_switch", `{"version":`+v()+`,"disabled":true}`); !strings.HasPrefix(got, "200") || invoke("helper") != 404 {
		t.Fatal("kill switch", got)
	}
	if got := write("POST", "/api/v1/admin/agents/helper/kill_switch", `{"version":`+v()+`,"disabled":false}`); !strings.HasPrefix(got, "200") || invoke("helper") != 200 {
		t.Fatal("re-enable", got)
	}
	// A YAML agent can be switched off from the console and reverted.
	if got := write("POST", "/api/v1/admin/agents/declared/kill_switch", `{"version":`+v()+`,"disabled":true}`); !strings.HasPrefix(got, "200") || invoke("declared") != 404 {
		t.Fatal("kill YAML agent", got)
	}
	if got := write("DELETE", "/api/v1/admin/agents/declared", `{"version":`+v()+`}`); !strings.HasPrefix(got, "200") || invoke("declared") != 200 {
		t.Fatal("revert YAML agent", got)
	}
	for name, bad := range map[string]string{
		"public http":   `{"version":` + v() + `,"agent":{"id":"x","name":"X","url":"http://agents.example/rpc","teams":["platform"]}}`,
		"unknown field": `{"version":` + v() + `,"agent":{"id":"x","name":"X","url":"https://a.example/rpc","teams":["platform"],"api_key":"inline"}}`,
		"stale version": `{"version":0,"agent":{"id":"x","name":"X","url":"https://a.example/rpc","teams":["platform"]}}`,
	} {
		if got := write("PUT", "/api/v1/admin/agents/x", bad); strings.HasPrefix(got, "200") {
			t.Errorf("%s accepted: %s", name, got)
		}
	}
	if got := write("DELETE", "/api/v1/admin/agents/helper", `{"version":`+v()+`}`); !strings.HasPrefix(got, "200") || invoke("helper") != 404 {
		t.Fatal("delete", got)
	}
}
