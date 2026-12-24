package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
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

// fakeFineTuningProvider is an OpenAI files + fine-tuning API that records
// every call, so tests can prove which requests never reached it.
type fakeFineTuningProvider struct {
	mu       sync.Mutex
	server   *httptest.Server
	files    map[string]string // provider file id -> content
	deleted  []string
	jobs     map[string]map[string]any
	created  []map[string]any
	calls    map[string]int // "METHOD path" without query
	queries  map[string]string
	nextFile int
	nextJob  int
	// impostor makes GET of a job answer with another job's object.
	impostor map[string]string
}

func newFakeFineTuningProvider(t *testing.T) *fakeFineTuningProvider {
	f := &fakeFineTuningProvider{files: map[string]string{}, jobs: map[string]map[string]any{}, calls: map[string]int{}, queries: map[string]string{}, impostor: map[string]string{}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls[r.Method+" "+r.URL.Path]++
		f.queries[r.Method+" "+r.URL.Path] = r.URL.RawQuery
		if r.Header.Get("Authorization") != "Bearer upstream-secret" {
			t.Errorf("provider credential missing on %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fail := func(status int, message string) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": message, "type": "invalid_request_error", "code": "provider_said_no"}})
		}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch {
		case r.Method == "POST" && r.URL.Path == "/files":
			if err := r.ParseMultipartForm(1 << 20); err != nil || r.FormValue("purpose") != "fine-tune" {
				fail(400, "bad upload")
				return
			}
			file, _, _ := r.FormFile("file")
			content, _ := io.ReadAll(file)
			f.nextFile++
			id := "file-up-" + strconv.Itoa(f.nextFile)
			f.files[id] = string(content)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "object": "file", "purpose": "fine-tune"})
		case r.Method == "DELETE" && len(parts) == 2 && parts[0] == "files":
			f.deleted = append(f.deleted, parts[1])
			delete(f.files, parts[1])
			_ = json.NewEncoder(w).Encode(map[string]any{"id": parts[1], "object": "file", "deleted": true})
		case r.Method == "POST" && r.URL.Path == "/fine_tuning/jobs":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.created = append(f.created, body)
			if body["model"] == "refused-model" {
				fail(400, "Model refused-model is not available for fine-tuning")
				return
			}
			if _, ok := f.files[body["training_file"].(string)]; !ok {
				fail(400, "training file unknown to the provider")
				return
			}
			f.nextJob++
			id := "ftjob-" + strconv.Itoa(f.nextJob)
			job := map[string]any{"id": id, "object": "fine_tuning.job", "model": body["model"], "training_file": body["training_file"], "validation_file": body["validation_file"], "status": "validating_files", "created_at": 1, "fine_tuned_model": nil, "organization_id": "org-x", "result_files": []any{}, "metadata": body["metadata"]}
			f.jobs[id] = job
			_ = json.NewEncoder(w).Encode(job)
		case r.Method == "GET" && r.URL.Path == "/fine_tuning/jobs":
			t.Error("the provider list holds every team's jobs and must never be read")
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []any{}})
		case len(parts) >= 3 && parts[0] == "fine_tuning" && parts[1] == "jobs":
			job, ok := f.jobs[parts[2]]
			if !ok {
				fail(404, "no such job")
				return
			}
			action := ""
			if len(parts) == 4 {
				action = parts[3]
			}
			switch {
			case r.Method == "GET" && action == "":
				if other, ok := f.impostor[parts[2]]; ok {
					job = f.jobs[other]
				}
				_ = json.NewEncoder(w).Encode(job)
			case r.Method == "POST" && (action == "cancel" || action == "pause" || action == "resume"):
				if status := job["status"]; status == "succeeded" || status == "failed" || status == "cancelled" {
					fail(400, "Job has already completed")
					return
				}
				job["status"] = map[string]string{"cancel": "cancelled", "pause": "paused", "resume": "running"}[action]
				_ = json.NewEncoder(w).Encode(job)
			case r.Method == "GET" && action == "events":
				_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []any{map[string]any{"object": "fine_tuning.job.event", "id": "ftevent-1", "message": "Validating training file"}}, "has_more": false})
			case r.Method == "GET" && action == "checkpoints":
				_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []any{map[string]any{"object": "fine_tuning.job.checkpoint", "id": "ftckpt-1", "fine_tuning_job_id": parts[2], "step_number": 10}}, "has_more": false})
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

func (f *fakeFineTuningProvider) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[key]
}

func (f *fakeFineTuningProvider) setStatus(id, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs[id]["status"] = status
	if status == "succeeded" {
		f.jobs[id]["fine_tuned_model"] = "ft:gpt-4o-mini:org-x::abc"
		f.jobs[id]["trained_tokens"] = 1234
	}
}

func (f *fakeFineTuningProvider) providerFiles() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.files)
}

const fineTuneExamples = `{"messages":[{"role":"user","content":"oi"},{"role":"assistant","content":"olá"}]}
{"messages":[{"role":"user","content":"tchau"},{"role":"assistant","content":"até logo"}]}
`

func TestFineTuningJobsPostgres(t *testing.T) {
	provider := newFakeFineTuningProvider(t)
	s, db, admin := ownershipFixture(t, provider.server.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	for _, f := range []string{"chat_completions", "batches"} {
		c.Features[f] = true
	}
	c.Models = append(c.Models,
		config.Model{ID: "tunable", Capabilities: []string{"chat", "fine_tuning"}, Targets: []config.Target{{Provider: "a", Model: "gpt-4o-mini-2024-07-18"}}},
		config.Model{ID: "refused", Capabilities: []string{"fine_tuning"}, Targets: []config.Target{{Provider: "a", Model: "refused-model"}}},
		config.Model{ID: "chat-only", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "x"}}},
		config.Model{ID: "forbidden", Capabilities: []string{"fine_tuning"}, Targets: []config.Target{{Provider: "a", Model: "y"}}},
	)
	var team, other store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Tuning"}`).Body.Bytes(), &team)
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Elsewhere"}`).Body.Bytes(), &other)
	newKey := func(teamID, scopes string) string {
		w := write("POST", "/api/admin/keys", `{"alias":"f`+corekit.RandomHex(3)+`","kind":"service_account","principal":"svc","team":"`+teamID+`","allowed_models":["tunable","refused","chat-only"],"scopes":`+scopes+`}`)
		var k struct{ Secret string }
		json.Unmarshal(w.Body.Bytes(), &k)
		if k.Secret == "" {
			t.Fatal("key", w.Code, w.Body.String())
		}
		return k.Secret
	}
	key := newKey(team.ID, `["batches:write","route:fine_tuning"]`)
	otherKey := newKey(other.ID, `["batches:write","route:fine_tuning"]`)
	filesOnly := newKey(team.ID, `["batches:write"]`)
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
	upload := func(secret, purpose, content string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		mw.WriteField("purpose", purpose)
		fw, _ := mw.CreateFormFile("file", "train.jsonl")
		fw.Write([]byte(content))
		mw.Close()
		r := httptest.NewRequest("POST", "/v1/files", &buf)
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("Content-Type", mw.FormDataContentType())
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	fileID := func(w *httptest.ResponseRecorder) string {
		var f struct{ ID string }
		json.Unmarshal(w.Body.Bytes(), &f)
		if w.Code != 200 || f.ID == "" {
			t.Fatal("upload", w.Code, w.Body.String())
		}
		return f.ID
	}
	create := func(secret, body string) *httptest.ResponseRecorder {
		return do(secret, "POST", "/v1/fine_tuning/jobs", body)
	}

	// Flag off: the routes are gone and fine-tune files are refused.
	if g := create(key, `{"model":"tunable","training_file":"file-x"}`); g.Code != 404 || !strings.Contains(g.Body.String(), "feature_disabled") {
		t.Fatal("flag off", g.Code, g.Body.String())
	}
	if g := upload(key, "fine-tune", fineTuneExamples); g.Code != 400 {
		t.Fatal("fine-tune purpose without the flag", g.Code)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["fine_tuning"] = true })

	// Files: JSONL of objects, owned by the uploading team.
	if g := upload(key, "fine-tune", "{\"messages\":[]}\nnot json\n"); g.Code != 400 || !strings.Contains(g.Body.String(), "line 2") {
		t.Fatal("invalid fine-tune file", g.Code, g.Body.String())
	}
	if g := upload(key, "fine-tune", "\n\n"); g.Code != 400 {
		t.Fatal("empty fine-tune file", g.Code)
	}
	training := fileID(upload(key, "fine-tune", fineTuneExamples))
	validation := fileID(upload(key, "fine-tune", fineTuneExamples))
	otherTraining := fileID(upload(otherKey, "fine-tune", fineTuneExamples))
	batchFile := fileID(upload(key, "batch", `{"custom_id":"a","method":"POST","url":"/v1/chat/completions","body":{"model":"chat-only","messages":[]}}`))

	// Refusals before anything reaches the provider.
	refusals := []struct {
		secret, body string
		status       int
		why          string
	}{
		{filesOnly, `{"model":"tunable","training_file":"` + training + `"}`, 403, "key without route:fine_tuning"},
		{key, `{"model":"tunable","training_file":"` + otherTraining + `"}`, 404, "another team's training file"},
		{key, `{"model":"tunable","training_file":"` + training + `","validation_file":"` + otherTraining + `"}`, 404, "another team's validation file"},
		{key, `{"model":"tunable","training_file":"` + batchFile + `"}`, 404, "a file of another purpose"},
		{key, `{"model":"tunable","training_file":"file-forged"}`, 404, "an unknown file"},
		{key, `{"model":"forbidden","training_file":"` + training + `"}`, 403, "a model the key may not use"},
		{key, `{"model":"chat-only","training_file":"` + training + `"}`, 422, "a model without fine_tuning"},
		{key, `{"model":"tunable","training_file":"` + training + `","integrations":[{"type":"wandb","wandb":{"project":"p"}}]}`, 400, "integrations"},
		{key, `{"model":"tunable","training_file":"` + training + `","bogus":1}`, 400, "an unknown field"},
		{key, `{"model":"tunable"}`, 400, "no training file"},
		{key, `{"model":"tunable","training_file":"` + training + `","metadata":{"a":1}}`, 400, "non-string metadata"},
		{key, `[]`, 400, "not an object"},
	}
	for _, r := range refusals {
		if g := create(r.secret, r.body); g.Code != r.status {
			t.Fatalf("%s: %d %s", r.why, g.Code, g.Body.String())
		}
	}
	// integrations are refused by name, not as just another unknown field.
	if g := create(key, `{"model":"tunable","training_file":"`+training+`","integrations":[]}`); !strings.Contains(g.Body.String(), "integrations are not available") {
		t.Fatal("integrations message", g.Body.String())
	}
	// A key without a team owns nothing: jobs and files are per team.
	editLiveConfig(s, func(c *config.Config) { c.Keys[0].Team = "" })
	if g := create(testToken, `{"model":"public","training_file":"`+training+`"}`); g.Code != 403 || !strings.Contains(g.Body.String(), "team_required") {
		t.Fatal("key without team", g.Code, g.Body.String())
	}
	if n := provider.count("POST /files") + provider.count("POST /fine_tuning/jobs"); n != 0 {
		t.Fatal("a refused request reached the provider", n)
	}

	// The provider's own refusal is passed through, and its copy removed.
	refused := create(key, `{"model":"refused","training_file":"`+training+`"}`)
	if refused.Code != 400 || !strings.Contains(refused.Body.String(), "not available for fine-tuning") || !strings.Contains(refused.Body.String(), "provider_said_no") {
		t.Fatal("provider refusal", refused.Code, refused.Body.String())
	}
	if provider.providerFiles() != 0 {
		t.Fatal("copy left at the provider after a refused job")
	}

	// Create: the provider gets the upstream model and its own file IDs; the
	// caller sees the alias and the gateway file IDs.
	created := do(key, "POST", "/v1/fine_tuning/jobs", `{"model":"tunable","training_file":"`+training+`","validation_file":"`+validation+`","suffix":"pt","hyperparameters":{"n_epochs":1},"metadata":{"run":"nightly"}}`, "X-Request-Id", "ft-create-1")
	var job map[string]any
	json.Unmarshal(created.Body.Bytes(), &job)
	if created.Code != 200 || job["model"] != "tunable" || job["training_file"] != training || job["validation_file"] != validation || job["id"] != "ftjob-1" {
		t.Fatal("create", created.Code, created.Body.String())
	}
	sent := provider.created[len(provider.created)-1]
	if sent["model"] != "gpt-4o-mini-2024-07-18" || !strings.HasPrefix(sent["training_file"].(string), "file-up-") || !strings.HasPrefix(sent["validation_file"].(string), "file-up-") || sent["suffix"] != "pt" {
		t.Fatalf("provider request: %+v", sent)
	}
	usage, err := db.Request(context.Background(), "ft-create-1")
	if err != nil || usage.Operation != "fine_tuning" || usage.Model != "tunable" || usage.Provider != "a" || usage.Team != team.ID {
		t.Fatalf("ledger: %+v %v", usage, err)
	}
	jobID := job["id"].(string)

	// Reads by the owner team go to the pinned provider, rewritten.
	got := do(key, "GET", "/v1/fine_tuning/jobs/"+jobID, "")
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"training_file":"`+training+`"`) || strings.Contains(got.Body.String(), "file-up-") {
		t.Fatal("retrieve", got.Code, got.Body.String())
	}
	// Another team, a forged ID and a malformed one are the same 404, and
	// none reaches the provider.
	before := provider.count("GET /fine_tuning/jobs/" + jobID)
	for _, path := range []string{"", "/events", "/checkpoints"} {
		if g := do(otherKey, "GET", "/v1/fine_tuning/jobs/"+jobID+path, ""); g.Code != 404 {
			t.Fatal("other team read", path, g.Code)
		}
	}
	for _, action := range []string{"cancel", "pause", "resume"} {
		if g := do(otherKey, "POST", "/v1/fine_tuning/jobs/"+jobID+"/"+action, ""); g.Code != 404 {
			t.Fatal("other team", action, g.Code)
		}
	}
	for _, id := range []string{"ftjob-999", url.PathEscape("ftjob-1 or 1=1")} {
		if g := do(key, "GET", "/v1/fine_tuning/jobs/"+id, ""); g.Code != 404 {
			t.Fatal("forged id", id, g.Code)
		}
	}
	if provider.count("GET /fine_tuning/jobs/"+jobID) != before || provider.count("POST /fine_tuning/jobs/"+jobID+"/cancel") != 0 || provider.count("GET /fine_tuning/jobs/ftjob-999") != 0 {
		t.Fatal("a denied request reached the provider")
	}

	// Events and checkpoints pass through, with only after and limit.
	events := do(key, "GET", "/v1/fine_tuning/jobs/"+jobID+"/events?limit=5&after=ftevent-0&order=x", "")
	if events.Code != 200 || !strings.Contains(events.Body.String(), "Validating training file") || provider.queries["GET /fine_tuning/jobs/"+jobID+"/events"] != "after=ftevent-0&limit=5" {
		t.Fatal("events", events.Code, events.Body.String(), provider.queries)
	}
	for _, q := range []string{"limit=0", "limit=101", "limit=x", "after=a%20b"} {
		if g := do(key, "GET", "/v1/fine_tuning/jobs/"+jobID+"/events?"+q, ""); g.Code != 400 {
			t.Fatal("events query", q, g.Code)
		}
	}
	if g := do(key, "GET", "/v1/fine_tuning/jobs/"+jobID+"/checkpoints", ""); g.Code != 200 || !strings.Contains(g.Body.String(), "ftckpt-1") {
		t.Fatal("checkpoints", g.Code, g.Body.String())
	}
	if g := do(key, "POST", "/v1/fine_tuning/jobs/"+jobID+"/pause", ""); g.Code != 200 || !strings.Contains(g.Body.String(), `"status":"paused"`) {
		t.Fatal("pause", g.Code, g.Body.String())
	}
	if g := do(key, "POST", "/v1/fine_tuning/jobs/"+jobID+"/resume", ""); g.Code != 200 || !strings.Contains(g.Body.String(), `"status":"running"`) {
		t.Fatal("resume", g.Code, g.Body.String())
	}

	// List: only the team's jobs, paginated by the gateway, never the
	// provider list.
	second := fileID(upload(key, "fine-tune", fineTuneExamples))
	for i := 0; i < 2; i++ {
		if g := create(key, `{"model":"tunable","training_file":"`+second+`"}`); g.Code != 200 {
			t.Fatal("create more", g.Code, g.Body.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if g := create(otherKey, `{"model":"tunable","training_file":"`+otherTraining+`"}`); g.Code != 200 {
		t.Fatal("other team create", g.Code, g.Body.String())
	}
	type page struct {
		Data []struct {
			ID           string `json:"id"`
			Model        string `json:"model"`
			TrainingFile string `json:"training_file"`
			Object       string `json:"object"`
			Status       string `json:"status"`
		} `json:"data"`
		HasMore bool `json:"has_more"`
	}
	list := func(secret, query string) page {
		w := do(secret, "GET", "/v1/fine_tuning/jobs"+query, "")
		var p page
		json.Unmarshal(w.Body.Bytes(), &p)
		if w.Code != 200 {
			t.Fatal("list", query, w.Code, w.Body.String())
		}
		return p
	}
	first := list(key, "?limit=2")
	if len(first.Data) != 2 || !first.HasMore || first.Data[0].ID != "ftjob-3" || first.Data[1].ID != "ftjob-2" {
		t.Fatalf("first page: %+v", first)
	}
	rest := list(key, "?limit=2&after="+first.Data[1].ID)
	if len(rest.Data) != 1 || rest.HasMore || rest.Data[0].ID != jobID || rest.Data[0].Model != "tunable" || rest.Data[0].TrainingFile != training {
		t.Fatalf("second page: %+v", rest)
	}
	if mine := list(otherKey, ""); len(mine.Data) != 1 || mine.Data[0].ID != "ftjob-4" {
		t.Fatalf("other team list: %+v", mine)
	}
	// A cursor from another team neither leaks nor shifts the page.
	if probe := list(otherKey, "?after="+jobID); len(probe.Data) != 0 || probe.HasMore {
		t.Fatalf("foreign cursor: %+v", probe)
	}
	if tagged := list(key, "?metadata[run]=nightly"); len(tagged.Data) != 1 || tagged.Data[0].ID != jobID {
		t.Fatalf("metadata filter: %+v", tagged)
	}
	if g := do(key, "GET", "/v1/fine_tuning/jobs?limit=500", ""); g.Code != 400 {
		t.Fatal("list limit", g.Code)
	}

	// Cancel by the owner: the job ends and the provider copies go away.
	copies := provider.providerFiles()
	cancelled := do(key, "POST", "/v1/fine_tuning/jobs/"+jobID+"/cancel", "")
	if cancelled.Code != 200 || !strings.Contains(cancelled.Body.String(), `"status":"cancelled"`) {
		t.Fatal("cancel", cancelled.Code, cancelled.Body.String())
	}
	if provider.providerFiles() != copies-2 {
		t.Fatal("training and validation copies kept after the job ended", provider.providerFiles(), copies)
	}
	stored, _ := db.GetFineTuningJob(context.Background(), jobID, team.ID)
	if stored.Status != "cancelled" || !stored.ProviderFilesGone {
		t.Fatalf("stored job: %+v", stored)
	}
	// Cancelling a finished job: the provider's refusal comes back as is.
	if again := do(key, "POST", "/v1/fine_tuning/jobs/"+jobID+"/cancel", ""); again.Code != 400 || !strings.Contains(again.Body.String(), "already completed") {
		t.Fatal("cancel finished", again.Code, again.Body.String())
	}
	// A job that succeeds at the provider is seen by the list refresh.
	provider.setStatus("ftjob-3", "succeeded")
	list(key, "")
	done, _ := db.GetFineTuningJob(context.Background(), "ftjob-3", team.ID)
	if done.Status != "succeeded" || done.FineTunedModel != "ft:gpt-4o-mini:org-x::abc" || done.TrainedTokens == nil || *done.TrainedTokens != 1234 || !done.ProviderFilesGone {
		t.Fatalf("refreshed job: %+v", done)
	}
	// A job that ended and was cleaned up is not asked about again.
	settled := provider.count("GET /fine_tuning/jobs/" + jobID)
	list(key, "")
	if provider.count("GET /fine_tuning/jobs/"+jobID) != settled {
		t.Fatal("list refreshed a settled job")
	}
	// A provider answer about another job never overwrites this one.
	provider.mu.Lock()
	provider.impostor["ftjob-2"] = "ftjob-4"
	provider.mu.Unlock()
	if ids := list(key, ""); len(ids.Data) != 3 || ids.Data[1].ID != "ftjob-2" {
		t.Fatalf("impostor answer shown: %+v", ids)
	}
	if kept, _ := db.GetFineTuningJob(context.Background(), "ftjob-2", team.ID); !strings.Contains(string(kept.Snapshot), `"ftjob-2"`) {
		t.Fatal("impostor answer stored", string(kept.Snapshot))
	}
	provider.mu.Lock()
	delete(provider.impostor, "ftjob-2")
	provider.mu.Unlock()

	// Console: admin sees every team, a team viewer only its own, and only
	// an administrator of the job's team may cancel it.
	var adminList struct {
		Data    []store.FineTuningJob `json:"data"`
		HasMore bool                  `json:"has_more"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/fine-tuning/jobs", admin).Body.Bytes(), &adminList)
	if len(adminList.Data) != 4 || adminList.Data[0].UpstreamModel != "gpt-4o-mini-2024-07-18" || adminList.Data[0].ProviderID != "a" {
		t.Fatalf("admin list: %+v", adminList)
	}
	_, globalViewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	var everything struct{ Data []store.FineTuningJob }
	json.Unmarshal(adminGet(s, "/api/v1/admin/fine-tuning/jobs", globalViewer).Body.Bytes(), &everything)
	if len(everything.Data) != 4 {
		t.Fatalf("global viewer list: %+v", everything.Data)
	}
	_, viewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", other.ID)
	var scoped struct{ Data []store.FineTuningJob }
	json.Unmarshal(adminGet(s, "/api/v1/admin/fine-tuning/jobs", viewer).Body.Bytes(), &scoped)
	if len(scoped.Data) != 1 || scoped.Data[0].TeamID != other.ID {
		t.Fatalf("team viewer list: %+v", scoped.Data)
	}
	viewerCSRF := strings.Split(viewer, ".")[2]
	if g := adminProviderRequest(s, "POST", "/api/v1/admin/fine-tuning/jobs/ftjob-4/cancel", viewer, viewerCSRF, `{}`); g.Code != 403 {
		t.Fatal("team viewer cancelled", g.Code)
	}
	_, otherAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", other.ID)
	otherAdminCSRF := strings.Split(otherAdmin, ".")[2]
	if g := adminProviderRequest(s, "POST", "/api/v1/admin/fine-tuning/jobs/ftjob-2/cancel", otherAdmin, otherAdminCSRF, `{}`); g.Code != 404 {
		t.Fatal("team admin cancelled another team's job", g.Code)
	}
	if provider.count("POST /fine_tuning/jobs/ftjob-2/cancel") != 0 {
		t.Fatal("foreign console cancel reached the provider")
	}
	if g := adminProviderRequest(s, "POST", "/api/v1/admin/fine-tuning/jobs/ftjob-4/cancel", otherAdmin, otherAdminCSRF, `{}`); g.Code != 200 || !strings.Contains(g.Body.String(), `"status":"cancelled"`) {
		t.Fatal("team admin cancel", g.Code, g.Body.String())
	}
	if g := write("POST", "/api/v1/admin/fine-tuning/jobs/ftjob-2/cancel", `{}`); g.Code != 200 {
		t.Fatal("admin cancel", g.Code, g.Body.String())
	}

	// A provider removed from the configuration: the job is unreachable.
	editLiveConfig(s, func(c *config.Config) { c.Providers[0].ID = "renamed" })
	if g := do(key, "GET", "/v1/fine_tuning/jobs/"+jobID, ""); g.Code != 404 {
		t.Fatal("job of a removed provider", g.Code)
	}
	editLiveConfig(s, func(c *config.Config) { c.Providers[0].ID = "a" })

	// Ownership cannot be recorded: the provider job is cancelled, not
	// left training unseen.
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), `ALTER TABLE gateway_fine_tuning_jobs RENAME TO gateway_fine_tuning_jobs_off`); err != nil {
		t.Fatal(err)
	}
	lost := create(key, `{"model":"tunable","training_file":"`+second+`"}`)
	if lost.Code != 503 || provider.count("POST /fine_tuning/jobs/ftjob-5/cancel") != 1 {
		t.Fatal("unrecorded job", lost.Code, lost.Body.String(), provider.count("POST /fine_tuning/jobs/ftjob-5/cancel"))
	}
	if _, err := conn.Exec(context.Background(), `ALTER TABLE gateway_fine_tuning_jobs_off RENAME TO gateway_fine_tuning_jobs`); err != nil {
		t.Fatal(err)
	}

	// A row whose provider object was never read (the provider answers 404
	// on refresh) still lists with its ID, object and state.
	if _, err := db.CreateFineTuningJob(context.Background(), store.FineTuningJob{ID: "ftjob-bare", TeamID: team.ID, KeyID: "k", ProviderID: "a", Model: "tunable", UpstreamModel: "u", TrainingFileID: training, Status: "queued", Snapshot: json.RawMessage(`{}`), RequestID: "r"}); err != nil {
		t.Fatal(err)
	}
	if bare := list(key, "?limit=1"); len(bare.Data) != 1 || bare.Data[0].ID != "ftjob-bare" || bare.Data[0].Object != "fine_tuning.job" || bare.Data[0].Status != "queued" || bare.Data[0].TrainingFile != training {
		t.Fatalf("bare row: %+v", bare)
	}
	// ftjob-bare is newer than the other team's job: its ID as a cursor
	// must not page through that team's own list either.
	if probe := list(otherKey, "?after=ftjob-bare"); len(probe.Data) != 0 {
		t.Fatalf("foreign newer cursor: %+v", probe)
	}
}

func TestFineTuningWithoutStorage(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1")
	c := s.config.Load()
	c.Features["fine_tuning"] = true
	c.Keys[0].Team = "team-a"
	if g := call(s, "POST", "/v1/fine_tuning/jobs", testToken, `{"model":"public","training_file":"f"}`); g.Code != 503 {
		t.Fatal("no storage", g.Code, g.Body.String())
	}
	if g := call(s, "GET", "/v1/fine_tuning/jobs/ftjob-1", testToken, ""); g.Code != 503 {
		t.Fatal("no storage read", g.Code)
	}
}

func TestFineTuningConfigValidation(t *testing.T) {
	base := func() *config.Config {
		return &config.Config{Version: 1, Features: map[string]bool{"fine_tuning": true, "batches": true}, Storage: config.Storage{DatabaseURLEnv: "DB"},
			Providers: []config.Provider{{ID: "oa", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKey: "k"}, {ID: "an", Protocol: "anthropic", BaseURL: "https://api.anthropic.com/v1", APIKey: "k"}},
			Models:    []config.Model{{ID: "m", Capabilities: []string{"chat", "fine_tuning"}, Targets: []config.Target{{Provider: "oa", Model: "gpt-4o-mini-2024-07-18"}}}},
			Keys:      gatewaytest.BootstrapKeys(config.Key{ID: "k", Principal: "p", Kind: "service_account", SHA256: strings.Repeat("a", 64), AllowedModels: []string{"m"}, Scopes: []string{"route:fine_tuning"}})}
	}
	if err := base().Validate(); err != nil {
		t.Fatal("valid config refused", err)
	}
	c := base()
	c.Features["batches"] = false
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "fine_tuning requires batches") {
		t.Fatal("fine_tuning without batches", err)
	}
	c = base()
	c.Models = append(c.Models, config.Model{ID: "anth", Capabilities: []string{"fine_tuning"}, Targets: []config.Target{{Provider: "an", Model: "claude"}}})
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "OpenAI-protocol first target") {
		t.Fatal("fine_tuning on a non-OpenAI first target", err)
	}
}
