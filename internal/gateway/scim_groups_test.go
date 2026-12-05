package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestSCIMGroupsMapToTeamsOnlyWhenBoundPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	const token = "scim_provisioning_token_with_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(hash[:]))
	c := s.config.Load()
	c.Admin.SCIMSHA256Env = "TEST_SCIM_HASH"
	c.Features["scim"], c.Features["granular_rbac"] = true, true
	if w := gatewaytest.SCIMRequest(s, "GET", "/scim/v2/Groups", token, ""); w.Code != 404 {
		t.Fatalf("groups visible with scim_groups off: %d", w.Code)
	}
	c.Features["scim_groups"] = true
	ctx := context.Background()
	research, err := db.CreateTeam(ctx, "research", "req")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := db.CreateTeam(ctx, "other", "req")
	newUser := func(name string) string {
		w := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Users", token, `{"userName":"`+name+`@example.com","externalId":"sub-`+name+`"}`)
		var u struct{ ID string }
		json.Unmarshal(w.Body.Bytes(), &u)
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body.String())
		}
		return u.ID
	}
	ana, bia := newUser("ana"), newUser("bia")
	teams := func(id string) (map[string]bool, int64) {
		w := adminGet(s, "/api/admin/users", admin)
		var list struct {
			Data []struct {
				ID      string   `json:"id"`
				TeamIDs []string `json:"team_ids"`
				Version int64    `json:"version"`
			} `json:"data"`
		}
		json.Unmarshal(w.Body.Bytes(), &list)
		for _, u := range list.Data {
			if u.ID == id {
				out := map[string]bool{}
				for _, t := range u.TeamIDs {
					out[t] = true
				}
				return out, u.Version
			}
		}
		t.Fatalf("user %s not listed", id)
		return nil, 0
	}
	created := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Groups", token, `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"Engineers","externalId":"grp-1","members":[{"value":"`+ana+`"}]}`)
	var group struct {
		ID      string `json:"id"`
		Members []struct {
			Value string `json:"value"`
		} `json:"members"`
	}
	json.Unmarshal(created.Body.Bytes(), &group)
	if created.Code != 201 || len(group.Members) != 1 {
		t.Fatal(created.Code, created.Body.String())
	}
	// Unbound: the IdP alone grants nothing.
	if got, _ := teams(ana); len(got) != 0 {
		t.Fatalf("unbound group granted %v", got)
	}
	bind := func(team string) int {
		return adminProviderRequest(s, "PUT", "/api/admin/scim-groups/"+group.ID+"/team", admin, csrf, `{"team_id":"`+team+`"}`).Code
	}
	if code := bind(research.ID); code != 200 {
		t.Fatalf("bind %d", code)
	}
	if got, _ := teams(ana); !got[research.ID] {
		t.Fatal("bound group did not grant its team")
	}
	if got, _ := teams(bia); got[research.ID] {
		t.Fatal("non-member got the team")
	}
	patch := func(body string) int {
		return gatewaytest.SCIMRequest(s, "PATCH", "/scim/v2/Groups/"+group.ID, token, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[`+body+`]}`).Code
	}
	if code := patch(`{"op":"add","path":"members","value":[{"value":"` + bia + `"}]}`); code != 200 {
		t.Fatalf("add %d", code)
	}
	if code := patch(`{"op":"remove","path":"members[value eq \"` + ana + `\"]"}`); code != 200 {
		t.Fatalf("remove %d", code)
	}
	if a, _ := teams(ana); a[research.ID] {
		t.Fatal("removed member kept the team")
	}
	// The console editor shows effective teams; saving them must not freeze
	// the group grant as a manual membership.
	got, version := teams(bia)
	if !got[research.ID] {
		t.Fatal("added member has no team")
	}
	if w := adminProviderRequest(s, "PUT", "/api/admin/users/"+bia, admin, csrf, `{"version":`+itoa64(version)+`,"name":"bia@example.com","role":"user","team_ids":["`+research.ID+`","`+other.ID+`"]}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if code := patch(`{"op":"replace","path":"members","value":[]}`); code != 200 {
		t.Fatalf("replace %d", code)
	}
	if got, _ := teams(bia); got[research.ID] || !got[other.ID] {
		t.Fatalf("after leaving the group bia has %v; want only the manual team", got)
	}
	// Members must be SCIM users; a filter and the rename work.
	manual, _ := namedConsoleUser(t, s, admin, csrf, "viewer")
	if code := patch(`{"op":"add","path":"members","value":[{"value":"` + manual + `"}]}`); code != 400 {
		t.Fatalf("non-SCIM member: %d", code)
	}
	if code := patch(`{"op":"replace","value":{"displayName":"Eng"}}`); code != 200 {
		t.Fatalf("rename %d", code)
	}
	if w := gatewaytest.SCIMRequest(s, "GET", "/scim/v2/Groups?filter="+urlQuery(`displayName eq "Eng"`), token, ""); !strings.Contains(w.Body.String(), `"totalResults":1`) {
		t.Fatalf("filter: %s", w.Body.String())
	}
	if code := bind("missing-team"); code != 422 {
		t.Fatalf("bind to unknown team: %d", code)
	}
	if w := gatewaytest.SCIMRequest(s, "DELETE", "/scim/v2/Groups/"+group.ID, token, ""); w.Code != 204 {
		t.Fatalf("delete %d", w.Code)
	}
}

func itoa64(v int64) string { return strconv.FormatInt(v, 10) }

func urlQuery(v string) string { return url.QueryEscape(v) }

// authentik sends two creates for one person in the same millisecond; the
// loser of the unique-index race must get 409 (reconcilable), never 500.
func TestSCIMConcurrentCreatesConflictCleanlyPostgres(t *testing.T) {
	s, _, _ := ownershipFixture(t, "http://127.0.0.1:1")
	const token = "scim_provisioning_token_with_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(hash[:]))
	c := s.config.Load()
	c.Admin.SCIMSHA256Env = "TEST_SCIM_HASH"
	c.Features["scim"], c.Features["granular_rbac"], c.Features["scim_groups"] = true, true, true
	for _, tc := range []struct{ path, body string }{
		{"/scim/v2/Users", `{"userName":"race@example.com","externalId":"sub-race"}`},
		{"/scim/v2/Groups", `{"displayName":"Racers","externalId":"grp-race"}`},
	} {
		codes := make(chan int, 8)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				codes <- gatewaytest.SCIMRequest(s, "POST", tc.path, token, tc.body).Code
			}()
		}
		close(start)
		wg.Wait()
		close(codes)
		count := map[int]int{}
		for code := range codes {
			count[code]++
		}
		if count[201] != 1 || count[409] != 7 {
			t.Fatalf("%s: %v; want one 201 and seven 409", tc.path, count)
		}
	}
}
