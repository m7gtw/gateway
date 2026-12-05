package gateway

import (
	"bytes"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Regressions: an empty organization is not one tenant, normalization
// never merges what a provider may read differently, and text parts never
// collide with a joined string.
func TestExactChatCacheRegressions(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"chat_cache_cross_tenant": true}}
	k := &config.Key{ID: "k1", Team: "blue"}
	p := &config.SemanticCachePolicy{Enabled: true, TTL: "1h", Scope: "team", Share: "organization"}
	if got := strings.Join(exactCacheScope(c, &usageState{keyID: "k1"}, k, p), "|"); got != "org:|team:blue" {
		t.Fatalf("share organization without an organization: %s", got)
	}
	if got := strings.Join(exactCacheScope(c, &usageState{keyID: "k1", organization: "acme"}, k, p), "|"); got != "org:acme" {
		t.Fatal(got)
	}
	for _, raw := range []string{`{"a":1,"a":2}`, `{"x":{"t":1,"t":2}}`, `"\ud800"`} {
		if got := canonicalCacheJSON([]byte(raw)); !bytes.HasPrefix(got, []byte("raw:")) {
			t.Errorf("%s normalized to %s", raw, got)
		}
	}
	if a, b := canonicalCacheJSON([]byte(`{"b":1, "a":"A"}`)), canonicalCacheJSON([]byte(`{"a":"A","b":1}`)); !bytes.Equal(a, b) {
		t.Fatalf("%s != %s", a, b)
	}
	joined := lastMessageMeta([]byte(`{"role":"user","content":"a\nb"}`), true)
	parts := lastMessageMeta([]byte(`{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}`), true)
	if bytes.Equal(joined, parts) {
		t.Fatal("parts collide with the joined text")
	}
	f := exactChatFixture(t, true)
	cacheState(t, f, testToken, `{"model":"public","messages":[{"role":"user","content":"a\nb"}]}`)
	if got := cacheState(t, f, testToken, `{"model":"public","messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}]}`); got != "miss" {
		t.Fatalf("parts hit the joined entry: %s", got)
	}
}
