package gateway

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/localinference"

	"github.com/jackc/pgx/v5"
)

// The pool list in YAML, API and console parity, on PostgreSQL. The
// API writes an override that replaces the YAML's list with the global
// version, audit and compare-and-set; what may be executed stays in the
// YAML; and the three permissions sit inside the roles: every reader role
// reads, admin and operator start and stop, only the admin changes pools.
func TestLocalInferenceManagementPostgres(t *testing.T) {
	replica := newFakeReplica(t)
	s, db, admin := ownershipFixture(t, "http://localhost:12345/v1")
	csrf := strings.Split(admin, ".")[1]
	s.base.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"

	if got := adminGet(s, "/api/v1/admin/local-inference", admin); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
		t.Fatal("flag off", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "PUT", "/api/admin/local-inference", admin, csrf, `{"version":0,"pools":[]}`); got.Code != 404 {
		t.Fatal("write with the flag off", got.Code)
	}
	t.Setenv("TEST_PROVIDER_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	editLiveConfig(s, func(c *config.Config) {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_PROVIDER_ENCRYPTION_KEY"
		for _, f := range []string{"local_inference", "routing_strategies", "provider_management", "granular_rbac"} {
			c.Features[f] = true
		}
		c.LocalInference.Supervise = true
		c.LocalInference.ModelDirs = []string{"/models"}
		c.LocalInference.Runtimes.LlamaCpp = "/opt/gateway-test/llama-server"
		c.LocalInference.Runtimes.Container = "/opt/gateway-test/docker"
		c.LocalInference.ContainerImages = []string{"registry.test/vllm:1"}
		c.Providers = append(c.Providers, config.Provider{ID: "taken-r1", Protocol: "openai", BaseURL: "http://localhost:12346/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
	})
	startLocal(t, s)

	type view struct {
		Version int64  `json:"version"`
		Source  string `json:"source"`
		Scope   string `json:"scope"`
		Boot    struct {
			Supervise bool            `json:"supervise"`
			Runtimes  map[string]bool `json:"runtimes"`
			ModelDirs []string        `json:"model_dirs"`
		} `json:"boot"`
		Pools []struct {
			ID       string `json:"id"`
			Replicas []struct {
				ID, State, Reason, Desired string
			} `json:"replica_status"`
			MissingFlags []string `json:"missing_flags"`
			Warnings     []string `json:"warnings"`
		} `json:"pools"`
	}
	read := func(cookie string) view {
		t.Helper()
		got := adminGet(s, "/api/v1/admin/local-inference", cookie)
		if got.Code != 200 {
			t.Fatal("read", got.Code, got.Body.String())
		}
		var v view
		if err := json.Unmarshal(got.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	first := read(admin)
	if first.Source != "default" || len(first.Pools) != 0 || first.Scope != "process" || !first.Boot.Supervise || !first.Boot.Runtimes["llama_cpp"] || first.Boot.Runtimes["mlx"] || first.Boot.ModelDirs[0] != "/models" {
		t.Fatalf("empty view: %+v", first)
	}
	// The executable paths are never served.
	if got := adminGet(s, "/api/v1/admin/local-inference", admin); strings.Contains(got.Body.String(), "/opt/gateway-test") {
		t.Fatal("the view serves a runtime path")
	}

	register := `{"id":"qwen","backend":"vllm","model":"qwen05","alias":"local-qwen","endpoints":[{"url":"` + replica.URL + `/v1","device":"MIG-1111"}]}`
	put := func(cookie, token, body string) (int, string) {
		got := adminProviderRequest(s, "PUT", "/api/admin/local-inference", cookie, token, body)
		return got.Code, got.Body.String()
	}
	version := func() string { return jsonNumber(read(admin).Version) }

	for name, c := range map[string]struct{ body, want string }{
		"extra_args through the API":      {`{"version":` + version() + `,"pools":[{"id":"x","backend":"llama_cpp","mode":"supervise","model":"m","weights":"/models/m.gguf","port_base":14301,"extra_args":["--verbose"]}]}`, "extra_args and api_key_env are set in the gateway YAML only"},
		"a key variable through the API":  {`{"version":` + version() + `,"pools":[{"id":"x","backend":"vllm","model":"m","api_key_env":"TEST_PROVIDER_KEY","endpoints":[{"url":"http://10.0.0.9:8000/v1"}]}]}`, "extra_args and api_key_env are set in the gateway YAML only"},
		"one alias for two pools":         {`{"version":` + version() + `,"pools":[{"id":"x","backend":"vllm","model":"m","alias":"dup","endpoints":[{"url":"http://10.0.0.9:8000/v1"}]},{"id":"y","backend":"vllm","model":"m","alias":"dup","endpoints":[{"url":"http://10.0.0.8:8000/v1"}]}]}`, "one alias belongs to one pool"},
		"weights outside model_dirs":      {`{"version":` + version() + `,"pools":[{"id":"x","backend":"llama_cpp","mode":"supervise","model":"m","weights":"/etc/passwd.gguf","port_base":14301}]}`, "model_dirs"},
		"image outside container_images":  {`{"version":` + version() + `,"pools":[{"id":"x","backend":"vllm","mode":"supervise","model":"m","weights":"/models/m","port_base":14301,"image":"evil/image:1"}]}`, "container_images"},
		"runtime the YAML did not admit":  {`{"version":` + version() + `,"pools":[{"id":"x","backend":"ollama","mode":"supervise","model":"m","weights":"/models/store","port_base":14301}]}`, "runtimes.ollama"},
		"replica takes a connection's ID": {`{"version":` + version() + `,"pools":[{"id":"taken","backend":"vllm","model":"m","endpoints":[{"url":"http://10.0.0.9:8000/v1"}]}]}`, "would take the ID of provider connection"},
	} {
		if code, body := put(admin, csrf, c.body); code != 422 || !strings.Contains(body, c.want) {
			t.Fatalf("%s: %d %s", name, code, body)
		}
	}
	if code, body := put(admin, csrf, `{"version":`+version()+`,"pools":[`+register+`],"runtimes":{"llama_cpp":"/bin/sh"}}`); code != 400 {
		t.Fatalf("a boot setting through the API: %d %s", code, body)
	}
	if code, _ := put(admin, csrf, `{"version":9999,"pools":[`+register+`]}`); code != 409 {
		t.Fatalf("stale version: %d", code)
	}
	if code, _ := put(admin, "wrong", `{"version":`+version()+`,"pools":[`+register+`]}`); code != 403 {
		t.Fatalf("wrong CSRF: %d", code)
	}
	before := read(admin).Version
	if code, body := put(admin, csrf, `{"version":`+jsonNumber(before)+`,"pools":[`+register+`]}`); code != 200 {
		t.Fatalf("save: %d %s", code, body)
	}
	saved := read(admin)
	if saved.Source != "console" || saved.Version != before+1 || len(saved.Pools) != 1 || len(saved.Pools[0].Replicas) != 1 || saved.Pools[0].Replicas[0].ID != "qwen-r1" {
		t.Fatalf("saved view: %+v", saved)
	}
	snapshot, err := db.ControlSnapshot(context.Background())
	if err != nil || snapshot.LocalInference == nil || len(*snapshot.LocalInference) != 1 || (*snapshot.LocalInference)[0].Alias != "local-qwen" {
		t.Fatalf("stored override: %+v %v", snapshot.LocalInference, err)
	}
	var action string
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if err := conn.QueryRow(context.Background(), `SELECT action FROM gateway_control_audit WHERE target_id='local_inference' ORDER BY version DESC LIMIT 1`).Scan(&action); err != nil || action != "local_inference.set" {
		t.Fatalf("audit: %q %v", action, err)
	}
	c := s.config.Load()
	if p := s.providerByID(c, "qwen-r1"); p == nil || p.Source != config.LocalInferenceSource {
		t.Fatalf("derived connection after the save: %+v", p)
	}
	waitReplica(t, s, "qwen-r1", localinference.StateReady)

	// The generated alias follows the pool: the model editor refuses it.
	editLiveConfig(s, func(c *config.Config) { c.Features["admin_model_editor"] = true })
	if got := adminProviderRequest(s, "PUT", "/api/admin/models/local-qwen", admin, csrf, `{"version":`+version()+`,"model":{"id":"local-qwen","targets":[{"provider":"qwen-r1","model":"qwen05"}]}}`); got.Code != 409 || !strings.Contains(got.Body.String(), "model_derived") {
		t.Fatal("generated alias through the model editor", got.Code, got.Body.String())
	}
	// A derived connection has no stored form: the provider API refuses it.
	if got := adminProviderRequest(s, "PUT", "/api/admin/providers/qwen-r1", admin, csrf, `{"version":`+version()+`,"provider":{"id":"qwen-r1","protocol":"openai","base_url":"https://example.org/v1"},"secret":"x"}`); got.Code != 409 || !strings.Contains(got.Body.String(), "provider_derived") {
		t.Fatal("derived provider upsert", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "DELETE", "/api/admin/providers/qwen-r1", admin, csrf, `{"version":`+version()+`}`); got.Code != 409 {
		t.Fatal("derived provider delete", got.Code, got.Body.String())
	}

	// Permissions inside the roles.
	_, viewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	_, operator := namedConsoleUser(t, s, admin, csrf, "operator")
	var team struct{ ID string }
	_ = json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Local inference team"}`).Body.Bytes(), &team)
	_, member := namedConsoleUser(t, s, admin, csrf, "user", team.ID)
	token := func(cookie string) string { return strings.Split(cookie, ".")[2] }
	replicaAction := func(cookie, tok, action string) (int, string) {
		got := adminProviderRequest(s, "POST", "/api/admin/local-inference/pools/qwen/replicas/1/"+action, cookie, tok, `{}`)
		return got.Code, got.Body.String()
	}
	if read(viewer).Source != "console" || read(operator).Source != "console" {
		t.Fatal("viewer and operator read the pools")
	}
	if got := adminGet(s, "/api/v1/admin/local-inference", member); got.Code != 403 {
		t.Fatal("a team user reads operator infrastructure", got.Code)
	}
	if code, _ := replicaAction(viewer, token(viewer), "stop"); code != 403 {
		t.Fatalf("viewer stops a replica: %d", code)
	}
	for name, cookie := range map[string]string{"viewer": viewer, "operator": operator} {
		if code, _ := put(cookie, token(cookie), `{"version":`+version()+`,"pools":[]}`); code != 403 {
			t.Fatalf("%s changes the pools: %d", name, code)
		}
		if got := adminProviderRequest(s, "DELETE", "/api/admin/local-inference", cookie, token(cookie), `{"version":`+version()+`}`); got.Code != 403 {
			t.Fatalf("%s reverts the pools: %d", name, got.Code)
		}
	}
	if code, body := replicaAction(operator, token(operator), "stop"); code != 202 || !strings.Contains(body, `"scope":"process"`) {
		t.Fatalf("operator stop: %d %s", code, body)
	}
	waitReplica(t, s, "qwen-r1", localinference.StateStopped)
	if got := read(viewer).Pools[0].Replicas[0]; got.State != "stopped" || got.Reason != "operator_stop" || got.Desired != "stopped" {
		t.Fatalf("stopped replica in the view: %+v", got)
	}
	if code, _ := replicaAction(operator, token(operator), "start"); code != 202 {
		t.Fatalf("operator start: %d", code)
	}
	waitReplica(t, s, "qwen-r1", localinference.StateReady)
	if code, body := replicaAction(admin, csrf, "restart"); code != 409 || !strings.Contains(body, "replica_not_supervised") {
		t.Fatalf("restart of a registered replica: %d %s", code, body)
	}
	if code, _ := replicaAction(admin, csrf, "explode"); code != 404 {
		t.Fatalf("unknown action: %d", code)
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/local-inference/pools/qwen/replicas/7/stop", admin, csrf, `{}`); got.Code != 404 {
		t.Fatal("unknown replica", got.Code)
	}
	if code, _ := replicaAction(admin, "wrong", "stop"); code != 403 {
		t.Fatalf("action with a wrong CSRF token: %d", code)
	}
	for role, want := range map[string][3]bool{"admin": {true, true, true}, "operator": {true, true, false}, "viewer": {true, false, false}, "user": {false, false, false}, "team_admin": {false, false, false}} {
		p := consolePermissions(role)
		if got := [3]bool{p["local_inference:read"], p["local_inference:operate"], p["local_inference:manage"]}; got != want {
			t.Fatalf("%s permissions %v, want %v", role, got, want)
		}
	}
	if !config.CustomRolePermissionAllowed("viewer", "local_inference:read") || !config.CustomRolePermissionAllowed("operator", "local_inference:read") || config.CustomRolePermissionAllowed("operator", "local_inference:operate") || config.CustomRolePermissionAllowed("user", "local_inference:read") {
		t.Fatal("custom role ceilings for local inference")
	}

	// Revert: the YAML's (empty) list is back and the replica is gone.
	if got := adminProviderRequest(s, "DELETE", "/api/admin/local-inference", admin, csrf, `{"version":`+version()+`}`); got.Code != 200 {
		t.Fatal("revert", got.Code, got.Body.String())
	}
	if v := read(admin); v.Source != "default" || len(v.Pools) != 0 {
		t.Fatalf("after the revert: %+v", v)
	}
	if s.providerByID(s.config.Load(), "qwen-r1") != nil {
		t.Fatal("the derived connection outlived its pool")
	}
	if got := adminProviderRequest(s, "DELETE", "/api/admin/local-inference", admin, csrf, `{"version":`+version()+`}`); got.Code != 404 {
		t.Fatal("second revert", got.Code)
	}
	// A stored list the boot settings stop admitting is set aside, with the
	// reason, and neither runs nor stops the refresh: here the YAML no
	// longer lets this process start model servers.
	if code, body := put(admin, csrf, `{"version":`+version()+`,"pools":[{"id":"sup","backend":"llama_cpp","mode":"supervise","model":"m","weights":"/models/m.gguf","port_base":14311,"disabled":true}]}`); code != 200 {
		t.Fatalf("supervised pool: %d %s", code, body)
	}
	editLiveConfig(s, func(c *config.Config) { c.LocalInference.Supervise = false })
	// As at the next start: no published version to shortcut to.
	s.version.Store(-1)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatalf("refresh with a stored list the YAML no longer admits: %v", err)
	}
	raw := adminGet(s, "/api/v1/admin/local-inference", admin).Body.String()
	if !strings.Contains(raw, `"override_ignored":"local_inference pool \"sup\": mode supervise needs`) || strings.Contains(raw, `"id":"sup"`) {
		t.Fatalf("ignored override: %s", raw)
	}
	// GET /config tells the console whether to show the screen.
	if got := adminGet(s, "/api/admin/config", admin); !strings.Contains(got.Body.String(), `"local_inference":{"enabled":true`) || !strings.Contains(got.Body.String(), `"local_inference:operate"`) {
		t.Fatal("config summary", got.Body.String()[:200])
	}
}
