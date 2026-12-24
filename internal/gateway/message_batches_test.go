package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// A chat-completions upstream: the alias behind /v1/messages is an OpenAI
// protocol provider, so every request is translated, as for any provider.
// A message saying "boom" fails upstream.
func messageBatchUpstream(t *testing.T, calls *atomic.Int32) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		calls.Add(1)
		last := textOf(in.Messages[len(in.Messages)-1]["content"])
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(last, "boom") {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"message":"synthetic upstream refusal","type":"invalid_request_error"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "x", "object": "chat.completion", "choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": "echo " + last}}}, "usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 3}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestMessageBatchesPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := messageBatchUpstream(t, &calls)
	s, _, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	for _, f := range []string{"chat_completions", "anthropic_messages", "batches"} {
		c.Features[f] = true
	}
	c.Models = append(c.Models, config.Model{ID: "claude-alias", Capabilities: []string{"chat", "messages"}, Targets: []config.Target{{Provider: "a", Model: "good-model"}}}, config.Model{ID: "other-alias", Capabilities: []string{"chat", "messages"}, Targets: []config.Target{{Provider: "a", Model: "x"}}})
	addTestTextPrices(c, "a", "good-model", "x")
	c.Features["message_batches"] = false
	var team, other store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Msg"}`).Body.Bytes(), &team)
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Other"}`).Body.Bytes(), &other)
	newKey := func(teamID, scopes string) string {
		w := write("POST", "/api/admin/keys", `{"alias":"m`+corekit.RandomHex(3)+`","kind":"service_account","principal":"svc","team":"`+teamID+`","allowed_models":["claude-alias"],"scopes":`+scopes+`}`)
		var k struct{ Secret string }
		json.Unmarshal(w.Body.Bytes(), &k)
		if k.Secret == "" {
			t.Fatal(w.Code, w.Body.String())
		}
		return k.Secret
	}
	key := newKey(team.ID, `["batches:write","route:messages"]`)
	otherKey := newKey(other.ID, `["batches:write","route:messages"]`)
	chatOnly := newKey(team.ID, `["batches:write","route:chat"]`)
	do := func(secret, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+secret)
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	request := func(id, model, text, extra string) string {
		return `{"custom_id":"` + id + `","params":{"model":"` + model + `","max_tokens":64,"messages":[{"role":"user","content":"` + text + `"}]` + extra + `}}`
	}
	body := func(reqs ...string) string { return `{"requests":[` + strings.Join(reqs, ",") + `]}` }
	good := body(request("first", "claude-alias", "hello one", ""), request("second", "claude-alias", "boom", ""), request("third", "claude-alias", "hello three", ""))
	if g := do(key, "POST", "/v1/messages/batches", good); g.Code != 404 {
		t.Fatalf("flag off: %d", g.Code)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["message_batches"] = true })
	if g := do(chatOnly, "POST", "/v1/messages/batches", good); g.Code != 403 {
		t.Fatalf("key without route:messages: %d", g.Code)
	}
	for why, b := range map[string]string{
		"custom_id":      body(request("bad id!", "claude-alias", "x", "")),
		"duplicate":      body(request("a", "claude-alias", "x", ""), request("a", "claude-alias", "y", "")),
		"model":          body(request("a", "other-alias", "x", "")),
		"stream":         body(request("a", "claude-alias", "x", `,"stream":true`)),
		"no max_tokens":  `{"requests":[{"custom_id":"a","params":{"model":"claude-alias","messages":[]}}]}`,
		"empty":          `{"requests":[]}`,
		"unknown fields": `{"requests":[],"extra":1}`,
	} {
		if g := do(key, "POST", "/v1/messages/batches", b); g.Code != 400 {
			t.Fatalf("%s accepted: %d %s", why, g.Code, g.Body.String())
		}
	}
	created := do(key, "POST", "/v1/messages/batches", good)
	var batch map[string]any
	json.Unmarshal(created.Body.Bytes(), &batch)
	id, _ := batch["id"].(string)
	if created.Code != 200 || !strings.HasPrefix(id, "msgbatch_") || batch["type"] != "message_batch" || batch["processing_status"] != "in_progress" {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && batch["processing_status"] != "ended" {
		time.Sleep(50 * time.Millisecond)
		json.Unmarshal(do(key, "GET", "/v1/messages/batches/"+id, "").Body.Bytes(), &batch)
	}
	counts, _ := batch["request_counts"].(map[string]any)
	if batch["processing_status"] != "ended" || counts["succeeded"] != float64(2) || counts["errored"] != float64(1) || batch["results_url"] != "/v1/messages/batches/"+id+"/results" || batch["ended_at"] == nil {
		t.Fatalf("ended batch: %v", batch)
	}
	results := do(key, "GET", "/v1/messages/batches/"+id+"/results", "")
	if results.Code != 200 || results.Header().Get("Content-Type") != "application/x-jsonl" {
		t.Fatalf("results: %d %s", results.Code, results.Body.String())
	}
	lines := strings.Split(strings.TrimSpace(results.Body.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("result lines: %s", results.Body.String())
	}
	type result struct {
		CustomID string `json:"custom_id"`
		Result   struct {
			Type    string `json:"type"`
			Message struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
			Error struct {
				Type  string `json:"type"`
				Error struct {
					Type    string `json:"type"`
					Message string `json:"message"`
				} `json:"error"`
			} `json:"error"`
		} `json:"result"`
	}
	var got []result
	for _, l := range lines {
		var r result
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(l)
		}
		got = append(got, r)
	}
	if got[0].CustomID != "first" || got[0].Result.Type != "succeeded" || got[0].Result.Message.Type != "message" || len(got[0].Result.Message.Content) == 0 || !strings.Contains(got[0].Result.Message.Content[0].Text, "hello one") {
		t.Fatalf("first: %s", lines[0])
	}
	if got[1].CustomID != "second" || got[1].Result.Type != "errored" || got[1].Result.Error.Type != "error" || got[1].Result.Error.Error.Type == "" {
		t.Fatalf("second: %s", lines[1])
	}
	if got[2].CustomID != "third" || got[2].Result.Type != "succeeded" {
		t.Fatalf("third: %s", lines[2])
	}
	// Another team never reaches the batch; the OpenAI API never lists or
	// reads a message batch.
	for _, path := range []string{"/v1/messages/batches/" + id, "/v1/messages/batches/" + id + "/results"} {
		if g := do(otherKey, "GET", path, ""); g.Code != 404 {
			t.Fatalf("other team %s: %d", path, g.Code)
		}
	}
	if g := do(otherKey, "POST", "/v1/messages/batches/"+id+"/cancel", ""); g.Code != 404 {
		t.Fatalf("other team cancel: %d", g.Code)
	}
	if g := do(otherKey, "DELETE", "/v1/messages/batches/"+id, ""); g.Code != 404 {
		t.Fatalf("other team delete: %d", g.Code)
	}
	if g := do(key, "GET", "/v1/batches/"+id, ""); g.Code != 404 {
		t.Fatalf("OpenAI read of a message batch: %d", g.Code)
	}
	if g := do(key, "GET", "/v1/batches", ""); strings.Contains(g.Body.String(), id) {
		t.Fatal("OpenAI list shows a message batch")
	}
	// A batch that has not ended cannot be deleted; cancel ends it and its
	// requests come back canceled.
	items := []store.BatchItem{{Line: 1, CustomID: "late", Body: json.RawMessage(`{"model":"claude-alias","max_tokens":8,"messages":[{"role":"user","content":"x"}]}`)}}
	f, err := s.store.CreateFile(context.Background(), store.File{ID: "file-" + corekit.RandomHex(12), TeamID: team.ID, KeyID: "k", Filename: "in.jsonl", Purpose: "batch", Content: []byte("{}"), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	keyID := "key-never-runs"
	idle, err := s.store.CreateBatch(context.Background(), store.Batch{ID: "msgbatch_idle" + corekit.RandomHex(4), TeamID: team.ID, KeyID: keyID, InputFileID: f.ID, Endpoint: store.MessageBatchEndpoint, Models: []string{"claude-alias"}, ExpiresAt: time.Now().Add(time.Hour)}, items)
	if err != nil {
		t.Fatal(err)
	}
	if g := do(key, "DELETE", "/v1/messages/batches/"+idle.ID, ""); g.Code != 409 {
		t.Fatalf("delete before end: %d", g.Code)
	}
	if g := do(key, "GET", "/v1/messages/batches/"+idle.ID+"/results", ""); g.Code != 409 {
		t.Fatalf("results before end: %d", g.Code)
	}
	cancelled := do(key, "POST", "/v1/messages/batches/"+idle.ID+"/cancel", "")
	json.Unmarshal(cancelled.Body.Bytes(), &batch)
	counts, _ = batch["request_counts"].(map[string]any)
	if cancelled.Code != 200 || batch["processing_status"] != "ended" || counts["canceled"] != float64(1) || batch["cancel_initiated_at"] == nil {
		t.Fatalf("cancel: %d %s", cancelled.Code, cancelled.Body.String())
	}
	if r := do(key, "GET", "/v1/messages/batches/"+idle.ID+"/results", ""); !strings.Contains(r.Body.String(), `"type":"canceled"`) {
		t.Fatalf("canceled result: %s", r.Body.String())
	}
	// Listing pages newest first.
	page := do(key, "GET", "/v1/messages/batches?limit=1", "")
	var list struct {
		Data    []map[string]any `json:"data"`
		HasMore bool             `json:"has_more"`
		FirstID string           `json:"first_id"`
		LastID  string           `json:"last_id"`
	}
	json.Unmarshal(page.Body.Bytes(), &list)
	if page.Code != 200 || len(list.Data) != 1 || !list.HasMore || list.FirstID != idle.ID {
		t.Fatalf("list page: %s", page.Body.String())
	}
	json.Unmarshal(do(key, "GET", "/v1/messages/batches?limit=1&after_id="+list.LastID, "").Body.Bytes(), &list)
	if len(list.Data) != 1 || list.Data[0]["id"] != id || list.HasMore {
		t.Fatalf("second page: %+v", list)
	}
	json.Unmarshal(do(key, "GET", "/v1/messages/batches?before_id="+id, "").Body.Bytes(), &list)
	if len(list.Data) != 1 || list.Data[0]["id"] != idle.ID {
		t.Fatalf("before page: %+v", list)
	}
	json.Unmarshal(do(otherKey, "GET", "/v1/messages/batches", "").Body.Bytes(), &list)
	if len(list.Data) != 0 {
		t.Fatalf("other team lists: %+v", list)
	}
	// Delete removes the batch and its results.
	if g := do(key, "DELETE", "/v1/messages/batches/"+id, ""); g.Code != 200 || !strings.Contains(g.Body.String(), "message_batch_deleted") {
		t.Fatalf("delete: %d %s", g.Code, g.Body.String())
	}
	if g := do(key, "GET", "/v1/messages/batches/"+id, ""); g.Code != 404 {
		t.Fatalf("deleted batch: %d", g.Code)
	}
	if g := do(key, "GET", "/v1/messages/batches/"+id+"/results", ""); g.Code != 404 {
		t.Fatalf("deleted results: %d", g.Code)
	}
	// /v1/batches never accepts a Messages line.
	var buf bytes.Buffer
	buf.WriteString(`{"custom_id":"a","method":"POST","url":"/v1/messages","body":{"model":"claude-alias","max_tokens":8,"messages":[]}}`)
	file, _ := s.store.CreateFile(context.Background(), store.File{ID: "file-" + corekit.RandomHex(12), TeamID: team.ID, KeyID: "k", Filename: "m.jsonl", Purpose: "batch", Content: buf.Bytes(), ExpiresAt: time.Now().Add(time.Hour)})
	if g := do(key, "POST", "/v1/batches", `{"input_file_id":"`+file.ID+`","endpoint":"/v1/messages","completion_window":"24h"}`); g.Code != 400 {
		t.Fatalf("OpenAI batch of Messages lines: %d", g.Code)
	}
	if calls.Load() != 3 {
		t.Fatalf("upstream calls %d, want 3", calls.Load())
	}
}
