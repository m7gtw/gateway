package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// sourcesOf returns team -> membership source for one user, as the console
// lists them.
func sourcesOf(t *testing.T, s *Server, admin, userID string) map[string]string {
	t.Helper()
	w := adminGet(s, "/api/admin/users", admin)
	var list struct {
		Data []struct {
			ID          string `json:"id"`
			Memberships []struct {
				TeamID string `json:"team_id"`
				Source string `json:"source"`
			} `json:"memberships"`
		} `json:"data"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil {
		t.Fatal("users", w.Code, w.Body.String())
	}
	for _, u := range list.Data {
		if u.ID == userID {
			out := map[string]string{}
			for _, m := range u.Memberships {
				out[m.TeamID] = m.Source
			}
			return out
		}
	}
	t.Fatal("user not listed", userID)
	return nil
}

func sameSources(got map[string]string, want map[string]string) bool {
	if len(got) != len(want) {
		return false
	}
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

// With SCIM groups: a mapped externalId adds the membership when the IdP
// adds the member, and removing the member or the group removes it.
func TestIdPTeamSyncFromSCIMPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	const token = "scim_provisioning_token_with_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(hash[:]))
	c := s.config.Load()
	c.Admin.SCIMSHA256Env = "TEST_SCIM_HASH"
	for _, flag := range []string{"scim", "scim_groups", "granular_rbac", "idp_team_sync"} {
		c.Features[flag] = true
	}
	ctx := context.Background()
	team, _ := db.CreateTeam(ctx, "SCIM synced", "scim-sync")
	s.base.Admin.IdPTeamSync = &config.IdPTeamSync{Source: "scim", Mappings: []config.IdPTeamMapping{{Group: "ext-eng", Team: team.ID}}}
	w := gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Users", token, `{"userName":"cai@example.com","externalId":"sub-cai"}`)
	var user struct{ ID string }
	json.Unmarshal(w.Body.Bytes(), &user)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = gatewaytest.SCIMRequest(s, "POST", "/scim/v2/Groups", token, `{"displayName":"Engineering","externalId":"ext-eng","members":[{"value":"`+user.ID+`"}]}`)
	var group struct{ ID string }
	json.Unmarshal(w.Body.Bytes(), &group)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := sourcesOf(t, s, admin, user.ID); !sameSources(got, map[string]string{team.ID: "idp:ext-eng"}) {
		t.Fatal("SCIM add", got)
	}
	w = gatewaytest.SCIMRequest(s, "PATCH", "/scim/v2/Groups/"+group.ID, token, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"remove","path":"members[value eq \"`+user.ID+`\"]"}]}`)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := sourcesOf(t, s, admin, user.ID); len(got) != 0 {
		t.Fatal("SCIM remove", got)
	}
	w = gatewaytest.SCIMRequest(s, "PATCH", "/scim/v2/Groups/"+group.ID, token, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"add","path":"members","value":[{"value":"`+user.ID+`"}]}]}`)
	if w.Code != 200 || !sameSources(sourcesOf(t, s, admin, user.ID), map[string]string{team.ID: "idp:ext-eng"}) {
		t.Fatal("SCIM re-add", w.Code, sourcesOf(t, s, admin, user.ID))
	}
	if w := gatewaytest.SCIMRequest(s, "DELETE", "/scim/v2/Groups/"+group.ID, token, ""); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if got := sourcesOf(t, s, admin, user.ID); len(got) != 0 {
		t.Fatal("SCIM group deletion", got)
	}
}

// scimSyncWorld is a gateway with SCIM groups and IdP team sync from SCIM
// on, teams named by the mapping's groups, and helpers that provision users
// and groups and read memberships.
type scimSyncWorld struct {
	s     *Server
	db    *store.Store
	admin string
	teams map[string]string
}

const scimSyncToken = "scim_provisioning_token_with_entropy"

func newSCIMSyncWorld(t *testing.T, groups ...string) *scimSyncWorld {
	t.Helper()
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	hash := sha256.Sum256([]byte(scimSyncToken))
	t.Setenv("TEST_SCIM_HASH", hex.EncodeToString(hash[:]))
	c := s.config.Load()
	c.Admin.SCIMSHA256Env = "TEST_SCIM_HASH"
	for _, flag := range []string{"scim", "scim_groups", "granular_rbac", "idp_team_sync"} {
		c.Features[flag] = true
	}
	w := &scimSyncWorld{s: s, db: db, admin: admin, teams: map[string]string{}}
	mappings := []config.IdPTeamMapping{}
	for i, group := range groups {
		team, err := db.CreateTeam(context.Background(), "SCIM team "+group, "scim-team-"+strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		w.teams[group] = team.ID
		mappings = append(mappings, config.IdPTeamMapping{Group: group, Team: team.ID})
	}
	s.base.Admin.IdPTeamSync = &config.IdPTeamSync{Source: "scim", Mappings: mappings}
	return w
}

func (w *scimSyncWorld) user(t *testing.T, name string) string {
	t.Helper()
	got := gatewaytest.SCIMRequest(w.s, "POST", "/scim/v2/Users", scimSyncToken, `{"userName":"`+name+`@example.com","externalId":"sub-`+name+`"}`)
	var u struct{ ID string }
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &u) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	return u.ID
}

func (w *scimSyncWorld) group(t *testing.T, body string) string {
	t.Helper()
	got := gatewaytest.SCIMRequest(w.s, "POST", "/scim/v2/Groups", scimSyncToken, body)
	var g struct{ ID string }
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &g) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	return g.ID
}

func (w *scimSyncWorld) patch(t *testing.T, group, operations string) {
	t.Helper()
	if got := gatewaytest.SCIMRequest(w.s, "PATCH", "/scim/v2/Groups/"+group, scimSyncToken, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":`+operations+`}`); got.Code != 200 {
		t.Fatal("patch", got.Code, got.Body.String())
	}
}
