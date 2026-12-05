package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
)

const (
	reviewKeyA    = "gw_review_key_acme_0123456789abcdef"
	reviewReaderA = "gw_review_reader_acme_0123456789ab"
	reviewKeyB    = "gw_review_key_globex_0123456789abcd"
)

// TestPublicReviewAPIPostgres: a key reviews as one more annotator, with
// the console's seats, annotators_per_item, finals and disagreement; it
// never sees a console identity, never reviews a queue assigned to named
// people, and another team's key reads nothing.
func TestPublicReviewAPIPostgres(t *testing.T) {
	l := newLadderLab(t, false)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Keys = append(c.Keys, otlpKey("rev-a", l.acmeTeam, reviewKeyA, "reviews:read", "reviews:write"), otlpKey("rev-reader-a", l.acmeTeam, reviewReaderA, "traces:read"),
			otlpKey("rev-b", l.globTeam, reviewKeyB, "reviews:read", "reviews:write"))
		c.Features[evaltypes.ReviewMultiFlag] = true
	})
	if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+l.acmeTeam, `{"purposes":["audit","evaluation"],"max_bytes":4096}`); got.Code != 200 {
		t.Fatal("policy", got.Code, got.Body.String())
	}
	must := func(got *httptest.ResponseRecorder, code int, what string) *httptest.ResponseRecorder {
		t.Helper()
		if got.Code != code {
			t.Fatalf("%s: %d %s", what, got.Code, got.Body.String())
		}
		return got
	}
	key := func(token, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		return l.keyCall(token, method, path, "application/json", []byte(body))
	}

	// Flag off: every caller, even without a key, reads 404 first.
	for _, token := range []string{reviewKeyA, "gw_not_a_key_at_all_but_long_enough"} {
		if g := key(token, "GET", "/v1/review-queues", ""); g.Code != 404 || !strings.Contains(g.Body.String(), "feature_disabled") {
			t.Fatal("flag off", g.Code, g.Body.String())
		}
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[publicTraceAPIFlag] = true })

	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"question rp-1"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", "rp-1")
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	must(w, 200, "chat")
	l.captureID(l.acmeTeam, "rp-1")
	must(l.asAdmin("POST", "/api/v1/admin/evals/score-configs", `{"team_id":"`+l.acmeTeam+`","name":"helpful","data_type":"boolean"}`), 201, "score config")
	alice, aliceC := namedConsoleUser(t, l.s, l.admin, l.csrf, "team_admin", l.acmeTeam)
	console := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		return adminProviderRequest(l.s, method, path, aliceC, strings.Split(aliceC, ".")[2], body)
	}
	var queue struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(must(console("POST", "/api/v1/admin/evals/queues", `{"team_id":"`+l.acmeTeam+`","name":"pairs","score_names":["helpful"],"required_names":["helpful"],"annotators_per_item":2}`), 201, "queue").Body.Bytes(), &queue)
	path := "/v1/review-queues/" + queue.ID

	// Scopes and teams.
	must(key(reviewReaderA, "GET", "/v1/review-queues", ""), 403, "a key without reviews scopes")
	must(key(reviewKeyB, "GET", path, ""), 404, "another team's key")
	if g := must(key(reviewKeyB, "GET", "/v1/review-queues", ""), 200, "another team's list"); strings.Contains(g.Body.String(), queue.ID) {
		t.Fatal("another team's key listed the queue")
	}
	must(key(reviewKeyA, "POST", path+"/items", `{"targets":[{"type":"request","id":"rp-missing"}]}`), 400, "a missing target")
	if g := must(key(reviewKeyA, "POST", path+"/items", `{"targets":[{"type":"request","id":"rp-1"}]}`), 200, "add"); !strings.Contains(g.Body.String(), `"added":1`) {
		t.Fatal("add", g.Body.String())
	}

	// Two annotators: the console reviewer and the key each take a seat.
	must(console("POST", "/api/v1/admin/evals/queues/"+queue.ID+"/next", ``), 200, "console next")
	if g := must(key(reviewKeyA, "POST", path+"/next", ``), 200, "key next"); !strings.Contains(g.Body.String(), `"target_id":"rp-1"`) {
		t.Fatal("the key got no seat beside the console reviewer", g.Body.String())
	}
	must(key(reviewKeyA, "POST", path+"/annotations", `{"target_type":"request","target_id":"rp-1","scores":[]}`), 400, "required field")
	if g := must(key(reviewKeyA, "POST", path+"/annotations", `{"target_type":"request","target_id":"rp-1","scores":[{"name":"helpful","value":1}]}`), 200, "key annotates"); !strings.Contains(g.Body.String(), `"item_status":"pending"`) {
		t.Fatal("one of two reviews completed the item", g.Body.String())
	}
	must(key(reviewKeyA, "POST", path+"/annotations", `{"target_type":"request","target_id":"rp-1","scores":[{"name":"helpful","value":0}]}`), 409, "the key reviews twice")
	done := must(console("POST", "/api/v1/admin/evals/queues/"+queue.ID+"/complete", `{"target_type":"request","target_id":"rp-1","scores":[{"name":"helpful","value":0}]}`), 200, "console completes")
	if !strings.Contains(done.Body.String(), `"item_status":"completed"`) || !strings.Contains(done.Body.String(), `"disagreement":true`) {
		t.Fatal("two annotators who disagree", done.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_scores WHERE target_id='rp-1' AND created_by='key:rev-a'`); n < 1 {
		t.Fatal("the key's review is not a result of its own", n)
	}
	items := must(key(reviewKeyA, "GET", path+"/items", ""), 200, "items").Body.String()
	if strings.Contains(items, alice) || !strings.Contains(items, `"mine":true`) || strings.Count(items, `"status":"completed"`) < 2 || strings.Contains(items, "finals") {
		t.Fatal("the key's view of the item", items)
	}

	// Comments: the key's and a person's, with no console identity shown.
	if g := must(key(reviewKeyA, "POST", "/v1/comments", `{"target_type":"request","target_id":"rp-1","content":"checked by CI"}`), 201, "key comment"); !strings.Contains(g.Body.String(), `"author":"key:rev-a"`) {
		t.Fatal("comment author", g.Body.String())
	}
	must(console("POST", "/api/v1/admin/evals/comments", `{"team_id":"`+l.acmeTeam+`","target_type":"request","target_id":"rp-1","content":"agreed"}`), 201, "console comment")
	thread := must(key(reviewKeyA, "GET", "/v1/comments?target_type=request&target_id=rp-1", ""), 200, "thread").Body.String()
	if strings.Contains(thread, alice) || !strings.Contains(thread, `"author":"person"`) || !strings.Contains(thread, "checked by CI") {
		t.Fatal("thread", thread)
	}
	must(key(reviewKeyB, "GET", "/v1/comments?target_type=request&target_id=rp-1", ""), 404, "another team's thread")
	must(key(reviewKeyA, "POST", "/v1/comments", `{"target_type":"prompt","target_id":"p","content":"x"}`), 400, "a prompt thread")

	// A queue assigned to named people is theirs.
	var assigned struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(must(console("POST", "/api/v1/admin/evals/queues", `{"team_id":"`+l.acmeTeam+`","name":"named","score_names":["helpful"],"assignees":["`+alice+`"]}`), 201, "assigned queue").Body.Bytes(), &assigned)
	if g := must(key(reviewKeyA, "POST", "/v1/review-queues/"+assigned.ID+"/next", ``), 403, "assigned queue"); !strings.Contains(g.Body.String(), "not_assigned") {
		t.Fatal(g.Body.String())
	}
}
