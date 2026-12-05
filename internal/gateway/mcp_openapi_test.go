package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// fakeAPI is a real HTTP API whose requests the test inspects.
type apiHit struct {
	Method, RawPath, Path, Query, Auth, RequestID, Body string
}

func fakeAPI(t *testing.T) (*httptest.Server, func() []apiHit) {
	t.Helper()
	var mu sync.Mutex
	var hits []apiHit
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, 4096)
		n, _ := r.Body.Read(body)
		mu.Lock()
		hits = append(hits, apiHit{Method: r.Method, RawPath: r.URL.EscapedPath(), Path: r.URL.Path, Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization"), RequestID: r.Header.Get("X-Request-Id"), Body: string(body[:n])})
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/redirect"):
			http.Redirect(w, r, "https://elsewhere.example/steal", http.StatusFound)
		case strings.HasSuffix(r.URL.Path, "/huge"):
			w.Write([]byte(strings.Repeat("x", 4096)))
		case r.Method == "POST":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(201)
			w.Write([]byte(`{"id":7}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`[{"name":"rex"}]`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []apiHit {
		mu.Lock()
		defer mu.Unlock()
		return append([]apiHit{}, hits...)
	}
}

const apiDoc = `openapi: 3.1.0
info: {title: Pets, version: "2"}
components:
  securitySchemes:
    bearer: {type: http, scheme: bearer}
paths:
  /pets:
    get:
      operationId: listPets
      summary: List pets by tag
      parameters:
        - {name: limit, in: query, schema: {type: integer, maximum: 1e2}}
        - {name: tag, in: query, schema: {type: array, items: {type: string}}}
    post:
      operationId: createPet
      security: [{bearer: []}]
      requestBody:
        required: true
        content: {application/json: {schema: {type: object, required: [name], properties: {name: {type: string}}}}}
  /files/{name}:
    get:
      operationId: getFile
      parameters: [{name: name, in: path, required: true, schema: {type: string}}]
  /redirect:
    get: {operationId: bounce}
  /huge:
    get: {operationId: huge}
`

func TestMCPOpenAPIToolsReviewedExecutionPostgres(t *testing.T) {
	api, hits := fakeAPI(t)
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	t.Setenv("TEST_BYOK_KEY", strings.Repeat("ef", 32))
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Storage.ProviderEncryptionKeyEnv = "TEST_BYOK_KEY"
	for _, flag := range []string{"mcp_registry", "mcp_execution", "mcp_connect", "mcp_team_credentials", "mcp_tool_search"} {
		c.Features[flag] = true
	}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowLoopbackHTTP: true, OpenAPI: config.MCPOpenAPIConfig{MaxResponseBytes: 1024}}
	base := api.URL + "/v1"
	importDoc := func(id, auth, scheme, doc string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"id": id, "name": "Pets API", "base_url": base, "auth": auth, "security_scheme": scheme, "spec": doc})
		return write("POST", "/api/v1/admin/mcp/openapi-sources", string(body))
	}
	if got := importDoc("pets", "none", "", apiDoc); got.Code != 404 {
		t.Fatal("flag off", got.Code, got.Body.String())
	}
	c.Features["mcp_openapi_tools"] = true
	var team, other store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Pets"}`).Body.Bytes(), &team)
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Other"}`).Body.Bytes(), &other)
	key := func(teamID string) string {
		w := write("POST", "/api/admin/keys", `{"alias":"k`+teamID[len(teamID)-6:]+`","kind":"service_account","principal":"svc","team":"`+teamID+`","allowed_models":["public"],"scopes":["mcp:read","mcp:execute"]}`)
		var k struct{ Secret string }
		json.Unmarshal(w.Body.Bytes(), &k)
		return k.Secret
	}
	petsKey, otherKey := key(team.ID), key(other.ID)

	// Unsafe documents are refused before anything is stored.
	for name, doc := range map[string]string{
		"swagger 2":  `{"swagger":"2.0","paths":{"/a":{"get":{}}}}`,
		"alias bomb": "a: &a [x,x,x,x,x,x,x,x,x]\nb: &b [*a,*a,*a,*a,*a,*a,*a,*a,*a]\nc: &c [*b,*b,*b,*b,*b,*b,*b,*b,*b]\nd: &d [*c,*c,*c,*c,*c,*c,*c,*c,*c]\ne: [*d,*d,*d,*d,*d,*d,*d,*d,*d]\n",
	} {
		if got := importDoc("bad", "none", "", doc); got.Code != 422 {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	if got := importDoc("bad", "team_credential", "", apiDoc); got.Code != 400 {
		t.Fatal("credential mode without scheme", got.Code)
	}
	created := importDoc("pets", "team_credential", "bearer", apiDoc)
	var imported struct {
		Server     store.MCPManagedServer `json:"server"`
		SnapshotID int64                  `json:"snapshot_id"`
		Operations []struct {
			Tool, Method string
			Credential   bool
			Unsupported  []string
		} `json:"operations"`
		Diagnostics []string `json:"diagnostics"`
	}
	json.Unmarshal(created.Body.Bytes(), &imported)
	if created.Code != 201 || imported.Server.Kind != "openapi" || imported.Server.Status != "draft" || len(imported.Operations) != 5 || len(imported.Diagnostics) == 0 {
		t.Fatal(created.Code, created.Body.String())
	}
	call := func(secret, tool, args string) *httptest.ResponseRecorder {
		return mcpExecutionCall(s, "POST", "/v1/mcp/servers/pets/tools/call", secret, `{"name":"`+tool+`","arguments":`+args+`}`)
	}
	if got := call(petsKey, "listPets", `{}`); got.Code != 404 || len(hits()) != 0 {
		t.Fatal("draft executed", got.Code)
	}
	// Generated sources have no live test; the generic editor refuses them.
	if got := write("POST", "/api/v1/admin/mcp/managed-servers/pets/test", ""); got.Code != 409 {
		t.Fatal("test of a generated source", got.Code)
	}
	approve := func(version int64, ack bool, tools ...string) *httptest.ResponseRecorder {
		list := []map[string]any{}
		for _, name := range tools {
			list = append(list, map[string]any{"name": name, "allowed_team_ids": []string{team.ID}})
		}
		body, _ := json.Marshal(map[string]any{"snapshot_id": imported.SnapshotID, "version": version, "tools": list, "acknowledge_side_effects": ack})
		return write("POST", "/api/v1/admin/mcp/managed-servers/pets/approve", string(body))
	}
	if got := approve(0, false, "listPets", "createPet"); got.Code != 400 || !strings.Contains(got.Body.String(), "side_effects_unacknowledged") {
		t.Fatal("POST approved without acknowledgement", got.Code, got.Body.String())
	}
	if got := approve(0, true, "listPets", "createPet", "getFile", "bounce", "huge"); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	listed := mcpExecutionCall(s, "GET", "/v1/mcp/servers/pets/tools", petsKey, "")
	if listed.Code != 200 || !strings.Contains(listed.Body.String(), `"readOnlyHint":false`) || !strings.Contains(listed.Body.String(), `"method":"POST"`) {
		t.Fatal(listed.Code, listed.Body.String())
	}
	got := call(petsKey, "listPets", `{"limit":2,"tag":["a","b c"]}`)
	h := hits()
	if got.Code != 200 || len(h) != 1 || h[0].Method != "GET" || h[0].Path != "/v1/pets" || h[0].Query != "limit=2&tag=a&tag=b+c" || h[0].Auth != "" || h[0].RequestID == "" || !strings.Contains(got.Body.String(), `"http_status":200`) {
		t.Fatal(got.Code, got.Body.String(), h)
	}
	if got := call(petsKey, "listPets", `{"limit":"x"}`); got.Code != 400 || len(hits()) != 1 {
		t.Fatal("invalid arguments reached the API", got.Code)
	}
	if got := call(otherKey, "listPets", `{}`); got.Code != 404 {
		t.Fatal("other team called", got.Code)
	}
	// Path values are escaped into one segment; separators and dot
	// segments are refused before anything is sent.
	if got := call(petsKey, "getFile", `{"name":"a b?x=1#y"}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if last := hits()[len(hits())-1]; last.Path != "/v1/files/a b?x=1#y" || last.RawPath != "/v1/files/a%20b%3Fx=1%23y" || last.Query != "" {
		t.Fatalf("path escaped wrongly: %+v", last)
	}
	before := len(hits())
	for _, value := range []string{"..", "../../admin", `a\\b`} {
		if got := call(petsKey, "getFile", `{"name":"`+value+`"}`); got.Code != 400 || len(hits()) != before {
			t.Fatal("unsafe path value sent", value, got.Code)
		}
	}
	// The team credential is required, encrypted per team and sent only to
	// operations whose security names the configured scheme.
	if got := call(petsKey, "createPet", `{"body":{"name":"rex"}}`); got.Code != 409 || len(hits()) != before {
		t.Fatal("call without credential", got.Code, got.Body.String())
	}
	if got := write("PUT", "/api/v1/admin/mcp/servers/pets/credentials/"+team.ID, `{"credential":"synthetic-api-credential-0123"}`); got.Code != 204 {
		t.Fatal(got.Code, got.Body.String())
	}
	got = call(petsKey, "createPet", `{"body":{"name":"rex"}}`)
	if last := hits()[len(hits())-1]; got.Code != 200 || last.Method != "POST" || last.Auth != "Bearer synthetic-api-credential-0123" || last.Body != `{"name":"rex"}` || !strings.Contains(got.Body.String(), `"http_status":201`) {
		t.Fatal(got.Code, got.Body.String(), last)
	}
	if strings.Contains(got.Body.String(), "synthetic-api-credential") {
		t.Fatal("credential echoed")
	}
	// Redirects are never followed; oversized responses fail, not truncate.
	before = len(hits())
	if got := call(petsKey, "bounce", `{}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"http_status":302`) || !strings.Contains(got.Body.String(), `"isError":true`) || len(hits()) != before+1 {
		t.Fatal("redirect", got.Code, got.Body.String())
	}
	if got := call(petsKey, "huge", `{}`); got.Code != 502 || !strings.Contains(got.Body.String(), "mcp_openapi_response_too_large") {
		t.Fatal("oversized response", got.Code, got.Body.String())
	}
	// Approved generated tools are searchable by the granted team only.
	if _, r := searchTools(t, s, petsKey, `{"query":"list pets tag"}`); len(r.Data) == 0 || r.Data[0].Tool != "listPets" {
		t.Fatal("generated tool not searchable", r)
	}
	if _, r := searchTools(t, s, otherKey, `{"query":"list pets"}`); r.Ranking.Candidates != 0 {
		t.Fatal("other team searched", r)
	}
	// A new document is a new snapshot: the approved mapping keeps running
	// until a reviewer approves the new one.
	var cur store.MCPManagedServer
	json.Unmarshal(write("GET", "/api/v1/admin/mcp/managed-servers", "").Body.Bytes(), &struct{ Data *[]store.MCPManagedServer }{})
	listAll := func() store.MCPManagedServer {
		var l struct {
			Data []store.MCPManagedServer `json:"data"`
		}
		json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/managed-servers", admin).Body.Bytes(), &l)
		for _, m := range l.Data {
			if m.ID == "pets" {
				return m
			}
		}
		return store.MCPManagedServer{}
	}
	cur = listAll()
	changed := strings.Replace(apiDoc, "    get:\n      operationId: listPets", "    delete:\n      operationId: listPets", 1)
	body, _ := json.Marshal(map[string]any{"name": "Pets API", "base_url": base, "auth": "team_credential", "security_scheme": "bearer", "spec": changed, "version": cur.Version})
	if got := write("PUT", "/api/v1/admin/mcp/openapi-sources/pets", string(body)); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	before = len(hits())
	if got := call(petsKey, "listPets", `{}`); got.Code != 200 || hits()[before].Method != "GET" {
		t.Fatal("unreviewed mapping ran", got.Code)
	}
	// A new origin is a new credential target: back to draft, approvals and
	// the teams' credentials gone.
	other2, _ := fakeAPI(t)
	cur = listAll()
	body, _ = json.Marshal(map[string]any{"name": "Pets API", "base_url": other2.URL + "/v1", "auth": "team_credential", "security_scheme": "bearer", "spec": apiDoc, "version": cur.Version})
	if got := write("PUT", "/api/v1/admin/mcp/openapi-sources/pets", string(body)); got.Code != 200 || !strings.Contains(got.Body.String(), `"status":"draft"`) || !strings.Contains(got.Body.String(), `"approvals":[]`) {
		t.Fatal("origin change kept approvals", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/v1/admin/mcp/servers/pets/credentials", admin); got.Code != 200 || strings.Contains(got.Body.String(), team.ID) {
		t.Fatal("credential kept for a new origin", got.Code, got.Body.String())
	}
	if got := call(petsKey, "listPets", `{}`); got.Code != 404 {
		t.Fatal("reset source executed", got.Code)
	}
	cur = listAll()
	if got := write("POST", "/api/v1/admin/mcp/managed-servers/pets/disable", `{"version":`+jsonInt(cur.Version)+`}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := call(petsKey, "listPets", `{}`); got.Code != 404 {
		t.Fatal("disabled source executed", got.Code)
	}
	// SSRF: a private address is refused at dial time.
	c = s.config.Load()
	c.MCPExecution.AllowLoopbackHTTP = false
	s.base.MCPExecution.AllowLoopbackHTTP = false
	body, _ = json.Marshal(map[string]any{"id": "loop", "name": "Loop", "base_url": "http://127.0.0.1:9/v1", "auth": "none", "spec": apiDoc})
	if got := write("POST", "/api/v1/admin/mcp/openapi-sources", string(body)); got.Code != 400 {
		t.Fatal("loopback http accepted without boot policy", got.Code)
	}
	// Viewers read the review but never import.
	_, viewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	if got := adminGet(s, "/api/v1/admin/mcp/openapi-sources/pets/snapshots/"+jsonInt(imported.SnapshotID), viewer); got.Code != 200 || !strings.Contains(got.Body.String(), `"listPets"`) {
		t.Fatal("viewer read", got.Code)
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/mcp/openapi-sources", viewer, strings.Split(viewer, ".")[2], string(body)); got.Code != 403 {
		t.Fatal("viewer imported", got.Code)
	}
}
