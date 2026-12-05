package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Every OpenAI answer sets a cookie (a CDN bot-management cookie). The
// gateway never sends a cookie to a provider, client-supplied or replayed,
// and never relays the provider's cookie to the client, so a cookie cannot
// personalize the answer and the exact cache stores it.
func TestExactCacheStoresAnswersThatSetACookieBecauseNoCookieTravels(t *testing.T) {
	for _, capability := range []string{"embeddings", "moderations"} {
		t.Run(capability, func(t *testing.T) {
			s := cacheFixture(t)
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers[0].ForwardClientHeaders = []string{"X-Tenant-Route"} })
			if s.client.Jar != nil || s.clientHTTP1.Jar != nil {
				t.Fatal("upstream client keeps cookies")
			}
			body := `{"object":"list","data":[{"object":"embedding","embedding":[0.1],"index":0}],"usage":{"prompt_tokens":1,"total_tokens":1}}`
			if capability == "moderations" {
				body = `{"id":"modr-synthetic","model":"omni-moderation-latest","results":[{"flagged":false,"categories":{"violence":false},"category_scores":{"violence":0.01}}]}`
			}
			var mu sync.Mutex
			var sent []http.Header
			s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				mu.Lock()
				sent = append(sent, r.Header.Clone())
				mu.Unlock()
				h := http.Header{"Content-Type": []string{"application/json"}}
				h.Add("Set-Cookie", "__cf_bm=synthetic-provider-cookie; path=/; HttpOnly; Secure; SameSite=None")
				h.Add("Set-Cookie", "_cfuvid=synthetic-visitor; path=/; HttpOnly; Secure; SameSite=None")
				return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
			})
			send := func(allow bool, cookie string) *httptest.ResponseRecorder {
				r := httptest.NewRequest("POST", "/v1/"+capability, strings.NewReader(`{"model":"public","input":"synthetic"}`))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Authorization", "Bearer "+testToken)
				r.Header.Set("X-Tenant-Route", "blue")
				if allow {
					r.Header.Set("X-Gateway-Cache", "allow")
				}
				if cookie != "" {
					r.Header.Set("Cookie", cookie)
				}
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				return w
			}
			miss := send(true, "")
			hit := send(true, "")
			if miss.Code != 200 || miss.Header().Get("X-Gateway-Cache") != "miss" || hit.Header().Get("X-Gateway-Cache") != "hit" || len(sent) != 1 {
				t.Fatalf("an answer that sets a cookie was not stored: %d %q/%q sends=%d", miss.Code, miss.Header().Get("X-Gateway-Cache"), hit.Header().Get("X-Gateway-Cache"), len(sent))
			}
			if hit.Body.String() != body || miss.Body.String() != body {
				t.Fatal("stored answer differs from the provider's")
			}
			// A request with its own cookie is not a cache candidate; it still
			// reaches the provider, without the cookie, and after the provider
			// set two, none is replayed.
			bypass := send(false, "session=client-private")
			if bypass.Code != 200 || len(sent) != 2 {
				t.Fatalf("bypass %d sends=%d", bypass.Code, len(sent))
			}
			for i, h := range sent {
				if h.Get("Cookie") != "" {
					t.Fatalf("send %d carried a cookie to the provider", i)
				}
				if h.Get("X-Tenant-Route") != "blue" {
					t.Fatalf("send %d lost the forwarded header, so the check above proves nothing", i)
				}
			}
			for name, w := range map[string]*httptest.ResponseRecorder{"miss": miss, "hit": hit, "bypass": bypass} {
				if len(w.Header().Values("Set-Cookie")) != 0 {
					t.Fatalf("%s relayed the provider's cookie: %v", name, w.Header().Values("Set-Cookie"))
				}
			}
		})
	}
}
