package store

import (
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// The epoch of a policy for public links is kept in the database, one row
// a policy: the first report inserts it and every later one, from any
// replica, finds it again, so a replica that loaded its policy before a
// newer policy made a link never takes an epoch newer than that link. A
// policy first run later gets a later epoch. A policy that comes back keeps
// its epoch while a replica still runs a later one, and gets a new one once
// it has run for five minutes with none, or as soon as a replica that
// loaded it after the later one was deployed reports it: one new epoch,
// however many such replicas report it. A settings change makes its policy
// the newest; its revert changes no epoch.
func TestArtifactLinkEpochIsKeptPerPolicyPostgres(t *testing.T) {
	s, ctx := artifactWorld(t)
	older := artifactPolicy()
	newer := older
	newer.PublicLinks, newer.MaxAudience = true, config.ArtifactAudiencePublic
	// A replica that loaded its policy an hour ago, and one loading it now.
	early, now := time.Hour, time.Duration(0)
	epoch := func(p config.ArtifactsPolicy, loaded *time.Duration) time.Time {
		t.Helper()
		if err := s.ReportArtifactLinkPolicy(ctx, p, loaded); err != nil {
			t.Fatal(err)
		}
		var e time.Time
		if err := s.pool.QueryRow(ctx, `SELECT epoch FROM gateway_artifact_link_policies WHERE policy=$1`, p.LinkPolicyID()).Scan(&e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	first := epoch(older, &early)
	spelled := older
	spelled.AudienceCaps = config.ArtifactAudienceCaps{Organizations: map[string]string{}, Teams: map[string]string{}}
	if again, other := epoch(older, &early), epoch(spelled, nil); !again.Equal(first) || !other.Equal(first) {
		t.Fatal("the same policy got another epoch:", first, again, other)
	}
	later := epoch(newer, &now)
	if !later.After(first) {
		t.Fatal("a policy first run later:", first, later)
	}
	// A replica on the older policy that loaded it before the newer one
	// came, whenever it reports it: the epoch it already had.
	if got := epoch(older, &early); !got.Equal(first) {
		t.Fatal("a stale replica took a new epoch:", got)
	}
	run := func(p config.ArtifactsPolicy, seen, alive string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `UPDATE gateway_artifact_link_policies SET seen_at=now()-$2::interval,alive_since=now()-$3::interval WHERE policy=$1`, p.LinkPolicyID(), seen, alive); err != nil {
			t.Fatal(err)
		}
	}
	// The older policy has run for ten minutes, while a replica still runs
	// the newer one: a deploy that may be leaving it.
	run(older, "1 minute", "10 minutes")
	run(newer, "1 minute", "1 minute")
	if got := epoch(older, &early); !got.Equal(first) {
		t.Fatal("a policy still followed by a later one took a new epoch:", got)
	}
	// No replica ran the newer policy for six minutes: the deploy went back.
	run(older, "1 minute", "10 minutes")
	run(newer, "6 minutes", "20 minutes")
	back := epoch(older, &early)
	if !back.After(later) {
		t.Fatal("a policy that came back kept its epoch:", back, later)
	}
	if got := epoch(older, &early); !got.Equal(back) {
		t.Fatal("the epoch of a policy that came back moved again:", got)
	}
	// A deploy that goes back to the newer policy while the older one still
	// runs: its replicas load it now, and the first one makes it the newest.
	run(newer, "1 minute", "20 minutes")
	if got := epoch(newer, &early); !got.Equal(later) {
		t.Fatal("a replica that loaded the newer policy before the older one came back took a new epoch:", got)
	}
	returned := epoch(newer, &now)
	if !returned.After(back) {
		t.Fatal("a deploy that went back kept the earlier epoch:", returned, back)
	}
	if got := epoch(newer, &now); !got.Equal(returned) {
		t.Fatal("a second replica of the deploy that went back moved the epoch again:", got)
	}
	// A settings change: its policy is the newest as it commits. Its revert
	// changes no epoch: each replica's YAML policy keeps its own.
	version, _, err := s.SetArtifactsPolicy(ctx, &older, 0, "req-set")
	if err != nil {
		t.Fatal(err)
	}
	set := epoch(older, nil)
	if !set.After(returned) {
		t.Fatal("a settings change kept an older epoch:", set, returned)
	}
	epochs := func() string {
		t.Helper()
		var all string
		if err := s.pool.QueryRow(ctx, `SELECT string_agg(policy||'='||epoch::text,',' ORDER BY policy) FROM gateway_artifact_link_policies`).Scan(&all); err != nil {
			t.Fatal(err)
		}
		return all
	}
	before := epochs()
	if _, reverted, err := s.SetArtifactsPolicy(ctx, nil, version, "req-revert"); err != nil || !reverted {
		t.Fatal("revert:", reverted, err)
	}
	if after := epochs(); after != before {
		t.Fatal("a revert changed the epochs:", before, after)
	}
}

// Migrations 456 and 457 on an upgrade from 455: the table of policy
// epochs and the index of pending objects by age are created, the SCIM
// groups keep every row with no recorded mapping, and a second run changes
// nothing.
func TestArtifactLinkPoliciesAndSCIMMappingMigrationsPostgres(t *testing.T) {
	s, ctx := artifactWorld(t)
	if _, err := s.pool.Exec(ctx, `DROP TABLE gateway_artifact_link_policies;
DROP INDEX gateway_artifact_pending_objects_created_idx;
ALTER TABLE gateway_scim_groups DROP COLUMN team_sync_mapping;
INSERT INTO gateway_scim_groups(display_name) VALUES('Engineering');
DELETE FROM gateway_schema_migrations WHERE version IN(456,457)`); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = migrateArtifactLinkPolicies(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = migrateSCIMGroupTeamSyncMapping(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var groups, indexes, versions int
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_scim_groups WHERE team_sync_mapping IS NULL),
 (SELECT count(*) FROM pg_indexes WHERE indexname='gateway_artifact_pending_objects_created_idx'),
 (SELECT count(*) FROM gateway_schema_migrations WHERE version IN(456,457))`).Scan(&groups, &indexes, &versions); err != nil || groups != 1 || indexes != 1 || versions != 2 {
		t.Fatal("after the upgrade:", groups, indexes, versions, err)
	}
	for _, statement := range []string{
		`INSERT INTO gateway_artifact_link_policies(policy,epoch,seen_at,alive_since) VALUES('not-hex',now(),now(),now())`,
		`INSERT INTO gateway_artifact_link_policies(policy,epoch,seen_at,alive_since) VALUES(repeat('a',64),now(),now()-interval '1 minute',now())`,
		`UPDATE gateway_scim_groups SET team_sync_mapping='short'`,
	} {
		if _, err := s.pool.Exec(ctx, statement); err == nil {
			t.Errorf("accepted: %s", statement)
		}
	}
}
