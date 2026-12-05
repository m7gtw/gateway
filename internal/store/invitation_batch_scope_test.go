package store

import (
	"crypto/sha256"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

// A bulk import key is the importing organization's: two organizations
// (and a global administrator) that choose the same key and row each keep
// their own invitation, and a retry returns that one. Migration 420 moves
// a database from the gateway-wide key to this one, keeps the rows it
// finds, and a second run changes nothing.
func TestInvitationBatchKeyIsTheOrganizationsPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	team := func(name string) (string, string) {
		t.Helper()
		tm, err := s.CreateTeam(ctx, name, "batch-"+name)
		if err != nil {
			t.Fatal(err)
		}
		org, err := s.CreateOrganization(ctx, "Org "+name, false, nil, "batch-org-"+name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.MoveTeam(ctx, tm.ID, org.ID, tm.Version, "batch-move-"+name); err != nil {
			t.Fatal(err)
		}
		return tm.ID, org.ID
	}
	teamX, orgX := team("x")
	teamY, orgY := team("y")
	var n atomic.Int32
	create := func(org, teamID, key string) (Invitation, bool, error) {
		i := n.Add(1)
		c := ctx
		if org != "" {
			c = WithOrganizationScope(ctx, org)
		}
		digest := sha256.Sum256([]byte(fmt.Sprint("batch token ", i)))
		return s.CreateInvitationDelivered(c, fmt.Sprintf("inv_batch%03d", i), "Batch row", "team_viewer", []string{teamID}, nil, digest[:], time.Now().Add(time.Hour), key, 1, InvitationDelivery{}, "admin", "batch-req")
	}
	invite := func(org, teamID, key string) (Invitation, bool) {
		t.Helper()
		inv, created, err := create(org, teamID, key)
		if err != nil {
			t.Fatal(org, key, err)
		}
		return inv, created
	}

	// The upgrade: back to the gateway-wide key, a row of that form, then
	// the migration, twice.
	if _, err := s.pool.Exec(ctx, `DROP INDEX gateway_console_invitations_batch_idx;
ALTER TABLE gateway_console_invitations ADD CONSTRAINT gateway_console_invitations_batch_key_batch_row_key UNIQUE(batch_key,batch_row);
DELETE FROM gateway_schema_migrations WHERE version=420`); err != nil {
		t.Fatal(err)
	}
	legacy, created := invite(orgX, teamX, "legacy-key")
	legacyGlobal, createdGlobal := invite("", teamY, "legacy-global")
	if !created || !createdGlobal || legacyGlobal.OrganizationID != "" {
		t.Fatal("legacy rows", created, createdGlobal, legacyGlobal.OrganizationID)
	}
	for run := 1; run <= 2; run++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if run == 2 {
			if _, err = tx.Exec(ctx, `DELETE FROM gateway_schema_migrations WHERE version=420`); err != nil {
				t.Fatal(err)
			}
		}
		if err = migrateInvitationBatchScope(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var indexes, constraints int
		if err = s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_indexes WHERE indexname='gateway_console_invitations_batch_idx'),
 (SELECT count(*) FROM pg_constraint WHERE conname='gateway_console_invitations_batch_key_batch_row_key')`).Scan(&indexes, &constraints); err != nil || indexes != 1 || constraints != 0 {
			t.Fatal("run", run, indexes, constraints, err)
		}
	}
	if again, created := invite(orgX, teamX, "legacy-key"); created || again.ID != legacy.ID {
		t.Fatal("a row from before the migration is still its batch's", again.ID, legacy.ID, created)
	}
	if again, created := invite("", teamY, "legacy-global"); created || again.ID != legacyGlobal.ID {
		t.Fatal("a row with no organization from before the migration is still its batch's", again.ID, legacyGlobal.ID, created)
	}

	// Two organizations and a global administrator, one key and row.
	x, createdX := invite(orgX, teamX, "shared-key")
	y, createdY := invite(orgY, teamY, "shared-key")
	g, createdG := invite("", teamY, "shared-key")
	if !createdX || !createdY || !createdG || x.ID == y.ID || y.ID == g.ID || x.OrganizationID != orgX || y.OrganizationID != orgY || g.OrganizationID != "" {
		t.Fatal("each scope keeps its own row", x, y, g)
	}
	for _, want := range []struct {
		org, team string
		inv       Invitation
	}{{orgX, teamX, x}, {orgY, teamY, y}, {"", teamY, g}} {
		if again, created := invite(want.org, want.team, "shared-key"); created || again.ID != want.inv.ID {
			t.Fatal("a retry returns the scope's own row", want.org, again.ID, want.inv.ID, created)
		}
	}

	// A retry racing the first attempt: the first holds its row
	// uncommitted, the retry's insert waits on the key, and once the first
	// commits the retry returns that row instead of failing.
	first, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(ctx)
	digest := sha256.Sum256([]byte("racing first attempt"))
	if _, err = first.Exec(ctx, `INSERT INTO gateway_console_invitations(id,name,role,team_ids,roles,token_sha256,created_by,expires_at,batch_key,batch_row,organization_id)
 VALUES('inv_batchrace','Batch row','team_viewer',ARRAY[$1],'{}',$2,'admin',now()+interval '1 hour','race-key',1,$3)`, teamY, digest[:], orgY); err != nil {
		t.Fatal(err)
	}
	type result struct {
		inv     Invitation
		created bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		inv, created, err := create(orgY, teamY, "race-key")
		done <- result{inv, created, err}
	}()
	waiting := false
	for i := 0; i < 500 && !waiting; i++ {
		if err = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if !waiting {
			select {
			case r := <-done:
				t.Fatal("the retry finished before the first attempt committed", r.inv.ID, r.created, r.err)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	if !waiting {
		t.Fatal("the retry never waited on the first attempt's key")
	}
	if err = first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.err != nil || r.created || r.inv.ID != "inv_batchrace" {
		t.Fatal("the racing retry returns the first attempt's row", r.inv.ID, r.created, r.err)
	}
}
