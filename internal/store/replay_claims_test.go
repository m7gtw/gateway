package store

import (
	"fmt"
	"strings"
	"testing"
)

// Migration 451 and the replay claims. A key is claimed once per operator
// and team: the second claim is refused and names the first, whose replay
// is recorded when it is answered; another operator, or another team, has
// keys of its own. The step runs twice without a change, and again after
// its table is gone.
func TestReplayClaimsPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	digest := strings.Repeat("ab", 32)
	for _, bad := range []string{
		`INSERT INTO gateway_request_replay_claims(team_id,actor,key_sha256,original_request_id) VALUES('t','a','not-a-digest','r')`,
		`INSERT INTO gateway_request_replay_claims(team_id,actor,key_sha256,original_request_id) VALUES('t','a','` + digest + `','')`,
	} {
		if _, err := s.pool.Exec(ctx, bad); err == nil {
			t.Fatalf("fresh: %s was accepted", bad)
		}
	}
	claim := ReplayClaim{TeamID: "acme", Actor: "console:ana", KeySHA256: digest, OriginalRequestID: "req-1"}
	if claimed, _, err := s.ClaimReplay(ctx, claim); err != nil || !claimed {
		t.Fatal("first claim", claimed, err)
	}
	claimed, earlier, err := s.ClaimReplay(ctx, ReplayClaim{TeamID: "acme", Actor: "console:ana", KeySHA256: digest, OriginalRequestID: "req-2"})
	if err != nil || claimed || earlier.OriginalRequestID != "req-1" || earlier.ReplayRequestID != "" {
		t.Fatalf("second claim: %v %+v %v", claimed, earlier, err)
	}
	claim.ReplayRequestID, claim.Status = "req-replay", 200
	for write := 1; write <= 2; write++ {
		if err := s.FinishReplayClaim(ctx, claim); err != nil {
			t.Fatal(err)
		}
	}
	if _, earlier, _ = s.ClaimReplay(ctx, claim); earlier.ReplayRequestID != "req-replay" || earlier.Status != 200 {
		t.Fatalf("the earlier replay: %+v", earlier)
	}
	for _, other := range []ReplayClaim{{TeamID: "acme", Actor: "console:bo", KeySHA256: digest, OriginalRequestID: "req-1"}, {TeamID: "globex", Actor: "console:ana", KeySHA256: digest, OriginalRequestID: "req-1"}} {
		if claimed, _, err := s.ClaimReplay(ctx, other); err != nil || !claimed {
			t.Fatalf("%+v: %v %v", other, claimed, err)
		}
	}
	// A claim past the window is forgotten when the operator claims again,
	// and its key replays again.
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_request_replay_claims SET created_at=clock_timestamp() - interval '25 hours' WHERE team_id='acme' AND actor='console:ana'`); err != nil {
		t.Fatal(err)
	}
	if claimed, _, err := s.ClaimReplay(ctx, claim); err != nil || !claimed {
		t.Fatal("a key past the window", claimed, err)
	}
	if claimed, _, err := s.ClaimReplay(ctx, claim); err != nil || claimed {
		t.Fatal("the key claimed again within the window", claimed, err)
	}
	count := func() (versions, rows int) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_schema_migrations WHERE version=451),(SELECT count(*) FROM gateway_request_replay_claims)`).Scan(&versions, &rows); err != nil {
			t.Fatal(err)
		}
		return versions, rows
	}
	migrate := func() {
		t.Helper()
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = migrateReplayClaims(ctx, tx); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for run := 1; run <= 2; run++ {
		migrate()
		if versions, rows := count(); versions != 1 || rows != 3 {
			t.Fatal("run", run, versions, rows)
		}
	}
	// An upgrade from a database without the step.
	if _, err = s.pool.Exec(ctx, `DROP TABLE gateway_request_replay_claims; DELETE FROM gateway_schema_migrations WHERE version=451`); err != nil {
		t.Fatal(err)
	}
	migrate()
	if versions, rows := count(); versions != 1 || rows != 0 {
		t.Fatal("upgraded", versions, rows)
	}
}

// A claim leaves the table: released when its replay sent nothing (an
// answered one stays), swept past the 24-hour window for every operator and
// team, and removed with its team's deletion.
func TestReplayClaimsAreRemovedPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	claim := func(team, actor string, n int) ReplayClaim {
		t.Helper()
		c := ReplayClaim{TeamID: team, Actor: actor, KeySHA256: fmt.Sprintf("%064x", n), OriginalRequestID: fmt.Sprintf("req-%d", n)}
		if claimed, _, err := s.ClaimReplay(ctx, c); err != nil || !claimed {
			t.Fatal("claim", c, claimed, err)
		}
		return c
	}
	count := func(where string, args ...any) int {
		t.Helper()
		var n int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_request_replay_claims WHERE `+where, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Released: the same key claims again. Answered, even with an error:
	// the release leaves it.
	sent := claim("acme", "console:ana", 1)
	if err := s.ReleaseReplayClaim(ctx, sent); err != nil || count(`key_sha256=$1`, sent.KeySHA256) != 0 {
		t.Fatal("release", err)
	}
	claim("acme", "console:ana", 1)
	sent.ReplayRequestID, sent.Status = "req-replay", 502
	if err := s.FinishReplayClaim(ctx, sent); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseReplayClaim(ctx, sent); err != nil || count(`key_sha256=$1`, sent.KeySHA256) != 1 {
		t.Fatal("an answered claim was released", err)
	}
	// Swept past the window, whoever claimed it and wherever; fresh ones
	// stay. A second pass removes nothing.
	old := []ReplayClaim{claim("acme", "console:bo", 2), claim("globex", "console:cy", 3)}
	fresh := claim("globex", "console:cy", 4)
	for _, c := range old {
		if _, err := s.pool.Exec(ctx, `UPDATE gateway_request_replay_claims SET created_at=clock_timestamp()-interval '25 hours' WHERE key_sha256=$1`, c.KeySHA256); err != nil {
			t.Fatal(err)
		}
	}
	for pass, want := range []int64{2, 0} {
		if n, more, err := s.PurgeReplayClaims(ctx); err != nil || n != want || more {
			t.Fatal("pass", pass, n, more, err)
		}
	}
	if count(`true`) != 2 || count(`key_sha256=$1`, fresh.KeySHA256) != 1 {
		t.Fatal("the sweep removed a claim within the window")
	}
	// A deleted team's claims go with it.
	team, err := s.CreateTeam(ctx, "Replays", "replay-claims-team")
	if err != nil {
		t.Fatal(err)
	}
	claim(team.ID, "console:ana", 5)
	if err := s.DeleteTeam(ctx, team.ID, "replay-claims-delete"); err != nil {
		t.Fatal(err)
	}
	if count(`team_id=$1`, team.ID) != 0 || count(`true`) != 2 {
		t.Fatal("team deletion")
	}
}
