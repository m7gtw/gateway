package store

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestKeyOwnershipProjectsReplaceLegacySchemaPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	assertCatalog := func() {
		t.Helper()
		var projects, accounts, bindings bool
		err := s.pool.QueryRow(ctx, `SELECT to_regclass('gateway_projects') IS NOT NULL,
			to_regclass('gateway_quota_accounts') IS NOT NULL,
			to_regclass('gateway_quota_attributions') IS NOT NULL`).Scan(&projects, &accounts, &bindings)
		if err != nil || !projects || accounts || bindings {
			t.Fatalf("projects=%t accounts=%t bindings=%t: %v", projects, accounts, bindings, err)
		}
	}
	assertCatalog()
	if _, err := s.pool.Exec(ctx, `
DROP VIEW gateway_key_ownership;
DROP TRIGGER gateway_key_creator_immutable ON gateway_managed_keys;
DROP TRIGGER gateway_identity_audit_key_ownership ON gateway_identity_audit;
DROP FUNCTION gateway_preserve_key_creator();
DROP FUNCTION gateway_audit_key_ownership();
ALTER TABLE gateway_managed_keys DROP COLUMN project_id, DROP COLUMN created_by, DROP COLUMN reason;
ALTER TABLE gateway_usage_events DROP COLUMN project_id, DROP COLUMN key_created_by;
ALTER TABLE gateway_durable_usage DROP COLUMN project_id, DROP COLUMN key_created_by;
ALTER TABLE gateway_identity_audit DROP COLUMN key_ownership;
DROP TABLE gateway_projects;
CREATE TABLE gateway_quota_accounts(id text PRIMARY KEY,kind text NOT NULL,name text NOT NULL,parent_id text REFERENCES gateway_quota_accounts(id));
CREATE TABLE gateway_quota_attributions(key_id text PRIMARY KEY,project_id text REFERENCES gateway_quota_accounts(id),organization_id text REFERENCES gateway_quota_accounts(id));
INSERT INTO gateway_quota_accounts VALUES ('old_org','organization','Old organization',NULL),('old_project','project','Old project','old_org');
INSERT INTO gateway_quota_attributions VALUES ('old_key','old_project','old_org');
INSERT INTO gateway_quota_state(id,version,base_fingerprint,policy_overrides)
VALUES(1,7,'baseline','{"old":{"subject":"project","subject_id":"old_project"},"keep":{"subject":"team","subject_id":"team_keep"},"mixed":{"subject":"subjects","subjects":[{"subject":"project","id":"old_project"},{"subject":"team","id":"team_keep"}]}}');
DELETE FROM gateway_schema_migrations WHERE version=465;
`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	assertCatalog()
	var count, version int
	var preserved bool
	err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_projects),version,policy_overrides ? 'keep'
		AND NOT (policy_overrides ? 'old')
		AND policy_overrides->'mixed'->'subjects'='[{"subject":"team","id":"team_keep"}]'::jsonb FROM gateway_quota_state WHERE id=1`).Scan(&count, &version, &preserved)
	if err != nil || count != 0 || version != 8 || !preserved {
		t.Fatalf("projects=%d version=%d policy preserved=%t: %v", count, version, preserved, err)
	}
	history := pendingMigrationHistory(t, ctx, s)
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(history, pendingMigrationHistory(t, ctx, s)) {
		t.Fatal("second migration changed history")
	}
	assertCatalog()
}

func TestKeyOwnershipFiltersAndTenancyPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	issue := func(suffix string) (Organization, Team, ManagedKey) {
		t.Helper()
		org, err := s.CreateOrganization(ctx, "Organization "+suffix, false, nil, "organization-"+suffix)
		if err != nil {
			t.Fatal(err)
		}
		team, err := s.CreateTeamInOrganization(ctx, "Team "+suffix, org.ID, "team-"+suffix)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.WriteProject(ctx, Project{Project: config.Project{ID: "research", TeamID: team.ID, Name: "Research " + suffix}}, "project-"+suffix); err != nil {
			t.Fatal(err)
		}
		owner, err := s.CreateConsoleUser(ctx, "Owner "+suffix, "user", []string{team.ID}, quotaCapDigest("owner-"+suffix), "bootstrap_admin", "owner-"+suffix)
		if err != nil {
			t.Fatal(err)
		}
		key, err := s.CreateManagedKeyResolved(WithAuditActor(ctx, "issuer-"+suffix), ManagedKey{
			ID: "key_" + suffix, Alias: "Key " + suffix, Principal: "workload", Kind: "virtual", Team: team.ID,
			OrganizationID: org.ID, ProjectID: "research", Reason: "Ticket " + suffix, CreatedBy: "forged",
			Owner: &config.KeyOwner{Kind: config.OwnerKindUser, ID: owner.ID},
			Tags:  map[string]string{"env": "test"}, AllowedModels: []string{"public"}, Scopes: []string{"route:chat"},
		}, quotaCapDigest("key-"+suffix), "issue-"+suffix, 0, "", nil, false, "")
		if err != nil {
			t.Fatal(err)
		}
		return org, team, key
	}

	orgA, teamA, keyA := issue("alpha")
	orgB, teamB, keyB := issue("beta")
	if _, err := s.WriteProject(ctx, Project{Project: config.Project{
		ID: "beta_only", TeamID: teamB.ID, Name: "Beta only",
	}}, "beta-project"); err != nil {
		t.Fatal(err)
	}
	foreignProject := "beta_only"
	if _, err := s.EditKeyOwnership(ctx, keyA.ID, EditKeyOwnershipInput{ProjectID: &foreignProject, UpdatedAt: keyA.UpdatedAt}, "foreign-project"); !errors.Is(err, ErrQuotaGovernanceInvalid) {
		t.Fatalf("foreign project assignment returned %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_managed_keys SET project_id=$1 WHERE id=$2 AND team_id=$3`,
		foreignProject, keyA.ID, teamA.ID); err == nil {
		t.Fatal("SQL allowed a project outside the key's team")
	}
	scoped := WithOrganizationScope(ctx, orgA.ID)
	scope := []string{teamA.ID, teamB.ID} // Simulates a team ID from an older authorization snapshot.
	projects, err := s.KeyProjects(scoped, scope)
	if err != nil || len(projects) != 1 || projects[0].Name != "Research alpha" {
		t.Fatalf("cross-tenant project listing: %+v %v", projects, err)
	}
	for _, filter := range []InventoryFilter{
		{OrganizationID: orgA.ID}, {TeamID: teamA.ID}, {ProjectID: "research"}, {OwnerID: keyA.Owner.ID}, {CreatedBy: "issuer-alpha"},
		{OrganizationID: orgB.ID}, {TeamID: teamB.ID}, {OwnerID: keyB.Owner.ID}, {CreatedBy: "issuer-beta"},
	} {
		filter.Limit = 1
		page, err := s.ListManagedKeyInventory(scoped, filter, scope)
		foreign := filter.OrganizationID == orgB.ID || filter.TeamID == teamB.ID || filter.OwnerID == keyB.Owner.ID || filter.CreatedBy == "issuer-beta"
		if err != nil || foreign && page.Total != 0 ||
			!foreign && (page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != keyA.ID || page.Items[0].ProjectName != "Research alpha") {
			t.Fatalf("filter %+v: %+v %v", filter, page, err)
		}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_managed_keys SET created_by='forged' WHERE id=$1 AND team_id=$2`, keyA.ID, teamA.ID); err == nil {
		t.Fatal("SQL allowed creator replacement")
	}
	reason := "Updated ticket"
	updated, err := s.EditKeyOwnership(ctx, keyA.ID, EditKeyOwnershipInput{Reason: &reason, UpdatedAt: keyA.UpdatedAt}, "edit")
	if err != nil || updated.CreatedBy != "issuer-alpha" || updated.Owner == nil || *updated.Owner != *keyA.Owner || updated.ProjectID != keyA.ProjectID {
		t.Fatalf("edit lost captured ownership: %+v %v", updated, err)
	}
	if _, err = s.EditKeyOwnership(scoped, keyB.ID, EditKeyOwnershipInput{Reason: &reason, UpdatedAt: keyB.UpdatedAt}, "cross-tenant-edit"); !errors.Is(err, ErrIdentityNotFound) {
		t.Fatalf("foreign edit returned %v", err)
	}
	var snapshot struct {
		CreatedBy string `json:"created_by"`
		Reason    string `json:"reason"`
	}
	var raw []byte
	err = s.pool.QueryRow(ctx, `SELECT key_ownership FROM gateway_identity_audit WHERE organization_id=$1 AND request_id='edit'`, orgA.ID).Scan(&raw)
	if err != nil || json.Unmarshal(raw, &snapshot) != nil || snapshot.CreatedBy != "issuer-alpha" || snapshot.Reason != reason {
		t.Fatalf("audit snapshot %s: %v", raw, err)
	}
}

func TestDisabledProjectFreesCapacityPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	team, err := s.CreateTeam(ctx, "Capacity team", "test")
	if err != nil {
		t.Fatal(err)
	}
	projects := make([]config.Project, 0, config.MaxProjects)
	for i := 0; i < config.MaxProjects; i++ {
		projects = append(projects, config.Project{ID: fmt.Sprintf("project-%d", i), TeamID: team.ID, Name: "Project"})
	}
	if err := s.EnsureDeclaredProjects(ctx, projects, nil, nil); err != nil {
		t.Fatal(err)
	}
	p := Project{Project: config.Project{ID: "new-project", TeamID: team.ID, Name: "New project", Disabled: true}}
	p, err = s.WriteProject(ctx, p, "test")
	if err != nil {
		t.Fatal(err)
	}
	p.Disabled = false
	if _, err = s.WriteProject(ctx, p, "test"); !errors.Is(err, ErrQuotaGovernanceInvalid) {
		t.Fatalf("activation above cap: %v", err)
	}
	projects[0].Disabled = true
	if err := s.EnsureDeclaredProjects(ctx, projects, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = s.WriteProject(ctx, p, "test"); err != nil {
		t.Fatal(err)
	}
}

func ownershipUser(t *testing.T, s *Store, ctx context.Context, role string, teams ...string) string {
	t.Helper()
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := s.pool.QueryRow(ctx, `INSERT INTO gateway_console_users(name,role,token_sha256) VALUES($1,$2,$3) RETURNING id`, "user "+role, role, token[:]).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, team := range teams {
		if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_console_user_teams(user_id,team_id) VALUES($1,$2)`, id, team); err != nil {
			t.Fatal(err)
		}
	}
	return id
}
