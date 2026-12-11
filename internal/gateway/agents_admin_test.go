package gateway

import (
	"os"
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
	t.Setenv("AGENT_CREDENTIAL_MANAGED", "managed-secret")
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
	body := `{"id":"helper","name":"Helper","url":"` + agent.URL + `/rpc","auth_header":"Authorization","secret_env":"AGENT_CREDENTIAL_MANAGED","teams":["platform"],"disabled":false}`
	if got := write("PUT", "/api/v1/admin/agents/helper", `{"version":`+v()+`,"agent":`+body+`}`); !strings.HasPrefix(got, "200") {
		t.Fatal("create", got)
	}
	if code := invoke("helper"); code != 200 || seen[len(seen)-1] != "POST /rpc Bearer managed-secret" {
		t.Fatal("invoke managed agent", code, seen)
	}
	list := adminGet(s, "/api/v1/admin/agents", admin).Body.String()
	if !strings.Contains(list, `"source":"console"`) || !strings.Contains(list, `"secret_env":"AGENT_CREDENTIAL_MANAGED"`) || strings.Contains(list, "managed-secret") {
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
	// A guardrail naming the YAML agent does not stop the revert: the
	// agent stays, as YAML declares it.
	guardOn := func(target string) {
		editLiveConfig(s, func(c *liveConfig) {
			c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Models: []string{target}}}
		})
	}
	guardOn("agent:declared")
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
	// A guardrail naming a console agent keeps it: without it the
	// configuration would not load.
	guardOn("agent:helper")
	if got := write("DELETE", "/api/v1/admin/agents/helper", `{"version":`+v()+`}`); !strings.HasPrefix(got, "422") || !strings.Contains(got, "agent_in_use") || invoke("helper") != 200 {
		t.Fatal("referenced delete", got)
	}
	editLiveConfig(s, func(c *liveConfig) { c.Guardrails = nil })
	if got := write("DELETE", "/api/v1/admin/agents/helper", `{"version":`+v()+`}`); !strings.HasPrefix(got, "200") || invoke("helper") != 404 {
		t.Fatal("delete", got)
	}
}

// secret_env from the API never names an arbitrary variable of the
// process: the gateway would send its value (here the database URL) to an
// agent URL the same write chooses. A write keeps or clears the variable
// the agent already uses, or names one under AGENT_CREDENTIAL_.
func TestAgentSecretEnvFromTheAPIIsNeverAnArbitraryVariable(t *testing.T) {
	var seen []string
	agent := fakeAgent(t, &seen)
	s, _, admin := ownershipFixture(t, "http://localhost:1/v1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("SUPPORT_AGENT_TOKEN", "declared-"+"secret")
	t.Setenv("AGENT_CREDENTIAL_PROBE", "probe-"+"secret")
	declared := config.Agent{ID: "declared", Name: "Declared", URL: agent.URL + "/rpc", AuthHeader: "Authorization", SecretEnv: "SUPPORT_AGENT_TOKEN", Teams: []string{"platform"}}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		c.Features["a2a_agents"] = true
		c.Agents = []config.Agent{declared}
	}
	k := &s.config.Load().Keys[0]
	k.Team, k.Scopes = "platform", append(k.Scopes, "agents:invoke")
	put := func(id, secretEnv string) (int, string) {
		body := `{"version":` + jsonInt(s.version.Load()) + `,"agent":{"id":"` + id + `","name":"Agent","url":"` + agent.URL + `/rpc","auth_header":"Authorization","secret_env":"` + secretEnv + `","teams":["platform"]}}`
		got := adminProviderRequest(s, "PUT", "/api/v1/admin/agents/"+id, admin, csrf, body)
		return got.Code, got.Body.String()
	}
	invoke := func(id string) int {
		return call(s, "POST", "/a2a/"+id, testToken, `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{}}`).Code
	}
	for name, tc := range map[string]struct{ id, env string }{
		"the database URL":                   {"probe", "TEST_OWNERSHIP_DATABASE_URL"},
		"the bare prefix":                    {"probe", "AGENT_CREDENTIAL_"},
		"another agent's variable":           {"probe", "SUPPORT_AGENT_TOKEN"},
		"a declared agent, another variable": {"declared", "TEST_OWNERSHIP_DATABASE_URL"},
	} {
		if code, body := put(tc.id, tc.env); code != 422 || !strings.Contains(body, "agent_secret_env_refused") {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if invoke("probe") != 404 {
		t.Fatal("a refused agent was saved")
	}
	// The declared agent keeps its own variable through an edit, and a
	// console agent names one under the prefix.
	if code, body := put("declared", "SUPPORT_AGENT_TOKEN"); code != 200 {
		t.Fatal("keep the declared variable", code, body)
	}
	if code, body := put("probe", "AGENT_CREDENTIAL_PROBE"); code != 200 {
		t.Fatal("a prefixed variable", code, body)
	}
	if invoke("declared") != 200 || invoke("probe") != 200 {
		t.Fatal("invoke", seen)
	}
	// Its current variable stays editable around it.
	if code, body := put("probe", "AGENT_CREDENTIAL_PROBE"); code != 200 {
		t.Fatal("keep the current variable", code, body)
	}
	database := os.Getenv("TEST_OWNERSHIP_DATABASE_URL")
	for _, line := range seen {
		if database != "" && strings.Contains(line, database) {
			t.Fatal("the database URL reached an agent")
		}
	}
	var calls []string
	for _, line := range seen {
		if strings.HasPrefix(line, "POST /rpc") {
			calls = append(calls, line)
		}
	}
	if strings.Join(calls, "\n") != "POST /rpc Bearer declared-secret\nPOST /rpc Bearer probe-secret" {
		t.Fatalf("agent calls %q", seen)
	}
}
