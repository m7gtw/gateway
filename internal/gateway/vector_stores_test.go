package gateway

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
)

// fakeEmbeddings hashes words into a bag-of-words vector, so texts that share
// words are close and search ranking is checkable. dims can change mid-test
// to simulate an alias retargeted to another embedding model.
var tiny atomic.Bool

func lastDocID(t *testing.T, w *httptest.ResponseRecorder) string {
	var page struct {
		Data []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"data"`
	}
	json.Unmarshal(w.Body.Bytes(), &page)
	for _, d := range page.Data {
		if d.Title == "Tiny" {
			return d.ID
		}
	}
	t.Fatal("tiny document missing", w.Body.String())
	return ""
}

func fakeEmbeddings(t *testing.T, calls, dims *atomic.Int32) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var in struct {
			Input []string `json:"input"`
		}
		if r.URL.Path != "/embeddings" || json.NewDecoder(r.Body).Decode(&in) != nil {
			w.WriteHeader(400)
			return
		}
		data := []map[string]any{}
		for i, text := range in.Input {
			v := make([]float64, dims.Load())
			for _, word := range strings.Fields(strings.ToLower(text)) {
				h := fnv.New32a()
				h.Write([]byte(strings.Trim(word, ".,?!")))
				v[int(h.Sum32())%len(v)]++
			}
			if tiny.Load() {
				// Unit-scale components plus ones whose products underflow float4.
				for j := range v {
					if v[j] == 0 {
						v[j] = 1e-30
					}
				}
			}
			data = append(data, map[string]any{"index": i, "embedding": v})
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data, "usage": map[string]int{"prompt_tokens": 7, "total_tokens": 7}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestVectorStoresPostgres(t *testing.T) {
	var calls, dims atomic.Int32
	dims.Store(64)
	embed := fakeEmbeddings(t, &calls, &dims)
	s, db, admin := ownershipFixture(t, embed.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Models = append(c.Models, config.Model{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "a", Model: "bow-64"}}})
	addTestTextPrices(c, "a", "bow-64")
	key := func(teamID string, models, scopes string) string {
		w := write("POST", "/api/admin/keys", `{"alias":"k`+corekit.RandomHex(4)+`","kind":"service_account","principal":"svc","team":"`+teamID+`","allowed_models":`+models+`,"scopes":`+scopes+`}`)
		var k struct{ Secret string }
		json.Unmarshal(w.Body.Bytes(), &k)
		if k.Secret == "" {
			t.Fatal("key", w.Code, w.Body.String())
		}
		return k.Secret
	}
	var docs, other store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Docs"}`).Body.Bytes(), &docs)
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Other"}`).Body.Bytes(), &other)
	rw := `["vector_store:read","vector_store:write","route:embeddings"]`
	docsKey := key(docs.ID, `["embed"]`, rw)
	otherKey := key(other.ID, `["embed"]`, rw)
	readOnly := key(docs.ID, `["embed"]`, `["vector_store:read","route:embeddings"]`)
	noEmbedModel := key(docs.ID, `["public"]`, rw)
	req := func(secret, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if got := req(docsKey, "GET", "/v1/vector_stores", ""); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["vector_stores"] = true })
	editLiveConfig(s, func(c *config.Config) {
		c.Keys[0].Team = ""
		c.Keys[0].Scopes = append(c.Keys[0].Scopes, "vector_store:read")
	})
	if got := req(testToken, "GET", "/v1/vector_stores", ""); got.Code != 403 || !strings.Contains(got.Body.String(), "team_required") {
		t.Fatal("key without team reached stores", got.Code, got.Body.String())
	}
	if got := req(readOnly, "POST", "/v1/vector_stores", `{"name":"x","embedding_model":"embed"}`); got.Code != 403 {
		t.Fatal("read scope created a store", got.Code)
	}
	if got := req(docsKey, "POST", "/v1/vector_stores", `{"name":"x","embedding_model":"public"}`); got.Code != 400 {
		t.Fatal("chat model accepted as embedding model", got.Code)
	}
	if got := req(noEmbedModel, "POST", "/v1/vector_stores", `{"name":"x","embedding_model":"embed"}`); got.Code != 403 {
		t.Fatal("store with a model the key cannot use", got.Code)
	}
	if got := req(docsKey, "POST", "/v1/vector_stores", `{"name":"x","embedding_model":"embed","file_ids":["f"]}`); got.Code != 400 || !strings.Contains(got.Body.String(), "file_ids") {
		t.Fatal("unsupported field silently ignored", got.Code, got.Body.String())
	}
	created := req(docsKey, "POST", "/v1/vector_stores", `{"name":"Runbooks","embedding_model":"embed"}`)
	var vs struct {
		ID     string `json:"id"`
		Object string `json:"object"`
	}
	json.Unmarshal(created.Body.Bytes(), &vs)
	if created.Code != 200 || vs.Object != "vector_store" || len(vs.ID) != 35 || !strings.HasPrefix(vs.ID, "vs_") {
		t.Fatal(created.Code, created.Body.String())
	}
	base := "/v1/vector_stores/" + vs.ID
	add := func(secret, title, text string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"title": title, "text": text, "attributes": map[string]any{"kind": "runbook"}})
		return req(secret, "POST", base+"/documents", string(body))
	}
	pods := strings.Repeat("Kubernetes schedules pods on nodes with free cpu and memory. ", 40)
	if got := add(docsKey, "Scheduling", pods); got.Code != 200 || !strings.Contains(got.Body.String(), `"chunk_count":`) {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := add(docsKey, "Bread", "Knead the dough, let the bread rise for an hour, then bake it."); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	search := func(secret, body string) *httptest.ResponseRecorder {
		return req(secret, "POST", base+"/search", body)
	}
	type page struct {
		Object string `json:"object"`
		Data   []struct {
			FileID   string  `json:"file_id"`
			Filename string  `json:"filename"`
			Score    float64 `json:"score"`
			Content  []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"data"`
	}
	var p page
	got := search(docsKey, `{"query":"how does kubernetes schedule pods","max_num_results":3}`)
	json.Unmarshal(got.Body.Bytes(), &p)
	if got.Code != 200 || p.Object != "vector_store.search_results.page" || len(p.Data) == 0 || p.Data[0].Filename != "Scheduling" || len(p.Data) > 3 {
		t.Fatal("ranking", got.Code, got.Body.String())
	}
	got = search(docsKey, `{"query":"bake bread dough","max_num_results":1}`)
	json.Unmarshal(got.Body.Bytes(), &p)
	if len(p.Data) != 1 || p.Data[0].Filename != "Bread" {
		t.Fatal("bread ranking", got.Body.String())
	}
	got = search(docsKey, `{"query":"bake bread dough","ranking_options":{"score_threshold":0.99}}`)
	json.Unmarshal(got.Body.Bytes(), &p)
	if len(p.Data) != 0 {
		t.Fatal("threshold ignored", got.Body.String())
	}
	for body, why := range map[string]string{
		`{"query":"x","filters":{"type":"eq","key":"kind","value":"a"}}`: "filters",
		`{"query":"x","rewrite_query":true}`:                             "rewrite",
		`{"query":"x","max_num_results":21}`:                             "too many results",
		`{"query":"` + strings.Repeat("a", 2001) + `"}`:                  "long query",
	} {
		if got := search(docsKey, body); got.Code != 400 && got.Code != 422 {
			t.Fatalf("%s accepted: %d", why, got.Code)
		}
	}

	// Real models emit components below float4 range when multiplied
	// (all-MiniLM did in the lab); the ranking must not fail on them.
	tiny.Store(true)
	if g := add(docsKey, "Tiny", "kubernetes tiny components"); g.Code != 200 {
		t.Fatal("tiny components on ingest", g.Code, g.Body.String())
	}
	if g := search(docsKey, `{"query":"kubernetes tiny"}`); g.Code != 200 {
		t.Fatal("tiny components on search", g.Code, g.Body.String())
	}
	tiny.Store(false)
	req(docsKey, "DELETE", base+"/documents/"+lastDocID(t, req(docsKey, "GET", base+"/documents", "")), "")

	// The embeddings ran as the caller: they are in the ledger under its key.
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var team string
	deadline := time.Now().Add(3 * time.Second)
	for team == "" && time.Now().Before(deadline) {
		_ = conn.QueryRow(context.Background(), `SELECT team FROM gateway_usage_events WHERE operation='embeddings' AND model='embed' ORDER BY id DESC LIMIT 1`).Scan(&team)
		time.Sleep(50 * time.Millisecond)
	}
	if team != docs.ID {
		t.Fatal("embedding not attributed to the caller's team", team)
	}

	// Another team: the store does not exist for it, by any route.
	notFound := req(otherKey, "POST", "/v1/vector_stores/vs_00000000000000000000000000000000/search", `{"query":"pods"}`)
	for name, got := range map[string]*httptest.ResponseRecorder{
		"get":    req(otherKey, "GET", base, ""),
		"search": search(otherKey, `{"query":"kubernetes pods"}`),
		"docs":   req(otherKey, "GET", base+"/documents", ""),
		"add":    add(otherKey, "Evil", "inject"),
		"delete": req(otherKey, "DELETE", base, ""),
	} {
		if got.Code != 404 || got.Body.String() != notFound.Body.String() {
			t.Fatalf("other team %s: %d %s", name, got.Code, got.Body.String())
		}
	}
	if got := req(otherKey, "GET", "/v1/vector_stores", ""); strings.Contains(got.Body.String(), vs.ID) {
		t.Fatal("listed to another team")
	}

	// Console sharing: read-only for the other team.
	var stores struct {
		Stores []store.VectorStore `json:"stores"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/vector-stores", admin).Body.Bytes(), &stores)
	if len(stores.Stores) != 1 {
		t.Fatal("console list", stores)
	}
	version := stores.Stores[0].Version
	for body, why := range map[string]string{
		`{"shared_with":["` + docs.ID + `"],"version":0}`: "owner",
		`{"shared_with":["team_typo"],"version":0}`:       "unknown team",
	} {
		if got := write("PUT", "/api/v1/admin/vector-stores/"+vs.ID+"/sharing", body); got.Code != 400 {
			t.Fatalf("shared with %s: %d", why, got.Code)
		}
	}
	if got := write("PUT", "/api/v1/admin/vector-stores/"+vs.ID+"/sharing", `{"shared_with":["`+other.ID+`"],"version":`+jsonInt(version)+`}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	got = search(otherKey, `{"query":"kubernetes pods"}`)
	json.Unmarshal(got.Body.Bytes(), &p)
	if got.Code != 200 || len(p.Data) == 0 {
		t.Fatal("share not effective", got.Code, got.Body.String())
	}
	if g := req(otherKey, "GET", base, ""); strings.Contains(g.Body.String(), "shared_with") || !strings.Contains(g.Body.String(), `"access":"shared"`) {
		t.Fatal("shared reader sees the sharing list", g.Body.String())
	}
	spent := calls.Load()
	if g := add(otherKey, "Evil", "inject"); g.Code != 404 || calls.Load() != spent {
		t.Fatal("shared reader wrote or spent embeddings", g.Code)
	}
	if g := req(otherKey, "DELETE", base, ""); g.Code != 404 {
		t.Fatal("shared reader deleted", g.Code)
	}

	// Limits are checked before spending embeddings.
	editLiveConfig(s, func(c *config.Config) { c.VectorStores.MaxDocuments = 2 })
	before := calls.Load()
	if g := add(docsKey, "Third", "one more"); g.Code != 409 || !strings.Contains(g.Body.String(), "vector_store_limit") {
		t.Fatal("document limit", g.Code, g.Body.String())
	}
	if calls.Load() != before {
		t.Fatal("embedding spent on a refused document")
	}
	editLiveConfig(s, func(c *config.Config) { c.VectorStores.MaxDocuments = 0 })

	// A retargeted alias with another dimension is refused, never mixed.
	dims.Store(32)
	if g := add(docsKey, "Other space", "kubernetes"); g.Code != 409 || !strings.Contains(g.Body.String(), "embedding_dimension_mismatch") {
		t.Fatal("dimension", g.Code, g.Body.String())
	}
	if g := search(docsKey, `{"query":"kubernetes"}`); g.Code != 409 {
		t.Fatal("search across dimensions", g.Code)
	}
	dims.Store(64)

	// A refusal of the inner embeddings call reaches the caller as is.
	editLiveConfig(s, func(c *config.Config) { c.Models[len(c.Models)-1].Disabled = true })
	if g := search(docsKey, `{"query":"kubernetes"}`); g.Code != 404 || !strings.Contains(g.Body.String(), "model_not_found") {
		t.Fatal("inner refusal", g.Code, g.Body.String())
	}
	editLiveConfig(s, func(c *config.Config) { c.Models[len(c.Models)-1].Disabled = false })

	// Team roles: a team viewer of the other team sees only what is shared.
	_, otherViewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", other.ID)
	if g := adminGet(s, "/api/v1/admin/vector-stores", otherViewer); !strings.Contains(g.Body.String(), vs.ID) {
		t.Fatal("shared store hidden from the shared team", g.Body.String())
	}
	_, docsAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", other.ID)
	if g := adminProviderRequest(s, "DELETE", "/api/v1/admin/vector-stores/"+vs.ID, docsAdmin, strings.Split(docsAdmin, ".")[2], `{"version":1}`); g.Code != 404 {
		t.Fatal("team admin of a reader deleted the store", g.Code)
	}

	// YAML-declared stores are read-only through every API.
	editLiveConfig(s, func(c *config.Config) {
		c.VectorStores.Stores = []config.DeclaredVectorStore{{ID: "vs-handbook", Name: "Handbook", Team: docs.ID, EmbeddingModel: "embed"}}
	})
	// The published configuration: the edit above replaced it.
	if err := db.EnsureDeclaredVectorStores(context.Background(), s.config.Load().VectorStores.Stores); err != nil {
		t.Fatal(err)
	}
	if g := req(docsKey, "DELETE", "/v1/vector_stores/vs-handbook", ""); g.Code != 409 || !strings.Contains(g.Body.String(), "vector_store_declared") {
		t.Fatal("declared store deleted", g.Code, g.Body.String())
	}
	if g := req(docsKey, "POST", "/v1/vector_stores/vs-handbook/documents", `{"title":"t","text":"declared stores still take documents"}`); g.Code != 200 {
		t.Fatal("ingest into declared store", g.Code, g.Body.String())
	}
	if err := db.EnsureDeclaredVectorStores(context.Background(), []config.DeclaredVectorStore{{ID: "vs-handbook", Name: "Handbook", Team: docs.ID, EmbeddingModel: "public"}}); err == nil {
		t.Fatal("embedding model changed under existing vectors")
	}

	// Deleting the store removes its chunks.
	if g := req(docsKey, "DELETE", base, ""); g.Code != 200 {
		t.Fatal(g.Code, g.Body.String())
	}
	var chunks int
	conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_vector_chunks WHERE store_id=$1`, vs.ID).Scan(&chunks)
	if chunks != 0 {
		t.Fatal("chunks left behind", chunks)
	}
	if g := search(docsKey, `{"query":"pods"}`); g.Code != 404 {
		t.Fatal("deleted store searchable", g.Code)
	}

	// The per-team store ceiling holds.
	editLiveConfig(s, func(c *config.Config) { c.VectorStores.MaxStoresPerTeam = 2 })
	req(docsKey, "POST", "/v1/vector_stores", `{"name":"A","embedding_model":"embed"}`)
	if g := req(docsKey, "POST", "/v1/vector_stores", `{"name":"B","embedding_model":"embed"}`); g.Code != 409 {
		t.Fatal("store ceiling", g.Code, g.Body.String())
	}
}

func TestChunkTextBoundaries(t *testing.T) {
	text := strings.Repeat("alpha beta gamma. ", 200)
	chunks := chunkText(text, 200, 30)
	if len(chunks) < 10 {
		t.Fatal(len(chunks))
	}
	for _, c := range chunks {
		if len([]rune(c)) > 200 || strings.HasPrefix(c, "eta") || strings.HasSuffix(c, "gam") {
			t.Fatalf("bad chunk %q", c)
		}
	}
	if got := chunkText("short", 200, 30); len(got) != 1 || got[0] != "short" {
		t.Fatal(got)
	}
	if got := chunkText(strings.Repeat("x", 450), 200, 30); len(got) != 3 {
		t.Fatal("unbroken text", len(got))
	}
}

// TestVectorStoreStepsFollowARaisedAdmissionBoundPostgres: with
// storage.database.admission_timeout raised for a far or busy database, a
// vector store API step held longer than its own 3 s budget but within
// the admission bound is answered, like the admission steps before it;
// the fixed 3 s refused it with 503 while the database was still
// answering. A step held past the admission bound still fails closed.
func TestVectorStoreStepsFollowARaisedAdmissionBoundPostgres(t *testing.T) {
	var calls, dims atomic.Int32
	dims.Store(64)
	embed := fakeEmbeddings(t, &calls, &dims)
	s, _, admin := ownershipFixture(t, embed.URL)
	csrf := strings.Split(admin, ".")[1]
	var docs store.Team
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Docs"}`).Body.Bytes(), &docs)
	created := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"vs","kind":"service_account","principal":"svc","team":"`+docs.ID+`","allowed_models":["public"],"scopes":["vector_store:read"]}`)
	var k struct{ Secret string }
	if json.Unmarshal(created.Body.Bytes(), &k); k.Secret == "" {
		t.Fatal("key", created.Code, created.Body.String())
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["vector_stores"] = true })
	list := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/v1/vector_stores", nil)
		r.Header.Set("Authorization", "Bearer "+k.Secret)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if got := list(); got.Code != 200 {
		t.Fatal("before the stall", got.Code, got.Body.String())
	}
	url := os.Getenv("TEST_OWNERSHIP_DATABASE_URL")
	s.databaseBounds.admission.Store(int64(8 * time.Second))
	release := lockTables(t, url, "gateway_vector_stores")
	time.AfterFunc(4*time.Second, release)
	started := time.Now()
	if got := list(); got.Code != 200 || time.Since(started) < 3500*time.Millisecond {
		t.Fatalf("a step within the raised admission bound = %d after %v: %s", got.Code, time.Since(started), got.Body.String())
	}
	s.databaseBounds.admission.Store(int64(250 * time.Millisecond))
	release = lockTables(t, url, "gateway_vector_stores")
	started = time.Now()
	got := list()
	release()
	if got.Code != 503 || time.Since(started) > 8*time.Second {
		t.Fatalf("a step past its bound = %d after %v, want a bounded 503", got.Code, time.Since(started))
	}
}
