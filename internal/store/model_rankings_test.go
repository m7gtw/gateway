package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"strings"
	"sync"
	"testing"
)

func TestModelRankingsMigration105AndCASPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	expected := migrationCatalog(t, ctx, s)
	history := pendingMigrationHistory(t, ctx, s)
	if _, ok := history[105]; !ok {
		t.Fatal("schema105 missing")
	}
	if _, e := s.pool.Exec(ctx, `DROP TABLE gateway_model_rankings_override;DELETE FROM gateway_schema_migrations WHERE version=105`); e != nil {
		t.Fatal(e)
	}
	if e := s.migrate(ctx); e != nil {
		t.Fatal(e)
	}
	if migrationCatalog(t, ctx, s) != expected {
		t.Fatal("fresh/104 upgrade schema differs")
	}
	afterhistory := pendingMigrationHistory(t, ctx, s)
	for id, stamp := range history {
		if id != 105 && afterhistory[id] != stamp {
			t.Fatal("prior history changed")
		}
	}
	before, e := s.ControlSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	value := config.ModelRankingsPolicy{FetchTimeout: "30s", CacheTTL: "15m"}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, e = s.SetModelRankingsPolicy(cancelled, &value, before.Version, "cancelled"); e == nil {
		t.Fatal("cancelled mutation")
	}
	if _, e = s.SetModelRankingsPolicy(ctx, &config.ModelRankingsPolicy{}, before.Version, "blank"); e == nil {
		t.Fatal("blank mutation")
	}
	var wg sync.WaitGroup
	out := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.SetModelRankingsPolicy(WithAuditActor(ctx, "rankings-author"), &value, before.Version, "rankings-cas")
			out <- err
		}()
	}
	wg.Wait()
	close(out)
	success, conflict := 0, 0
	for err := range out {
		if err == nil {
			success++
		} else if errors.Is(err, ErrConflict) {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatal("CAS", success, conflict)
	}
	current, e := s.ControlSnapshot(ctx)
	if e != nil || current.ModelRankings == nil || current.ModelRankings.CacheTTL != "15m" {
		t.Fatal("persisted settings", e)
	}
	var actor, request string
	if e = s.pool.QueryRow(ctx, `SELECT actor,request_id FROM gateway_control_audit WHERE target_id='model_rankings' AND version=$1`, current.Version).Scan(&actor, &request); e != nil || actor != "rankings-author" || request != "rankings-cas" {
		t.Fatal("audit correlation", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_model_rankings_override SET body='{"secret-canary":true}'::jsonb WHERE id=1`); e != nil {
		t.Fatal(e)
	}
	if _, e = s.ControlSnapshot(ctx); e == nil || strings.Contains(e.Error(), "secret-canary") {
		t.Fatal("corrupt policy not fail closed")
	}
	version, e := s.SetModelRankingsPolicy(ctx, nil, current.Version, "revert")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SetModelRankingsPolicy(ctx, nil, version, "missing"); !errors.Is(e, ErrModelRankingsPolicyNotFound) {
		t.Fatal("missing revert")
	}
}
