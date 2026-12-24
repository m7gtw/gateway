package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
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
)

// Cache-only requests (cache_only_requests): Cache-Control: only-if-cached
// on a request, or cache_only on its key, is answered from the chat answer
// cache or with 504 cache_miss_only_if_cached. The oracle of every case is
// the stand-in upstream's own request count: a cache-only request never
// adds to it.

const cacheOnlyHeader = "only-if-cached"

type cacheOnlyFixture struct {
	*semanticFixture
	conn *pgx.Conn
}

// newCacheOnlyFixture is the chat answer cache on PostgreSQL with two
// targets on the alias (a failover is one more way to reach a provider),
// the policy scoped to the team and both declared keys in one team, so one
// key can record what the other replays.
func newCacheOnlyFixture(t *testing.T, flag bool) *cacheOnlyFixture {
	t.Helper()
	db, url := isolatedPostgresStore(t)
	f := &semanticFixture{}
	upstream := f.semanticUpstream(t) + "/v1"
	f.s = fixture(t, upstream, upstream)
	f.s.SetStore(db, 0)
	enableSemanticCache(t, f.s, config.SemanticCachePolicy{Enabled: true, TTL: "1h", Scope: "team"})
	c := f.s.config.Load()
	t.Setenv("TEST_CACHE_ONLY_DATABASE_URL", url)
	c.Storage.DatabaseURLEnv = "TEST_CACHE_ONLY_DATABASE_URL"
	c.Keys[0].Team, c.Keys[1].Team = "ci", "ci"
	c.Features["usage_analytics"], c.Features["exact_chat_cache"], c.Features["cache_only_requests"] = true, true, flag
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return &cacheOnlyFixture{semanticFixture: f, conn: conn}
}

// record sends body as an ordinary request of the second key, which the
// provider answers, and waits for the answer to be stored: the write is
// off the request path. The writes an earlier request left in flight land
// before the count it starts from: one landing after it would pass for this
// answer's, and the replay that follows would miss.
func (f *cacheOnlyFixture) record(t *testing.T, body string, header ...string) {
	t.Helper()
	var before int
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := f.s.semanticWrites.wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.conn.QueryRow(ctx, `SELECT count(*) FROM gateway_semantic_cache`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if got := cacheState(t, f.semanticFixture, semOtherToken, body, header...); got != "miss" {
		t.Fatalf("recording request: X-Gateway-Cache %q", got)
	}
	waitUntil(t, "the recorded answer to be stored", 10*time.Second, func() bool {
		rows := before
		if err := f.conn.QueryRow(ctx, `SELECT count(*) FROM gateway_semantic_cache`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows != before
	})
}

// refused asserts the cache-only miss contract: 504, the gateway's error
// envelope with the distinct code, the alias in the message, the cache
// status header saying miss, and nothing of a stream.
func refused(t *testing.T, w *httptest.ResponseRecorder, alias string) {
	t.Helper()
	var body struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if w.Code != 504 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Code != "cache_miss_only_if_cached" || !strings.Contains(body.Error.Message, `"`+alias+`"`) {
		t.Fatalf("cache-only miss: %d %s", w.Code, w.Body)
	}
	if got := w.Header().Get("X-Gateway-Cache"); got != "miss" {
		t.Fatalf("X-Gateway-Cache %q on a cache-only miss", got)
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" || strings.Contains(w.Body.String(), "data:") {
		t.Fatalf("cache-only miss started a stream: %q %s", got, w.Body)
	}
}

func TestCacheOnlyRequestHitAndMissPostgres(t *testing.T) {
	f := newCacheOnlyFixture(t, true)
	question := chatBody(user("recorded question"))
	f.record(t, question)
	if got := f.chats.Load(); got != 1 {
		t.Fatalf("recording reached the provider %d times", got)
	}
	hit := callWith(f.s, testToken, question, "Cache-Control", cacheOnlyHeader)
	if hit.Code != 200 || hit.Header().Get("X-Gateway-Cache") != "hit" || !strings.Contains(hit.Body.String(), "recorded question") {
		t.Fatalf("cache-only hit: %d %v %s", hit.Code, hit.Header(), hit.Body)
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody(user("never recorded"))))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Cache-Control", cacheOnlyHeader)
	r.Header.Set("X-Request-Id", "cache-only-miss")
	miss := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(miss, r)
	refused(t, miss, "public")
	if got := f.chats.Load(); got != 1 {
		t.Fatalf("a cache-only request reached the provider: %d calls", got)
	}
	// Counted apart from an ordinary miss: the recording is the only miss.
	metrics := metricsText(f.s)
	if !strings.Contains(metrics, `gateway_semantic_cache_total{model="public",result="only_if_cached_miss"} 1`) || !strings.Contains(metrics, `gateway_semantic_cache_total{model="public",result="miss"} 1`) {
		t.Fatalf("cache-only miss metric:\n%s", metrics)
	}
	// The usage event of the miss names no provider and no tokens.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var status int
	var provider, code string
	var input *int64
	var err error
	waitUntil(t, "the usage event of the miss", 10*time.Second, func() bool {
		err = f.conn.QueryRow(ctx, `SELECT status,coalesce(provider,''),input_tokens,coalesce(error_code,'') FROM gateway_usage_events WHERE request_id='cache-only-miss'`).Scan(&status, &provider, &input, &code)
		return err != pgx.ErrNoRows
	})
	if err != nil || status != 504 || provider != "" || input != nil || code != "cache_miss_only_if_cached" {
		t.Fatalf("usage event of the miss: status=%d provider=%q input=%v code=%q err=%v", status, provider, input, code, err)
	}
}

func TestCacheOnlyRequestStreamsPostgres(t *testing.T) {
	f := newCacheOnlyFixture(t, true)
	stream := func(text string) string {
		return `{"model":"public","stream":true,"messages":[{"role":"user","content":"` + text + `"}]}`
	}
	// 504 before the first byte: no SSE header, no chunk.
	refused(t, callWith(f.s, testToken, stream("unrecorded stream"), "Cache-Control", cacheOnlyHeader), "public")
	f.record(t, chatBody(user("recorded stream")))
	replay := callWith(f.s, testToken, stream("recorded stream"), "Cache-Control", cacheOnlyHeader)
	if replay.Code != 200 || replay.Header().Get("Content-Type") != "text/event-stream" || replay.Header().Get("X-Gateway-Cache") != "hit" || !strings.Contains(replay.Body.String(), "recorded stream") || !strings.HasSuffix(strings.TrimSpace(replay.Body.String()), "data: [DONE]") {
		t.Fatalf("stream replay: %d %v %s", replay.Code, replay.Header(), replay.Body)
	}
	if got := f.chats.Load(); got != 1 {
		t.Fatalf("cache-only streams reached the provider: %d calls", got)
	}
}

// Every other way to an answer stays closed: the alias's second target,
// its retries, its semantic fallback alias, an alias without a cache
// policy and a route that has no answer cache at all.
func TestCacheOnlyRequestNeverReachesAProviderPostgres(t *testing.T) {
	f := newCacheOnlyFixture(t, true)
	c := f.s.config.Load()
	c.Features["semantic_fallbacks"], c.Features["inference_retries"] = true, true
	c.Models = append(c.Models, config.Model{ID: "backup", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "upstream-model"}}})
	c.Models[0].ContextWindowFallback, c.Models[0].ContentPolicyFallback = "backup", "backup"
	c.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 3, InitialBackoff: "10ms", MaxBackoff: "20ms"}
	for i := range c.Keys {
		c.Keys[i].AllowedModels = append(c.Keys[i].AllowedModels, "backup")
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	refused(t, callWith(f.s, testToken, chatBody(user("no answer anywhere")), "Cache-Control", cacheOnlyHeader), "public")
	// No cache policy on the alias: nothing can be replayed, so 504.
	refused(t, callWith(f.s, testToken, `{"model":"backup","messages":[{"role":"user","content":"no policy"}]}`, "Cache-Control", cacheOnlyHeader), "backup")
	// The policy switched off answers the same way.
	c.Models[0].SemanticCache.Enabled = false
	refused(t, callWith(f.s, testToken, chatBody(user("policy off")), "Cache-Control", cacheOnlyHeader), "public")
	// A route without an answer cache.
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"embed","input":"text"}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Cache-Control", cacheOnlyHeader)
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, r)
	refused(t, w, "embed")
	if chats, embeddings := f.chats.Load(), f.embeddings.Load(); chats != 0 || embeddings != 0 {
		t.Fatalf("cache-only requests reached the provider: %d chat and %d embedding calls", chats, embeddings)
	}
}

func TestCacheOnlyRequestDirectiveCombinationsPostgres(t *testing.T) {
	f := newCacheOnlyFixture(t, true)
	question := chatBody(user("combined directives"))
	f.record(t, question)
	// only-if-cached with no-cache: the gateway does not revalidate, so
	// there is nothing it may serve.
	refused(t, callWith(f.s, testToken, question, "Cache-Control", "only-if-cached, no-cache"), "public")
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(question))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Add("Cache-Control", "no-cache")
	r.Header.Add("Cache-Control", "Only-If-Cached")
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, r)
	refused(t, w, "public")
	// only-if-cached with no-store: a lookup and nothing else.
	if w := callWith(f.s, testToken, question, "Cache-Control", "only-if-cached, no-store"); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("only-if-cached, no-store: %d %v", w.Code, w.Header())
	}
	// An entry past the lifetime its request asked for is a miss.
	short := chatBody(user("short lived"))
	f.record(t, short, "X-Gateway-Cache-TTL", "60")
	if w := callWith(f.s, testToken, short, "Cache-Control", cacheOnlyHeader); w.Code != 200 {
		t.Fatalf("a live short-lived entry: %d %s", w.Code, w.Body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// The entry was stored with the 60 s the request asked for, not the
	// alias's hour; 61 s later it is expired.
	tag, err := f.conn.Exec(ctx, `UPDATE gateway_semantic_cache SET expires_at=expires_at-interval '61 seconds' WHERE expires_at<now()+interval '2 minutes'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("aging the short-lived entry: %v, %d rows", err, tag.RowsAffected())
	}
	refused(t, callWith(f.s, testToken, short, "Cache-Control", cacheOnlyHeader), "public")
	if got := f.chats.Load(); got != 2 {
		t.Fatalf("provider calls %d, want the two recordings only", got)
	}
}

// cache_only on a key: no header needed, and the client cannot weaken it.
func TestCacheOnlyKeyPolicyPostgres(t *testing.T) {
	f := newCacheOnlyFixture(t, true)
	f.s.config.Load().Keys[0].CacheOnly = true
	question := chatBody(user("key policy question"))
	refused(t, callWith(f.s, testToken, question), "public")
	f.record(t, question)
	if w := callWith(f.s, testToken, question); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("cache-only key hit: %d %v %s", w.Code, w.Header(), w.Body)
	}
	for _, header := range [][]string{{"Cache-Control", "no-cache"}, {"X-Gateway-Cache", "bypass"}} {
		refused(t, callWith(f.s, testToken, question, header...), "public")
	}
	refused(t, callWith(f.s, testToken, `{"model":"public","cache":{"no-cache":true},"messages":[{"role":"user","content":"key policy question"}]}`), "public")
	if got := f.chats.Load(); got != 1 {
		t.Fatalf("a cache-only key reached the provider: %d calls", got)
	}
}

// Without the flag neither the directive nor the key setting acts.
func TestCacheOnlyRequestsFlagOffPostgres(t *testing.T) {
	f := newCacheOnlyFixture(t, false)
	f.s.config.Load().Keys[0].CacheOnly = true
	w := callWith(f.s, testToken, chatBody(user("flag off")), "Cache-Control", cacheOnlyHeader)
	if w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" || f.chats.Load() != 1 {
		t.Fatalf("flag off: %d %q, %d provider calls", w.Code, w.Header().Get("X-Gateway-Cache"), f.chats.Load())
	}
	if strings.Contains(metricsText(f.s), "only_if_cached_miss") {
		t.Fatal("flag off counted a cache-only miss")
	}
}

// One organization's recording never answers another's cache-only request,
// nor another team's of the same organization.
func TestCacheOnlyRequestStaysInItsOrganizationAndTeamPostgres(t *testing.T) {
	f := newCacheOnlyFixture(t, true)
	c := f.s.config.Load()
	digest := sha256.Sum256([]byte("gw_cache_only_third_token_with_entropy"))
	c.Keys = append(c.Keys, config.Key{ID: "third", Principal: "third", Kind: "service_account", SHA256: fmt.Sprintf("%x", digest), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}, Team: "acme-other"})
	c.Keys[0].Team, c.Keys[1].Team = "globex-team", "acme-team"
	c.Organizations = []config.Organization{{ID: "acme", Name: "Acme", Teams: []string{"acme-team", "acme-other"}}, {ID: "globex", Name: "Globex", Teams: []string{"globex-team"}}}
	// Organizations need the console's settings to validate.
	t.Setenv("TEST_CACHE_ONLY_ADMIN_HASH", fmt.Sprintf("%x", sha256.Sum256([]byte("cache-only-admin"))))
	t.Setenv("TEST_CACHE_ONLY_SESSION_KEY", strings.Repeat("x", 40))
	c.Admin = config.Admin{TokenSHA256Env: "TEST_CACHE_ONLY_ADMIN_HASH", SessionKeyEnv: "TEST_CACHE_ONLY_SESSION_KEY", AllowInsecureHTTP: true}
	c.Features["organizations"], c.Features["team_management"], c.Features["ui"] = true, true, true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	question := chatBody(user("acme's recording"))
	f.record(t, question) // the second key: acme, acme-team
	refused(t, callWith(f.s, testToken, question, "Cache-Control", cacheOnlyHeader), "public")
	refused(t, callWith(f.s, "gw_cache_only_third_token_with_entropy", question, "Cache-Control", cacheOnlyHeader), "public")
	if w := callWith(f.s, semOtherToken, question, "Cache-Control", cacheOnlyHeader); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("the recording's own team: %d %v", w.Code, w.Header())
	}
	if got := f.chats.Load(); got != 1 {
		t.Fatalf("provider calls %d", got)
	}
}

// A managed key's cache_only: versioned and audited, read by the same query
// that authenticates the key, YAML keys read-only here, and a team
// administrator reaches only keys of the teams it administers.
func TestKeyCacheOnlyAPIWithPostgres(t *testing.T) {
	f := &semanticFixture{}
	s, db, admin := ownershipFixture(t, f.semanticUpstream(t)+"/v1")
	defer s.CloseIdleConnections()
	ctx := context.Background()
	digest := sha256.Sum256([]byte("declared-cache-only-key"))
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Features["semantic_cache"], cfg.Features["cache_only_requests"] = true, true
		cfg.Keys = append(s.config.Load().Keys, config.Key{ID: "declared", Principal: "declared", Kind: "service_account", SHA256: fmt.Sprintf("%x", digest), Team: "platform", CacheOnly: true})
	})
	csrf := strings.Split(admin, ".")[1]
	request := func(cookie, token, method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, cookie, token, body)
	}
	var view keyCacheOnlyView
	got := adminGet(s, "/api/v1/admin/keys/declared/cache-only", admin)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.Source != "yaml" || !view.CacheOnly || !view.Enabled {
		t.Fatal("declared key view", got.Code, got.Body.String())
	}
	if got := request(admin, csrf, "PUT", "/api/v1/admin/keys/declared/cache-only", `{"version":0,"cache_only":false}`); got.Code != 409 {
		t.Fatal("declared key became writable", got.Code)
	}
	teams := map[string]store.Team{}
	keys := map[string]store.ManagedKey{}
	secrets := map[string]string{}
	for _, name := range []string{"replay", "others"} {
		var team store.Team
		got := request(admin, csrf, "POST", "/api/v1/admin/teams", fmt.Sprintf(`{"name":"Cache %s"}`, name))
		if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &team) != nil {
			t.Fatal("team create", got.Code)
		}
		teams[name] = team
		var created struct {
			Key    store.ManagedKey `json:"key"`
			Secret string           `json:"secret"`
		}
		got = request(admin, csrf, "POST", "/api/v1/admin/keys", fmt.Sprintf(`{"alias":"%s key","kind":"virtual","principal":"app","team":%q,"allowed_models":["public"],"scopes":["route:chat"]}`, name, team.ID))
		if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &created) != nil {
			t.Fatal("key create", got.Code, got.Body.String())
		}
		keys[name], secrets[name] = created.Key, created.Secret
	}
	path := "/api/v1/admin/keys/" + keys["replay"].ID + "/cache-only"
	got = adminGet(s, path, admin)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.Source != "console" || view.CacheOnly || view.Version != 0 {
		t.Fatal("new key view", got.Code, got.Body.String())
	}
	// Off by default: the new key's request is the provider's.
	if w := callWith(s, secrets["replay"], chatBody(user("before the policy"))); w.Code != 200 || f.chats.Load() != 1 {
		t.Fatalf("key without the policy: %d %s, %d provider calls", w.Code, w.Body, f.chats.Load())
	}
	for _, body := range []string{`{"version":0}`, `{"version":0,"cache_only":"yes"}`, `{"version":0,"cache_only":null}`, `{"version":-1,"cache_only":true}`, `{"version":0,"cache_only":true,"extra":1}`} {
		if got := request(admin, csrf, "PUT", path, body); got.Code != 400 {
			t.Fatal("invalid body accepted", body, got.Code)
		}
	}
	if got := request(admin, "wrong", "PUT", path, `{"version":0,"cache_only":true}`); got.Code != 403 {
		t.Fatal("cache-only write bypassed CSRF", got.Code)
	}
	if got := request(admin, csrf, "PUT", path, `{"version":0,"cache_only":true}`); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || !view.CacheOnly || view.Version != 1 {
		t.Fatal("cache-only update", got.Code, got.Body.String())
	}
	if got := request(admin, csrf, "PUT", path, `{"version":0,"cache_only":false}`); got.Code != 409 {
		t.Fatal("stale version accepted", got.Code)
	}
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var audited int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='key.cache_only' AND target_id=$1 AND request_id<>''`, keys["replay"].ID).Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("audit rows %d (%v), want the one accepted write", audited, err)
	}
	keyDigest := sha256.Sum256([]byte(secrets["replay"]))
	for name, lookup := range map[string]func() (*config.Key, error){"bearer": func() (*config.Key, error) { return db.LookupManagedKey(ctx, keyDigest[:]) }, "jwt": func() (*config.Key, error) {
		return db.LookupJWTIdentity(ctx, strings.Repeat("a", 64), "subject", keys["replay"].ID)
	}} {
		if k, err := lookup(); err != nil || k == nil || !k.CacheOnly {
			t.Fatal(name, "lookup lost cache_only", err)
		}
	}
	otherDigest := sha256.Sum256([]byte(secrets["others"]))
	if k, err := db.LookupManagedKey(ctx, otherDigest[:]); err != nil || k == nil || k.CacheOnly {
		t.Fatal("another key took cache_only", err)
	}
	// The managed key is now cache-only on the request path, and its
	// client cannot opt out.
	refused(t, callWith(s, secrets["replay"], chatBody(user("after the policy"))), "public")
	refused(t, callWith(s, secrets["replay"], chatBody(user("after the policy")), "Cache-Control", "no-cache"), "public")
	if got := f.chats.Load(); got != 1 {
		t.Fatalf("a cache-only managed key reached the provider: %d calls", got)
	}
	var member struct {
		User   store.ConsoleUser `json:"user"`
		Secret string            `json:"secret"`
	}
	got = request(admin, csrf, "POST", "/api/v1/admin/users", fmt.Sprintf(`{"name":"Replay admin","role":"team_admin","team_ids":[%q]}`, teams["replay"].ID))
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &member) != nil {
		t.Fatal("team admin create", got.Code)
	}
	login := adminProviderRequest(s, "POST", "/api/v1/admin/login", "", "", fmt.Sprintf(`{"token":%q}`, member.Secret))
	if login.Code != 200 {
		t.Fatal("team admin login", login.Code)
	}
	cookie := login.Result().Cookies()[0].String()
	memberCSRF := strings.Split(cookie, ".")[2]
	if got := request(cookie, memberCSRF, "PUT", path, `{"version":1,"cache_only":false}`); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.CacheOnly || view.Version != 2 {
		t.Fatal("team admin update", got.Code, got.Body.String())
	}
	// Another team's key does not exist for it, and a YAML key of another
	// team neither.
	other := "/api/v1/admin/keys/" + keys["others"].ID + "/cache-only"
	if got := adminGet(s, other, cookie); got.Code != 404 {
		t.Fatal("foreign key visible", got.Code)
	}
	if got := request(cookie, memberCSRF, "PUT", other, `{"version":0,"cache_only":true}`); got.Code != 404 {
		t.Fatal("foreign key writable", got.Code)
	}
	if got := adminGet(s, "/api/v1/admin/keys/declared/cache-only", cookie); got.Code != 404 {
		t.Fatal("foreign declared key visible", got.Code)
	}
	if k, err := db.LookupManagedKey(ctx, otherDigest[:]); err != nil || k == nil || k.CacheOnly {
		t.Fatal("foreign key changed", err)
	}
	// A demoted administrator loses the writer at once.
	if _, err := db.UpdateConsoleUser(ctx, member.User.ID, "Demoted", "team_viewer", []string{teams["replay"].ID}, member.User.Version, "bootstrap_admin", "cache-only-demote"); err != nil {
		t.Fatal(err)
	}
	if got := request(cookie, memberCSRF, "PUT", path, `{"version":2,"cache_only":true}`); got.Code != 403 {
		t.Fatal("demoted team admin kept the writer", got.Code)
	}
}

// The routes served natively have no answer cache: a cache-only request
// there is admitted and refused, by the directive or by the key, and the
// same request without the mode is the provider's.
func TestCacheOnlyRequestNativeRoutes(t *testing.T) {
	for _, tc := range []struct {
		capability, protocol, flag, path, body, answer string
	}{
		{"messages", "anthropic", "anthropic_messages", "/v1/messages", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, `{"type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`},
		{"responses", "openai", "openai_responses", "/v1/responses", `{"model":"public","input":"hi","store":false}`, `{"id":"resp_1","object":"response","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`},
		{"generate_content", "gemini", "gemini_generate_content", "/v1beta/models/public:generateContent", `{"contents":[{"parts":[{"text":"hi"}]}]}`, `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}`},
	} {
		t.Run(tc.capability, func(t *testing.T) {
			var calls atomic.Int64
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.answer)
			}))
			defer upstream.Close()
			s := fixture(t, upstream.URL+"/v1")
			c := s.config.Load()
			c.Features[tc.flag], c.Features["semantic_cache"], c.Features[cacheOnlyFlag] = true, true, true
			c.Providers[0].Protocol = tc.protocol
			if tc.protocol == "anthropic" {
				c.Providers[0].APIVersion = "2023-06-01"
			}
			c.Models[0].Capabilities = []string{tc.capability}
			send := func(header ...string) *httptest.ResponseRecorder {
				r := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Authorization", "Bearer "+testToken)
				for i := 0; i+1 < len(header); i += 2 {
					r.Header.Set(header[i], header[i+1])
				}
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				return w
			}
			if w := send(); w.Code != 200 || calls.Load() != 1 {
				t.Fatalf("ordinary request: %d %s, %d provider calls", w.Code, w.Body, calls.Load())
			}
			if w := send("Cache-Control", cacheOnlyHeader); w.Code != 504 || w.Header().Get("X-Gateway-Cache") != "miss" {
				t.Fatalf("only-if-cached: %d %v %s", w.Code, w.Header(), w.Body)
			}
			c.Keys[0].CacheOnly = true
			if w := send("Cache-Control", "no-cache"); w.Code != 504 || w.Header().Get("X-Gateway-Cache") != "miss" {
				t.Fatalf("cache-only key: %d %v %s", w.Code, w.Header(), w.Body)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("cache-only requests reached the provider: %d calls", got)
			}
		})
	}
}

// A call the gateway makes on a cache-only request's behalf inherits the
// mode: the summary that context overflow asks a model for is not sent
// (TestContextOverflowSummarizesBilledToCaller shows it sent otherwise).
func TestCacheOnlyRequestHelperCallsInheritTheMode(t *testing.T) {
	lab := newOverflowLab(t, &config.ContextOverflowPolicy{SummarizeModel: "summ", SummaryMaxTokens: 64}, 250)
	c := lab.s.config.Load()
	c.Features["semantic_cache"], c.Features[cacheOnlyFlag] = true, true
	raw, _ := json.Marshal(map[string]any{"model": "public", "messages": fruitConversation(6)})
	w := callWith(lab.s, testToken, string(raw), "Cache-Control", cacheOnlyHeader)
	lab.mu.Lock()
	sent := len(lab.sent)
	lab.mu.Unlock()
	if w.Code == 200 || sent != 0 {
		t.Fatalf("cache-only request with a summary policy: %d %s, %d provider calls", w.Code, w.Body, sent)
	}
}

// Choosing a destination for an auto-routed alias embeds the question: on a
// cache-only request that call is refused inside the gateway, the request
// goes to the default route, and the router's index is not poisoned for the
// next ordinary request.
func TestCacheOnlyRequestAutoRouteCallsNoModel(t *testing.T) {
	s, embeddings, _ := autoRouteFixture(t)
	c := s.config.Load()
	c.Features["semantic_cache"], c.Features[cacheOnlyFlag] = true, true
	body, _ := json.Marshal(map[string]any{"model": "auto", "messages": []map[string]any{{"role": "user", "content": "Write a Python function that sorts"}}})
	w := callWith(s, testToken, string(body), "Cache-Control", cacheOnlyHeader)
	if w.Code != 504 || !strings.Contains(w.Body.String(), "cache_miss_only_if_cached") || embeddings.Load() != 0 {
		t.Fatalf("cache-only auto route: %d %s, %d embedding calls", w.Code, w.Body, embeddings.Load())
	}
	if got := autoChat(s, "Write a Python function that sorts"); got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != "code" {
		t.Fatalf("ordinary request after a cache-only one: %d %q %s", got.Code, got.Header().Get("X-Gateway-Auto-Route"), got.Body)
	}
}

// Admission is not skipped: the moderation guardrail checks a cache-only
// request and its RPM counts it, so the second one is refused by the rate
// limit, not by the cache.
func TestCacheOnlyRequestIsAdmittedLikeAnyOtherWithPostgres(t *testing.T) {
	key := config.RatePolicy{ID: "cache-only-rpm", Subject: "key", SubjectID: "test", RPM: 1}
	g := newModerationGuard(t, []string{"rate_limits", "semantic_cache", cacheOnlyFlag}, func(c *config.Config) {
		c.RatePolicies = []config.RatePolicy{key}
		c.Keys[0].CacheOnly = true
	})
	// The RPM window is the database clock's minute: the two requests prove
	// the limit only inside one window. When the minute turns between them,
	// the pair runs again in the new window (the fresh window is the limit's
	// documented behaviour, not a flake).
	minute := func() time.Time {
		now, err := g.db.DatabaseNow(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return now.UTC().Truncate(time.Minute)
	}
	for attempt := 0; ; attempt++ {
		start, moderations := minute(), g.moderations.Load()
		first := g.chat("cache-only-admitted")
		moderated, used := g.moderations.Load()-moderations, g.rpmUsed(t, key)
		second := g.chat("cache-only-limited")
		if minute() != start && attempt == 0 {
			continue
		}
		refused(t, first, "public")
		if moderated != 1 || g.chats.Load() != 0 || used != 1 {
			t.Fatalf("cache-only request: moderations=%d chats=%d rpm=%d", moderated, g.chats.Load(), used)
		}
		if second.Code != 429 || !strings.Contains(second.Body.String(), "rate_limit_exceeded") || g.chats.Load() != 0 {
			t.Fatalf("cache-only request over its rpm: %d %s", second.Code, second.Body)
		}
		break
	}
}

// The money path. A cache-only miss on a customer with a budget allowance
// is admitted, so it takes a reservation, and ends without a provider: the
// reservation is released and nothing is counted as spent. Once the
// allowance is exhausted, the allowance fallback moves the request to its
// cheaper alias, where it is cache-only too: no provider call, the
// original refusal, and still no spend.
func TestCacheOnlyRequestSpendsNothingOnTheMoneyPathPostgres(t *testing.T) {
	f := newCustomerFixture(t)
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["semantic_cache"], cfg.Features[cacheOnlyFlag] = true, true })
	if w := f.admin("PUT", "/trusted-keys/"+f.s.base.Keys[0].ID, `{}`); w.Code != 200 {
		t.Fatal("trust", w.Code, w.Body.String())
	}
	if w := f.admin("PUT", "/organizations/"+f.team+"/acme", `{"name":"Acme"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	member := "/organizations/" + f.team + "/acme/members/alice"
	if w := f.admin("PUT", member, `{"model_allowances":[{"model":"public","budget_usd":"1","budget_period":"day","fallback_model":"cheap"}]}`); w.Code != 200 {
		t.Fatal("member", w.Code, w.Body.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// money is what the ledger holds: reservations by state and the
	// units every counter counted.
	money := func() (released, open, settled int, used int64) {
		t.Helper()
		if err := f.conn.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state='released'),count(*) FILTER (WHERE state IN('reserved','unknown')),count(*) FILTER (WHERE state='settled') FROM gateway_quota_reservations`).Scan(&released, &open, &settled); err != nil {
			t.Fatal(err)
		}
		if err := f.conn.QueryRow(ctx, `SELECT coalesce(sum(used),0) FROM gateway_quota_counters WHERE dimension<>'tokens'`).Scan(&used); err != nil {
			t.Fatal(err)
		}
		return
	}
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":8}`
	replay := map[string]string{config.CustomerOrgHeader: "acme", config.CustomerMemberHeader: "alice", "Cache-Control": cacheOnlyHeader}
	refused(t, customerCall(f.s, testToken, request, replay), "public")
	var released, open, settled int
	var used int64
	waitUntil(t, "the allowance reservation to close", 10*time.Second, func() bool {
		released, open, settled, used = money()
		return open == 0
	})
	if released != 1 || open != 0 || settled != 0 || used != 0 || f.calls.Load() != 0 {
		t.Fatalf("cache-only miss within the allowance: reservations released=%d open=%d settled=%d, counted units=%d, provider calls=%d", released, open, settled, used, f.calls.Load())
	}
	// One ordinary request spends the allowance, which is then set to
	// exactly what was spent.
	paying := map[string]string{config.CustomerOrgHeader: "acme", config.CustomerMemberHeader: "alice"}
	if w := customerCall(f.s, testToken, request, paying); w.Code != 200 || f.calls.Load() != 1 {
		t.Fatal("ordinary request", w.Code, w.Body.String())
	}
	_, _, _, spent := money()
	if spent == 0 {
		t.Fatal("the ordinary request counted nothing")
	}
	if w := f.admin("PUT", member, `{"version":1,"model_allowances":[{"model":"public","budget_usd":"0.000003","budget_period":"day","fallback_model":"cheap"}]}`); w.Code != 200 {
		t.Fatal("member", w.Code, w.Body.String())
	}
	// Control: the exhausted allowance does fall back to a provider.
	if w := customerCall(f.s, testToken, request, paying); w.Code != 200 || w.Header().Get("X-Gateway-Fallback") != "allowance:cheap" || f.calls.Load() != 2 {
		t.Fatal("ordinary fallback", w.Code, w.Header(), w.Body.String())
	}
	_, _, _, before := money()
	w := customerCall(f.s, testToken, request, replay)
	if w.Code != 429 || w.Header().Get("X-Gateway-Fallback-Refused") != "allowance:"+cacheOnlyMissCode || w.Header().Get("X-Gateway-Fallback") != "" {
		t.Fatalf("cache-only request through the allowance fallback: %d %v %s", w.Code, w.Header(), w.Body)
	}
	var after int64
	waitUntil(t, "the fallback's reservation to close", 10*time.Second, func() bool {
		_, open, _, after = money()
		return open == 0
	})
	if f.calls.Load() != 2 || open != 0 || after != before {
		t.Fatalf("cache-only fallback: provider calls=%d open reservations=%d counted units %d, were %d", f.calls.Load(), open, after, before)
	}
}

// The classifier of an auto route is a model call, so a cache-only request
// does not make it; those refusals say nothing about the classifier's
// provider and must not open its breaker for everyone else.
func TestCacheOnlyRequestsLeaveTheClassifierBreakerClosed(t *testing.T) {
	s, up := classifierFixture(t)
	c := s.config.Load()
	c.Features["semantic_cache"], c.Features[cacheOnlyFlag] = true, true
	body, _ := json.Marshal(map[string]any{"model": "auto", "messages": []map[string]any{{"role": "user", "content": "hi"}}})
	for i := range 8 {
		if w := callWith(s, testToken, string(body), "Cache-Control", cacheOnlyHeader); w.Code != 504 || !strings.Contains(w.Body.String(), cacheOnlyMissCode) {
			t.Fatalf("cache-only request %d: %d %s", i, w.Code, w.Body)
		}
	}
	if got := up.calls.Load(); got != 0 {
		t.Fatalf("cache-only requests called the classifier %d times", got)
	}
	// The next ordinary request is classified by the model, as before.
	if got := autoChat(s, "hi"); got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != "complex" || up.calls.Load() != 1 {
		t.Fatalf("ordinary request after cache-only ones: %d route %q, %d classifier calls", got.Code, got.Header().Get("X-Gateway-Auto-Route"), up.calls.Load())
	}
}
