package routeexperiments

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// The watcher's read of the running guarded experiments
// (watchRouteExperiments) had a fixed 5 s bound: a database that held
// gateway_route_experiments longer skipped the whole pass, so an
// experiment whose canary was removed kept running. It now takes the
// background step bound (storage.database.background_timeout, 30 s in the
// fixture): held 5.6 s, the pass reads the experiment and ends it.
func TestRouteExperimentStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	s, db, admin := gatewaytest.OwnershipFixture(t, gateway.New, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	created := gatewaytest.AdminRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Acme"}`)
	var team store.Team
	if created.Code != 201 || json.Unmarshal(created.Body.Bytes(), &team) != nil {
		t.Fatal("team", created.Code, created.Body.String())
	}
	ctx := t.Context()
	// The alias has no canary: the watcher's judgement ends the
	// experiment as stopped, canary_removed.
	x, err := db.CreateRouteExperiment(ctx, store.RouteExperiment{ID: "rx_" + strings.Repeat("ab", 12), TeamID: team.ID, Name: "bounds", Alias: "public", EvaluatorID: "ev_bounds", MinSamples: 5, MaxDrop: 10, WindowMinutes: 60, GuardedRollback: true}, false, "bounds-test")
	if err != nil {
		t.Fatal(err)
	}
	c := gatewaytest.Running(s)
	for _, f := range []string{routeExperimentsFlag, "canary_routing", "evaluators", "span_store"} {
		c.Features[f] = true
	}
	m := &module{h: gatewaytest.Host(s).(eehooks.RouteExperimentHost)}
	released := gatewaytest.HoldTables(t, 5600*time.Millisecond, "gateway_route_experiments")
	start := time.Now()
	m.watchRouteExperiments(ctx, c, time.Now())
	took := time.Since(start)
	<-released
	got, err := db.RouteExperimentByID(ctx, x.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.RouteExperimentStopped || got.StatusReason != "canary_removed" {
		t.Fatalf("a watcher pass held 5.6 s left the experiment %s (%q) after %v", got.Status, got.StatusReason, took)
	}
	if took < 5*time.Second {
		t.Fatal("the pass did not wait for the held table", took)
	}
}
