package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testservices"

	"github.com/jackc/pgx/v5"
)

// Cache groups (cache_groups): X-Gateway-Cache-Group on a request, the body
// field cache.group, or cache_group on its key, keeps the request's answers
// in a group of their own. The oracles are the stand-in upstream's request
// count (a hit never adds to it), the cache status headers of the answer
// and the rows PostgreSQL holds.

const groupHeader = "X-Gateway-Cache-Group"

// newCacheGroupFixture is the cache-only fixture (the chat answer cache on
// PostgreSQL, the policy scoped to the team, both declared keys in the team
// "ci") with cache_groups set to flag.
func newCacheGroupFixture(t *testing.T, flag bool) *cacheOnlyFixture {
	t.Helper()
	f := newCacheOnlyFixture(t, true)
	c := f.s.config.Load()
	c.Features["cache_groups"] = flag
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return f
}

// hitIn asserts a replay from the cache that names the group it ran in
// ("" for none).
func hitIn(t *testing.T, w *httptest.ResponseRecorder, group string) {
	t.Helper()
	if w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "hit" || w.Header().Get(groupHeader) != group {
		t.Fatalf("want a hit in group %q: %d cache=%q group=%q %s", group, w.Code, w.Header().Get("X-Gateway-Cache"), w.Header().Get(groupHeader), w.Body)
	}
}

// refusedWith asserts a refusal by status and problem code.
func refusedWith(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if w.Code != status || problemCode(w) != code {
		t.Fatalf("want %d %s: %d %s", status, code, w.Code, w.Body)
	}
}

func (f *cacheOnlyFixture) groupRows(t *testing.T) (grouped, plain int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := f.conn.QueryRow(ctx, `SELECT count(*) FILTER (WHERE cache_group IS NOT NULL),count(*) FILTER (WHERE cache_group IS NULL) FROM gateway_semantic_cache`).Scan(&grouped, &plain); err != nil {
		t.Fatal(err)
	}
	return
}

func TestCacheGroupIsolatesReadsAndWritesPostgres(t *testing.T) {
	f := newCacheGroupFixture(t, true)
	question := chatBody(user("grouped question"))
	f.record(t, question, groupHeader, "suite-a")
	hitIn(t, callWith(f.s, testToken, question, groupHeader, "suite-a"), "suite-a")
	// The default space never reads a group, and another group neither:
	// each is a miss the provider answers, and stores in its own space.
	f.record(t, question)
	f.record(t, question, groupHeader, "suite-b")
	if got := f.chats.Load(); got != 3 {
		t.Fatalf("provider calls %d, want one recording per space", got)
	}
	hitIn(t, callWith(f.s, testToken, question), "")
	hitIn(t, callWith(f.s, testToken, question, groupHeader, "suite-b"), "suite-b")
	// A group never falls back to the default space on a miss.
	plain := chatBody(user("default space only"))
	f.record(t, plain)
	refused(t, callWith(f.s, testToken, plain, groupHeader, "suite-a", "Cache-Control", cacheOnlyHeader), "public")
	if got := cacheState(t, f.semanticFixture, testToken, plain, groupHeader, "suite-a", "Cache-Control", "no-store"); got != "miss" {
		t.Fatalf("a group read the default space: X-Gateway-Cache %q", got)
	}
	// The body field names the group as the header does, and never reaches
	// the provider.
	hitIn(t, callWith(f.s, testToken, `{"model":"public","cache":{"group":"suite-a"},"messages":[{"role":"user","content":"grouped question"}]}`), "suite-a")
	f.record(t, `{"model":"public","cache":{"group":"suite-c"},"messages":[{"role":"user","content":"grouped question"}]}`)
	f.mu.Lock()
	_, forwarded := f.last["cache"]
	f.mu.Unlock()
	if forwarded {
		t.Fatal("the body's cache object reached the provider")
	}
	hitIn(t, callWith(f.s, testToken, question, groupHeader, "suite-c"), "suite-c")
	// Stored state: three grouped answers and two in the default space, and
	// no row holds a group's name.
	if grouped, plain := f.groupRows(t); grouped != 3 || plain != 2 {
		t.Fatalf("rows: %d grouped, %d in the default space", grouped, plain)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var named, tagLength int
	if err := f.conn.QueryRow(ctx, `SELECT count(*) FILTER (WHERE position('suite-'::bytea in cache_group)>0 OR position('suite-'::bytea in bucket)>0),min(length(cache_group)) FROM gateway_semantic_cache WHERE cache_group IS NOT NULL`).Scan(&named, &tagLength); err != nil || named != 0 || tagLength != 32 {
		t.Fatalf("stored group tags: %d rows name a group, shortest tag %d bytes (%v)", named, tagLength, err)
	}
}

func TestCacheGroupStreamsPostgres(t *testing.T) {
	f := newCacheGroupFixture(t, true)
	stream := func(text string) string {
		return `{"model":"public","stream":true,"messages":[{"role":"user","content":"` + text + `"}]}`
	}
	f.record(t, chatBody(user("grouped stream")), groupHeader, "suite-a")
	replay := callWith(f.s, testToken, stream("grouped stream"), groupHeader, "suite-a")
	if replay.Code != 200 || replay.Header().Get("Content-Type") != "text/event-stream" || replay.Header().Get("X-Gateway-Cache") != "hit" || replay.Header().Get(groupHeader) != "suite-a" || !strings.HasSuffix(strings.TrimSpace(replay.Body.String()), "data: [DONE]") {
		t.Fatalf("stream replay in the group: %d %v %s", replay.Code, replay.Header(), replay.Body)
	}
	// The same stream in another group, or in none, has nothing to replay.
	for _, header := range [][]string{{groupHeader, "suite-b", "Cache-Control", cacheOnlyHeader}, {"Cache-Control", cacheOnlyHeader}} {
		refused(t, callWith(f.s, testToken, stream("grouped stream"), header...), "public")
	}
	// An answer the provider streamed is stored in the request's group too.
	grouped, _ := f.groupRows(t)
	if w := callWith(f.s, semOtherToken, stream("streamed recording"), groupHeader, "suite-s"); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" || w.Header().Get(groupHeader) != "suite-s" {
		t.Fatalf("streamed recording: %d %v", w.Code, w.Header())
	}
	waitUntil(t, "the streamed answer to be stored in its group", 10*time.Second, func() bool {
		now, _ := f.groupRows(t)
		return now == grouped+1
	})
	hitIn(t, callWith(f.s, testToken, stream("streamed recording"), groupHeader, "suite-s"), "suite-s")
	refused(t, callWith(f.s, testToken, stream("streamed recording"), "Cache-Control", cacheOnlyHeader), "public")
	if got := f.chats.Load(); got != 2 {
		t.Fatalf("provider calls %d, want the two recordings", got)
	}
}

func TestCacheGroupNameRulePostgres(t *testing.T) {
	f := newCacheGroupFixture(t, true)
	question := chatBody(user("name rule"))
	for _, name := range []string{strings.Repeat("a", 101), "two words", "suite:a", "suite\\a", "süite", "suite?", "a,b"} {
		refusedWith(t, callWith(f.s, testToken, question, groupHeader, name), 400, "invalid_cache_group")
	}
	// A repeated header names no single group.
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(question))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Add(groupHeader, "suite-a")
	r.Header.Add(groupHeader, "suite-b")
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, r)
	refusedWith(t, w, 400, "invalid_cache_group")
	for _, body := range []string{`{"group":7}`, `{"group":"two words"}`, `{"group":["suite-a"]}`, `{"group":null,"x":1}`} {
		w := callWith(f.s, testToken, `{"model":"public","cache":`+body+`,"messages":[{"role":"user","content":"name rule"}]}`)
		if body == `{"group":null,"x":1}` {
			// JSON null is an absent group, as for the cache's other fields.
			if w.Code != 200 || w.Header().Get(groupHeader) != "" {
				t.Fatalf("null group: %d %v", w.Code, w.Header())
			}
			continue
		}
		refusedWith(t, w, 400, "invalid_cache_group")
	}
	if got := f.chats.Load(); got != 1 {
		t.Fatalf("provider calls %d: a refused name reached the provider, or the null group did not", got)
	}
	// record waits for a new row. The earlier null-group request also writes
	// asynchronously, so first wait for its answer in the default space.
	waitUntil(t, "the null-group answer to be stored", 10*time.Second, func() bool {
		_, plain := f.groupRows(t)
		return plain == 1
	})
	// Every character of the rule, at the longest length, is a group.
	longest := strings.Repeat("a", 91) + "Z9._/-xyz"
	if len(longest) != 100 {
		t.Fatal("test name is not 100 characters")
	}
	f.record(t, question, groupHeader, longest)
	hitIn(t, callWith(f.s, testToken, question, groupHeader, longest), longest)
	// An empty header is no group.
	if w := callWith(f.s, testToken, question, groupHeader, ""); w.Code != 200 || w.Header().Get(groupHeader) != "" || w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("empty header: %d %v", w.Code, w.Header())
	}
}

// cache_group on a key: the group of every request of the key, with or
// without the header, and never another one.
func TestCacheGroupKeyPolicyPostgres(t *testing.T) {
	f := newCacheGroupFixture(t, true)
	f.s.config.Load().Keys[0].CacheGroup = "ci/suite"
	question := chatBody(user("key group question"))
	f.record(t, question, groupHeader, "ci/suite")
	hitIn(t, callWith(f.s, testToken, question), "ci/suite")
	hitIn(t, callWith(f.s, testToken, question, groupHeader, "ci/suite"), "ci/suite")
	refusedWith(t, callWith(f.s, testToken, question, groupHeader, "other-suite"), 400, "cache_group_mismatch")
	refusedWith(t, callWith(f.s, testToken, `{"model":"public","cache":{"group":"other-suite"},"messages":[{"role":"user","content":"key group question"}]}`), 400, "cache_group_mismatch")
	// The key's group is its only space: an answer of the default space is
	// not its to read.
	plain := chatBody(user("recorded without a group"))
	f.record(t, plain)
	refused(t, callWith(f.s, testToken, plain, "Cache-Control", cacheOnlyHeader), "public")
	if got := f.chats.Load(); got != 2 {
		t.Fatalf("provider calls %d, want the two recordings", got)
	}
}

// Without the flag the header, the body field and the key's setting are
// not read: the request behaves as it did before cache groups existed.
func TestCacheGroupsFlagOffPostgres(t *testing.T) {
	f := newCacheGroupFixture(t, false)
	f.s.config.Load().Keys[0].CacheGroup = "ci/suite"
	question := chatBody(user("flag off"))
	f.record(t, question, groupHeader, "suite-a")
	for _, header := range [][]string{nil, {groupHeader, "suite-b"}, {groupHeader, "not a name!"}} {
		hitIn(t, callWith(f.s, testToken, question, header...), "")
	}
	hitIn(t, callWith(f.s, testToken, `{"model":"public","cache":{"group":7},"messages":[{"role":"user","content":"flag off"}]}`), "")
	if grouped, plain := f.groupRows(t); grouped != 0 || plain != 1 || f.chats.Load() != 1 {
		t.Fatalf("flag off: %d grouped rows, %d in the default space, %d provider calls", grouped, plain, f.chats.Load())
	}
	// The purge filter is refused, not ignored: ignoring it would purge
	// every entry.
	admin, csrf := semanticAdmin(t, f.s)
	refusedWith(t, adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?team=ci&group=suite-a", admin, csrf, ""), 404, "feature_disabled")
	if _, plain := f.groupRows(t); plain != 1 {
		t.Fatal("a refused purge removed entries")
	}
}

// cache_only (cache-only requests) with a group: the key replays its own
// group's recordings and nothing else, and never reaches a provider.
func TestCacheGroupWithCacheOnlyKeyPostgres(t *testing.T) {
	f := newCacheGroupFixture(t, true)
	c := f.s.config.Load()
	c.Keys[0].CacheOnly, c.Keys[0].CacheGroup = true, "nightly"
	question := chatBody(user("replayed by the suite"))
	// Recorded in the default space and in another group: not the suite's.
	f.record(t, question)
	f.record(t, question, groupHeader, "weekly")
	miss := callWith(f.s, testToken, question)
	refused(t, miss, "public")
	if got := miss.Header().Get(groupHeader); got != "nightly" {
		t.Fatalf("cache-only miss names group %q", got)
	}
	f.record(t, question, groupHeader, "nightly")
	hitIn(t, callWith(f.s, testToken, question), "nightly")
	refusedWith(t, callWith(f.s, testToken, question, groupHeader, "weekly"), 400, "cache_group_mismatch")
	if got := f.chats.Load(); got != 3 {
		t.Fatalf("provider calls %d, want the three recordings", got)
	}
}

// The group lives inside the organization and team: the same name in
// another team, or another organization, is another group, for requests
// and for a purge.
func TestCacheGroupStaysInItsOrganizationAndTeamPostgres(t *testing.T) {
	f := newCacheGroupFixture(t, true)
	c := f.s.config.Load()
	// Built at run time: no key-shaped literal in the source.
	third := strings.Join([]string{"gw", "cache", "group", "third", "token", "with", "entropy"}, "_")
	digest := sha256.Sum256([]byte(third))
	c.Keys = append(c.Keys, config.Key{ID: "third", Principal: "third", Kind: "service_account", SHA256: fmt.Sprintf("%x", digest), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}, Team: "acme-other"})
	c.Keys[0].Team, c.Keys[1].Team = "globex-team", "acme-team"
	c.Organizations = []config.Organization{{ID: "acme", Name: "Acme", Teams: []string{"acme-team", "acme-other"}}, {ID: "globex", Name: "Globex", Teams: []string{"globex-team"}}}
	c.Features["organizations"], c.Features["team_management"] = true, true
	admin, csrf := semanticAdmin(t, f.s)
	if err := f.s.config.Load().Validate(); err != nil {
		t.Fatal(err)
	}
	question := chatBody(user("one name, three teams"))
	shared := []string{groupHeader, "shared-name"}
	replay := append([]string{"Cache-Control", cacheOnlyHeader}, shared...)
	f.record(t, question, shared...) // the second key: acme, acme-team
	refused(t, callWith(f.s, testToken, question, replay...), "public")
	refused(t, callWith(f.s, third, question, replay...), "public")
	hitIn(t, callWith(f.s, semOtherToken, question, replay...), "shared-name")
	// Each of the other teams records its own answer in its own group of
	// that name.
	for _, token := range []string{testToken, third} {
		before, _ := f.groupRows(t)
		if got := cacheState(t, f.semanticFixture, token, question, shared...); got != "miss" {
			t.Fatalf("recording: X-Gateway-Cache %q", got)
		}
		waitUntil(t, "the team's own recording", 10*time.Second, func() bool {
			now, _ := f.groupRows(t)
			return now == before+1
		})
	}
	purge := func(team string) int64 {
		t.Helper()
		w := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?team="+team+"&group=shared-name", admin, csrf, "")
		var status struct {
			Purged *int64 `json:"purged"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &status) != nil || status.Purged == nil {
			t.Fatalf("purge of %s: %d %s", team, w.Code, w.Body)
		}
		return *status.Purged
	}
	// Purging one team's group removes that team's entry alone: not the
	// other team of its organization, not the other organization.
	if n := purge("acme-team"); n != 1 {
		t.Fatalf("purged %d entries of acme-team's group, want 1", n)
	}
	refused(t, callWith(f.s, semOtherToken, question, replay...), "public")
	hitIn(t, callWith(f.s, third, question, replay...), "shared-name")
	hitIn(t, callWith(f.s, testToken, question, replay...), "shared-name")
	// A second run finds nothing left to remove.
	if n := purge("acme-team"); n != 0 {
		t.Fatalf("a repeated purge removed %d entries", n)
	}
	if grouped, _ := f.groupRows(t); grouped != 2 || f.chats.Load() != 3 {
		t.Fatalf("%d grouped rows left, %d provider calls", grouped, f.chats.Load())
	}
}

// Purge by group: one group's entries of one team, on every alias, and
// nothing of another group, of the default space or of another team.
func TestCacheGroupPurgePostgres(t *testing.T) {
	f := newCacheGroupFixture(t, true)
	c := f.s.config.Load()
	c.Keys[1].Team = "other-team"
	admin, csrf := semanticAdmin(t, f.s)
	one, two := chatBody(user("first question")), chatBody(user("second question"))
	own := func(body string, header ...string) {
		t.Helper()
		before, plain := f.groupRows(t)
		if got := cacheState(t, f.semanticFixture, testToken, body, header...); got != "miss" {
			t.Fatalf("recording: X-Gateway-Cache %q", got)
		}
		waitUntil(t, "the recording to be stored", 10*time.Second, func() bool {
			grouped, now := f.groupRows(t)
			return grouped+now == before+plain+1
		})
	}
	own(one, groupHeader, "suite-a")
	own(two, groupHeader, "suite-a")
	own(one, groupHeader, "suite-b")
	own(one)
	f.record(t, one, groupHeader, "suite-a") // the second key: other-team
	del := func(query string) *httptest.ResponseRecorder {
		return adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?"+query, admin, csrf, "")
	}
	refusedWith(t, del("team=ci&group=two%20words"), 400, "invalid_cache_group")
	refusedWith(t, del("team=ci"), 400, "invalid_cache_group")
	refusedWith(t, del("group=suite-a"), 400, "invalid_request")
	refusedWith(t, del("team=ci&group=suite-a&model=public"), 400, "invalid_request")
	if w := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?team=ci&group=suite-a", admin, "wrong", ""); w.Code != 403 {
		t.Fatalf("purge without CSRF: %d", w.Code)
	}
	if grouped, plain := f.groupRows(t); grouped != 4 || plain != 1 {
		t.Fatalf("refused purges removed entries: %d grouped, %d plain", grouped, plain)
	}
	w := del("team=ci&group=suite-a")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"purged":2`) {
		t.Fatalf("purge: %d %s", w.Code, w.Body)
	}
	replay := func(token, body string, header ...string) *httptest.ResponseRecorder {
		return callWith(f.s, token, body, append([]string{"Cache-Control", cacheOnlyHeader}, header...)...)
	}
	refused(t, replay(testToken, one, groupHeader, "suite-a"), "public")
	refused(t, replay(testToken, two, groupHeader, "suite-a"), "public")
	hitIn(t, replay(testToken, one, groupHeader, "suite-b"), "suite-b")
	hitIn(t, replay(testToken, one), "")
	hitIn(t, replay(semOtherToken, one, groupHeader, "suite-a"), "suite-a")
	if got := f.chats.Load(); got != 5 {
		t.Fatalf("provider calls %d, want the five recordings", got)
	}
}

// The Redis chat cache backend keeps groups apart as PostgreSQL does, and a
// purge by group starts a new generation of that group alone.
func TestCacheGroupSharedBackend(t *testing.T) {
	f, b, kv := sharedReplicas(t, config.SemanticCachePolicy{Enabled: true, TTL: "1h", Scope: "team"})
	for _, s := range []*Server{f.s, b} {
		c := s.config.Load()
		c.Keys[0].Team, c.Keys[1].Team = "ci", "ci"
		c.Features["cache_groups"], c.Features["cache_only_requests"] = true, true
	}
	admin, csrf := semanticAdmin(t, f.s)
	question := chatBody(user("shared grouped question"))
	ask := func(s *Server, token string, header ...string) *httptest.ResponseRecorder {
		t.Helper()
		w := callWith(s, token, question, header...)
		if err := s.WaitSemanticCacheWrites(context.Background()); err != nil {
			t.Fatal(err)
		}
		return w
	}
	if w := ask(f.s, semOtherToken, groupHeader, "suite-a"); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("recording: %v", w.Header())
	}
	// A lookup in a group that was never purged leaves no key of its own:
	// only the two generations every lookup reads.
	generations := 0
	for _, key := range kv.keys() {
		if strings.Contains(key, ":sc:group:") {
			generations++
		}
	}
	if generations != 0 {
		t.Fatalf("%d group generation keys before any purge", generations)
	}
	// The other replica replays it in the group, and nowhere else.
	hitIn(t, ask(b, testToken, groupHeader, "suite-a"), "suite-a")
	refused(t, ask(b, testToken, groupHeader, "suite-b", "Cache-Control", cacheOnlyHeader), "public")
	refused(t, ask(b, testToken, "Cache-Control", cacheOnlyHeader), "public")
	if w := ask(f.s, semOtherToken, groupHeader, "suite-b"); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("second group's recording: %v", w.Header())
	}
	if w := ask(f.s, semOtherToken); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("default space's recording: %v", w.Header())
	}
	w := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?team=ci&group=suite-a", admin, csrf, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"purged":-1`) {
		t.Fatalf("purge: %d %s", w.Code, w.Body)
	}
	refused(t, ask(b, testToken, groupHeader, "suite-a", "Cache-Control", cacheOnlyHeader), "public")
	hitIn(t, ask(b, testToken, groupHeader, "suite-b", "Cache-Control", cacheOnlyHeader), "suite-b")
	hitIn(t, ask(b, testToken, "Cache-Control", cacheOnlyHeader), "")
	// The purged group records and replays again.
	if w := ask(f.s, semOtherToken, groupHeader, "suite-a"); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("recording after the purge: %v", w.Header())
	}
	hitIn(t, ask(b, testToken, groupHeader, "suite-a", "Cache-Control", cacheOnlyHeader), "suite-a")
	if got := f.chats.Load(); got != 4 {
		t.Fatalf("provider calls %d, want the four recordings", got)
	}
}

// The same on a real Redis, through the configured backend exactly as the
// binary builds it.
func TestCacheGroupRealRedis(t *testing.T) {
	endpoint := testservices.Redis(t)
	t.Setenv("CACHE_GROUP_KEY", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("g", 32))))
	t.Setenv("CACHE_GROUP_URL", endpoint)
	f := &semanticFixture{}
	f.s = fixture(t, f.semanticUpstream(t)+"/v1")
	enableSemanticCache(t, f.s, config.SemanticCachePolicy{Enabled: true, TTL: "1h", Scope: "team"})
	c := f.s.config.Load()
	c.Keys[0].Team, c.Keys[1].Team = "ci", "ci"
	c.Features["distributed_semantic_cache"], c.Features["cache_groups"], c.Features["cache_only_requests"] = true, true, true
	c.CacheBackend = config.CacheBackendConfig{Backend: "redis", Namespace: fmt.Sprintf("cache_group_%d", time.Now().UnixNano()), KeyEnv: "CACHE_GROUP_KEY", URLEnv: "CACHE_GROUP_URL", Timeout: "1s", AllowInsecure: true}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	m := newConfiguredExactResponseCache(c)
	t.Cleanup(func() { _ = m.remote.Close() })
	f.s.exactCache.Store(m)
	admin, csrf := semanticAdmin(t, f.s)
	question := chatBody(user("real redis grouped question"))
	ask := func(token string, header ...string) *httptest.ResponseRecorder {
		t.Helper()
		w := callWith(f.s, token, question, header...)
		if err := f.s.WaitSemanticCacheWrites(context.Background()); err != nil {
			t.Fatal(err)
		}
		return w
	}
	for _, header := range [][]string{{groupHeader, "suite-a"}, {groupHeader, "suite-b"}, nil} {
		if w := ask(semOtherToken, header...); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" {
			t.Fatalf("recording %v: %d %v", header, w.Code, w.Header())
		}
	}
	hitIn(t, ask(testToken, groupHeader, "suite-a", "Cache-Control", cacheOnlyHeader), "suite-a")
	refused(t, ask(testToken, groupHeader, "suite-c", "Cache-Control", cacheOnlyHeader), "public")
	if w := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?team=ci&group=suite-a", admin, csrf, ""); w.Code != 200 {
		t.Fatalf("purge: %d %s", w.Code, w.Body)
	}
	refused(t, ask(testToken, groupHeader, "suite-a", "Cache-Control", cacheOnlyHeader), "public")
	hitIn(t, ask(testToken, groupHeader, "suite-b", "Cache-Control", cacheOnlyHeader), "suite-b")
	hitIn(t, ask(testToken, "Cache-Control", cacheOnlyHeader), "")
	if got := f.chats.Load(); got != 3 {
		t.Fatalf("provider calls %d, want the three recordings", got)
	}
}

// A managed key's cache_group: versioned and audited, read by the same
// query that authenticates the key, YAML keys read-only here, and a team
// administrator reaches only keys of the teams it administers.
func TestKeyCacheGroupAPIWithPostgres(t *testing.T) {
	f := &semanticFixture{}
	s, db, admin := ownershipFixture(t, f.semanticUpstream(t)+"/v1")
	defer s.CloseIdleConnections()
	ctx := context.Background()
	digest := sha256.Sum256([]byte("declared-cache-group-key"))
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Features["semantic_cache"], cfg.Features["cache_groups"] = true, true
		cfg.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1h"}
		cfg.Keys = append(s.config.Load().Keys, config.Key{ID: "declared", Principal: "declared", Kind: "service_account", SHA256: fmt.Sprintf("%x", digest), Team: "platform", CacheGroup: "declared-suite"})
	})
	csrf := strings.Split(admin, ".")[1]
	request := func(cookie, token, method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, cookie, token, body)
	}
	var view keyCacheGroupView
	got := adminGet(s, "/api/v1/admin/keys/declared/cache-group", admin)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.Source != "yaml" || view.CacheGroup != "declared-suite" || !view.Enabled {
		t.Fatal("declared key view", got.Code, got.Body.String())
	}
	if got := request(admin, csrf, "PUT", "/api/v1/admin/keys/declared/cache-group", `{"version":0,"cache_group":""}`); got.Code != 409 {
		t.Fatal("declared key became writable", got.Code)
	}
	teams := map[string]store.Team{}
	keys := map[string]store.ManagedKey{}
	secrets := map[string]string{}
	for _, name := range []string{"suite", "others"} {
		var team store.Team
		got := request(admin, csrf, "POST", "/api/v1/admin/teams", fmt.Sprintf(`{"name":"Group %s"}`, name))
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
	path := "/api/v1/admin/keys/" + keys["suite"].ID + "/cache-group"
	got = adminGet(s, path, admin)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.Source != "console" || view.CacheGroup != "" || view.Version != 0 {
		t.Fatal("new key view", got.Code, got.Body.String())
	}
	// No group by default: the new key's request runs in the default space.
	if w := callWith(s, secrets["suite"], chatBody(user("before the group"))); w.Code != 200 || w.Header().Get(groupHeader) != "" {
		t.Fatalf("key without a group: %d %v", w.Code, w.Header())
	}
	for _, body := range []string{`{"version":0}`, `{"version":0,"cache_group":7}`, `{"version":0,"cache_group":null}`, `{"version":0,"cache_group":"two words"}`, `{"version":0,"cache_group":"` + strings.Repeat("a", 101) + `"}`, `{"version":-1,"cache_group":"nightly"}`, `{"version":0,"cache_group":"nightly","extra":1}`} {
		if got := request(admin, csrf, "PUT", path, body); got.Code != 400 {
			t.Fatal("invalid body accepted", body, got.Code)
		}
	}
	if got := request(admin, "wrong", "PUT", path, `{"version":0,"cache_group":"nightly"}`); got.Code != 403 {
		t.Fatal("cache group write bypassed CSRF", got.Code)
	}
	if got := request(admin, csrf, "PUT", path, `{"version":0,"cache_group":"nightly"}`); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.CacheGroup != "nightly" || view.Version != 1 {
		t.Fatal("cache group update", got.Code, got.Body.String())
	}
	if got := request(admin, csrf, "PUT", path, `{"version":0,"cache_group":"weekly"}`); got.Code != 409 {
		t.Fatal("stale version accepted", got.Code)
	}
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var audited int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='key.cache_group' AND target_id=$1 AND request_id<>''`, keys["suite"].ID).Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("audit rows %d (%v), want the one accepted write", audited, err)
	}
	keyDigest := sha256.Sum256([]byte(secrets["suite"]))
	for name, lookup := range map[string]func() (*config.Key, error){"bearer": func() (*config.Key, error) { return db.LookupManagedKey(ctx, keyDigest[:]) }, "jwt": func() (*config.Key, error) {
		return db.LookupJWTIdentity(ctx, strings.Repeat("a", 64), "subject", keys["suite"].ID)
	}} {
		if k, err := lookup(); err != nil || k == nil || k.CacheGroup != "nightly" {
			t.Fatal(name, "lookup lost cache_group", err)
		}
	}
	otherDigest := sha256.Sum256([]byte(secrets["others"]))
	if k, err := db.LookupManagedKey(ctx, otherDigest[:]); err != nil || k == nil || k.CacheGroup != "" {
		t.Fatal("another key took the group", err)
	}
	// The managed key's requests now run in its group, and no other.
	if w := callWith(s, secrets["suite"], chatBody(user("after the group"))); w.Code != 200 || w.Header().Get(groupHeader) != "nightly" {
		t.Fatalf("key with a group: %d %v %s", w.Code, w.Header(), w.Body)
	}
	refusedWith(t, callWith(s, secrets["suite"], chatBody(user("after the group")), groupHeader, "weekly"), 400, "cache_group_mismatch")
	var member struct {
		User   store.ConsoleUser `json:"user"`
		Secret string            `json:"secret"`
	}
	got = request(admin, csrf, "POST", "/api/v1/admin/users", fmt.Sprintf(`{"name":"Suite admin","role":"team_admin","team_ids":[%q]}`, teams["suite"].ID))
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &member) != nil {
		t.Fatal("team admin create", got.Code)
	}
	login := adminProviderRequest(s, "POST", "/api/v1/admin/login", "", "", fmt.Sprintf(`{"token":%q}`, member.Secret))
	if login.Code != 200 {
		t.Fatal("team admin login", login.Code)
	}
	cookie := login.Result().Cookies()[0].String()
	memberCSRF := strings.Split(cookie, ".")[2]
	// An empty name removes the group.
	if got := request(cookie, memberCSRF, "PUT", path, `{"version":1,"cache_group":""}`); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.CacheGroup != "" || view.Version != 2 {
		t.Fatal("team admin update", got.Code, got.Body.String())
	}
	// Another team's key does not exist for it, and a YAML key of another
	// team neither.
	other := "/api/v1/admin/keys/" + keys["others"].ID + "/cache-group"
	if got := adminGet(s, other, cookie); got.Code != 404 {
		t.Fatal("foreign key visible", got.Code)
	}
	if got := request(cookie, memberCSRF, "PUT", other, `{"version":0,"cache_group":"nightly"}`); got.Code != 404 {
		t.Fatal("foreign key writable", got.Code)
	}
	if got := adminGet(s, "/api/v1/admin/keys/declared/cache-group", cookie); got.Code != 404 {
		t.Fatal("foreign declared key visible", got.Code)
	}
	if k, err := db.LookupManagedKey(ctx, otherDigest[:]); err != nil || k == nil || k.CacheGroup != "" {
		t.Fatal("foreign key changed", err)
	}
	// A team administrator purges no cache, a group's included: the purge
	// by group keeps the cache purge's permission, which only global roles
	// hold.
	if got := request(cookie, memberCSRF, "DELETE", "/api/v1/admin/semantic-cache?team="+teams["others"].ID+"&group=nightly", ""); got.Code != 403 {
		t.Fatal("team admin purged another team's group", got.Code)
	}
	// A demoted administrator loses the writer at once.
	if _, err := db.UpdateConsoleUser(ctx, member.User.ID, "Demoted", "team_viewer", []string{teams["suite"].ID}, member.User.Version, "bootstrap_admin", "cache-group-demote"); err != nil {
		t.Fatal(err)
	}
	if got := request(cookie, memberCSRF, "PUT", path, `{"version":2,"cache_group":"nightly"}`); got.Code != 403 {
		t.Fatal("demoted team admin kept the writer", got.Code)
	}
}

// A call the gateway makes on a grouped request's behalf stays in the
// group. The alias an exhausted allowance falls back to is asked by an
// internal request that does not carry the client's header: its answer is
// stored and replayed in the client's group all the same, and a request
// without the group does not read it.
func TestCacheGroupFallbackCallsInheritTheGroupPostgres(t *testing.T) {
	f := newCustomerFixture(t)
	editLiveConfig(f.s, func(cfg *liveConfig) {
		cfg.Features["semantic_cache"], cfg.Features[cacheGroupsFlag] = true, true
		for i := range cfg.Models {
			if cfg.Models[i].ID == "cheap" {
				cfg.Models[i].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1h"}
			}
		}
	})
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
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":8}`
	plain := map[string]string{config.CustomerOrgHeader: "acme", config.CustomerMemberHeader: "alice"}
	grouped := map[string]string{config.CustomerOrgHeader: "acme", config.CustomerMemberHeader: "alice", groupHeader: "suite-a"}
	// One ordinary request spends the allowance, which is then set below
	// what was spent: every later request falls back to the cheaper alias.
	if w := customerCall(f.s, testToken, request, plain); w.Code != 200 || f.calls.Load() != 1 {
		t.Fatal("ordinary request", w.Code, w.Body.String())
	}
	if w := f.admin("PUT", member, `{"version":1,"model_allowances":[{"model":"public","budget_usd":"0.000003","budget_period":"day","fallback_model":"cheap"}]}`); w.Code != 200 {
		t.Fatal("member", w.Code, w.Body.String())
	}
	fallback := func(headers map[string]string, wantCalls int32, what string) {
		t.Helper()
		w := customerCall(f.s, testToken, request, headers)
		if w.Code != 200 || w.Header().Get("X-Gateway-Fallback") != "allowance:cheap" || f.calls.Load() != wantCalls {
			t.Fatalf("%s: %d fallback=%q, %d provider calls, want %d: %s", what, w.Code, w.Header().Get("X-Gateway-Fallback"), f.calls.Load(), wantCalls, w.Body)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rows := func() (grouped, plain int) {
		t.Helper()
		if err := f.conn.QueryRow(ctx, `SELECT count(*) FILTER (WHERE cache_group IS NOT NULL),count(*) FILTER (WHERE cache_group IS NULL) FROM gateway_semantic_cache WHERE model='cheap'`).Scan(&grouped, &plain); err != nil {
			t.Fatal(err)
		}
		return
	}
	fallback(grouped, 2, "the grouped request's fallback")
	waitUntil(t, "the fallback's answer to be stored in the request's group", 10*time.Second, func() bool {
		inGroup, _ := rows()
		return inGroup == 1
	})
	fallback(grouped, 2, "the grouped request again, replayed by the fallback alias")
	fallback(plain, 3, "the same request without the group")
	waitUntil(t, "the ungrouped fallback's answer to be stored in the default space", 10*time.Second, func() bool {
		_, inDefault := rows()
		return inDefault == 1
	})
	if inGroup, _ := rows(); inGroup != 1 {
		t.Fatalf("%d grouped answers of the fallback alias, want 1", inGroup)
	}
}
