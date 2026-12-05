package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestKeySourcePolicyPostgresLifecycleScopeAndProof(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://localhost:1/v1")
	defer s.CloseIdleConnections()
	ctx := context.Background()
	for _, id := range []string{"a", "Bootstrap.Key"} {
		// Complete declared keys: the key write below refreshes
		// control, which validates every declared key.
		digest := sha256.Sum256([]byte("declared-source-key-" + id))
		editLiveConfig(s, func(cfg *config.Config) {
			cfg.Keys = append(s.config.Load().Keys, config.Key{ID: id, Principal: "declared", Kind: "service_account", SHA256: fmt.Sprintf("%x", digest), Team: "platform", AllowedSourceCIDRs: []string{"192.0.2.0/24"}})
		})
	}
	csrf := strings.Split(admin, ".")[1]
	request := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	for _, id := range []string{"a", "Bootstrap.Key"} {
		path := "/api/v1/admin/keys/" + id + "/source-cidrs"
		got := adminGet(s, path, admin)
		var view keySourceCIDRsView
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.ID != id || view.Source != "yaml" {
			t.Fatal("declared key source parity", id, got.Code)
		}
		if got := request("PUT", path, `{"version":0,"allowed_source_cidrs":[]}`); got.Code != 409 {
			t.Fatal("declared policy became writable", got.Code)
		}
	}
	var team store.Team
	got := request("POST", "/api/v1/admin/teams", `{"name":"Source CIDR owners"}`)
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &team) != nil {
		t.Fatal("team create", got.Code)
	}
	var created struct {
		Key    store.ManagedKey `json:"key"`
		Secret string           `json:"secret"`
	}
	body := fmt.Sprintf(`{"alias":"network scoped","kind":"virtual","principal":"app","team":%q,"allowed_models":["public"],"scopes":["route:chat"],"allowed_source_cidrs":["192.0.2.99/24"]}`, team.ID)
	got = request("POST", "/api/v1/admin/keys", body)
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &created) != nil || len(created.Key.AllowedSourceCIDRs) != 1 || created.Key.AllowedSourceCIDRs[0] != "192.0.2.0/24" {
		t.Fatal("source key create", got.Code, got.Body.String())
	}
	path := "/api/v1/admin/keys/" + created.Key.ID + "/source-cidrs"
	policy := func() keySourceCIDRsView {
		t.Helper()
		var out keySourceCIDRsView
		got := adminGet(s, path, admin)
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatal("source policy read", got.Code)
		}
		return out
	}
	if p := policy(); p.Enabled || p.Version != 0 || p.Source != "console" {
		t.Fatal("staged policy not truthful", p)
	}
	got = request("PUT", path, `{"version":0,"allowed_source_cidrs":["2001:db8::f/64"]}`)
	if got.Code != 200 || policy().Version != 1 {
		t.Fatal("versioned policy update", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", path, admin, "wrong", `{"version":1,"allowed_source_cidrs":[]}`); got.Code != 403 {
		t.Fatal("source policy bypassed CSRF", got.Code)
	}
	if got := request("PUT", path, `{"version":0,"allowed_source_cidrs":[]}`); got.Code != 409 {
		t.Fatal("stale source version accepted", got.Code)
	}
	if got := request("PUT", path, `{"version":1,"allowed_source_cidrs":null}`); got.Code != 400 {
		t.Fatal("null source policy accepted", got.Code)
	}
	digest := sha256.Sum256([]byte(created.Secret))
	for name, lookup := range map[string]func() (*config.Key, error){"bearer": func() (*config.Key, error) { return db.LookupManagedKey(ctx, digest[:]) }, "jwt": func() (*config.Key, error) {
		return db.LookupJWTIdentity(ctx, strings.Repeat("a", 64), "subject", created.Key.ID)
	}} {
		k, err := lookup()
		if err != nil || k == nil || !k.ManagedSourceCIDRProof || len(k.AllowedSourceCIDRs) != 1 || k.AllowedSourceCIDRs[0] != "2001:db8::/64" {
			t.Fatal(name, "same-query source proof lost", err)
		}
	}
	var inventory store.InventoryPage[store.KeyInventoryItem]
	got = adminGet(s, "/api/v1/admin/keys/page", admin)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &inventory) != nil || len(inventory.Items) != 1 || inventory.Items[0].SourceCIDRVersion != 1 {
		t.Fatal("inventory omitted source policy", got.Code)
	}
	var detail IdentityDetail
	got = adminGet(s, "/api/v1/admin/keys/"+created.Key.ID+"/detail", admin)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &detail) != nil || detail.Key == nil || detail.Key.SourceCIDRVersion != 1 || len(detail.Key.AllowedSourceCIDRs) != 1 {
		t.Fatal("detail omitted source policy", got.Code)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, cidr := range []string{"198.51.100.0/24", "203.0.113.0/24"} {
		wg.Add(1)
		go func(value string) {
			defer wg.Done()
			_, err := db.SetManagedKeySourceCIDRs(ctx, created.Key.ID, []string{value}, 1, "source-concurrency", "")
			results <- err
		}(cidr)
	}
	wg.Wait()
	close(results)
	success, conflicts := 0, 0
	for err := range results {
		if err == nil {
			success++
		} else if errors.Is(err, store.ErrConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflicts != 1 {
		t.Fatal("source CAS was not atomic", success, conflicts)
	}
	before := policy()
	newDigest := sha256.Sum256([]byte("synthetic rotated network credential"))
	if _, err := db.RotateManagedKey(ctx, store.RotateManagedKeyInput{KeyID: created.Key.ID, Version: 0, OverlapSeconds: 0, ExpiresAt: time.Now().Add(time.Hour), Digest: newDigest[:], RequestID: "source-rotate"}); err != nil {
		t.Fatal(err)
	}
	k, err := db.LookupManagedKey(ctx, newDigest[:])
	if err != nil || k == nil || strings.Join(k.AllowedSourceCIDRs, ",") != strings.Join(before.AllowedSourceCIDRs, ",") || policy().Version != before.Version {
		t.Fatal("credential rotation lost parent source policy", err)
	}
	var member struct {
		User   store.ConsoleUser `json:"user"`
		Secret string            `json:"secret"`
	}
	got = request("POST", "/api/v1/admin/users", fmt.Sprintf(`{"name":"Network team admin","role":"team_admin","team_ids":[%q]}`, team.ID))
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &member) != nil {
		t.Fatal("team admin create", got.Code)
	}
	login := adminProviderRequest(s, "POST", "/api/v1/admin/login", "", "", fmt.Sprintf(`{"token":%q}`, member.Secret))
	if login.Code != 200 {
		t.Fatal("team admin login", login.Code)
	}
	cookie := login.Result().Cookies()[0].String()
	memberCSRF := strings.Split(cookie, ".")[2]
	got = adminProviderRequest(s, "PUT", path, cookie, memberCSRF, fmt.Sprintf(`{"version":%d,"allowed_source_cidrs":[]}`, before.Version))
	if got.Code != 200 {
		t.Fatal("active team admin policy update", got.Code)
	}
	if _, err := db.UpdateConsoleUser(ctx, member.User.ID, "Demoted viewer", "team_viewer", []string{team.ID}, member.User.Version, "bootstrap_admin", "source-demote"); err != nil {
		t.Fatal(err)
	}
	got = adminProviderRequest(s, "PUT", path, cookie, memberCSRF, fmt.Sprintf(`{"version":%d,"allowed_source_cidrs":["0.0.0.0/0"]}`, before.Version+1))
	if got.Code != 403 {
		t.Fatal("demoted team admin retained source writer", got.Code)
	}
	if k, err := db.LookupManagedKey(ctx, newDigest[:]); err != nil || k == nil || !k.ManagedSourceCIDRProof || k.AllowedSourceCIDRs == nil || len(k.AllowedSourceCIDRs) != 0 {
		t.Fatal("explicit clear did not retain verified empty policy", err)
	}
}
