package store

import (
	"errors"
	"runtime"
	"testing"
)

func TestOrganizationTargetDeletionCannotAcquireTeamPostgres(t *testing.T) {
	for _, kind := range []string{"create", "move"} {
		t.Run(kind, func(t *testing.T) {
			db, ctx := inventoryTestStore(t)
			target, err := db.CreateOrganization(ctx, "Deletion target", true, []string{"restricted"}, "org-race-target")
			if err != nil {
				t.Fatal(err)
			}
			var team Team
			if kind == "move" {
				team, err = db.CreateTeam(ctx, "Existing team", "org-race-existing")
				if err != nil {
					t.Fatal(err)
				}
			}
			deleting, err := db.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer deleting.Rollback(ctx)
			var id string
			if err = deleting.QueryRow(ctx, `SELECT id FROM gateway_organizations WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, target.ID).Scan(&id); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				if kind == "create" {
					_, e := db.CreateTeamInOrganization(ctx, "Concurrent team", target.ID, "org-race-create")
					done <- e
				} else {
					_, e := db.MoveTeam(ctx, team.ID, target.ID, team.Version, "org-race-move")
					done <- e
				}
			}()
			// Observe the engine's actual blocking edge, not a timing/sleep guess.
			for {
				var blocked bool
				if err = db.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity a WHERE a.datname=current_database() AND $1::int=ANY(pg_blocking_pids(a.pid)))`, int32(deleting.Conn().PgConn().PID())).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("team mutation bypassed held organization authority: %v", err)
				default:
				}
				runtime.Gosched()
			}
			// Complete the competing logical-deletion transaction while its organization
			// lock is held; normal DeleteOrganization API behavior has separate coverage.
			if _, err = deleting.Exec(ctx, `UPDATE gateway_organizations SET deleted_at=now(),version=version+1 WHERE id=$1`, target.ID); err != nil {
				t.Fatal(err)
			}
			if _, err = deleting.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES('organization.delete',$1,'bootstrap_admin','org-race-delete')`, target.ID); err != nil {
				t.Fatal(err)
			}
			if err = deleting.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err = <-done; !errors.Is(err, ErrIdentityNotFound) {
				t.Fatalf("team linked after target deletion: %v", err)
			}
			var attached, auditRows int
			if err = db.pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM gateway_teams WHERE organization_id=$1 AND deleted_at IS NULL),(SELECT COUNT(*) FROM gateway_identity_audit WHERE request_id IN('org-race-create','org-race-move'))`, target.ID).Scan(&attached, &auditRows); err != nil {
				t.Fatal(err)
			}
			if attached != 0 || auditRows != 0 {
				t.Fatal("refused team link changed state or audit")
			}
			if kind == "move" {
				var organization string
				var version int64
				if err = db.pool.QueryRow(ctx, `SELECT organization_id,version FROM gateway_teams WHERE id=$1`, team.ID).Scan(&organization, &version); err != nil {
					t.Fatal(err)
				}
				if organization != team.OrganizationID || version != team.Version {
					t.Fatal("refused move changed prior tenant/version")
				}
			}
		})
	}
}

func TestOrganizationCeilingKnownBrokenAuthorityAndUnknownBootstrapPostgres(t *testing.T) {
	db, ctx := inventoryTestStore(t)
	if _, restricted, err := db.OrganizationCeiling(ctx, "unknown-bootstrap-team"); err != nil || restricted {
		t.Fatal("unknown bootstrap team did not use active default organization", err)
	}
	organization, err := db.CreateOrganization(ctx, "Restricted owner", true, []string{"limited"}, "ceiling-owner")
	if err != nil {
		t.Fatal(err)
	}
	team, err := db.CreateTeamInOrganization(ctx, "Stored team", organization.ID, "ceiling-team")
	if err != nil {
		t.Fatal(err)
	}
	if models, restricted, err := db.OrganizationCeiling(ctx, team.ID); err != nil || !restricted || len(models) != 1 || models[0] != "limited" {
		t.Fatal("active stored organization ceiling not preserved", err)
	}
	// The request event names the organization from the same row.
	if id, models, restricted, err := db.TeamOrganizationCeiling(ctx, team.ID); err != nil || id != organization.ID || !restricted || len(models) != 1 {
		t.Fatal("organization ID of the ceiling", id, err)
	}
	if id, _, restricted, err := db.TeamOrganizationCeiling(ctx, "unknown-bootstrap-team"); err != nil || restricted || id != "org_default" {
		t.Fatal("unknown bootstrap team reads the default organization", id, err)
	}
	if _, err = db.pool.Exec(ctx, `UPDATE gateway_organizations SET deleted_at=now() WHERE id=$1`, organization.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err = db.OrganizationCeiling(ctx, team.ID); !errors.Is(err, ErrIdentityNotFound) {
		t.Fatal("stored inactive organization silently became unrestricted", err)
	}
	if id, _, _, err := db.TeamOrganizationCeiling(ctx, team.ID); !errors.Is(err, ErrIdentityNotFound) || id != "" {
		t.Fatal("inactive organization named", id, err)
	}
}
