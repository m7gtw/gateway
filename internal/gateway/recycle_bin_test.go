package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestRecycleBinListsTombstonesPostgres(t *testing.T) {
	s, _, admin := ownershipFixture(t, "http://localhost:12345/v1")
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Features["key_deletion"], c.Features["team_deletion"] = true, true
	var team struct{ ID string }
	created := adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Bin team"}`)
	if created.Code != 201 || json.Unmarshal(created.Body.Bytes(), &team) != nil {
		t.Fatal(created.Code, created.Body.String())
	}
	var key struct {
		Key struct{ ID string } `json:"key"`
	}
	k := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"bin-key","kind":"virtual","principal":"bin","team":"`+team.ID+`","allowed_models":["public"],"scopes":["route:models"]}`)
	if k.Code != 201 || json.Unmarshal(k.Body.Bytes(), &key) != nil {
		t.Fatal(k.Code, k.Body.String())
	}
	if got := adminGet(s, "/api/admin/recycle-bin", admin); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["recycle_bin"] = true })
	if got := adminGet(s, "/api/admin/recycle-bin", admin); got.Code != 200 || !strings.Contains(got.Body.String(), `"items":[]`) {
		t.Fatal("empty bin", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/keys/"+key.Key.ID+"/revoke", admin, csrf, ""); got.Code != 204 {
		t.Fatal(got.Code)
	}
	if got := adminProviderRequest(s, "DELETE", "/api/admin/keys/"+key.Key.ID, admin, csrf, ""); got.Code != 204 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "DELETE", "/api/admin/teams/"+team.ID, admin, csrf, ""); got.Code != 204 {
		t.Fatal(got.Code, got.Body.String())
	}
	bin := adminGet(s, "/api/admin/recycle-bin", admin)
	var page struct {
		Items []struct {
			Kind, ID, Name string
			DeletedBy      string `json:"deleted_by"`
			RequestID      string `json:"request_id"`
		} `json:"items"`
		Restore bool `json:"restore"`
	}
	if bin.Code != 200 || json.Unmarshal(bin.Body.Bytes(), &page) != nil || len(page.Items) != 2 || page.Restore {
		t.Fatal(bin.Code, bin.Body.String())
	}
	if page.Items[0].Kind != "team" || page.Items[1].Kind != "key" || page.Items[1].Name != "bin-key" || page.Items[0].DeletedBy == "" || page.Items[0].RequestID == "" {
		t.Fatalf("newest first with actor: %+v", page.Items)
	}
	userID, _ := namedConsoleUser(t, s, admin, csrf, "viewer")
	if got := adminProviderRequest(s, "DELETE", "/api/admin/users/"+userID, admin, csrf, ""); got.Code != 204 {
		t.Fatal("disable user", got.Code, got.Body.String())
	}
	users := adminGet(s, "/api/admin/recycle-bin?kind=user", admin)
	if users.Code != 200 || !strings.Contains(users.Body.String(), `"kind":"user"`) || !strings.Contains(users.Body.String(), userID) || !strings.Contains(users.Body.String(), `"deleted_by":"`) || strings.Contains(users.Body.String(), `"kind":"key"`) {
		t.Fatal("disabled user tombstone", users.Code, users.Body.String())
	}
	if only := adminGet(s, "/api/admin/recycle-bin?kind=key", admin); strings.Contains(only.Body.String(), `"kind":"team"`) {
		t.Fatal("kind filter", only.Body.String())
	}
	if bad := adminGet(s, "/api/admin/recycle-bin?kind=service", admin); bad.Code != 400 {
		t.Fatal("unknown kind", bad.Code)
	}
	for role, want := range map[string]bool{"admin": true, "viewer": true, "operator": false, "team_admin": false} {
		if consolePermissions(role)["recycle_bin:read"] != want {
			t.Fatal(role)
		}
	}
}
