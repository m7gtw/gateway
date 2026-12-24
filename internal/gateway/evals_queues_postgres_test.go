package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Description, assignees, sessions as targets and item management.
func TestAnnotationQueueManagementPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := fakeModelAndJudge(t, &calls)
	s, _, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(cookie, token, method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, cookie, token, body)
	}
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	t.Setenv("TEST_EVAL_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	c.Storage.ProviderEncryptionKeyEnv = "TEST_EVAL_ENCRYPTION_KEY"
	for _, f := range []string{"chat_completions", "durable_usage", "evals", "eval_capture", "session_tracking", "request_logs"} {
		c.Features[f] = true
	}
	c.Models = append(c.Models, config.Model{ID: "good", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "good-model"}}})
	addTestTextPrices(c, "a", "good-model")
	var team, other store.Team
	json.Unmarshal(write(admin, csrf, "POST", "/api/admin/teams", `{"name":"Review"}`).Body.Bytes(), &team)
	json.Unmarshal(write(admin, csrf, "POST", "/api/admin/teams", `{"name":"Elsewhere"}`).Body.Bytes(), &other)
	write(admin, csrf, "PUT", "/api/v1/admin/evals/capture-policies/"+team.ID, `{"enabled":true,"sample_rate":1,"retention_days":7}`)
	write(admin, csrf, "POST", "/api/v1/admin/evals/score-configs", `{"team_id":"`+team.ID+`","name":"helpful","data_type":"boolean"}`)
	k := write(admin, csrf, "POST", "/api/admin/keys", `{"alias":"rev","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["good"],"scopes":["route:chat"]}`)
	var key struct{ Secret string }
	json.Unmarshal(k.Body.Bytes(), &key)
	chat := func(id, session string) {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"good","messages":[{"role":"user","content":"capital of France? `+id+`"}]}`))
		r.Header.Set("Authorization", "Bearer "+key.Secret)
		r.Header.Set("X-Request-Id", id)
		r.Header.Set(corekit.SessionHeader, session)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	chat("turn-1", "conv-1")
	chat("turn-2", "conv-1")
	chat("solo-1", "conv-2")

	alice, aliceCookie := namedConsoleUser(t, s, admin, csrf, "team_admin", team.ID)
	aliceCSRF := strings.Split(aliceCookie, ".")[2]
	_, bobCookie := namedConsoleUser(t, s, admin, csrf, "team_admin", team.ID)
	bobCSRF := strings.Split(bobCookie, ".")[2]
	outsider, _ := namedConsoleUser(t, s, admin, csrf, "team_admin", other.ID)

	// Assignees must be able to annotate for the queue's team.
	if g := write(admin, csrf, "POST", "/api/v1/admin/evals/queues", `{"team_id":"`+team.ID+`","name":"q","score_names":["helpful"],"assignees":["`+outsider+`"]}`); g.Code != 400 || !strings.Contains(g.Body.String(), "cannot annotate") {
		t.Fatal("assignee from another team accepted", g.Code, g.Body.String())
	}
	if g := write(admin, csrf, "POST", "/api/v1/admin/evals/queues", `{"team_id":"`+team.ID+`","name":"q","score_names":["helpful"],"assignees":["ghost"]}`); g.Code != 400 {
		t.Fatal("unknown assignee accepted", g.Code)
	}
	if g := write(admin, csrf, "POST", "/api/v1/admin/evals/queues", `{"team_id":"`+team.ID+`","name":"q","score_names":["helpful"],"description":"`+strings.Repeat("x", 1001)+`"}`); g.Code != 400 {
		t.Fatal("description over 1000 characters accepted", g.Code)
	}
	var q store.AnnotationQueue
	got := write(admin, csrf, "POST", "/api/v1/admin/evals/queues", `{"team_id":"`+team.ID+`","name":"conversations","description":"Whole conversations","score_names":["helpful"],"assignees":["`+alice+`"]}`)
	json.Unmarshal(got.Body.Bytes(), &q)
	if got.Code != 201 || q.Description != "Whole conversations" || len(q.Assignees) != 1 {
		t.Fatal(got.Code, got.Body.String())
	}

	// Sessions are targets once the team has requests in them; the
	// capture is written off the request path, so wait for it.
	deadline := time.Now().Add(10 * time.Second)
	for {
		g := write(admin, csrf, "POST", "/api/v1/admin/evals/queues/"+q.ID+"/items", `{"targets":[{"type":"session","id":"conv-1"},{"type":"request","id":"solo-1"}]}`)
		if g.Code == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("session target", g.Code, g.Body.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	if g := write(admin, csrf, "POST", "/api/v1/admin/evals/queues/"+q.ID+"/items", `{"targets":[{"type":"session","id":"never-seen"}]}`); g.Code != 400 {
		t.Fatal("unknown session queued", g.Code)
	}

	// Only the assignee (and global admins) take items.
	if g := write(bobCookie, bobCSRF, "POST", "/api/v1/admin/evals/queues/"+q.ID+"/next", ``); g.Code != 403 || !strings.Contains(g.Body.String(), "not_assigned") {
		t.Fatal("unassigned reviewer took an item", g.Code, g.Body.String())
	}
	if g := write(bobCookie, bobCSRF, "POST", "/api/v1/admin/evals/queues/"+q.ID+"/complete", `{"target_type":"session","target_id":"conv-1","scores":[]}`); g.Code != 403 {
		t.Fatal("unassigned reviewer completed an item", g.Code)
	}
	var listed struct {
		Data []store.AnnotationQueue `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/queues", bobCookie).Body.Bytes(), &listed)
	if len(listed.Data) != 1 || listed.Data[0].CanAnnotate {
		t.Fatal("can_annotate for an unassigned reviewer", listed.Data)
	}
	next := write(aliceCookie, aliceCSRF, "POST", "/api/v1/admin/evals/queues/"+q.ID+"/next", ``)
	var item struct {
		Item    store.QueueItem `json:"item"`
		Content struct {
			Summary  store.SessionSummary `json:"summary"`
			Requests int                  `json:"requests"`
			Turns    []struct {
				RequestID string `json:"request_id"`
				Output    string `json:"output"`
			} `json:"turns"`
		} `json:"content"`
	}
	json.Unmarshal(next.Body.Bytes(), &item)
	if next.Code != 200 || item.Item.TargetType != "session" || item.Content.Summary.Requests != 2 || item.Content.Requests != 2 {
		t.Fatal("session item", next.Code, next.Body.String())
	}
	if len(item.Content.Turns) != 2 || item.Content.Turns[0].RequestID != "turn-1" || item.Content.Turns[1].RequestID != "turn-2" || item.Content.Turns[0].Output == "" {
		t.Fatal("session turns out of order or missing", next.Body.String())
	}

	// Listing shows the lock; a pending item can be removed, a completed one stays.
	var items struct {
		Data []store.QueueItem `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/queues/"+q.ID+"/items?status=pending", admin).Body.Bytes(), &items)
	if len(items.Data) != 2 || items.Data[0].LockedBy != alice {
		t.Fatal("pending items", items.Data)
	}
	if g := adminGet(s, "/api/v1/admin/evals/queues/"+q.ID+"/items?status=open", admin); g.Code != 400 {
		t.Fatal("unknown status accepted", g.Code)
	}
	if g := write(aliceCookie, aliceCSRF, "POST", "/api/v1/admin/evals/queues/"+q.ID+"/complete", `{"target_type":"session","target_id":"conv-1","scores":[{"name":"helpful","value":1}]}`); g.Code != 200 {
		t.Fatal(g.Code, g.Body.String())
	}
	if g := adminGet(s, "/api/v1/admin/evals/scores?target_id=conv-1", admin); !strings.Contains(g.Body.String(), `"target_type":"session"`) || !strings.Contains(g.Body.String(), `"source":"annotation"`) {
		t.Fatal("session score", g.Body.String())
	}
	if g := write(admin, csrf, "DELETE", "/api/v1/admin/evals/queues/"+q.ID+"/items?target_type=session&target_id=conv-1", ``); g.Code != 409 {
		t.Fatal("completed item removed", g.Code)
	}
	if g := write(admin, csrf, "DELETE", "/api/v1/admin/evals/queues/"+q.ID+"/items?target_type=request&target_id=solo-1", ``); g.Code != 204 {
		t.Fatal("pending item not removed", g.Code, g.Body.String())
	}
	if g := write(admin, csrf, "DELETE", "/api/v1/admin/evals/queues/"+q.ID+"/items?target_type=request&target_id=solo-1", ``); g.Code != 404 {
		t.Fatal("removing twice", g.Code)
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/queues/"+q.ID+"/items", admin).Body.Bytes(), &items)
	if len(items.Data) != 1 || items.Data[0].Status != "completed" || items.Data[0].CompletedBy != alice {
		t.Fatal("items after removal", items.Data)
	}

	// Editing keeps the team; clearing the assignees opens the queue.
	if g := write(admin, csrf, "PUT", "/api/v1/admin/evals/queues/"+q.ID, `{"team_id":"`+other.ID+`","name":"conversations","score_names":["helpful"]}`); g.Code != 400 {
		t.Fatal("queue moved to another team", g.Code)
	}
	got = write(admin, csrf, "PUT", "/api/v1/admin/evals/queues/"+q.ID, `{"name":"chats","description":"","score_names":["helpful"],"assignees":[]}`)
	json.Unmarshal(got.Body.Bytes(), &q)
	if got.Code != 200 || q.Name != "chats" || len(q.Assignees) != 0 || q.Completed != 1 {
		t.Fatal(got.Code, got.Body.String())
	}
	if g := write(bobCookie, bobCSRF, "POST", "/api/v1/admin/evals/queues/"+q.ID+"/next", ``); g.Code != 200 {
		t.Fatal("open queue refused a team writer", g.Code, g.Body.String())
	}

	// Deleting hides the queue; the scores it produced stay.
	if g := write(bobCookie, bobCSRF, "DELETE", "/api/v1/admin/evals/queues/"+q.ID, ``); g.Code != 204 {
		t.Fatal(g.Code, g.Body.String())
	}
	if g := adminGet(s, "/api/v1/admin/evals/queues/"+q.ID+"/items", admin); g.Code != 404 {
		t.Fatal("deleted queue still readable", g.Code)
	}
	if g := adminGet(s, "/api/v1/admin/evals/scores?target_id=conv-1", admin); !strings.Contains(g.Body.String(), `"helpful"`) {
		t.Fatal("queue deletion removed its scores")
	}
}
