package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

const semOtherToken = "gw_other_token_with_enough_entropy_for_auth"

type semanticFixture struct {
	s          *Server
	chats      atomic.Int64
	embeddings atomic.Int64
	mu         sync.Mutex
	last       map[string]any
	// streamMode shapes streamed answers: "" (text), "tools" or "truncated".
	streamMode string
	// embedded is every text the embeddings route was sent.
	embedded []string
}

// semanticUpstream serves chat answers that name the question, and embeds
// by topic with keywordVector, so similarity is deterministic.
func (f *semanticFixture) semanticUpstream(t *testing.T) string {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("semantic cache upstream received invalid JSON: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/embeddings" {
			f.embeddings.Add(1)
			data := []map[string]any{}
			input, ok := body["input"].([]any)
			if !ok {
				t.Error("semantic cache upstream expected an embedding input array")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for i, item := range input {
				text, ok := item.(string)
				if !ok {
					t.Error("semantic cache upstream expected text in the embedding input")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				f.mu.Lock()
				f.embedded = append(f.embedded, text)
				f.mu.Unlock()
				data = append(data, map[string]any{"index": i, "embedding": keywordVector(text)})
			}
			json.NewEncoder(w).Encode(map[string]any{"data": data, "usage": map[string]int{"prompt_tokens": 1, "total_tokens": 1}})
			return
		}
		n := f.chats.Add(1)
		f.mu.Lock()
		f.last = body
		mode := f.streamMode
		f.mu.Unlock()
		messages, ok := body["messages"].([]any)
		if !ok || len(messages) == 0 {
			t.Error("semantic cache upstream expected a nonempty messages array")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		last, ok := messages[len(messages)-1].(map[string]any)
		if !ok {
			t.Error("semantic cache upstream expected a final message object")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		question, _ := json.Marshal(last["content"])
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			chunk := func(delta any, finish any) {
				b, _ := json.Marshal(map[string]any{"id": "chatcmpl-up", "object": "chat.completion.chunk", "model": "upstream-model", "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
				fmt.Fprintf(w, "data: %s\n\n", b)
			}
			chunk(map[string]any{"role": "assistant", "content": ""}, nil)
			if mode == "tools" {
				chunk(map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "call_1", "type": "function", "function": map[string]any{"name": "lookup", "arguments": `{"q":`}}}}, nil)
				chunk(map[string]any{"tool_calls": []any{map[string]any{"index": 0, "function": map[string]any{"arguments": `"paris"}`}}}}, nil)
				chunk(map[string]any{}, "tool_calls")
			} else {
				chunk(map[string]any{"content": "streamed "}, nil)
				chunk(map[string]any{"content": "answer " + string(question)}, nil)
				if mode == "truncated" {
					return
				}
				chunk(map[string]any{}, "stop")
			}
			b, _ := json.Marshal(map[string]any{"id": "chatcmpl-up", "object": "chat.completion.chunk", "model": "upstream-model", "choices": []any{}, "usage": map[string]int{"prompt_tokens": 3, "completion_tokens": 4, "total_tokens": 7}})
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"id": "chatcmpl-up", "object": "chat.completion", "created": 1, "model": "upstream-model", "choices": []map[string]any{{"index": 0, "message": map[string]string{"role": "assistant", "content": "answer " + string(question)}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 3, "completion_tokens": int(n), "total_tokens": 3 + int(n)}})
	}))
	t.Cleanup(upstream.Close)
	return upstream.URL
}

// enableSemanticCache adds the embeddings alias, a second key and the policy.
func enableSemanticCache(t *testing.T, s *Server, policy config.SemanticCachePolicy) {
	t.Helper()
	c := s.config.Load()
	c.Features["semantic_cache"] = true
	c.Models = append(c.Models, config.Model{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "a", Model: "embedder"}}})
	addTestTextPrices(c, "a", "embedder")
	model, ok := c.ResolveModel("public")
	if len(c.Keys) == 0 || !ok {
		t.Fatal("semantic cache setup requires a primary key and the public alias")
	}
	p := policy
	model.SemanticCache = &p
	c.Keys[0].AllowedModels = []string{"public", "embed"}
	hash := sha256.Sum256([]byte(semOtherToken))
	c.Keys = append(c.Keys, config.Key{ID: "other", Team: "platform", Principal: "other", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public", "embed"}, Scopes: []string{"route:*"}})
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func semanticCacheFixture(t *testing.T, policy config.SemanticCachePolicy) *semanticFixture {
	t.Helper()
	f := &semanticFixture{}
	f.s = fixture(t, f.semanticUpstream(t)+"/v1")
	enableSemanticCache(t, f.s, policy)
	return f
}

func chatBody(messages ...map[string]any) string {
	body, _ := json.Marshal(map[string]any{"model": "public", "messages": messages})
	return string(body)
}

func user(text string) map[string]any { return map[string]any{"role": "user", "content": text} }

func semanticPolicy() config.SemanticCachePolicy {
	return config.SemanticCachePolicy{Enabled: true, TTL: "1h", EmbeddingModel: "embed", Threshold: 0.9}
}

func TestSemanticCacheServesExactAndSimilarQuestionsOnly(t *testing.T) {
	f := semanticCacheFixture(t, semanticPolicy())
	first := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function")))
	if first.Code != 200 || first.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("first: %d %q %s", first.Code, first.Header().Get("X-Gateway-Cache"), first.Body)
	}
	exact := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function")))
	if exact.Header().Get("X-Gateway-Cache") != "hit" || exact.Header().Get("X-Gateway-Cache-Kind") != "exact" || exact.Header().Get("X-Gateway-Cache-Similarity") != "" {
		t.Fatalf("exact: %v", exact.Header())
	}
	embedsAfterExact := f.embeddings.Load()
	similar := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("fix this function")))
	if similar.Header().Get("X-Gateway-Cache-Kind") != "semantic" || similar.Header().Get("X-Gateway-Cache-Similarity") != "1.0000" || !strings.Contains(similar.Body.String(), "write a python function") {
		t.Fatalf("similar: %v %s", similar.Header(), similar.Body)
	}
	if f.embeddings.Load() != embedsAfterExact+1 {
		t.Fatalf("a semantic lookup embeds once, got %d", f.embeddings.Load()-embedsAfterExact)
	}
	different := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("will it rain tomorrow")))
	if different.Header().Get("X-Gateway-Cache") != "miss" || f.chats.Load() != 2 {
		t.Fatalf("unrelated question was served from cache: %v chats=%d", different.Header(), f.chats.Load())
	}
	var a, b map[string]any
	json.Unmarshal(exact.Body.Bytes(), &a)
	json.Unmarshal(similar.Body.Bytes(), &b)
	if a["id"] == b["id"] || a["id"] == "chatcmpl-up" {
		t.Fatalf("hits must carry fresh ids: %v %v", a["id"], b["id"])
	}
	if exact.Header().Get("X-Gateway-Provider") != "a" {
		t.Fatalf("provider header: %v", exact.Header())
	}
	if !strings.Contains(metricsText(f.s), `gateway_semantic_cache_total{model="public",result="semantic_hit"} 1`) {
		t.Fatal("semantic hit not counted")
	}
}

func metricsText(s *Server) string {
	w := httptest.NewRecorder()
	s.metrics.ServeHTTP(w, nil)
	return w.Body.String()
}

func TestSemanticCacheNeverCrossesKeysOrConversations(t *testing.T) {
	f := semanticCacheFixture(t, semanticPolicy())
	call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function")))
	if other := call(f.s, "POST", "/v1/chat/completions", semOtherToken, chatBody(user("write a python function"))); other.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("another key received a cached answer: %v", other.Header())
	}
	history := chatBody(map[string]any{"role": "system", "content": "answer in French"}, user("write a python function"))
	if h := call(f.s, "POST", "/v1/chat/completions", testToken, history); h.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("a different conversation matched: %v", h.Header())
	}
	params, _ := json.Marshal(map[string]any{"model": "public", "temperature": 1.5, "messages": []any{user("write a python function")}})
	if p := call(f.s, "POST", "/v1/chat/completions", testToken, string(params)); p.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("different parameters matched: %v", p.Header())
	}
	if f.chats.Load() != 4 {
		t.Fatalf("chats = %d", f.chats.Load())
	}
}

func TestSemanticCacheTeamScopeSharesWithinTeam(t *testing.T) {
	p := semanticPolicy()
	p.Scope = "team"
	f := semanticCacheFixture(t, p)
	c := f.s.config.Load()
	if len(c.Keys) != 2 {
		t.Fatal("semantic cache fixture requires two keys")
	}
	c.Keys[0].Team, c.Keys[1].Team = "blue", "blue"
	c.Keys[0].OrganizationID, c.Keys[1].OrganizationID = "acme", "acme"
	call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function")))
	if other := call(f.s, "POST", "/v1/chat/completions", semOtherToken, chatBody(user("write a python function"))); other.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("team scope did not share: %v", other.Header())
	}
	c.Keys[1].OrganizationID = "beta"
	if other := call(f.s, "POST", "/v1/chat/completions", semOtherToken, chatBody(user("write a python function"))); other.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("another organization reused the team cache: %v", other.Header())
	}
	c.Keys[1].OrganizationID = "acme"
	c.Keys[1].Team = "red"
	if other := call(f.s, "POST", "/v1/chat/completions", semOtherToken, chatBody(user("write a python function"))); other.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("another team received the answer: %v", other.Header())
	}
}

func TestSemanticCacheReplaysAsStream(t *testing.T) {
	f := semanticCacheFixture(t, semanticPolicy())
	call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function")))
	body, _ := json.Marshal(map[string]any{"model": "public", "stream": true, "stream_options": map[string]bool{"include_usage": true}, "messages": []any{user("write a python function")}})
	w := call(f.s, "POST", "/v1/chat/completions", testToken, string(body))
	out := w.Body.String()
	if w.Header().Get("Content-Type") != "text/event-stream" || !strings.HasSuffix(out, "data: [DONE]\n\n") || strings.Count(out, "data: ") != 4 {
		t.Fatalf("stream replay: %v\n%s", w.Header(), out)
	}
	if !strings.Contains(out, `"object":"chat.completion.chunk"`) || !strings.Contains(out, `"finish_reason":"stop"`) || !strings.Contains(out, `"usage"`) || !strings.Contains(out, `write a python function`) {
		t.Fatalf("chunks: %s", out)
	}
	if f.chats.Load() != 1 {
		t.Fatal("stream hit reached the provider")
	}
}

func TestSemanticCacheClientControls(t *testing.T) {
	f := semanticCacheFixture(t, semanticPolicy())
	req := func(header, value, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		if header != "" {
			r.Header.Set(header, value)
		}
		w := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(w, r)
		return w
	}
	q := chatBody(user("write a python function"))
	req("Cache-Control", "no-store", q)
	if w := req("", "", q); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("no-store stored: %v", w.Header())
	}
	if w := req("Cache-Control", "no-cache", q); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("no-cache looked up: %v", w.Header())
	}
	if w := req("X-Gateway-Cache", "bypass", q); w.Header().Get("X-Gateway-Cache") != "" {
		t.Fatalf("bypass touched the cache: %v", w.Header())
	}
	withCache, _ := json.Marshal(map[string]any{"model": "public", "cache": map[string]bool{"no-cache": true}, "messages": []any{user("write a python function")}})
	if w := req("", "", string(withCache)); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("body no-cache ignored: %v", w.Header())
	}
	f.mu.Lock()
	_, leaked := f.last["cache"]
	f.mu.Unlock()
	if leaked {
		t.Fatal("the cache field reached the provider")
	}
	if w := req("", "", q); w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("stored answer not served: %v", w.Header())
	}
}

func TestSemanticCacheSkipsToolTurnsAndFallsBackToExact(t *testing.T) {
	f := semanticCacheFixture(t, semanticPolicy())
	tool := chatBody(user("weather?"), map[string]any{"role": "tool", "tool_call_id": "c1", "content": "sunny"})
	call(f.s, "POST", "/v1/chat/completions", testToken, tool)
	if w := call(f.s, "POST", "/v1/chat/completions", testToken, tool); w.Header().Get("X-Gateway-Cache") != "" || f.chats.Load() != 2 {
		t.Fatalf("a tool turn was cached: %v", w.Header())
	}
	// Without access to the embeddings alias the lookup stays exact.
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Keys[0].AllowedModels = []string{"public"} })
	call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function")))
	if w := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("fix this function"))); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("semantic match without embedding access: %v", w.Header())
	}
	if w := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function"))); w.Header().Get("X-Gateway-Cache-Kind") != "exact" {
		t.Fatalf("exact match lost: %v", w.Header())
	}
}

func TestSemanticCacheExactOnlyPolicyNeverEmbeds(t *testing.T) {
	f := semanticCacheFixture(t, config.SemanticCachePolicy{Enabled: true, TTL: "1m"})
	call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function")))
	call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("fix this function")))
	if w := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function"))); w.Header().Get("X-Gateway-Cache-Kind") != "exact" {
		t.Fatalf("exact hit: %v", w.Header())
	}
	if f.embeddings.Load() != 0 || f.chats.Load() != 2 {
		t.Fatalf("embeddings=%d chats=%d", f.embeddings.Load(), f.chats.Load())
	}
}

func TestSemanticCacheConfigValidation(t *testing.T) {
	base := func(p config.SemanticCachePolicy) error {
		c := &config.Config{Version: 1, Models: []config.Model{
			{ID: "chat", Targets: []config.Target{{Provider: "p", Model: "m"}}, SemanticCache: &p},
			{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "p", Model: "e"}}},
		}}
		return c.ValidateSemanticCache()
	}
	for name, p := range map[string]config.SemanticCachePolicy{
		"ttl too long":            {Enabled: true, TTL: "48h"},
		"threshold without model": {Enabled: true, TTL: "1m", Threshold: 0.9},
		"model without threshold": {Enabled: true, TTL: "1m", EmbeddingModel: "embed"},
		"chat as embedder":        {Enabled: true, TTL: "1m", EmbeddingModel: "chat", Threshold: 0.9},
		"bad scope":               {Enabled: true, TTL: "1m", Scope: "global"},
		"low threshold":           {Enabled: true, TTL: "1m", EmbeddingModel: "embed", Threshold: 0.3},
	} {
		if base(p) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := base(semanticPolicy()); err != nil {
		t.Fatal(err)
	}
}

func TestSemanticCacheSharedThroughPostgresAndSealed(t *testing.T) {
	f := &semanticFixture{}
	url := f.semanticUpstream(t) + "/v1"
	s, _, admin := ownershipFixture(t, url)
	csrf := cookieCSRF(admin)
	if csrf == "" {
		t.Fatal("admin session cookie did not contain a CSRF token")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL" })
	enableSemanticCache(t, s, semanticPolicy())
	if w := call(s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function"))); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("first: %v %s", w.Header(), w.Body)
	}
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var rows int
	var sealed []byte
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline) && rows == 0; time.Sleep(20 * time.Millisecond) {
		_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_semantic_cache`).Scan(&rows)
	}
	if rows != 1 {
		t.Fatalf("stored rows = %d", rows)
	}
	if err := conn.QueryRow(context.Background(), `SELECT sealed FROM gateway_semantic_cache`).Scan(&sealed); err != nil || strings.Contains(string(sealed), "python") || strings.Contains(string(sealed), "answer") {
		t.Fatalf("answer stored in clear: %v", err)
	}
	// A second replica on the same database and session secret serves it.
	replica := fixture(t, url)
	editLiveConfig(replica, func(cfg *liveConfig) { cfg.Admin = s.config.Load().Admin })
	replica.base.Admin = s.base.Admin
	enableSemanticCache(t, replica, semanticPolicy())
	replica.SetStore(s.store, 0)
	if w := call(replica, "POST", "/v1/chat/completions", testToken, chatBody(user("fix this function"))); w.Header().Get("X-Gateway-Cache-Kind") != "semantic" || !strings.Contains(w.Body.String(), "write a python function") {
		t.Fatalf("replica: %v %s", w.Header(), w.Body)
	}
	if w := call(replica, "POST", "/v1/chat/completions", testToken, chatBody(user("will it rain tomorrow"))); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("unrelated question matched in PostgreSQL: %v", w.Header())
	}
	// Another secret cannot open the row: a miss, never an error.
	t.Setenv("OTHER_SESSION_KEY", strings.Repeat("y", 40))
	stranger := fixture(t, url)
	stranger.base.Admin.SessionKeyEnv = "OTHER_SESSION_KEY"
	enableSemanticCache(t, stranger, semanticPolicy())
	stranger.SetStore(s.store, 0)
	if w := call(stranger, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function"))); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("stranger: %d %v", w.Code, w.Header())
	}
	status := adminProviderRequest(s, "GET", "/api/admin/semantic-cache", admin, "", "")
	if status.Code != 200 || !strings.Contains(status.Body.String(), `"backend":"postgres"`) || !strings.Contains(status.Body.String(), `"mode":"semantic"`) {
		t.Fatalf("status: %d %s", status.Code, status.Body)
	}
	purge := adminProviderRequest(s, "DELETE", "/api/admin/semantic-cache?model=public", admin, csrf, "")
	if purge.Code != 200 || !strings.Contains(purge.Body.String(), `"purged":`) {
		t.Fatalf("purge: %d %s", purge.Code, purge.Body)
	}
	if w := call(s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function"))); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("purged entry served: %v", w.Header())
	}
}

func TestSemanticCachePolicyThroughModelEditorPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	f := &semanticFixture{}
	url := f.semanticUpstream(t)
	s, cookie := adminFixture(t)
	s.base.Features["admin_model_editor"] = true
	s.base.Features["semantic_cache"] = true
	s.base.Providers[0].BaseURL = url + "/v1"
	t.Setenv("TEST_MODEL_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "TEST_MODEL_DATABASE_URL"
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := cookieCSRF(cookie)
	if csrf == "" {
		t.Fatal("admin session cookie did not contain a CSRF token")
	}
	put := func(model config.Model) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"version": s.version.Load(), "model": model})
		return adminProviderRequest(s, "PUT", "/api/admin/models/"+model.ID, cookie, csrf, string(body))
	}
	model := s.base.Models[0]
	model.SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1m", Threshold: 0.9}
	if got := put(model); got.Code < 400 {
		t.Fatalf("threshold without embedding model accepted: %d", got.Code)
	}
	model.SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1m", Scope: "team"}
	if got := put(model); got.Code != 200 {
		t.Fatalf("policy rejected: %d %s", got.Code, got.Body)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := adminProviderRequest(s, "GET", "/api/admin/config", cookie, "", "")
	if !strings.Contains(cfg.Body.String(), `"semantic_cache":{"enabled":true,"ttl":"1m","scope":"team"}`) {
		t.Fatalf("policy not in the console config: %s", cfg.Body)
	}
	call(s, "POST", "/v1/chat/completions", testToken, chatBody(user("hello there")))
	var hit *httptest.ResponseRecorder
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if hit = call(s, "POST", "/v1/chat/completions", testToken, chatBody(user("hello there"))); hit.Header().Get("X-Gateway-Cache") == "hit" {
			break
		}
	}
	if hit.Header().Get("X-Gateway-Cache-Kind") != "exact" {
		t.Fatalf("stored policy did not cache: %v", hit.Header())
	}
}

// The editor saves whole models; every editable field must come back in the
// console config, or the next save of another field erases it.
func TestAdminConfigReturnsEveryEditableModelField(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Models = append(c.Models, config.Model{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "a", Model: "e"}}},
		config.Model{ID: "auto", AutoRoute: &config.AutoRoute{EmbeddingModel: "embed", Default: "public", Routes: []config.AutoRouteRoute{{Name: "r", Target: "public", Utterances: []string{"x"}}}}})
	c.Models[0].RoutingStrategy = "cost"
	c.Models[0].ContextWindowFallback = "public"
	c.Models[0].ContentPolicyFallback = "public"
	c.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1m"}
	got := adminProviderRequest(s, "GET", "/api/admin/config", cookie, "", "").Body.String()
	for _, want := range []string{`"routing_strategy":"cost"`, `"context_window_fallback":"public"`, `"content_policy_fallback":"public"`, `"semantic_cache":{"enabled":true,"ttl":"1m"}`, `"auto_route":{"embedding_model":"embed"`} {
		if !strings.Contains(got, want) {
			t.Errorf("console config lacks %s", want)
		}
	}
}

func streamChat(s *Server, text string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]any{"model": "public", "stream": true, "stream_options": map[string]bool{"include_usage": true}, "messages": []any{user(text)}})
	return call(s, "POST", "/v1/chat/completions", testToken, string(body))
}

func TestSemanticCachePopulatedFromStreams(t *testing.T) {
	f := semanticCacheFixture(t, semanticPolicy())
	first := streamChat(f.s, "write a python function")
	if first.Header().Get("X-Gateway-Cache") != "miss" || !strings.Contains(first.Body.String(), "[DONE]") {
		t.Fatalf("stream miss: %v %s", first.Header(), first.Body)
	}
	hit := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("fix this function")))
	var answer struct {
		Choices []struct {
			Message      map[string]any `json:"message"`
			FinishReason string         `json:"finish_reason"`
		} `json:"choices"`
		Usage map[string]any `json:"usage"`
	}
	json.Unmarshal(hit.Body.Bytes(), &answer)
	if hit.Header().Get("X-Gateway-Cache-Kind") != "semantic" || len(answer.Choices) != 1 || answer.Choices[0].Message["content"] != `streamed answer "write a python function"` || answer.Choices[0].FinishReason != "stop" || answer.Usage["total_tokens"] != float64(7) {
		t.Fatalf("assembled answer: %v %s", hit.Header(), hit.Body)
	}
	if replay := streamChat(f.s, "write a python function"); replay.Header().Get("X-Gateway-Cache") != "hit" || !strings.Contains(replay.Body.String(), "streamed answer") {
		t.Fatalf("stream replay: %v", replay.Header())
	}
	if f.chats.Load() != 1 {
		t.Fatalf("chats = %d", f.chats.Load())
	}
}

func TestSemanticCacheStreamsWithToolCallsAndTruncation(t *testing.T) {
	f := semanticCacheFixture(t, config.SemanticCachePolicy{Enabled: true, TTL: "1m"})
	f.streamMode = "truncated"
	streamChat(f.s, "cut short")
	if w := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("cut short"))); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("a stream without [DONE] was stored: %v", w.Header())
	}
	f.streamMode = "tools"
	streamChat(f.s, "find paris")
	w := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("find paris")))
	if w.Header().Get("X-Gateway-Cache") != "hit" || !strings.Contains(w.Body.String(), `"tool_calls":[{"function":{"arguments":"{\"q\":\"paris\"}","name":"lookup"},"id":"call_1","type":"function"}]`) || !strings.Contains(w.Body.String(), `"finish_reason":"tool_calls"`) {
		t.Fatalf("tool call answer: %v %s", w.Header(), w.Body)
	}
}

func TestSemanticCacheStreamsSkipAliasesWithOutputGuardrails(t *testing.T) {
	f := semanticCacheFixture(t, config.SemanticCachePolicy{Enabled: true, TTL: "1m"})
	c := f.s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}}
	streamChat(f.s, "write a python function")
	if w := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function"))); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("an unmasked stream was stored: %v", w.Header())
	}
	// The JSON answer, masked by the guardrail, is stored.
	if w := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function"))); w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("masked JSON answer not stored: %v", w.Header())
	}
}

func TestStreamAssemblerRefusesWhatItCannotRebuild(t *testing.T) {
	for name, stream := range map[string]string{
		"refusal":    `data: {"choices":[{"index":0,"delta":{"refusal":"no"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n",
		"error":      `data: {"error":{"message":"x"}}` + "\n\ndata: [DONE]\n\n",
		"unfinished": `data: {"choices":[{"index":0,"delta":{"content":"a"}}]}` + "\n\ndata: [DONE]\n\n",
		"no done":    `data: {"choices":[{"index":0,"delta":{"content":"a"},"finish_reason":"stop"}]}` + "\n\n",
		"after done": `data: {"choices":[{"index":0,"delta":{"content":"a"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\ndata: {\"choices\":[]}\n\n",
	} {
		a := newStreamAssembler()
		a.Write([]byte(stream))
		if a.completion() != nil {
			t.Errorf("%s rebuilt", name)
		}
	}
	a := newStreamAssembler()
	// Chunks split mid-line must still be reassembled.
	whole := `data: {"id":"x","choices":[{"index":0,"delta":{"role":"assistant","content":"he"}}]}` + "\r\n\r\n" + `data: {"choices":[{"index":0,"delta":{"content":"llo"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
	for i := 0; i < len(whole); i += 7 {
		a.Write([]byte(whole[i:min(i+7, len(whole))]))
	}
	if got := string(a.completion()); !strings.Contains(got, `"content":"hello"`) {
		t.Fatalf("split stream: %s", got)
	}
}
