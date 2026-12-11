package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	ur "github.com/m7gtw/gateway/internal/usagerepo"
)

// A control request a key counts leaves one usage row, named for what it
// is, with measured zero tokens.
func TestCountedControlScopesNameTheirUsageRow(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	cfg, network := s.providerNetworkSnapshot()
	want := map[string]string{
		"mcp:execute": "mcp", "vector_store:read": "vector_stores", "vector_store:write": "vector_stores",
		"scores:write": "scores", "traces:write": "traces", "traces:read": "traces", "evaluations:read": "evaluations",
		"evaluators:read": "evaluators", "evaluators:write": "evaluators", "reviews:read": "reviews", "reviews:write": "reviews",
		"evals:read": "evals", "evals:write": "evals", "prompts:read": "prompts", "prompts:render": "prompts",
		"batches:write": "batches", "agents:invoke": "agents", "skills:install": "skills",
	}
	for scope := range countedScopes {
		if !strings.HasPrefix(scope, "route:") && want[scope] == "" {
			t.Errorf("%s counts and has no usage row operation in this test", scope)
		}
	}
	for scope, operation := range want {
		c.Keys[0].Scopes = []string{scope}
		u := &usageState{}
		base := httptest.NewRequest("GET", "/v1/anything", nil)
		base.Header.Set("Authorization", "Bearer "+testToken)
		r := base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: u})
		if s.callerFor(httptest.NewRecorder(), r, scope) == nil {
			t.Fatalf("%s refused", scope)
		}
		if u.operation != operation {
			t.Errorf("%s names the operation %q, want %q", scope, u.operation, operation)
		}
		u.settleControlTokens()
		if unvaluedOperation(operation) != (operation != "vector_stores") {
			t.Errorf("%s: unvalued = %v", operation, unvaluedOperation(operation))
		}
		if operation != "vector_stores" && (u.inputTokens == nil || *u.inputTokens != 0 || u.outputTokens == nil || *u.outputTokens != 0) {
			t.Errorf("%s: tokens are not the measured zero", scope)
		}
		if operation == "vector_stores" && u.inputTokens != nil {
			t.Errorf("%s: the vector store handler values its own row", scope)
		}
	}
	// Files share the batches scope.
	c.Keys[0].Scopes = []string{"batches:write"}
	u := &usageState{}
	base := httptest.NewRequest("POST", "/v1/files", nil)
	base.Header.Set("Authorization", "Bearer "+testToken)
	r := base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: u})
	if s.callerFor(httptest.NewRecorder(), r, "batches:write") == nil || u.operation != "files" {
		t.Fatalf("a file upload names %q", u.operation)
	}
	// An operation a handler named stays, with the tokens it measured, and a
	// second admission of the same request changes nothing.
	u = &usageState{operation: "a2a"}
	r = base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: u})
	if s.callerFor(httptest.NewRecorder(), r, "batches:write") == nil || u.operation != "a2a" {
		t.Fatalf("a handler's operation became %q", u.operation)
	}
	u.settleControlTokens()
	if u.inputTokens != nil {
		t.Fatal("a handler's row got tokens it did not measure")
	}
	// A scope that does not count leaves no row.
	for _, scope := range []string{"route:models", "mcp:read"} {
		c.Keys[0].Scopes = []string{scope}
		u = &usageState{}
		r = base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: u})
		if s.callerFor(httptest.NewRecorder(), r, scope) == nil || u.operation != "" {
			t.Errorf("%s left the operation %q", scope, u.operation)
		}
	}
}

// capturedUsage keeps the usage rows the gateway writes.
type capturedUsage struct {
	usageWriterFixture
	mu     sync.Mutex
	events []ur.UsageEvent
}

func (c *capturedUsage) Record(_ context.Context, e ur.UsageEvent) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
	return nil
}

func (c *capturedUsage) take() []ur.UsageEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.events
	c.events = nil
	return out
}

// A file upload and a batch list each write exactly one usage row stamped
// with the key, team and organization, a model list writes none, and the
// rows of two organizations stay apart.
func TestControlRequestsWriteOneUsageRowPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1/v1")
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Features["batches"] = true
	c.Models = append(c.Models, config.Model{ID: "good", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "good-model"}}})
	capture := &capturedUsage{}
	s.SetUsageRepository(capture)
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	ctx := context.Background()
	newTeamKey := func(name, organization string) (store.Team, string, string) {
		var team store.Team
		json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"`+name+`"}`).Body.Bytes(), &team)
		if organization != "" {
			if _, err := db.MoveTeam(ctx, team.ID, organization, team.Version, "move-"+name); err != nil {
				t.Fatal(err)
			}
		}
		w := write("POST", "/api/admin/keys", `{"alias":"k`+corekit.RandomHex(3)+`","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["good"],"scopes":["batches:write","route:*"]}`)
		var k struct {
			Key    struct{ ID string } `json:"key"`
			Secret string
		}
		json.Unmarshal(w.Body.Bytes(), &k)
		if k.Secret == "" {
			t.Fatal("no key", w.Body.String())
		}
		return team, k.Key.ID, k.Secret
	}
	other, err := db.CreateOrganization(ctx, "Other organization", false, nil, "org-create")
	if err != nil {
		t.Fatal(err)
	}
	teamA, keyA, secretA := newTeamKey("Alpha", "")
	teamB, keyB, secretB := newTeamKey("Bravo", other.ID)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["organizations"] = true })
	capture.take()
	do := func(secret, method, path string, body []byte, contentType string) int {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+secret)
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code
	}
	upload := func(secret string) int {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		mw.WriteField("purpose", "batch")
		fw, _ := mw.CreateFormFile("file", "in.jsonl")
		fw.Write([]byte(`{"custom_id":"a","method":"POST","url":"/v1/chat/completions","body":{"model":"good","messages":[{"role":"user","content":"x"}]}}`))
		mw.Close()
		return do(secret, "POST", "/v1/files", buf.Bytes(), mw.FormDataContentType())
	}
	if code := upload(secretA); code != 200 {
		t.Fatal("upload", code)
	}
	rows := capture.take()
	if len(rows) != 1 || rows[0].Operation != "files" || rows[0].KeyID != keyA || rows[0].Team != teamA.ID || rows[0].InputTokens == nil || *rows[0].InputTokens != 0 || rows[0].Model != "" || rows[0].Provider != "" {
		t.Fatalf("file upload rows: %+v", rows)
	}
	orgA := rows[0].Organization
	if code := do(secretB, "GET", "/v1/batches", nil, ""); code != 200 {
		t.Fatal("batch list", code)
	}
	rows = capture.take()
	if len(rows) != 1 || rows[0].Operation != "batches" || rows[0].KeyID != keyB || rows[0].Team != teamB.ID || rows[0].Organization != other.ID || rows[0].Organization == orgA {
		t.Fatalf("batch list rows: %d %q org %q want %q (A %q)", len(rows), rows[0].Operation, rows[0].Organization, other.ID, orgA)
	}
	if code := do(secretA, "GET", "/v1/models", nil, ""); code != 200 {
		t.Fatal("model list", code)
	}
	if rows = capture.take(); len(rows) != 0 {
		t.Fatalf("a model list wrote %+v", rows)
	}
}
