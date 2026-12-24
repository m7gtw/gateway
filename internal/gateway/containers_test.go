package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// fakeContainerProvider is an OpenAI containers + Responses API whose IDs
// carry its name, so a test can tell which provider served a call. It
// records every call, so tests prove which requests never reached it.
type fakeContainerProvider struct {
	mu         sync.Mutex
	name       string
	server     *httptest.Server
	containers map[string]map[string]any
	files      map[string]map[string]string // container -> file id -> content
	calls      []string                     // "METHOD path?query"
	bodies     map[string][]byte            // last body per "METHOD path"
	next       int
	// failFiles makes every container file upload fail.
	failFiles bool
	// impostor makes GET of a container answer with another's object.
	impostor map[string]string
}

func newFakeContainerProvider(t *testing.T, name string) *fakeContainerProvider {
	f := &fakeContainerProvider{name: name, containers: map[string]map[string]any{}, files: map[string]map[string]string{}, bodies: map[string][]byte{}, impostor: map[string]string{}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
		f.bodies[r.Method+" "+r.URL.Path] = body
		if r.Header.Get("Authorization") != "Bearer upstream-secret" {
			t.Errorf("provider credential missing on %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fail := func(status int, message string) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": message, "type": "invalid_request_error", "code": "provider_said_no"}})
		}
		create := func(name string) map[string]any {
			f.next++
			id := fmt.Sprintf("cntr_%s%d", f.name, f.next)
			c := map[string]any{"id": id, "object": "container", "name": name, "status": "running", "created_at": 1, "last_active_at": 2, "expires_after": map[string]any{"anchor": "last_active_at", "minutes": 20}, "memory_limit": "1g"}
			f.containers[id] = c
			f.files[id] = map[string]string{}
			return c
		}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch {
		case r.Method == "POST" && r.URL.Path == "/containers":
			var req map[string]any
			_ = json.Unmarshal(body, &req)
			if _, ok := req["file_ids"]; ok {
				t.Error("file_ids reached the provider")
			}
			if _, ok := req["model"]; ok {
				t.Error("the gateway model field reached the provider")
			}
			if req["name"] == "refuse" {
				fail(400, "Container name refused")
				return
			}
			if req["name"] == "bad-id" {
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "../files", "object": "container"})
				return
			}
			_ = json.NewEncoder(w).Encode(create(req["name"].(string)))
		case r.Method == "GET" && r.URL.Path == "/containers":
			t.Error("the provider list holds every team's containers and must never be read")
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []any{}})
		case r.Method == "POST" && r.URL.Path == "/responses":
			var req struct {
				Stream bool `json:"stream"`
				Tools  []struct {
					Container json.RawMessage `json:"container"`
				} `json:"tools"`
			}
			_ = json.Unmarshal(body, &req)
			id := ""
			if len(req.Tools) > 0 && json.Unmarshal(req.Tools[0].Container, &id) != nil {
				id = create("auto")["id"].(string)
			}
			call := map[string]any{"id": "ci_1", "type": "code_interpreter_call", "status": "completed", "code": "print(1)", "container_id": id}
			response := map[string]any{"id": "resp_" + f.name, "object": "response", "status": "completed", "output": []any{call, map[string]any{"id": "msg_1", "type": "message", "content": []any{map[string]any{"type": "output_text", "text": "1", "annotations": []any{map[string]any{"type": "container_file_citation", "container_id": id, "file_id": "cfile_1"}}}}}}, "usage": map[string]any{"input_tokens": 3, "output_tokens": 1}}
			if req.Stream {
				w.Header().Set("Content-Type", "text/event-stream")
				added, _ := json.Marshal(map[string]any{"type": "response.output_item.added", "output_index": 0, "item": call})
				done, _ := json.Marshal(map[string]any{"type": "response.completed", "response": response})
				fmt.Fprintf(w, "event: response.output_item.added\ndata: %s\n\nevent: response.completed\ndata: %s\n\n", added, done)
				return
			}
			_ = json.NewEncoder(w).Encode(response)
		case len(parts) >= 2 && parts[0] == "containers":
			c, ok := f.containers[parts[1]]
			if !ok {
				fail(404, "Container "+parts[1]+" not found")
				return
			}
			switch {
			case len(parts) == 2 && r.Method == "GET":
				if other, ok := f.impostor[parts[1]]; ok {
					c = f.containers[other]
				}
				_ = json.NewEncoder(w).Encode(c)
			case len(parts) == 2 && r.Method == "DELETE":
				delete(f.containers, parts[1])
				_ = json.NewEncoder(w).Encode(map[string]any{"id": parts[1], "object": "container.deleted", "deleted": true})
			case len(parts) == 3 && r.Method == "POST":
				if f.failFiles {
					fail(400, "File type not supported")
					return
				}
				mr, err := multipart.NewReader(bytes.NewReader(body), strings.TrimPrefix(r.Header.Get("Content-Type"), "multipart/form-data; boundary=")).ReadForm(1 << 20)
				if err != nil || len(mr.File["file"]) != 1 || len(mr.Value) != 0 || len(mr.File) != 1 {
					fail(400, "bad upload")
					return
				}
				fh := mr.File["file"][0]
				file, _ := fh.Open()
				content, _ := io.ReadAll(file)
				fileID := fmt.Sprintf("cfile_%s%d", f.name, len(f.files[parts[1]])+1)
				f.files[parts[1]][fileID] = string(content)
				_ = json.NewEncoder(w).Encode(map[string]any{"id": fileID, "object": "container.file", "container_id": parts[1], "path": "/mnt/data/" + fh.Filename, "source": "user", "bytes": len(content), "created_at": 3})
			case len(parts) == 3 && r.Method == "GET":
				data := []any{}
				for id := range f.files[parts[1]] {
					data = append(data, map[string]any{"id": id, "object": "container.file", "container_id": parts[1]})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data, "has_more": false})
			case len(parts) >= 4:
				content, ok := f.files[parts[1]][parts[3]]
				if !ok {
					fail(404, "File not found")
					return
				}
				switch {
				case len(parts) == 5 && parts[4] == "content":
					w.Header().Set("Content-Type", "application/octet-stream")
					w.Header().Set("Content-Disposition", `attachment; filename="data.csv"`)
					io.WriteString(w, content)
				case r.Method == "DELETE":
					delete(f.files[parts[1]], parts[3])
					_ = json.NewEncoder(w).Encode(map[string]any{"id": parts[3], "object": "container.file.deleted", "deleted": true})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"id": parts[3], "object": "container.file", "container_id": parts[1], "bytes": len(content)})
				}
			default:
				fail(404, "unknown")
			}
		default:
			fail(404, "unknown route "+r.URL.Path)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

// count counts calls whose "METHOD path" starts with prefix.
func (f *fakeContainerProvider) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeContainerProvider) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeContainerProvider) exists(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.containers[id]
	return ok
}

func (f *fakeContainerProvider) lastCall() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return ""
	}
	return f.calls[len(f.calls)-1]
}

func TestContainersPostgres(t *testing.T) {
	pa := newFakeContainerProvider(t, "a")
	pb := newFakeContainerProvider(t, "b")
	s, db, admin := ownershipFixture(t, pa.server.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Providers = append(c.Providers, config.Provider{ID: "b", Protocol: "openai", BaseURL: pb.server.URL, APIKeyEnv: "TEST_PROVIDER_KEY"})
	for _, f := range []string{"openai_responses", "batches"} {
		c.Features[f] = true
	}
	c.Models = append(c.Models,
		config.Model{ID: "coder", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "a", Model: "gpt-4.1-mini"}, {Provider: "b", Model: "gpt-4.1-mini"}}},
		config.Model{ID: "coder-b", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "b", Model: "gpt-4.1-mini"}}},
		config.Model{ID: "coder-a", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "a", Model: "gpt-4.1-mini"}}},
		config.Model{ID: "chat-only", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "x"}}},
	)
	addTestTextPrices(c, "a", "gpt-4.1-mini", "x")
	addTestTextPrices(c, "b", "gpt-4.1-mini")
	var team, other store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Data"}`).Body.Bytes(), &team)
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Elsewhere"}`).Body.Bytes(), &other)
	newKey := func(teamID, scopes string) string {
		w := write("POST", "/api/admin/keys", `{"alias":"c`+corekit.RandomHex(3)+`","kind":"service_account","principal":"svc","team":"`+teamID+`","allowed_models":["coder","coder-a","coder-b","chat-only"],"scopes":`+scopes+`}`)
		var k struct{ Secret string }
		json.Unmarshal(w.Body.Bytes(), &k)
		if k.Secret == "" {
			t.Fatal("key", w.Code, w.Body.String())
		}
		return k.Secret
	}
	key := newKey(team.ID, `["batches:write","route:responses"]`)
	mate := newKey(team.ID, `["route:responses"]`)
	otherKey := newKey(other.ID, `["batches:write","route:responses"]`)
	filesOnly := newKey(team.ID, `["batches:write"]`)
	// each key write refreshes and republishes the configuration,
	// so c is no longer the snapshot the handlers read: a later change goes
	// to the base and to the current snapshot.
	editConfig := func(change func(*config.Config)) {
		change(s.base)
		change(s.config.Load())
	}
	setFeature := func(name string, on bool) {
		editConfig(func(c *config.Config) { c.Features[name] = on })
	}
	do := func(secret, method, path, body string, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("Content-Type", "application/json")
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	multipartBody := func(fields map[string]string, files map[string]string) (*bytes.Buffer, string) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		for k, v := range fields {
			mw.WriteField(k, v)
		}
		for name, content := range files {
			fw, _ := mw.CreateFormFile("file", name)
			fw.Write([]byte(content))
		}
		mw.Close()
		return &buf, mw.FormDataContentType()
	}
	upload := func(secret, path string, fields map[string]string, files map[string]string) *httptest.ResponseRecorder {
		buf, contentType := multipartBody(fields, files)
		r := httptest.NewRequest("POST", path, buf)
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	gatewayFile := func(secret, content string) string {
		w := upload(secret, "/v1/files", map[string]string{"purpose": "user_data"}, map[string]string{"data.csv": content})
		var f struct{ ID string }
		json.Unmarshal(w.Body.Bytes(), &f)
		if w.Code != 200 || f.ID == "" {
			t.Fatal("gateway file", w.Code, w.Body.String())
		}
		return f.ID
	}
	idOf := func(w *httptest.ResponseRecorder) string {
		var o struct{ ID string }
		json.Unmarshal(w.Body.Bytes(), &o)
		if w.Code != 200 || o.ID == "" {
			t.Fatal("no id", w.Code, w.Body.String())
		}
		return o.ID
	}

	// Flag off: the routes are gone, and Responses passes containers as
	// before (no ownership to check).
	if g := do(key, "POST", "/v1/containers", `{"name":"x"}`); g.Code != 404 || !strings.Contains(g.Body.String(), "feature_disabled") {
		t.Fatal("flag off", g.Code, g.Body.String())
	}
	if g := do(key, "GET", "/v1/containers", ""); g.Code != 404 {
		t.Fatal("flag off list", g.Code)
	}
	if g := adminGet(s, "/api/v1/admin/containers", admin); g.Code != 404 {
		t.Fatal("flag off console", g.Code)
	}
	setFeature("containers", true)
	if g := do(key, "GET", "/v1/containers", ""); g.Code != 200 {
		t.Fatal("flag on, responses on", g.Code, g.Body.String())
	}
	setFeature("openai_responses", false)
	if g := do(key, "GET", "/v1/containers", ""); g.Code != 404 {
		t.Fatal("containers without openai_responses", g.Code)
	}
	setFeature("openai_responses", true)

	data := gatewayFile(key, "a,b\n1,2\n")
	otherData := gatewayFile(otherKey, "secret,1\n")

	// Refusals before anything reaches the provider.
	refusals := []struct {
		secret, body string
		status       int
		why          string
	}{
		{filesOnly, `{"name":"x"}`, 403, "key without route:responses"},
		{key, `{}`, 400, "no name"},
		{key, `{"name":"  "}`, 400, "blank name"},
		{key, `{"name":"x","model":1}`, 400, "non-string model"},
		{key, `{"name":"x"}`, 422, "two providers and no model"},
		{key, `{"name":"x","model":"chat-only"}`, 422, "a model without responses"},
		{key, `{"name":"x","model":"forbidden"}`, 403, "a model the key may not use"},
		{key, `{"name":"x","model":"coder-a","file_ids":["` + otherData + `"]}`, 404, "another team's file"},
		{key, `{"name":"x","model":"coder-a","file_ids":["file-provider-raw"]}`, 404, "a provider file ID"},
		{key, `{"name":"x","model":"coder-a","file_ids":"` + data + `"}`, 400, "file_ids not an array"},
		{key, `{"name":"x","model":"coder-a","file_ids":[""]}`, 400, "empty file id"},
		{key, `{"name":"x","model":"coder-a","file_ids":[` + strings.TrimSuffix(strings.Repeat(`"f",`, 21), ",") + `]}`, 400, "more than 20 file ids"},
		{key, `{"name":"x","model":"coder-a","skills":[{"type":"skill_reference","skill_id":"skill_1"}]}`, 400, "a provider skill reference"},
		{key, `{"name":"x","model":"coder-a","skills":{}}`, 400, "skills not an array"},
		{key, `[]`, 400, "not an object"},
	}
	for _, r := range refusals {
		if g := do(r.secret, "POST", "/v1/containers", r.body); g.Code != r.status {
			t.Fatalf("%s: %d %s", r.why, g.Code, g.Body.String())
		}
	}
	if g := do(key, "POST", "/v1/containers?x=1", `{"name":"x","model":"coder-a"}`); g.Code != 400 {
		t.Fatal("query on create", g.Code)
	}
	if g := do(key, "POST", "/v1/containers", `{"name":"x","model":"coder-a"}`, "Content-Type", "text/plain"); g.Code != 415 {
		t.Fatal("non-JSON create", g.Code)
	}
	if n := pa.total() + pb.total(); n != 0 {
		t.Fatal("a refused request reached the provider", n)
	}

	// The provider's own refusal passes through intact.
	if g := do(key, "POST", "/v1/containers", `{"name":"refuse","model":"coder-a"}`); g.Code != 400 || !strings.Contains(g.Body.String(), "provider_said_no") {
		t.Fatal("provider refusal", g.Code, g.Body.String())
	}
	// An ID that could not be a provider container ID is never recorded.
	if g := do(key, "POST", "/v1/containers", `{"name":"bad-id","model":"coder-a"}`); g.Code != 502 {
		t.Fatal("malformed provider id", g.Code, g.Body.String())
	}

	// Create on the alias's provider, with a gateway file copied in.
	created := do(key, "POST", "/v1/containers", `{"name":"analysis","model":"coder-b","file_ids":["`+data+`","`+data+`"],"memory_limit":"1g","expires_after":{"anchor":"last_active_at","minutes":5},"skills":[{"type":"inline","name":"s","description":"d","source":{}}]}`, "X-Request-Id", "cntr-create-1")
	box := idOf(created)
	if !strings.HasPrefix(box, "cntr_b") || created.Header().Get("X-Gateway-Provider") != "b" {
		t.Fatal("create went to the wrong provider", box, created.Header())
	}
	sent := string(pb.bodies["POST /containers"])
	if !strings.Contains(sent, `"memory_limit":"1g"`) || !strings.Contains(sent, `"minutes":5`) || !strings.Contains(sent, `"inline"`) {
		t.Fatal("provider create body", sent)
	}
	if pb.count("POST /containers/"+box+"/files") != 1 {
		t.Fatal("a duplicated file id was copied twice or not at all", pb.count("POST /containers/"+box+"/files"))
	}
	usage, err := db.Request(context.Background(), "cntr-create-1")
	if err != nil || usage.Operation != "containers" || usage.Model != "coder-b" || usage.Provider != "b" || usage.Team != team.ID {
		t.Fatalf("ledger: %+v %v", usage, err)
	}

	// The team owns it: a teammate's key reads it; another team, a forged
	// ID and a malformed one get the same 404, and none reaches the
	// provider.
	if g := do(mate, "GET", "/v1/containers/"+box, ""); g.Code != 200 || !strings.Contains(g.Body.String(), `"analysis"`) {
		t.Fatal("teammate read", g.Code, g.Body.String())
	}
	before := pb.total() + pa.total()
	denied := []struct{ method, path string }{
		{"GET", "/v1/containers/" + box}, {"DELETE", "/v1/containers/" + box},
		{"GET", "/v1/containers/" + box + "/files"}, {"POST", "/v1/containers/" + box + "/files"},
		{"GET", "/v1/containers/" + box + "/files/cfile_b1"}, {"DELETE", "/v1/containers/" + box + "/files/cfile_b1"},
		{"GET", "/v1/containers/" + box + "/files/cfile_b1/content"},
	}
	for _, d := range denied {
		if g := do(otherKey, d.method, d.path, `{"file_id":"`+otherData+`"}`); g.Code != 404 || g.Header().Get("X-Gateway-Provider") != "" {
			t.Fatal("other team", d.method, d.path, g.Code, g.Body.String())
		}
	}
	for _, id := range []string{"cntr_b999", "cntr_b1%20or%201", "cntr.b1", "cntr_" + strings.Repeat("x", 130)} {
		if g := do(key, "GET", "/v1/containers/"+id, ""); g.Code != 404 {
			t.Fatal("forged id", id, g.Code)
		}
	}
	if pa.total()+pb.total() != before {
		t.Fatal("a denied request reached the provider", pa.total()+pb.total()-before)
	}

	// Files of an owned container: upload (multipart or a gateway file),
	// list, read, download and delete.
	if g := upload(key, "/v1/containers/"+box+"/files", nil, map[string]string{"notes.txt": "hello"}); g.Code != 200 || !strings.Contains(g.Body.String(), "/mnt/data/notes.txt") {
		t.Fatal("multipart upload", g.Code, g.Body.String())
	}
	if g := do(key, "POST", "/v1/containers/"+box+"/files", `{"file_id":"`+data+`"}`); g.Code != 200 || !strings.Contains(g.Body.String(), "container.file") {
		t.Fatal("gateway file upload", g.Code, g.Body.String())
	}
	fileRefusals := []struct {
		body        func() *httptest.ResponseRecorder
		status      int
		why         string
		reachedFake bool
	}{
		{func() *httptest.ResponseRecorder {
			return upload(key, "/v1/containers/"+box+"/files", map[string]string{"file_id": "file-raw"}, map[string]string{"a.txt": "x"})
		}, 400, "a file_id part next to the file", false},
		{func() *httptest.ResponseRecorder {
			return upload(key, "/v1/containers/"+box+"/files", map[string]string{"file_id": "file-raw"}, nil)
		}, 400, "a provider file_id in multipart", false},
		{func() *httptest.ResponseRecorder {
			return upload(key, "/v1/containers/"+box+"/files", nil, map[string]string{"big.bin": strings.Repeat("x", fileMaxBytes+1)})
		}, 413, "a file over 50 MiB", false},
		{func() *httptest.ResponseRecorder {
			return upload(key, "/v1/containers/"+box+"/files", nil, map[string]string{"empty.txt": ""})
		}, 400, "an empty file", false},
		{func() *httptest.ResponseRecorder {
			return do(key, "POST", "/v1/containers/"+box+"/files", `{"file_id":"file-provider-raw"}`)
		}, 404, "a provider file ID", false},
		{func() *httptest.ResponseRecorder {
			return do(key, "POST", "/v1/containers/"+box+"/files", `{"file_id":"`+otherData+`"}`)
		}, 404, "another team's gateway file", false},
		{func() *httptest.ResponseRecorder {
			return do(key, "POST", "/v1/containers/"+box+"/files", `{"file_id":"`+data+`","x":1}`)
		}, 400, "extra JSON fields", false},
		{func() *httptest.ResponseRecorder {
			return do(key, "POST", "/v1/containers/"+box+"/files", `x`, "Content-Type", "text/plain")
		}, 415, "neither multipart nor JSON", false},
	}
	before = pb.total()
	for _, r := range fileRefusals {
		if g := r.body(); g.Code != r.status {
			t.Fatalf("%s: %d %s", r.why, g.Code, g.Body.String())
		}
	}
	if pb.total() != before {
		t.Fatal("a refused file upload reached the provider")
	}
	// Two files in one body, and a file under another field name.
	for _, fields := range [][]string{{"file", "file"}, {"attachment"}} {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		for _, field := range fields {
			fw, _ := mw.CreateFormFile(field, "a.txt")
			fw.Write([]byte("x"))
		}
		mw.Close()
		r := httptest.NewRequest("POST", "/v1/containers/"+box+"/files", &buf)
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", mw.FormDataContentType())
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 400 || pb.total() != before {
			t.Fatal("multipart parts", fields, w.Code)
		}
	}
	listed := do(key, "GET", "/v1/containers/"+box+"/files?limit=5&order=asc&after=cfile_b0", "")
	if listed.Code != 200 || !strings.Contains(listed.Body.String(), "cfile_b1") || !strings.HasSuffix(pb.lastCall(), "/files?after=cfile_b0&limit=5&order=asc") {
		t.Fatal("file list", listed.Code, listed.Body.String(), pb.lastCall())
	}
	for _, q := range []string{"limit=0", "limit=101", "order=up", "after=a%20b", "include=x", "limit=1&limit=2"} {
		if g := do(key, "GET", "/v1/containers/"+box+"/files?"+q, ""); g.Code != 400 {
			t.Fatal("file list query", q, g.Code)
		}
	}
	if g := do(key, "GET", "/v1/containers/"+box+"/files/cfile_b1", ""); g.Code != 200 || !strings.Contains(g.Body.String(), `"bytes":8`) {
		t.Fatal("file read", g.Code, g.Body.String())
	}
	content := do(key, "GET", "/v1/containers/"+box+"/files/cfile_b1/content", "")
	if content.Code != 200 || content.Body.String() != "a,b\n1,2\n" || content.Header().Get("Content-Type") != "application/octet-stream" || !strings.Contains(content.Header().Get("Content-Disposition"), "data.csv") {
		t.Fatal("download", content.Code, content.Body.String(), content.Header())
	}
	if g := do(key, "GET", "/v1/containers/"+box+"/files/cfile_b1/content?x=1", ""); g.Code != 400 {
		t.Fatal("query on download", g.Code)
	}
	if g := do(key, "GET", "/v1/containers/"+box+"/files/cfile_b99", ""); g.Code != 404 || !strings.Contains(g.Body.String(), "provider_said_no") {
		t.Fatal("provider 404 on a file passes through", g.Code, g.Body.String())
	}
	before = pb.total()
	if g := do(key, "GET", "/v1/containers/"+box+"/files/bad%2Fid", ""); g.Code != 404 || pb.total() != before {
		t.Fatal("malformed file id", g.Code, pb.total()-before)
	}
	for _, path := range []string{"", "/files"} {
		if g := do(key, "GET", "/v1/containers/"+box+path+"?x=1", ""); g.Code != 400 || pb.total() != before {
			t.Fatal("unknown query parameter", path, g.Code)
		}
	}
	if g := upload(key, "/v1/containers/"+box+"/files?x=1", nil, map[string]string{"a.txt": "x"}); g.Code != 400 || pb.total() != before {
		t.Fatal("query on upload", g.Code)
	}
	if g := do(key, "DELETE", "/v1/containers/"+box+"/files/cfile_b2", ""); g.Code != 200 || !strings.Contains(g.Body.String(), "container.file.deleted") {
		t.Fatal("file delete", g.Code, g.Body.String())
	}

	// List: only the owner's containers, paged by the gateway, never the
	// provider list.
	var mine []string
	for i := 0; i < 3; i++ {
		mine = append(mine, idOf(do(key, "POST", "/v1/containers", `{"name":"run-`+fmt.Sprint(i)+`","model":"coder-a"}`)))
		time.Sleep(5 * time.Millisecond)
	}
	foreign := idOf(do(otherKey, "POST", "/v1/containers", `{"name":"run-0","model":"coder-a"}`))
	type page struct {
		Data []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Status string `json:"status"`
			Object string `json:"object"`
		} `json:"data"`
		HasMore bool    `json:"has_more"`
		FirstID *string `json:"first_id"`
		LastID  *string `json:"last_id"`
		Object  string  `json:"object"`
	}
	list := func(secret, query string) page {
		w := do(secret, "GET", "/v1/containers"+query, "")
		var p page
		json.Unmarshal(w.Body.Bytes(), &p)
		if w.Code != 200 || p.Object != "list" {
			t.Fatal("list", query, w.Code, w.Body.String())
		}
		return p
	}
	first := list(key, "?limit=2")
	if len(first.Data) != 2 || !first.HasMore || first.Data[0].ID != mine[2] || first.Data[1].ID != mine[1] || *first.FirstID != mine[2] || *first.LastID != mine[1] {
		t.Fatalf("first page: %+v", first)
	}
	rest := list(key, "?limit=2&after="+first.Data[1].ID)
	if len(rest.Data) != 2 || rest.HasMore || rest.Data[0].ID != mine[0] || rest.Data[1].ID != box {
		t.Fatalf("second page: %+v", rest)
	}
	if asc := list(key, "?order=asc&limit=1&after="+box); len(asc.Data) != 1 || asc.Data[0].ID != mine[0] || !asc.HasMore {
		t.Fatalf("ascending page: %+v", asc)
	}
	if named := list(key, "?name=run-1"); len(named.Data) != 1 || named.Data[0].ID != mine[1] {
		t.Fatalf("name filter: %+v", named)
	}
	if theirs := list(otherKey, ""); len(theirs.Data) != 1 || theirs.Data[0].ID != foreign {
		t.Fatalf("other team list: %+v", theirs)
	}
	// A cursor from another owner neither leaks nor shifts the page.
	if probe := list(otherKey, "?after="+mine[2]); len(probe.Data) != 0 || probe.HasMore || probe.FirstID != nil {
		t.Fatalf("foreign cursor: %+v", probe)
	}
	// The other team's container is newer than all of these: as a cursor it
	// must not page through this team's list either.
	if probe := list(key, "?after="+foreign); len(probe.Data) != 0 {
		t.Fatalf("foreign newer cursor: %+v", probe)
	}
	for _, q := range []string{"limit=0", "limit=101", "order=x", "after=a%20b", "name=", "bogus=1", "limit=1&limit=2"} {
		if g := do(key, "GET", "/v1/containers?"+q, ""); g.Code != 400 {
			t.Fatal("list query", q, g.Code)
		}
	}

	// A container gone at the provider shows as deleted once, then leaves.
	pa.mu.Lock()
	delete(pa.containers, mine[0])
	pa.mu.Unlock()
	if gone := list(key, "?name=run-0"); len(gone.Data) != 1 || gone.Data[0].Status != "deleted" {
		t.Fatalf("gone container: %+v", gone)
	}
	if gone := list(key, "?name=run-0"); len(gone.Data) != 0 {
		t.Fatalf("gone container listed again: %+v", gone)
	}
	// An expired container is not asked about again.
	pa.mu.Lock()
	pa.containers[mine[1]]["status"] = "expired"
	pa.mu.Unlock()
	list(key, "")
	asked := pa.count("GET /containers/" + mine[1])
	if expired := list(key, "?name=run-1"); expired.Data[0].Status != "expired" || pa.count("GET /containers/"+mine[1]) != asked {
		t.Fatalf("expired container refreshed: %+v", expired)
	}

	// Delete by the owner: gone from the provider and from the gateway.
	if g := do(mate, "DELETE", "/v1/containers/"+mine[2], ""); g.Code != 200 || !strings.Contains(g.Body.String(), "container.deleted") || pa.exists(mine[2]) {
		t.Fatal("delete", g.Code, g.Body.String())
	}
	asked = pa.count("GET /containers/" + mine[2])
	if g := do(key, "GET", "/v1/containers/"+mine[2], ""); g.Code != 404 || pa.count("GET /containers/"+mine[2]) != asked {
		t.Fatal("deleted container still reachable", g.Code)
	}
	if g := do(key, "DELETE", "/v1/containers/"+box+"?x=1", ""); g.Code != 400 || !pb.exists(box) {
		t.Fatal("query on delete", g.Code)
	}
	// A retrieve that finds the container gone at the provider retires it.
	pa.mu.Lock()
	delete(pa.containers, mine[1])
	pa.mu.Unlock()
	if g := do(key, "GET", "/v1/containers/"+mine[1], ""); g.Code != 404 || !strings.Contains(g.Body.String(), "provider_said_no") {
		t.Fatal("retrieve of a container gone at the provider", g.Code, g.Body.String())
	}
	if row, err := db.GetContainer(context.Background(), mine[1], ""); err == nil {
		t.Fatalf("container gone at the provider still live: %+v", row)
	}

	// Responses: the team's own container goes to its provider, even on a
	// multi-target alias whose first target is another provider.
	responses := func(secret, body string) *httptest.ResponseRecorder {
		return do(secret, "POST", "/v1/responses", body)
	}
	tool := func(container string) string {
		return `"tools":[{"type":"code_interpreter","container":` + container + `}]`
	}
	pinned := responses(mate, `{"model":"coder","input":"run",`+tool(`"`+box+`"`)+`}`)
	if pinned.Code != 200 || pinned.Header().Get("X-Gateway-Provider") != "b" || pa.count("POST /responses") != 0 {
		t.Fatal("own container", pinned.Code, pinned.Body.String(), pinned.Header())
	}
	// Another team's container, an unknown one and a malformed one never
	// reach a provider, as a tool, a shell environment or an input item.
	before = pa.total() + pb.total()
	foreignBodies := []string{
		`{"model":"coder","input":"run",` + tool(`"`+box+`"`) + `}`,
		`{"model":"coder","input":"run",` + tool(`"cntr_unknown"`) + `}`,
		`{"model":"coder","input":"run",` + tool(`"bad/id"`) + `}`,
		`{"model":"coder","input":"run","tools":[{"type":"shell","environment":{"type":"container_reference","container_id":"` + box + `"}}]}`,
		`{"model":"coder","input":[{"type":"code_interpreter_call","id":"ci_9","code":"x","container_id":"` + box + `"}],` + tool(`{"type":"auto"}`) + `}`,
		`{"model":"coder","input":[{"type":"shell_call","call_id":"c","action":{"commands":["ls"]},"environment":{"type":"container_reference","container_id":"` + box + `"}}]}`,
	}
	for _, body := range foreignBodies {
		if g := responses(otherKey, body); g.Code != 404 || !strings.Contains(g.Body.String(), "container_not_found") {
			t.Fatal("foreign container through Responses", body, g.Code, g.Body.String())
		}
	}
	if g := responses(otherKey, `{"model":"coder","input":"run",`+tool(`{"type":"auto","file_ids":["file-x"]}`)+`}`); g.Code != 400 || !strings.Contains(g.Body.String(), "invalid_container") {
		t.Fatal("auto container with provider files", g.Code, g.Body.String())
	}
	if g := responses(otherKey, `{"model":"coder","input":"run","tools":[{"type":"shell","environment":{"type":"container_auto","file_ids":["file-x"]}}]}`); g.Code != 400 {
		t.Fatal("shell auto container with provider files", g.Code, g.Body.String())
	}
	if pa.total()+pb.total() != before {
		t.Fatal("a refused Responses call reached a provider")
	}
	// The team's container on an alias that cannot reach its provider.
	if g := responses(key, `{"model":"coder-a","input":"run",`+tool(`"`+box+`"`)+`}`); g.Code != 404 {
		t.Fatal("alias without the container's provider", g.Code, g.Body.String())
	}
	// Containers at two providers in one call.
	boxA := idOf(do(key, "POST", "/v1/containers", `{"name":"a-side","model":"coder-a"}`))
	if g := responses(key, `{"model":"coder","input":[{"type":"code_interpreter_call","id":"ci_1","code":"x","container_id":"`+boxA+`"}],`+tool(`"`+box+`"`)+`}`); g.Code != 422 || !strings.Contains(g.Body.String(), "conflicting_state") {
		t.Fatal("containers at two providers", g.Code, g.Body.String())
	}
	many := []string{}
	for i := 0; i < 33; i++ {
		many = append(many, `{"type":"code_interpreter_call","id":"ci","code":"x","container_id":"cntr_`+fmt.Sprint(i)+`"}`)
	}
	if g := responses(key, `{"model":"coder","input":[`+strings.Join(many, ",")+`]}`); g.Code != 400 {
		t.Fatal("more than 32 containers", g.Code, g.Body.String())
	}
	// A stored response at one provider and a container at another.
	setFeature("responses_lifecycle", true)
	var stored struct{ ID string }
	json.Unmarshal(responses(key, `{"model":"coder-a","input":"remember"}`).Body.Bytes(), &stored)
	if !strings.HasPrefix(stored.ID, "resp_gw1.") {
		t.Fatal("signed response id", stored.ID)
	}
	if g := responses(key, `{"model":"coder","input":"next","previous_response_id":"`+stored.ID+`",`+tool(`"`+box+`"`)+`}`); g.Code != 422 || !strings.Contains(g.Body.String(), "conflicting_state") {
		t.Fatal("stored state and container at different providers", g.Code, g.Body.String())
	}
	setFeature("responses_lifecycle", false)

	// Auto mode: the container the provider creates becomes the caller
	// team's, in JSON and in a stream, and only theirs.
	auto := responses(key, `{"model":"coder-a","input":"run",`+tool(`{"type":"auto","memory_limit":"1g"}`)+`}`)
	var answer struct {
		Output []struct {
			ContainerID string `json:"container_id"`
		} `json:"output"`
	}
	json.Unmarshal(auto.Body.Bytes(), &answer)
	if auto.Code != 200 || len(answer.Output) == 0 || !strings.HasPrefix(answer.Output[0].ContainerID, "cntr_a") {
		t.Fatal("auto container", auto.Code, auto.Body.String())
	}
	autoBox := answer.Output[0].ContainerID
	if g := do(mate, "GET", "/v1/containers/"+autoBox, ""); g.Code != 200 || !strings.Contains(g.Body.String(), `"auto"`) {
		t.Fatal("teammate reads the auto container", g.Code, g.Body.String())
	}
	if g := do(otherKey, "GET", "/v1/containers/"+autoBox, ""); g.Code != 404 {
		t.Fatal("other team reads the auto container", g.Code)
	}
	if g := responses(key, `{"model":"coder","input":"again",`+tool(`"`+autoBox+`"`)+`}`); g.Code != 200 || g.Header().Get("X-Gateway-Provider") != "a" {
		t.Fatal("reuse of the auto container", g.Code, g.Body.String())
	}
	row, _ := db.GetContainer(context.Background(), autoBox, "")
	if row.Source != "responses" || row.TeamID != team.ID || row.ProviderID != "a" {
		t.Fatalf("auto container row: %+v", row)
	}
	stream := responses(otherKey, `{"model":"coder-a","input":"run","stream":true,`+tool(`{"type":"auto"}`)+`}`)
	streamed := ""
	for _, line := range strings.Split(stream.Body.String(), "\n") {
		if strings.Contains(line, `"container_id":"cntr_a`) {
			var event struct {
				Item struct {
					ContainerID string `json:"container_id"`
				} `json:"item"`
			}
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event) == nil && event.Item.ContainerID != "" {
				streamed = event.Item.ContainerID
			}
		}
	}
	if stream.Code != 200 || streamed == "" || !strings.Contains(stream.Body.String(), "response.completed") {
		t.Fatal("streamed auto container", stream.Code, stream.Body.String())
	}
	if g := do(otherKey, "GET", "/v1/containers/"+streamed, ""); g.Code != 200 {
		t.Fatal("streamed auto container not owned", g.Code)
	}
	if g := do(key, "GET", "/v1/containers/"+streamed, ""); g.Code != 404 {
		t.Fatal("other team reads a streamed auto container", g.Code)
	}
	// A provider answer about another container never overwrites this one.
	pa.mu.Lock()
	pa.impostor[boxA] = autoBox
	pa.mu.Unlock()
	if shown := list(key, "?name=a-side"); len(shown.Data) != 1 || shown.Data[0].ID != boxA {
		t.Fatalf("impostor answer listed: %+v", shown)
	}
	if kept, _ := db.GetContainer(context.Background(), boxA, ""); kept.Name != "a-side" || !strings.Contains(string(kept.Snapshot), boxA) {
		t.Fatalf("impostor answer stored: %+v %s", kept, kept.Snapshot)
	}
	pa.mu.Lock()
	delete(pa.impostor, boxA)
	pa.mu.Unlock()
	// A claim never moves a recorded container to another owner.
	if mine, err := db.ClaimContainer(context.Background(), store.Container{ID: box, Owner: "team:" + other.ID, TeamID: other.ID, KeyID: "k", ProviderID: "b", RequestID: "r"}); err != nil || mine {
		t.Fatal("claim moved a container", mine, err)
	}
	if again, err := db.ClaimContainer(context.Background(), store.Container{ID: box, Owner: "team:" + team.ID, TeamID: team.ID, KeyID: "k", ProviderID: "b", RequestID: "r"}); err != nil || !again {
		t.Fatal("claim by the owner", again, err)
	}

	// A key without a team owns containers by itself; no team's key sees
	// them, and it owns no gateway files.
	editConfig(func(c *config.Config) { c.Models[0].Capabilities = []string{"responses"} })
	solo := idOf(do(testToken, "POST", "/v1/containers", `{"name":"solo","model":"public"}`))
	if g := do(key, "GET", "/v1/containers/"+solo, ""); g.Code != 404 {
		t.Fatal("team key reads a key-owned container", g.Code)
	}
	if g := do(testToken, "GET", "/v1/containers/"+solo, ""); g.Code != 200 {
		t.Fatal("key-owned container", g.Code)
	}
	if g := do(testToken, "POST", "/v1/containers", `{"name":"solo","model":"public","file_ids":["`+data+`"]}`); g.Code != 404 {
		t.Fatal("teamless key used a team file", g.Code)
	}
	if p := list(testToken, ""); len(p.Data) != 1 || p.Data[0].ID != solo {
		t.Fatalf("teamless list: %+v", p)
	}

	// Console: admin sees every owner, a team viewer only its team, and
	// only an administrator of the container's team may delete it.
	var adminList struct {
		Data []struct {
			store.Container
			MemoryLimit    string `json:"memory_limit"`
			ExpiresMinutes *int64 `json:"expires_after_minutes"`
			LastActiveAt   *int64 `json:"last_active_at"`
		} `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/containers", admin).Body.Bytes(), &adminList)
	// Live: box, boxA, the two auto containers, the other team's and the
	// key-owned one; the deleted and the gone are not listed.
	if len(adminList.Data) != 6 {
		t.Fatalf("admin list: %d %+v", len(adminList.Data), adminList.Data)
	}
	for _, r := range adminList.Data {
		if r.ID == box && (r.MemoryLimit != "1g" || r.ExpiresMinutes == nil || *r.ExpiresMinutes != 20 || r.LastActiveAt == nil || r.ProviderID != "b" || r.Source != "api") {
			t.Fatalf("admin row: %+v", r)
		}
	}
	_, viewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", other.ID)
	var scoped struct{ Data []store.Container }
	json.Unmarshal(adminGet(s, "/api/v1/admin/containers", viewer).Body.Bytes(), &scoped)
	if len(scoped.Data) != 2 {
		t.Fatalf("team viewer list: %+v", scoped.Data)
	}
	for _, r := range scoped.Data {
		if r.TeamID != other.ID {
			t.Fatalf("team viewer saw %+v", r)
		}
	}
	viewerCSRF := strings.Split(viewer, ".")[2]
	if g := adminProviderRequest(s, "DELETE", "/api/v1/admin/containers/"+foreign, viewer, viewerCSRF, ""); g.Code != 403 {
		t.Fatal("team viewer deleted", g.Code)
	}
	_, otherAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", other.ID)
	otherAdminCSRF := strings.Split(otherAdmin, ".")[2]
	for _, id := range []string{box, solo} {
		if g := adminProviderRequest(s, "DELETE", "/api/v1/admin/containers/"+id, otherAdmin, otherAdminCSRF, ""); g.Code != 404 {
			t.Fatal("team admin deleted a container it does not administer", id, g.Code)
		}
	}
	if !pb.exists(box) {
		t.Fatal("foreign console delete reached the provider")
	}
	if g := adminProviderRequest(s, "DELETE", "/api/v1/admin/containers/"+foreign, otherAdmin, otherAdminCSRF, ""); g.Code != 200 || pa.exists(foreign) {
		t.Fatal("team admin delete", g.Code, g.Body.String())
	}
	if g := write("DELETE", "/api/v1/admin/containers/"+solo, ""); g.Code != 200 {
		t.Fatal("admin delete", g.Code, g.Body.String())
	}

	// A provider removed from the configuration: its containers are
	// unreachable.
	editConfig(func(c *config.Config) { c.Providers[1].ID = "renamed" })
	if g := do(key, "GET", "/v1/containers/"+box, ""); g.Code != 404 {
		t.Fatal("container of a removed provider", g.Code)
	}
	editConfig(func(c *config.Config) { c.Providers[1].ID = "b" })

	// A file that cannot be copied: the container is removed, the
	// provider's reason reported.
	pa.mu.Lock()
	pa.failFiles = true
	pa.mu.Unlock()
	failed := do(key, "POST", "/v1/containers", `{"name":"broken","model":"coder-a","file_ids":["`+data+`"]}`)
	if failed.Code != 400 || !strings.Contains(failed.Body.String(), "File type not supported") {
		t.Fatal("file copy failure", failed.Code, failed.Body.String())
	}
	if broken := list(key, "?name=broken"); len(broken.Data) != 0 {
		t.Fatalf("container kept after a failed copy: %+v", broken)
	}
	pa.mu.Lock()
	pa.failFiles = false
	live := len(pa.containers)
	pa.mu.Unlock()

	// Ownership cannot be recorded: the provider container is deleted, not
	// left running unseen.
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), `ALTER TABLE gateway_containers RENAME TO gateway_containers_off`); err != nil {
		t.Fatal(err)
	}
	lost := do(key, "POST", "/v1/containers", `{"name":"lost","model":"coder-a"}`)
	pa.mu.Lock()
	after := len(pa.containers)
	pa.mu.Unlock()
	if lost.Code != 503 || after != live {
		t.Fatal("unrecorded container", lost.Code, lost.Body.String(), live, after)
	}
	if g := responses(key, `{"model":"coder","input":"run",`+tool(`"`+box+`"`)+`}`); g.Code != 503 {
		t.Fatal("ownership lookup failure in Responses", g.Code)
	}
	if _, err := conn.Exec(context.Background(), `ALTER TABLE gateway_containers_off RENAME TO gateway_containers`); err != nil {
		t.Fatal(err)
	}
}

func TestContainersWithoutStorage(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1")
	c := s.config.Load()
	c.Features["openai_responses"] = true
	c.Features["containers"] = true
	if g := call(s, "POST", "/v1/containers", testToken, `{"name":"x"}`); g.Code != 503 {
		t.Fatal("no storage", g.Code, g.Body.String())
	}
	if g := call(s, "GET", "/v1/containers/cntr_1", testToken, ""); g.Code != 503 {
		t.Fatal("no storage read", g.Code)
	}
}

// TestResponsesContainersFlagOff proves the flag is what turns the checks
// on: without it, Responses forwards container IDs as before.
func TestResponsesContainersFlagOff(t *testing.T) {
	p := newFakeContainerProvider(t, "a")
	s := fixture(t, p.server.URL)
	c := s.config.Load()
	c.Features["openai_responses"] = true
	c.Models[0].Capabilities = []string{"responses"}
	body := `{"model":"public","input":"x","tools":[{"type":"code_interpreter","container":"cntr_someone_else"}]}`
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || p.count("POST /responses") != 1 {
		t.Fatal("flag off", w.Code, w.Body.String())
	}
	// With the flag on but no storage, a named container cannot be
	// checked, so the call is refused; a call naming none still runs.
	c.Features["containers"] = true
	w = httptest.NewRecorder()
	r = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	s.Handler().ServeHTTP(w, r)
	if w.Code != 503 || p.count("POST /responses") != 1 {
		t.Fatal("flag on without storage", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	r = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"public","input":"x"}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal("no container named", w.Code, w.Body.String())
	}
}

func TestContainerRefs(t *testing.T) {
	cases := []struct {
		body string
		refs []string
		bad  bool
	}{
		{`{"tools":[{"type":"code_interpreter","container":"cntr_1"},{"type":"code_interpreter","container":"cntr_1"}]}`, []string{"cntr_1"}, false},
		{`{"tools":[{"type":"code_interpreter","container":{"type":"auto"}}]}`, nil, false},
		{`{"tools":[{"type":"code_interpreter","container":{"type":"auto","file_ids":[]}}]}`, nil, false},
		{`{"tools":[{"type":"code_interpreter","container":{"type":"auto","file_ids":["f"]}}]}`, nil, true},
		{`{"tools":[{"type":"code_interpreter","container":""}]}`, nil, true},
		{`{"tools":[{"type":"shell","environment":{"type":"container_reference","container_id":"cntr_2"}}]}`, []string{"cntr_2"}, false},
		{`{"tools":[{"type":"shell","environment":{"type":"container_reference","container_id":5}}]}`, nil, true},
		{`{"tools":[{"type":"shell","environment":{"type":"container_auto","file_ids":["f"]}}]}`, nil, true},
		{`{"tools":[{"type":"shell","environment":{"type":"local"}}]}`, nil, false},
		{`{"tools":[{"type":"function","name":"f","parameters":{"properties":{"container_id":{"type":"string"}}}}]}`, nil, false},
		{`{"input":[{"type":"code_interpreter_call","container_id":"cntr_3"},{"type":"shell_call","environment":{"type":"container_reference","container_id":"cntr_4"}},{"type":"message","role":"user","content":"container_id cntr_9"}]}`, []string{"cntr_3", "cntr_4"}, false},
		{`{"input":"text","metadata":{"container_id":"cntr_5"}}`, nil, false},
		{`{"tools":"oops","input":{}}`, nil, false},
		{`{"input":[{"type":"code_interpreter_call","container_id":null},{"type":"code_interpreter_call"}]}`, nil, false},
	}
	for _, c := range cases {
		var body map[string]json.RawMessage
		json.Unmarshal([]byte(c.body), &body)
		refs, why := containerRefs(body)
		if (why != "") != c.bad || strings.Join(refs, ",") != strings.Join(c.refs, ",") {
			t.Errorf("%s: refs %v why %q", c.body, refs, why)
		}
	}
}

func TestContainerClaimObserve(t *testing.T) {
	var got []string
	observe := func(raw string) {
		var doc map[string]json.RawMessage
		json.Unmarshal([]byte(raw), &doc)
		got = append(got, containerIDsUsed(doc)...)
	}
	observe(`{"object":"response","output":[{"type":"code_interpreter_call","container_id":"cntr_1"},{"type":"message","content":[{"annotations":[{"type":"container_file_citation","container_id":"cntr_x"}]}]}]}`)
	observe(`{"type":"response.output_item.done","item":{"type":"shell_call","environment":{"type":"container_reference","container_id":"cntr_2"}}}`)
	observe(`{"type":"response.completed","response":{"output":[{"type":"code_interpreter_call","container_id":"cntr_3"},{"type":"shell_call","environment":{"type":"local","container_id":"cntr_y"}}]}}`)
	// No container yet, or an ID that could not be the provider's.
	observe(`{"output":[{"type":"code_interpreter_call","container_id":""},{"type":"code_interpreter_call","container_id":"../x"},{"type":"code_interpreter_call"}]}`)
	if strings.Join(got, ",") != "cntr_1,cntr_2,cntr_3" {
		t.Fatal(got)
	}
}

func TestContainersConfigValidation(t *testing.T) {
	base := func() *config.Config {
		return &config.Config{Version: 1, Features: map[string]bool{"containers": true, "openai_responses": true}, Storage: config.Storage{DatabaseURLEnv: "DB"},
			Providers: []config.Provider{{ID: "oa", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKey: "k"}},
			Models:    []config.Model{{ID: "m", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "oa", Model: "gpt-4.1-mini"}}}},
			Keys:      gatewaytest.BootstrapKeys(config.Key{ID: "k", Principal: "p", Kind: "service_account", SHA256: strings.Repeat("a", 64), AllowedModels: []string{"m"}, Scopes: []string{"route:responses"}})}
	}
	if err := base().Validate(); err != nil {
		t.Fatal("valid config refused", err)
	}
	c := base()
	c.Features["openai_responses"] = false
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "containers requires openai_responses") {
		t.Fatal("containers without openai_responses", err)
	}
}
