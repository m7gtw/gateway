package teamconsole

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// The read of a team administrator's team policies (teamAdminModels, with
// team_policy_enforcement) had a fixed 2 s bound: a database that held
// gateway_team_policy_overrides longer answered the console 503. It now
// takes the admin step bound (storage.database.admin_timeout, 30 s in the
// fixture): held 3.6 s, the team administrator still gets the models its
// team's policy allows.
func TestTeamConsoleStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	s, db, admin := gatewaytest.OwnershipFixture(t, gateway.New, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	created := gatewaytest.AdminRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Acme"}`)
	var team store.Team
	if created.Code != 201 || json.Unmarshal(created.Body.Bytes(), &team) != nil {
		t.Fatal("team", created.Code, created.Body.String())
	}
	if _, err := db.SetTeamPolicy(t.Context(), config.TeamPolicy{Team: team.ID, AllowedModels: []string{"public"}, Scopes: []string{}}, team.Version, "bounds-test"); err != nil {
		t.Fatal(err)
	}
	_, teamAdmin := gatewaytest.NamedConsoleUser(t, s, admin, csrf, "team_admin", team.ID)
	base := gatewaytest.Running(s)
	base.Features["team_policy_enforcement"] = true

	r := httptest.NewRequest("GET", "/api/admin/config", nil)
	r.Header.Set("Cookie", teamAdmin)
	w := httptest.NewRecorder()
	released := gatewaytest.HoldTables(t, 3600*time.Millisecond, "gateway_team_policy_overrides")
	start := time.Now()
	models, ok := teamAdminModels(gatewaytest.Host(s).(eehooks.TeamConsoleHost), w, r, base)
	took := time.Since(start)
	<-released
	if !ok || len(models) != 1 || models[0]["id"] != "public" {
		t.Fatalf("team policies held 3.6 s: ok %v after %v, models %v, answer %d %s", ok, took, models, w.Code, w.Body.String())
	}
	if took < 3*time.Second {
		t.Fatal("the read did not wait for the held table", took)
	}
}
