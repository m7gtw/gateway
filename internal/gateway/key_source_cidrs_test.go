package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestKeySourcePolicyStrictInputAndCanonicalDuplicates(t *testing.T) {
	values, version, err := decodeKeySourceCIDRs([]byte(`{"version":0,"allowed_source_cidrs":["192.0.2.55/24","2001:db8::4/64"]}`))
	if err != nil || version != 0 || len(values) != 2 || values[0] != "192.0.2.0/24" || values[1] != "2001:db8::/64" {
		t.Fatal("canonical policy failed", err)
	}
	for _, raw := range []string{`{"version":0,"allowed_source_cidrs":null}`, `{"version":0,"allowed_source_cidrs":[null]}`, `{"Version":0,"allowed_source_cidrs":[]}`, `{"version":0,"allowed_source_cidrs":[],"extra":true}`, `{"version":0,"version":1,"allowed_source_cidrs":[]}`, `{"version":null,"allowed_source_cidrs":[]}`, `{"version":-0,"allowed_source_cidrs":[]}`, `{"version":1e0,"allowed_source_cidrs":[]}`, `{"version":0,"allowed_source_cidrs":["192.0.2.1/24","192.0.2.0/24"]}`, `{"version":0,"allowed_source_cidrs":["::ffff:192.0.2.1/128"]}`} {
		if _, _, err := decodeKeySourceCIDRs([]byte(raw)); err == nil {
			t.Fatal("invalid source policy accepted", raw)
		}
	}
	values, _, err = decodeKeySourceCIDRs([]byte(`{"version":1,"allowed_source_cidrs":[]}`))
	if err != nil || values == nil || len(values) != 0 {
		t.Fatal("explicit clearing lost", err)
	}
}

// Declared policy metadata is served before touching a database. Since native
// MFA every session read consults the store, so an empty marker
// store can no longer stand in for one; this runs on PostgreSQL.
func TestDeclaredKeySourceIDPathEscaping(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.store = db
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["identity_management"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["team_scoped_console"] = true })
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Keys = append(s.config.Load().Keys, config.Key{ID: "foo/bar", Team: "platform", AllowedSourceCIDRs: []string{"192.0.2.0/24"}})
	})
	csrf := strings.Split(cookie, ".")[1]
	for _, prefix := range []string{"/api/v1/admin/", "/api/admin/"} {
		path := prefix + "keys/foo%2Fbar/source-cidrs"
		got := adminGet(s, path, cookie)
		var policy keySourceCIDRsView
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &policy) != nil || policy.ID != "foo/bar" {
			t.Fatal("escaped declared identity lost at routing", prefix, got.Code)
		}
		if got := adminProviderRequest(s, "PUT", path, cookie, csrf, `{"version":0,"allowed_source_cidrs":[]}`); got.Code != 409 {
			t.Fatal("escaped YAML policy became writable", got.Code)
		}
		if got := adminGet(s, prefix+"keys/foo%252Fbar/source-cidrs", cookie); got.Code != 400 {
			t.Fatal("escaped identity decoded twice", got.Code)
		}
		if got := adminGet(s, prefix+"keys%2Ffoo%2Fbar/source-cidrs", cookie); got.Code != 404 {
			t.Fatal("escaped route delimiter became a literal route", got.Code)
		}
		r := httptest.NewRequest("GET", path, nil)
		r = r.WithContext(context.WithValue(r.Context(), adminSessionContextKey{}, adminSession{Role: "team_viewer", UserID: "usr_scoped", TeamIDs: []string{"another-team"}}))
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 404 {
			t.Fatal("foreign declared source policy leaked", w.Code)
		}
	}
}

func TestManagedKeyCIDRsOwnedAndAccounted(t *testing.T) {
	k := &config.Key{AllowedSourceCIDRs: []string{"192.0.2.0/24"}, ManagedSourceCIDRProof: true}
	clone := cloneManagedKey(k)
	clone.AllowedSourceCIDRs[0] = "0.0.0.0/0"
	if k.AllowedSourceCIDRs[0] != "192.0.2.0/24" || !clone.ManagedSourceCIDRProof {
		t.Fatal("cached source authority aliased or proof lost")
	}
	if managedKeyWeight(k) <= managedKeyWeight(&config.Key{}) {
		t.Fatal("source CIDRs escaped byte accounting")
	}
}
