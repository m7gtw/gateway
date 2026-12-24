package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The default bounds of the in-process exact cache, read from the
// configuration that enforces them.
var (
	exactCacheMaxEntries = config.CacheBackendConfig{}.EntryLimit()
	exactCacheMaxBytes   = config.CacheBackendConfig{}.ByteLimit()
)

func cacheFixture(t *testing.T) *Server {
	t.Helper()
	s := fixture(t, "https://provider.example/v1")
	c := s.config.Load()
	c.Features["exact_cache"] = true
	c.Models[0].Capabilities = []string{"embeddings", "moderations"}
	c.Models[0].Cache = &config.ExactCachePolicy{Enabled: true, TTL: "30s"}
	return s
}
func cacheRequest(s *Server, payload, key, team string) *http.Request {
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(payload))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Gateway-Cache", "allow")
	r = r.WithContext(context.WithValue(r.Context(), configContextKey{}, s.config.Load()))
	return r.WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{keyID: key, team: team, operation: "embeddings", model: "public"}))
}
func prepareCache(t *testing.T, s *Server, r *http.Request, payload string) (*exactCacheSession, bool) {
	t.Helper()
	return s.prepareExactCache(r, &s.current(r).Models[0], "embeddings", []byte(payload))
}
func populateCache(t *testing.T, session *exactCacheSession, body string, header http.Header) {
	t.Helper()
	if session == nil {
		t.Fatal("missing cache session")
	}
	if header == nil {
		header = http.Header{"Content-Type": []string{"application/json"}}
	}
	response := &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader(body)), ContentLength: -1}
	session.wrapResponse(response)
	_, err := io.Copy(io.Discard, response.Body)
	session.complete(err)
	_ = response.Body.Close()
}

func TestExactCacheIsolationExactBytesExpiryCredentialAndConfiguration(t *testing.T) {
	s := cacheFixture(t)
	payload := `{"model":"public","input":"synthetic"}`
	now := time.Now()
	s.exactCache.Load().now = func() time.Time { return now }
	r := cacheRequest(s, payload, "key-one", "team-one")
	session, hit := prepareCache(t, s, r, payload)
	if hit {
		t.Fatal("initial hit")
	}
	populateCache(t, session, `{"data":[{"embedding":[0.1]}],"usage":{"prompt_tokens":10}}`, nil)
	if _, hit = prepareCache(t, s, cacheRequest(s, payload, "key-one", "team-one"), payload); !hit {
		t.Fatal("exact repeat missed")
	}
	for _, args := range []struct{ key, team, body string }{{"key-two", "team-one", payload}, {"key-one", "team-two", payload}, {"key-one", "team-one", `{ "model":"public","input":"synthetic"}`}} {
		if _, hit = prepareCache(t, s, cacheRequest(s, args.body, args.key, args.team), args.body); hit {
			t.Fatal("cross identity or nonexact bytes hit")
		}
	}
	for _, scope := range []struct{ organization, project string }{{"other-org", ""}, {"", "other-project"}} {
		scoped := cacheRequest(s, payload, "key-one", "team-one")
		usageFor(scoped).organization, usageFor(scoped).projectID = scope.organization, scope.project
		if _, hit = prepareCache(t, s, scoped, payload); hit {
			t.Fatalf("another organization or project reused the entry: %+v", scope)
		}
	}
	rotated := cacheRequest(s, payload, "key-one", "team-one")
	rotated.Header.Set("Authorization", "Bearer a_different_client_credential")
	if _, hit = prepareCache(t, s, rotated, payload); hit {
		t.Fatal("client credential reused entry")
	}
	now = now.Add(31 * time.Second)
	if _, hit = prepareCache(t, s, r, payload); hit {
		t.Fatal("expired hit")
	}
	session, _ = prepareCache(t, s, r, payload)
	populateCache(t, session, `{"data":[]}`, nil)
	t.Setenv("TEST_PROVIDER_KEY", "rotated-upstream-secret")
	if _, hit = prepareCache(t, s, r, payload); hit {
		t.Fatal("upstream credential reused entry")
	}
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	if _, hit = prepareCache(t, s, r, payload); hit {
		t.Fatal("credential restoration resurrected entry")
	}
	session, _ = prepareCache(t, s, r, payload)
	populateCache(t, session, `{"data":[]}`, nil)
	old := s.config.Load()
	next := *old
	next.Models = append([]config.Model(nil), old.Models...)
	next.Models[0].Cache = &config.ExactCachePolicy{Enabled: true, TTL: "1s"}
	s.config.Store(&next)
	if _, hit = prepareCache(t, s, cacheRequest(s, payload, "key-one", "team-one"), payload); hit {
		t.Fatal("config update reused entry")
	}
	s.config.Store(old)
	if _, hit = prepareCache(t, s, cacheRequest(s, payload, "key-one", "team-one"), payload); hit {
		t.Fatal("rollback resurrected old cache")
	}
}

func TestExactCacheExplicitOptInAndNegativeControl(t *testing.T) {
	s := cacheFixture(t)
	payload := `{"model":"public","input":"synthetic"}`
	session, _ := prepareCache(t, s, cacheRequest(s, payload, "k", "t"), payload)
	populateCache(t, session, `{"data":[]}`, nil)
	for _, test := range []struct {
		name   string
		change func(*http.Request)
		body   string
	}{
		{"missing opt in", func(r *http.Request) { r.Header.Del("X-Gateway-Cache") }, payload},
		{"wrong opt in", func(r *http.Request) { r.Header.Set("X-Gateway-Cache", "yes") }, payload},
		{"ambiguous opt in", func(r *http.Request) { r.Header.Add("X-Gateway-Cache", "allow") }, payload},
		{"request no store", func(r *http.Request) { r.Header.Set("Cache-Control", "no-store") }, payload},
		{"request no cache", func(r *http.Request) { r.Header.Set("Pragma", "no-cache") }, payload},
		{"cookie", func(r *http.Request) { r.Header.Set("Cookie", "synthetic=private") }, payload},
		{"range", func(r *http.Request) { r.Header.Set("Range", "bytes=0-1") }, payload},
		{"stream", func(*http.Request) {}, `{"model":"public","input":"synthetic","stream":true}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := cacheRequest(s, test.body, "k", "t")
			test.change(r)
			if candidate, hit := prepareCache(t, s, r, test.body); candidate != nil || hit {
				t.Fatal("bypass returned cache session")
			}
		})
	}
	r := cacheRequest(s, payload, "k", "t")
	if session, hit := s.prepareExactCache(r, &s.current(r).Models[0], "chat", []byte(payload)); session != nil || hit {
		t.Fatal("chat cache enabled")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["exact_cache"] = false })
	if session, hit := prepareCache(t, s, r, payload); session != nil || hit {
		t.Fatal("disabled cache used")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["exact_cache"] = true })
	if _, hit := prepareCache(t, s, r, payload); hit {
		t.Fatal("off/on resurrected entries")
	}
}

func TestExactCacheRejectsUnsafeIncompleteOversizedAndCanceledResponses(t *testing.T) {
	for _, test := range []struct {
		name    string
		status  int
		headers http.Header
		body    string
		copyErr error
		cancel  bool
		length  int64
	}{
		{"error", 500, nil, `{"error":"no"}`, nil, false, -1},
		{"partial status", 206, nil, `{"data":[]}`, nil, false, -1},
		{"no store", 200, http.Header{"Cache-Control": []string{"no-store"}}, `{"data":[]}`, nil, false, -1},
		{"vary", 200, http.Header{"Vary": []string{"Accept-Language"}}, `{"data":[]}`, nil, false, -1},
		{"cookie header", 200, http.Header{"Cookie": []string{"secret=synthetic"}}, `{"data":[]}`, nil, false, -1},
		{"obsolete cookie", 200, http.Header{"Set-Cookie2": []string{"secret=synthetic"}}, `{"data":[]}`, nil, false, -1},
		{"authenticate", 200, http.Header{"Www-Authenticate": []string{"Bearer"}}, `{"data":[]}`, nil, false, -1},
		{"authorization", 200, http.Header{"Authorization": []string{"sensitive"}}, `{"data":[]}`, nil, false, -1},
		{"encoding", 200, http.Header{"Content-Encoding": []string{"gzip"}}, `{"data":[]}`, nil, false, -1},
		{"stream type", 200, http.Header{"Content-Type": []string{"text/event-stream"}}, "data: {}\n\n", nil, false, -1},
		{"invalid json", 200, nil, `{"data":`, nil, false, -1},
		{"error envelope", 200, nil, `{"error":{"message":"provider failed"}}`, nil, false, -1},
		{"oversized", 200, nil, `{"data":"` + strings.Repeat("x", exactCacheMaxBody) + `"}`, nil, false, -1},
		{"incomplete length", 200, nil, `{"data":[]}`, nil, false, 999},
		{"write failed", 200, nil, `{"data":[]}`, errors.New("client write failed"), false, -1},
		{"canceled", 200, nil, `{"data":[]}`, nil, true, -1},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := cacheFixture(t)
			payload := `{"model":"public","input":"synthetic"}`
			r := cacheRequest(s, payload, "k", "t")
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			r = r.WithContext(ctx)
			session, _ := prepareCache(t, s, r, payload)
			h := http.Header{"Content-Type": []string{"application/json"}}
			for key, values := range test.headers {
				h[key] = values
			}
			response := &http.Response{StatusCode: test.status, Header: h, Body: io.NopCloser(strings.NewReader(test.body)), ContentLength: test.length}
			session.wrapResponse(response)
			_, err := io.Copy(io.Discard, response.Body)
			if test.copyErr != nil {
				err = test.copyErr
			}
			if test.cancel {
				cancel()
			}
			session.complete(err)
			if got := s.cacheStatus(s.config.Load(), false); got.Entries != 0 {
				t.Fatalf("stored unsafe response: %+v", got)
			}
		})
	}
}

func TestExactCacheBoundedConcurrentLRUAndPurgePreventsLateCommit(t *testing.T) {
	s := cacheFixture(t)
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 48; i++ {
				payload := fmt.Sprintf(`{"model":"public","input":"synthetic-%d-%d"}`, worker, i)
				r := cacheRequest(s, payload, "k", "t")
				session, _ := prepareCache(t, s, r, payload)
				populateCache(t, session, `{"data":[]}`, nil)
			}
		}(worker)
	}
	wg.Wait()
	status := s.cacheStatus(s.config.Load(), false)
	if status.Entries != exactCacheMaxEntries || status.AccountedBytes > exactCacheMaxBytes || status.Counters.Evictions == 0 {
		t.Fatalf("bounds %+v", status)
	}
	payload := `{"model":"public","input":"late"}`
	late, _ := prepareCache(t, s, cacheRequest(s, payload, "k", "t"), payload)
	purged := s.cacheStatus(s.config.Load(), true)
	if purged.Entries != 0 || purged.AccountedBytes != 0 {
		t.Fatal("purge retained data")
	}
	populateCache(t, late, `{"data":[]}`, nil)
	if status = s.cacheStatus(s.config.Load(), false); status.Entries != 0 {
		t.Fatal("late callback repopulated purge")
	}
}

func TestExactCacheRealOperationHitFreshCorrelationAndNoProviderUsage(t *testing.T) {
	for _, capability := range []string{"embeddings", "moderations"} {
		t.Run(capability, func(t *testing.T) {
			s := cacheFixture(t)
			var calls atomic.Int64
			responseBody := `{"data":[{"embedding":[0.1],"index":0}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`
			if capability == "moderations" {
				responseBody = `{"id":"synthetic-moderation","results":[{"flagged":false,"categories":{"violence":false}}]}`
			}
			s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"upstream-private-id"}}, Body: io.NopCloser(strings.NewReader(responseBody)), ContentLength: -1}, nil
			})
			makeCall := func(id string, allow bool) *httptest.ResponseRecorder {
				r := httptest.NewRequest("POST", "/v1/"+capability, strings.NewReader(`{"model":"public","input":"synthetic"}`))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Authorization", "Bearer "+testToken)
				r.Header.Set("X-Request-Id", id)
				if allow {
					r.Header.Set("X-Gateway-Cache", "allow")
				}
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				return w
			}
			first := makeCall("cache-first", true)
			hit := makeCall("cache-hit", true)
			if first.Code != 200 || first.Header().Get("X-Gateway-Cache") != "miss" || hit.Header().Get("X-Gateway-Cache") != "hit" || calls.Load() != 1 {
				t.Fatalf("miss/hit failed %d/%d/%d headers=%v", first.Code, hit.Code, calls.Load(), hit.Header())
			}
			if trace := hit.Header().Get("Traceparent"); trace == "" || trace == first.Header().Get("Traceparent") ||
				hit.Header().Get("X-Request-Id") != "cache-hit" || hit.Header().Get("Cache-Control") != "private, no-store" || first.Body.String() != hit.Body.String() {
				t.Fatal("replay headers/body mismatch")
			}
			if bypass := makeCall("cache-bypass", false); bypass.Code != 200 || calls.Load() != 2 || bypass.Header().Get("X-Gateway-Cache") != "" {
				t.Fatal("non-opt-in request used cache")
			}
			r := cacheRequest(s, `{"model":"public","input":"synthetic"}`, "test", s.config.Load().Keys[0].Team)
			session, found := s.prepareExactCache(r, &s.current(r).Models[0], capability, []byte(`{"model":"public","input":"synthetic"}`))
			if !found {
				t.Fatal("expected populated cache")
			}
			u := usageFor(r)
			u.inputTokens = new(int64)
			u.outputTokens = new(int64)
			u.cachedInput = new(int64)
			s.serveExactCacheHit(httptest.NewRecorder(), r, session)
			rate, reason, tokens := u.valuationInputs()
			value := u.requestValuation(store.UsageEvent{Status: http.StatusOK}, rate, reason)
			if u.inputTokens != nil || u.outputTokens != nil || u.cachedInput != nil || tokens != nil ||
				value.State != "known" || value.Reason != "cache_hit" || value.AmountUSD == nil || *value.AmountUSD != "0" {
				t.Fatalf("hit carried provider usage or a wrong valuation: input=%v output=%v tokens=%v valuation=%+v", u.inputTokens, u.outputTokens, tokens, value)
			}
		})
	}
}

// A remote image URL is downloaded by the provider at call time; the same
// request bytes can name a different image later, so its verdict is never
// stored or replayed. Data URLs carry the image and stay cacheable.
func TestExactCacheModerationRemoteImageIsNeverStored(t *testing.T) {
	const verdict = `{"id":"modr-synthetic","model":"omni-moderation-latest","results":[{"flagged":false,"categories":{"violence":false},"category_scores":{"violence":0.01},"category_applied_input_types":{"violence":["text","image"]}}]}`
	for name, tc := range map[string]struct {
		input  string
		cached bool
	}{
		"https image":                {`[{"type":"text","text":"synthetic"},{"type":"image_url","image_url":{"url":"https://images.example/a.png"}}]`, false},
		"http image":                 {`[{"type":"image_url","image_url":{"url":"http://images.example/a.png"}}]`, false},
		"image field on a text part": {`[{"type":"text","text":"synthetic","image_url":{"url":"https://images.example/a.png"}}]`, false},
		"case-varied url key":        {`[{"type":"image_url","image_url":{"url":"https://images.example/a.png","URL":"data:image/png;base64,iVBORw0KGgo="}}]`, false},
		"repeated url key":           {`[{"type":"image_url","image_url":{"url":"https://images.example/a.png","url":"data:image/png;base64,iVBORw0KGgo="}}]`, false},
		"repeated image_url member":  {`[{"type":"image_url","image_url":{"url":"https://images.example/a.png"},"image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]`, false},
		"only an upper-case URL key": {`[{"type":"image_url","image_url":{"URL":"data:image/png;base64,iVBORw0KGgo="}}]`, false},
		"unknown part type":          {`[{"type":"image_file","image_file":{"file_id":"file-synthetic"}}]`, false},
		"data image":                 {`[{"type":"text","text":"synthetic"},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]`, true},
		"upper-case data scheme":     {`[{"type":"image_url","image_url":{"url":"DATA:image/png;base64,iVBORw0KGgo="}}]`, true},
		"text array":                 {`["synthetic one","synthetic two"]`, true},
	} {
		t.Run(name, func(t *testing.T) {
			s := cacheFixture(t)
			var calls atomic.Int64
			s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(verdict)), ContentLength: -1}, nil
			})
			payload := `{"model":"public","input":` + tc.input + `}`
			headers := make([]string, 0, 2)
			for attempt := 0; attempt < 2; attempt++ {
				r := httptest.NewRequest("POST", "/v1/moderations", strings.NewReader(payload))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Authorization", "Bearer "+testToken)
				r.Header.Set("X-Gateway-Cache", "allow")
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				if w.Code != 200 || w.Body.String() != verdict {
					t.Fatalf("passthrough changed code=%d body=%q", w.Code, w.Body.String())
				}
				headers = append(headers, w.Header().Get("X-Gateway-Cache"))
			}
			entries := s.cacheStatus(s.config.Load(), false).Entries
			if tc.cached && (calls.Load() != 1 || headers[0] != "miss" || headers[1] != "hit" || entries != 1) {
				t.Fatalf("self-contained input not cached calls=%d headers=%v entries=%d", calls.Load(), headers, entries)
			}
			if !tc.cached && (calls.Load() != 2 || headers[0] != "" || headers[1] != "" || entries != 0) {
				t.Fatalf("remote or unknown input used the cache calls=%d headers=%v entries=%d", calls.Load(), headers, entries)
			}
		})
	}
}

func TestExactCacheLRUPromotionAndSnapshotChangeRejectsInflightCommit(t *testing.T) {
	s := cacheFixture(t)
	payload := func(i int) string { return fmt.Sprintf(`{"model":"public","input":"lru-%d"}`, i) }
	for i := 0; i < exactCacheMaxEntries; i++ {
		body := payload(i)
		session, _ := prepareCache(t, s, cacheRequest(s, body, "k", "t"), body)
		populateCache(t, session, `{"data":[]}`, nil)
	}
	if _, hit := prepareCache(t, s, cacheRequest(s, payload(0), "k", "t"), payload(0)); !hit {
		t.Fatal("initial LRU entry missing")
	}
	body := payload(exactCacheMaxEntries)
	session, _ := prepareCache(t, s, cacheRequest(s, body, "k", "t"), body)
	populateCache(t, session, `{"data":[]}`, nil)
	if _, hit := prepareCache(t, s, cacheRequest(s, payload(0), "k", "t"), payload(0)); !hit {
		t.Fatal("promoted entry evicted")
	}
	if _, hit := prepareCache(t, s, cacheRequest(s, payload(1), "k", "t"), payload(1)); hit {
		t.Fatal("least recently used entry retained")
	}
	body = payload(999)
	late, _ := prepareCache(t, s, cacheRequest(s, body, "k", "t"), body)
	next := *s.config.Load()
	s.config.Store(&next)
	populateCache(t, late, `{"data":[]}`, nil)
	if _, hit := prepareCache(t, s, cacheRequest(s, body, "k", "t"), body); hit {
		t.Fatal("old snapshot callback stored response")
	}
}

func TestExactCacheAdministrativeStatusPurgeCSRFAndNoContentLeak(t *testing.T) {
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Features["exact_cache"], c.Features["admin_viewer"] = true, true
	c.Models[0].Capabilities = []string{"embeddings"}
	c.Models[0].Cache = &config.ExactCachePolicy{Enabled: true, TTL: "30s"}
	payload := `{"model":"public","input":"never-expose-private-cache-payload"}`
	session, _ := prepareCache(t, s, cacheRequest(s, payload, "private-cache-key-id", "private-cache-team-id"), payload)
	populateCache(t, session, `{"data":["never-expose-private-response"]}`, nil)
	read := adminProviderRequest(s, "GET", "/api/v1/admin/cache", cookie, "", "")
	if read.Code != 200 || !strings.Contains(read.Body.String(), `"entries":1`) {
		t.Fatalf("cache status %d %s", read.Code, read.Body.String())
	}
	for _, secret := range []string{"never-expose-private-cache-payload", "never-expose-private-response", "private-cache-key-id", "private-cache-team-id", testToken, "upstream-secret"} {
		if strings.Contains(read.Body.String(), secret) {
			t.Fatal("cache status leaked content or identity")
		}
	}
	if denied := adminProviderRequest(s, "DELETE", "/api/v1/admin/cache", cookie, "wrong", ""); denied.Code != 403 {
		t.Fatal("purge bypassed CSRF")
	}
	viewerCSRF := "cache-viewer-csrf"
	viewer := adminCookie + "=" + s.signSharedSession(fmt.Sprintf("%d.viewer.%s", time.Now().Add(time.Hour).Unix(), viewerCSRF), c, "viewer")
	if got := adminProviderRequest(s, "GET", "/api/v1/admin/cache", viewer, "", ""); got.Code != 200 {
		t.Fatal("viewer cannot inspect cache")
	}
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/cache", viewer, viewerCSRF, ""); got.Code != 403 {
		t.Fatal("viewer purged cache")
	}
	for _, role := range []string{"user", "team_admin", "team_viewer"} {
		if consoleRouteAllowed(role, &http.Request{Pattern: "GET /api/admin/cache"}) {
			t.Fatal("scoped role leaked global cache status")
		}
	}
	if !consoleRouteAllowed("operator", &http.Request{Pattern: "DELETE /api/admin/cache"}) {
		t.Fatal("operator cannot purge process cache")
	}
	csrf := cookieCSRF(cookie)
	if csrf == "" {
		t.Fatal("admin session cookie did not contain a CSRF token")
	}
	purged := adminProviderRequest(s, "DELETE", "/api/v1/admin/cache", cookie, csrf, "")
	if purged.Code != 200 || !strings.Contains(purged.Body.String(), `"entries":0`) {
		t.Fatal("purge did not clear local cache")
	}
	c.Features["exact_cache"] = false
	if got := adminProviderRequest(s, "GET", "/api/v1/admin/cache", cookie, "", ""); got.Code != 404 {
		t.Fatal("disabled status remained exposed")
	}
}

func TestExactCacheHTTP200ErrorAndWrongFamilyRemainPassthroughMisses(t *testing.T) {
	for _, capability := range []string{"embeddings", "moderations"} {
		wrong := `{"results":[]}`
		if capability == "moderations" {
			wrong = `{"data":[]}`
		}
		for name, body := range map[string]string{"error": `{"error":{"message":"synthetic provider error"},"data":[],"results":[]}`, "errors": `{"errors":["synthetic provider error"],"data":[],"results":[]}`, "null error": `{"error":null,"data":[],"results":[]}`, "wrong family": wrong, "array": "[]", "missing array": `{"id":"synthetic"}`, "null arrays": `{"data":null,"results":null}`, "object arrays": `{"data":{},"results":{}}`} {
			t.Run(capability+"/"+name, func(t *testing.T) {
				s := cacheFixture(t)
				var calls atomic.Int64
				s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
					calls.Add(1)
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: -1}, nil
				})
				for attempt := 0; attempt < 2; attempt++ {
					r := httptest.NewRequest("POST", "/v1/"+capability, strings.NewReader(`{"model":"public","input":"synthetic"}`))
					r.Header.Set("Content-Type", "application/json")
					r.Header.Set("Authorization", "Bearer "+testToken)
					r.Header.Set("X-Gateway-Cache", "allow")
					w := httptest.NewRecorder()
					s.Handler().ServeHTTP(w, r)
					if w.Code != 200 || w.Body.String() != body || w.Header().Get("X-Gateway-Cache") != "miss" {
						t.Fatalf("storage validation changed passthrough code=%d body=%q headers=%v", w.Code, w.Body.String(), w.Header())
					}
				}
				if calls.Load() != 2 || s.cacheStatus(s.config.Load(), false).Entries != 0 {
					t.Fatal("HTTP200error/wrong family was cached")
				}
			})
		}
	}
}

// cacheStatus reads the exact cache status without a request context.
func (s *Server) cacheStatus(c *config.Config, purge bool) exactCacheStatus {
	status, _ := s.cacheStatusContext(context.Background(), c, purge)
	return status
}
