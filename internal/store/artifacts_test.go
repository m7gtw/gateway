package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// artifactWorld seeds two organizations: Acme with two teams (alice and
// bob on one, carol on the other) and Globex (dave).
func artifactWorld(t *testing.T) (*Store, context.Context) {
	t.Helper()
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_organizations(id,name,source) VALUES('org_acme','Acme','console'),('org_globex','Globex','console');
INSERT INTO gateway_teams(id,name,source,organization_id) VALUES('t_acme','Acme','console','org_acme'),('t_acme2','Acme 2','console','org_acme'),('t_globex','Globex','console','org_globex');
INSERT INTO gateway_console_users(id,name,role,token_sha256,organization_id) VALUES('usr_alice','alice@acme.test','user','\x11','org_acme'),('usr_bob','bob@acme.test','user','\x12','org_acme'),('usr_carol','carol@acme.test','user','\x13','org_acme'),('usr_dave','dave@globex.test','user','\x14','org_globex');
INSERT INTO gateway_console_user_teams(user_id,team_id) VALUES('usr_alice','t_acme'),('usr_bob','t_acme'),('usr_carol','t_acme2'),('usr_dave','t_globex')`); err != nil {
		t.Fatal(err)
	}
	return s, ctx
}

func artifactPolicy() config.ArtifactsPolicy { return config.ArtifactsConfig{}.Base() }

func publishAs(t *testing.T, s *Store, ctx context.Context, owner, team, org, id, content string) Artifact {
	t.Helper()
	a, _, _, err := s.PublishArtifact(ctx, ArtifactPublish{ID: id, OwnerUserID: owner, TeamID: team, OrganizationID: org, Title: "Page " + id, Format: "html", Content: content, SHA256: strings.Repeat("a", 64), Size: len(content), MaxPerUser: 10, RequestID: "req-" + id}, ArtifactSharing{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Migration 452: a fresh database holds the tables and lets the policy
// table name artifacts; as an upgrade from 450 (the previous step of this
// line) it keeps every policy row, and a second run changes nothing.
func TestArtifactsMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_policy_overrides(name,body) VALUES('artifacts','{}')`); err != nil {
		t.Fatal("fresh: the artifacts policy name was refused:", err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_policy_overrides(name,body) VALUES('unknown_block','{}')`); err == nil {
		t.Fatal("fresh: an unknown block was accepted")
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_policy_overrides WHERE name='artifacts';
DROP TABLE gateway_artifact_pending_objects, gateway_artifact_publishes, gateway_artifact_invites, gateway_artifacts;
ALTER TABLE gateway_policy_overrides DROP CONSTRAINT gateway_policy_overrides_name_check;
ALTER TABLE gateway_policy_overrides ADD CONSTRAINT gateway_policy_overrides_name_check CHECK(name IN('management_mcp'));
INSERT INTO gateway_policy_overrides(name,body) VALUES('management_mcp','{"writes":"off"}');
DELETE FROM gateway_schema_migrations WHERE version=452`); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = migrateArtifacts(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var kept string
	if err := s.pool.QueryRow(ctx, `SELECT body::text FROM gateway_policy_overrides WHERE name='management_mcp'`).Scan(&kept); err != nil || !strings.Contains(kept, "off") {
		t.Fatal("upgrade lost a policy row:", kept, err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_policy_overrides(name,body) VALUES('artifacts','{}')`); err != nil {
		t.Fatal("upgraded: the artifacts policy name was refused:", err)
	}
	var tables int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE tablename IN('gateway_artifacts','gateway_artifact_invites','gateway_artifact_publishes','gateway_artifact_pending_objects')`).Scan(&tables); err != nil || tables != 4 {
		t.Fatal("tables:", tables, err)
	}
}

// The runtime policy is stored once however often it is sent, refused at a
// stale version, read back by the snapshot and reverted once.
func TestArtifactsPolicyOverridePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	snapshot, err := s.ControlSnapshot(ctx)
	if err != nil || snapshot.Artifacts != nil {
		t.Fatal(snapshot.Artifacts, err)
	}
	p := artifactPolicy()
	p.MaxPerUser, p.AudienceCaps.Teams = 7, map[string]string{"t_acme": "team"}
	version, changed, err := s.SetArtifactsPolicy(ctx, &p, snapshot.Version, "req-1")
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	if _, again, err := s.SetArtifactsPolicy(ctx, &p, snapshot.Version, "req-2"); err != nil || again {
		t.Fatal("a repeated policy wrote again:", again, err)
	}
	stale := p
	stale.MaxPerUser = 8
	if _, _, err := s.SetArtifactsPolicy(ctx, &stale, snapshot.Version, "req-3"); !errors.Is(err, ErrConflict) {
		t.Fatal("a stale version:", err)
	}
	if read, err := s.ControlSnapshot(ctx); err != nil || read.Artifacts == nil || read.Artifacts.MaxPerUser != 7 || read.Artifacts.AudienceCaps.Teams["t_acme"] != "team" {
		t.Fatal("snapshot:", read.Artifacts, err)
	}
	if _, reverted, err := s.SetArtifactsPolicy(ctx, nil, version, "req-4"); err != nil || !reverted {
		t.Fatal("revert:", reverted, err)
	}
	var audits int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE target_id='artifacts'`).Scan(&audits); err != nil || audits != 2 {
		t.Fatal("audit rows:", audits, err)
	}
}

// One predicate decides who reads: a page of another organization is never
// read, listed or found, whatever its visibility; caps close a page to all
// but its owner and managers.
func TestArtifactsReadablePostgres(t *testing.T) {
	s, ctx := artifactWorld(t)
	page := publishAs(t, s, ctx, "usr_alice", "t_acme", "org_acme", "art_000000000000000000000001", "<p>x</p>")
	globex := publishAs(t, s, ctx, "usr_dave", "t_globex", "org_globex", "art_000000000000000000000002", "<p>y</p>")
	policy := artifactPolicy()
	as := func(user string) ArtifactReader { return ArtifactReader{UserID: user, Policy: policy} }
	reads := func(user string, id string) bool {
		_, err := s.Artifact(ctx, as(user), id)
		if err != nil && !errors.Is(err, ErrArtifactNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}
	share := func(visibility string, invitees []string) {
		v := visibility
		if _, _, err := s.ShareArtifact(ctx, as("usr_alice"), page.ID, ArtifactSharing{Visibility: &v, Invitees: invitees}, nil, "req"); err != nil {
			t.Fatal(err)
		}
	}
	for _, stage := range []struct {
		visibility string
		invitees   []string
		want       map[string]bool
	}{
		{"private", []string{}, map[string]bool{"usr_alice": true, "usr_bob": false, "usr_carol": false, "usr_dave": false}},
		{"private", []string{"usr_carol"}, map[string]bool{"usr_bob": false, "usr_carol": true, "usr_dave": false}},
		{"team", []string{}, map[string]bool{"usr_bob": true, "usr_carol": false, "usr_dave": false}},
		{"organization", []string{}, map[string]bool{"usr_bob": true, "usr_carol": true, "usr_dave": false}},
		{"public", []string{}, map[string]bool{"usr_carol": true, "usr_dave": false}},
	} {
		share(stage.visibility, stage.invitees)
		for user, want := range stage.want {
			if reads(user, page.ID) != want {
				t.Fatalf("%s %v: %s reads %v", stage.visibility, stage.invitees, user, !want)
			}
			listed, err := s.ListArtifacts(ctx, as(user), ArtifactQuery{Search: "page", Limit: 50})
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, a := range listed {
				found = found || a.ID == page.ID
				if a.ID == globex.ID && user != "usr_dave" {
					t.Fatalf("%s listed another organization's page", user)
				}
			}
			if found != want {
				t.Fatalf("%s: %s lists %v", stage.visibility, user, found)
			}
		}
	}
	// Managers: an organization admin reads its organization's pages only.
	org := ArtifactReader{UserID: "usr_carol", ManageOrganization: "org_acme", Policy: policy}
	share("private", []string{})
	if _, err := s.Artifact(ctx, org, page.ID); err != nil {
		t.Fatal("the organization's manager:", err)
	}
	if _, err := s.Artifact(ctx, org, globex.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal("another organization's page to a manager:", err)
	}
	// Global administrators get the full catalog, with the requested view
	// still applied. The direct query must bind only parameters it uses.
	global := ArtifactReader{UserID: "usr_alice", ManageAll: true, Policy: policy}
	for view, want := range map[string][]string{
		"":        {page.ID, globex.ID},
		"mine":    {page.ID},
		"shared":  {globex.ID},
		"managed": {page.ID, globex.ID},
	} {
		pages, err := s.ListArtifacts(ctx, global, ArtifactQuery{View: view, Limit: 50})
		if err != nil || len(pages) != len(want) {
			t.Fatalf("global view %q: %v (%v)", view, pages, err)
		}
		for _, row := range pages {
			if !slices.Contains(want, row.ID) {
				t.Fatalf("global view %q includes %s", view, row.ID)
			}
		}
	}
	// A cap below the page's audience closes it to its audience.
	share("organization", []string{})
	capped := policy
	capped.AudienceCaps = config.ArtifactAudienceCaps{Organizations: map[string]string{"org_acme": "team"}, Teams: map[string]string{}}
	if _, err := s.Artifact(ctx, ArtifactReader{UserID: "usr_bob", Policy: capped}, page.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal("over its cap:", err)
	}
	if _, err := s.Artifact(ctx, ArtifactReader{UserID: "usr_alice", Policy: capped}, page.ID); err != nil {
		t.Fatal("the owner over its cap:", err)
	}
}

// An invitation counts only while the invitee belongs to the page's
// organization: moved to another one, the invitee neither reads, lists nor
// finds the page, and the page no longer counts them among its invitees.
func TestArtifactsInviteeOfAnotherOrganizationPostgres(t *testing.T) {
	s, ctx := artifactWorld(t)
	page := publishAs(t, s, ctx, "usr_alice", "t_acme", "org_acme", "art_000000000000000000000001", "<p>x</p>")
	policy := artifactPolicy()
	private := "private"
	if _, _, err := s.ShareArtifact(ctx, ArtifactReader{UserID: "usr_alice", Policy: policy}, page.ID, ArtifactSharing{Visibility: &private, Invitees: []string{"usr_bob", "usr_carol"}}, nil, "req"); err != nil {
		t.Fatal(err)
	}
	bob := ArtifactReader{UserID: "usr_bob", Policy: policy}
	if _, err := s.Artifact(ctx, bob, page.ID); err != nil {
		t.Fatal("bob before the move:", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_console_users SET organization_id='org_globex' WHERE id='usr_bob'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Artifact(ctx, bob, page.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal("bob in Globex reads the page:", err)
	}
	if _, err := s.ArtifactContent(ctx, bob, page.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal("bob in Globex reads the content:", err)
	}
	for _, q := range []ArtifactQuery{{Limit: 50}, {View: "shared", Limit: 50}, {Search: "page", Limit: 50}} {
		listed, err := s.ListArtifacts(ctx, bob, q)
		if err != nil || len(listed) != 0 {
			t.Fatalf("bob in Globex lists %+v: %d pages (%v)", q, len(listed), err)
		}
	}
	owned, err := s.Artifact(ctx, ArtifactReader{UserID: "usr_alice", Policy: policy}, page.ID)
	if err != nil || strings.Join(owned.Invites, ",") != "usr_carol" {
		t.Fatalf("the owner's invitees: %v (%v)", owned.Invites, err)
	}
}

// A publish under one idempotency key is stored once, even when sent
// concurrently; per-user limits hold under concurrency; an update keeps
// the ID and records the object it replaced.
func TestArtifactsPublishIdempotentPostgres(t *testing.T) {
	s, ctx := artifactWorld(t)
	in := ArtifactPublish{OwnerUserID: "usr_alice", TeamID: "t_acme", OrganizationID: "org_acme", Title: "Once", Format: "html", StorageKey: "k/1", StorageStore: "store-a", SHA256: strings.Repeat("b", 64), Size: 3, IdempotencyKey: "key-1", MaxPerUser: 3, RequestID: "req"}
	var wg sync.WaitGroup
	ids := make([]string, 8)
	reused := make([]bool, 8)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			attempt := in
			attempt.ID = "art_00000000000000000000001" + string(rune('0'+i))
			attempt.StorageKey = "k/" + string(rune('0'+i))
			a, again, _, err := s.PublishArtifact(ctx, attempt, ArtifactSharing{}, nil)
			if err != nil {
				t.Error(err)
				return
			}
			ids[i], reused[i] = a.ID, again
		}(i)
	}
	wg.Wait()
	fresh := 0
	for i := range ids {
		if ids[i] != ids[0] {
			t.Fatal("concurrent publishes made several pages:", ids)
		}
		if !reused[i] {
			fresh++
		}
	}
	var rows, pending int
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_artifacts),(SELECT count(*) FROM gateway_artifact_pending_objects WHERE reason='replace' AND store='store-a')`).Scan(&rows, &pending); err != nil || fresh != 1 || rows != 1 || pending != 7 {
		t.Fatalf("%d fresh, %d rows, %d unused objects pending (%v)", fresh, rows, pending, err)
	}
	if _, _, _, err := s.PublishArtifact(ctx, ArtifactPublish{ID: "art_000000000000000000000020", OwnerUserID: "usr_alice", Title: "Other", Format: "html", Content: "x", SHA256: strings.Repeat("c", 64), IdempotencyKey: "key-1", MaxPerUser: 3}, ArtifactSharing{}, nil); !errors.Is(err, ErrArtifactIdempotency) {
		t.Fatal("other content under the key:", err)
	}
	updated, _, replaced, err := s.PublishArtifact(ctx, ArtifactPublish{ID: ids[0], Update: true, OwnerUserID: "usr_alice", Title: "Twice", Format: "markdown", StorageKey: "k/new", StorageStore: "store-b", SHA256: strings.Repeat("d", 64), Size: 4, MaxPerUser: 3}, ArtifactSharing{}, nil)
	// The object replaced stays with the store that holds it, not the one
	// the update wrote to.
	if err != nil || updated.ID != ids[0] || updated.Version != 2 || updated.StorageStore != "store-b" || replaced.Key == "" || replaced.Key == "k/new" || replaced.Store != "store-a" {
		t.Fatal("update:", updated, replaced, err)
	}
	if _, _, _, err := s.PublishArtifact(ctx, ArtifactPublish{ID: ids[0], Update: true, OwnerUserID: "usr_bob", Title: "Mine", Format: "html", Content: "x", SHA256: strings.Repeat("e", 64), MaxPerUser: 3}, ArtifactSharing{}, nil); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal("another user's update:", err)
	}
	// max_per_user holds when publishes race.
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		go func(i int) {
			_, _, _, err := s.PublishArtifact(ctx, ArtifactPublish{ID: "art_00000000000000000000003" + string(rune('0'+i)), OwnerUserID: "usr_bob", Title: "B", Format: "html", Content: "x", SHA256: strings.Repeat("f", 64), MaxPerUser: 3}, ArtifactSharing{}, nil)
			errs <- err
		}(i)
	}
	limited := 0
	for i := 0; i < 6; i++ {
		if err := <-errs; errors.Is(err, ErrArtifactLimit) {
			limited++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if limited != 3 {
		t.Fatal("pages past max_per_user:", 6-limited)
	}
}

// A share that leaves the page as it was writes nothing; a refused
// decision leaves nothing behind; invitees resolve by ID, name or federated
// e-mail inside the organization only.
func TestArtifactsShareAndInviteesPostgres(t *testing.T) {
	s, ctx := artifactWorld(t)
	page := publishAs(t, s, ctx, "usr_alice", "t_acme", "org_acme", "art_000000000000000000000001", "x")
	reader := ArtifactReader{UserID: "usr_alice", Policy: artifactPolicy()}
	team := "team"
	if _, changed, err := s.ShareArtifact(ctx, reader, page.ID, ArtifactSharing{Visibility: &team}, nil, "req-1"); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if after, changed, err := s.ShareArtifact(ctx, reader, page.ID, ArtifactSharing{Visibility: &team}, nil, "req-2"); err != nil || changed || after.Version != 2 {
		t.Fatal("an unchanged share wrote:", changed, after.Version, err)
	}
	refuse := errors.New("refused")
	organization := "organization"
	if _, _, err := s.ShareArtifact(ctx, reader, page.ID, ArtifactSharing{Visibility: &organization, Invitees: []string{"usr_bob"}}, func(Artifact, Artifact) error { return refuse }, "req-3"); !errors.Is(err, refuse) {
		t.Fatal(err)
	}
	if a, err := s.Artifact(ctx, reader, page.ID); err != nil || a.Visibility != "team" || len(a.Invites) != 0 {
		t.Fatal("a refused share changed the page:", a, err)
	}
	if _, _, err := s.ShareArtifact(ctx, ArtifactReader{UserID: "usr_bob", Policy: artifactPolicy()}, page.ID, ArtifactSharing{Visibility: &organization}, nil, "req-4"); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal("a reader who does not own the page shared it:", err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_federated_identities(protocol,issuer,subject,user_id,state,email) VALUES('oidc','https://idp.test','sub-carol','usr_carol','approved','Carol.Fed@Acme.test')`); err != nil {
		t.Fatal(err)
	}
	ids, unknown, err := s.ArtifactInvitees(ctx, "org_acme", []string{"usr_bob", "BOB@acme.test", "carol.fed@acme.test"})
	if err != nil || unknown != "" || len(ids) != 2 || ids[0] != "usr_bob" || ids[1] != "usr_carol" {
		t.Fatal(ids, unknown, err)
	}
	for _, ref := range []string{"usr_dave", "dave@globex.test", "nobody@acme.test"} {
		if _, unknown, err := s.ArtifactInvitees(ctx, "org_acme", []string{ref}); err != nil || unknown != ref {
			t.Fatal(ref, unknown, err)
		}
	}
}

// Deleting a page takes its invitations and keys with it and records its
// object as pending in the same transaction; the pending objects are
// listed by age and resolved or marked failed.
func TestArtifactsDeleteAndPendingObjectsPostgres(t *testing.T) {
	s, ctx := artifactWorld(t)
	in := ArtifactPublish{ID: "art_000000000000000000000001", OwnerUserID: "usr_alice", TeamID: "t_acme", OrganizationID: "org_acme", Title: "Stored", Format: "html", StorageKey: "k/stored", StorageStore: "store-a", SHA256: strings.Repeat("a", 64), IdempotencyKey: "k", MaxPerUser: 10}
	if err := s.NoteArtifactObjectWrite(ctx, ArtifactObject{Key: in.StorageKey, Store: in.StorageStore}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.PublishArtifact(ctx, in, ArtifactSharing{Invitees: []string{"usr_bob"}}, nil); err != nil {
		t.Fatal(err)
	}
	if counts, err := s.ArtifactObjectsPending(ctx, "store-a"); err != nil || counts != (ArtifactObjectCounts{}) {
		t.Fatal("a committed write is still pending:", counts, err)
	}
	if _, err := s.DeleteArtifact(ctx, ArtifactReader{UserID: "usr_bob", Policy: artifactPolicy()}, in.ID, "req"); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal("an invited reader deleted the page:", err)
	}
	if held, err := s.ArtifactObjectReferenced(ctx, in.StorageKey); err != nil || !held {
		t.Fatal(held, err)
	}
	deleted, err := s.DeleteArtifact(ctx, ArtifactReader{UserID: "usr_alice", Policy: artifactPolicy()}, in.ID, "req-del")
	if err != nil || deleted.StorageKey != in.StorageKey {
		t.Fatal(deleted, err)
	}
	var left int
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_artifact_invites)+(SELECT count(*) FROM gateway_artifact_publishes)`).Scan(&left); err != nil || left != 0 {
		t.Fatal("rows left:", left, err)
	}
	if listed, err := s.PendingArtifactObjects(ctx, "store-a", time.Minute, 10); err != nil || len(listed) != 0 {
		t.Fatal("a fresh pending object is listed before its age:", listed, err)
	}
	if listed, err := s.PendingArtifactObjects(ctx, "store-a", 0, 10); err != nil || len(listed) != 1 || listed[0].Reason != "delete" || listed[0].Store != "store-a" {
		t.Fatal(listed, err)
	}
	// Another store, or none, never lists it: there it is an orphan.
	for _, other := range []string{"store-b", ""} {
		if listed, err := s.PendingArtifactObjects(ctx, other, 0, 10); err != nil || len(listed) != 0 {
			t.Fatal("listed for", other, listed, err)
		}
		if counts, err := s.ArtifactObjectsPending(ctx, other); err != nil || counts != (ArtifactObjectCounts{Orphaned: 1}) {
			t.Fatal("counts for", other, counts, err)
		}
	}
	if err := s.ResolveArtifactObject(ctx, in.StorageKey, "rejected_500"); err != nil {
		t.Fatal(err)
	}
	if counts, err := s.ArtifactObjectsPending(ctx, "store-a"); err != nil || counts != (ArtifactObjectCounts{Pending: 1, Failed: 1}) {
		t.Fatal(counts, err)
	}
	if err := s.ResolveArtifactObject(ctx, in.StorageKey, ""); err != nil {
		t.Fatal(err)
	}
	if counts, err := s.ArtifactObjectsPending(ctx, "store-a"); err != nil || counts != (ArtifactObjectCounts{}) {
		t.Fatal(counts, err)
	}
	var audit int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action='artifacts.delete' AND request_id='req-del' AND organization_id='org_acme'`).Scan(&audit); err != nil || audit != 1 {
		t.Fatal("delete audit:", audit, err)
	}
}

// A listing gathers the reader's pages through indexes, one branch per way
// in, and never reads every organization's pages: with 50,000 pages of
// 5,000 other organizations and 20,000 teams, no view of a member, of a
// manager of its organization or of a search reads more than a few hundred
// rows of gateway_artifacts, or more than 100 buffers, as the
// executor counts them (EXPLAIN ANALYZE, BUFFERS). A plan that walks the
// whole table through an index, which no Seq Scan names, reads them all.
func TestArtifactsListingUsesIndexesPostgres(t *testing.T) {
	const artifactListingBuffers = 100
	s, ctx := artifactWorld(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_artifacts(id,owner_user_id,organization_id,team_id,title,format,visibility,content,content_sha256,size_bytes)
SELECT 'art_'||lpad(to_hex(n),24,'0'),'usr_dave','org_g'||(n%5000),'t_g'||(n%20000),'Other page '||n,'html',(ARRAY['private','team','organization'])[1+n%3],'x',repeat('a',64),1 FROM generate_series(1,50000) n`); err != nil {
		t.Fatal(err)
	}
	publishAs(t, s, ctx, "usr_alice", "t_acme", "org_acme", "art_ffffffffffffffffffff0001", "<p>x</p>")
	// Statistics as autovacuum keeps them on a live database.
	if _, err := s.pool.Exec(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	// The bound constrains: the table alone is several times larger, so a
	// plan that walks it through an index, which no Seq Scan names, fails.
	var pages float64
	if err := s.pool.QueryRow(ctx, `SELECT pg_relation_size('gateway_artifacts')/current_setting('block_size')::float8`).Scan(&pages); err != nil || pages < 4*artifactListingBuffers {
		t.Fatalf("gateway_artifacts holds %.0f pages, not several times the bound (%v)", pages, err)
	}
	policy := artifactPolicy()
	readers := map[string]ArtifactReader{"member": {UserID: "usr_bob", Policy: policy}, "manager": {UserID: "usr_carol", ManageOrganization: "org_acme", Policy: policy}}
	for name, reader := range readers {
		for _, q := range []ArtifactQuery{{Limit: 50}, {View: "mine", Limit: 50}, {View: "shared", Limit: 50}, {View: "managed", Limit: 50}, {Search: "page", Limit: 20}} {
			query, args := listArtifactsSQL(reader, q)
			var raw []byte
			if err := s.pool.QueryRow(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+query, args...).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var plans []struct {
				Plan map[string]any `json:"Plan"`
			}
			if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
				t.Fatal(err, string(raw))
			}
			rows, buffers := relationRowsRead(plans[0].Plan, "gateway_artifacts"), plans[0].Plan["Shared Hit Blocks"].(float64)+plans[0].Plan["Shared Read Blocks"].(float64)
			t.Logf("%s %+v: %.0f rows, %.0f buffers", name, q, rows, buffers)
			if rows > 500 || buffers > artifactListingBuffers {
				t.Errorf("%s %+v read %.0f rows of gateway_artifacts and %.0f buffers:\n%s", name, q, rows, buffers, raw)
			}
			if listed, err := s.ListArtifacts(ctx, reader, q); err != nil || len(listed) > 1 {
				t.Errorf("%s %+v listed %d pages (%v)", name, q, len(listed), err)
			}
		}
	}
}

// Migration 454: a fresh database records stores and holds the indexes; as
// an upgrade from 453 it keeps every page and pending object (with no
// store: one of the store configured now), and a second run changes
// nothing.
func TestArtifactStoresMigrationPostgres(t *testing.T) {
	s, ctx := artifactWorld(t)
	publishAs(t, s, ctx, "usr_alice", "t_acme", "org_acme", "art_000000000000000000000001", "<p>x</p>")
	if _, err := s.pool.Exec(ctx, `DROP INDEX gateway_artifact_publishes_created_idx, gateway_artifacts_team_idx, gateway_artifacts_updated_idx, gateway_artifacts_storage_key_idx;
ALTER TABLE gateway_artifacts DROP COLUMN storage_store;
ALTER TABLE gateway_artifact_pending_objects DROP COLUMN store;
INSERT INTO gateway_artifact_pending_objects(storage_key,reason) VALUES('k/old','replace');
DELETE FROM gateway_schema_migrations WHERE version=454`); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = migrateArtifactStores(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var pages, indexes int
	var store string
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_artifacts WHERE storage_store IS NULL),(SELECT store FROM gateway_artifact_pending_objects WHERE storage_key='k/old'),
 (SELECT count(*) FROM pg_indexes WHERE indexname IN('gateway_artifact_publishes_created_idx','gateway_artifacts_team_idx','gateway_artifacts_updated_idx','gateway_artifacts_storage_key_idx'))`).Scan(&pages, &store, &indexes); err != nil || pages != 1 || store != "" || indexes != 4 {
		t.Fatal("after the upgrade:", pages, store, indexes, err)
	}
	if counts, err := s.ArtifactObjectsPending(ctx, "store-a"); err != nil || counts != (ArtifactObjectCounts{Pending: 1}) {
		t.Fatal("an object of no recorded store:", counts, err)
	}
	if counts, err := s.ArtifactObjectsPending(ctx, ""); err != nil || counts != (ArtifactObjectCounts{Orphaned: 1}) {
		t.Fatal("an object of no recorded store, with no object store:", counts, err)
	}
}

// Revocation clears exactly the links the policy no longer allows, with
// one audit row each, and the expiry forgets only keys past their window,
// of every user.
func TestArtifactsRevocationAndExpiryPostgres(t *testing.T) {
	s, ctx := artifactWorld(t)
	policy := artifactPolicy()
	policy.PublicLinks, policy.MaxAudience = true, config.ArtifactAudiencePublic
	public := "public"
	for i, owner := range []struct{ user, team, org string }{{"usr_alice", "t_acme", "org_acme"}, {"usr_dave", "t_globex", "org_globex"}} {
		page := publishAs(t, s, ctx, owner.user, owner.team, owner.org, "art_00000000000000000000000"+string(rune('1'+i)), "<p>x</p>")
		if _, _, err := s.ShareArtifact(ctx, ArtifactReader{UserID: owner.user, Policy: policy}, page.ID, ArtifactSharing{Visibility: &public, PublicToken: strings.Repeat(string(rune('a'+i)), 64)}, nil, "req"); err != nil {
			t.Fatal(err)
		}
	}
	capped := policy
	capped.AudienceCaps = config.ArtifactAudienceCaps{Organizations: map[string]string{"org_acme": "organization"}, Teams: map[string]string{}}
	// The only policy run, so the newest.
	if n, err := s.RevokeArtifactPublicLinks(WithAuditActor(ctx, "system:test"), capped, nil, "req-revoke"); err != nil || n != 1 {
		t.Fatal("revoked:", n, err)
	}
	if n, err := s.RevokeArtifactPublicLinks(ctx, capped, nil, "req-again"); err != nil || n != 0 {
		t.Fatal("a second run revoked:", n, err)
	}
	var left, audits int
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_artifacts WHERE public_token IS NOT NULL),(SELECT count(*) FROM gateway_control_audit WHERE action='artifacts.public_link_revoked' AND organization_id='org_acme' AND actor='system:test')`).Scan(&left, &audits); err != nil || left != 1 || audits != 1 {
		t.Fatal("links left, audit rows:", left, audits, err)
	}
	// Its owner shares the page as public again: a new link, never the old.
	again, changed, err := s.ShareArtifact(ctx, ArtifactReader{UserID: "usr_alice", Policy: policy}, "art_000000000000000000000001", ArtifactSharing{Visibility: &public, PublicToken: strings.Repeat("c", 64)}, nil, "req-again")
	if err != nil || !changed || again.PublicToken != strings.Repeat("c", 64) {
		t.Fatal("shared again:", again.PublicToken, changed, err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_artifact_publishes(owner_user_id,idempotency_key,artifact_id,content_sha256,created_at) VALUES('usr_alice','old','art_000000000000000000000001','x',now()-interval '25 hours'),('usr_dave','old','art_000000000000000000000002','x',now()-interval '25 hours'),('usr_alice','new','art_000000000000000000000001','x',now())`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ExpireArtifactPublishes(ctx, 1000); err != nil || n != 2 {
		t.Fatal("expired:", n, err)
	}
	if id, _, err := s.ArtifactByIdempotencyKey(ctx, "usr_alice", "new"); err != nil || id == "" {
		t.Fatal("a fresh key was forgotten:", id, err)
	}
}

// Migration 455: as an upgrade from 454 it keeps every page, link and
// pending object (sizes unknown, links of the oldest epoch), adds the
// indexes, and a second run changes nothing.
func TestArtifactObjectRecordsMigrationPostgres(t *testing.T) {
	s, ctx := artifactWorld(t)
	publishAs(t, s, ctx, "usr_alice", "t_acme", "org_acme", "art_000000000000000000000001", "<p>x</p>")
	if _, err := s.pool.Exec(ctx, `DROP INDEX gateway_artifacts_storage_store_idx, gateway_request_replay_claims_created_idx;
ALTER TABLE gateway_artifact_pending_objects DROP COLUMN size_bytes;
ALTER TABLE gateway_artifacts DROP COLUMN public_token_epoch;
INSERT INTO gateway_artifact_pending_objects(storage_key,reason,store) VALUES('k/old','replace','store-a');
DELETE FROM gateway_schema_migrations WHERE version=455`); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = migrateArtifactObjectRecords(ctx, tx); err != nil {
			t.Fatal("run", run, err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var pages, indexes int
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_artifacts WHERE public_token_epoch IS NULL),
 (SELECT count(*) FROM pg_indexes WHERE indexname IN('gateway_artifacts_storage_store_idx','gateway_request_replay_claims_created_idx'))`).Scan(&pages, &indexes); err != nil || pages != 1 || indexes != 2 {
		t.Fatal("after the upgrade:", pages, indexes, err)
	}
	listed, err := s.ArtifactObjectList(ctx, time.Time{}, "", 10)
	if err != nil || len(listed) != 1 || listed[0].StorageKey != "k/old" || listed[0].SizeBytes != nil || listed[0].Store != "store-a" || !listed[0].Settled {
		t.Fatal("the pending object after the upgrade:", listed, err)
	}
}

// Only a replica on the newest policy run in the last five minutes
// revokes, and it revokes every link its policy disallows, whatever policy
// made it: a replica on an older policy still run revokes none, and once
// the newer policy has not been run for five minutes the older one is the
// newest and revokes them all.
func TestArtifactsRevocationFollowsTheNewestPolicyPostgres(t *testing.T) {
	s, ctx := artifactWorld(t)
	policy := artifactPolicy()
	policy.PublicLinks, policy.MaxAudience = true, config.ArtifactAudiencePublic
	public := "public"
	for i := range 2 {
		page := publishAs(t, s, ctx, "usr_alice", "t_acme", "org_acme", "art_00000000000000000000000"+string(rune('1'+i)), "<p>x</p>")
		if _, _, err := s.ShareArtifact(ctx, ArtifactReader{UserID: "usr_alice", Policy: policy}, page.ID, ArtifactSharing{Visibility: &public, PublicToken: strings.Repeat(string(rune('a'+i)), 64)}, nil, "req"); err != nil {
			t.Fatal(err)
		}
	}
	off := policy
	off.PublicLinks = false
	loaded := time.Hour
	if err := s.ReportArtifactLinkPolicy(ctx, off, &loaded); err != nil {
		t.Fatal(err)
	}
	if err := s.ReportArtifactLinkPolicy(ctx, policy, &loaded); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RevokeArtifactPublicLinks(ctx, off, &loaded, "req-older"); err != nil || n != 0 {
		t.Fatal("a replica on an older policy revoked:", n, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_artifact_link_policies SET seen_at=now()-interval '6 minutes',alive_since=now()-interval '6 minutes' WHERE policy=$1`, policy.LinkPolicyID()); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RevokeArtifactPublicLinks(ctx, off, &loaded, "req-newest"); err != nil || n != 2 {
		t.Fatal("the newest policy run revoked:", n, err)
	}
}

// An adoption rebinds every page and pending object of the adopted store, a
// bounded batch a transaction, each batch audited once; a second adoption
// rebinds nothing and writes nothing.
func TestArtifactsAdoptionIsBatchedAndIdempotentPostgres(t *testing.T) {
	s, ctx := artifactWorld(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_artifacts(id,owner_user_id,organization_id,team_id,title,format,visibility,storage_key,storage_store,content_sha256,size_bytes)
SELECT 'art_'||lpad(to_hex(n),24,'0'),'usr_alice','org_acme','t_acme','Page '||n,'html','private','k/'||n,'old',repeat('a',64),1 FROM generate_series(1,1500) n;
INSERT INTO gateway_artifact_pending_objects(storage_key,reason,store) SELECT 'p/'||n,'replace','old' FROM generate_series(1,1200) n;
INSERT INTO gateway_artifact_pending_objects(storage_key,reason,store) VALUES('p/other','replace','other')`); err != nil {
		t.Fatal(err)
	}
	actor := WithAuditActor(ctx, "usr_admin")
	if pages, objects, err := s.AdoptArtifactObjects(actor, "new", "old", "req-adopt"); err != nil || pages != 1500 || objects != 1200 {
		t.Fatal("the adoption:", pages, objects, err)
	}
	if pages, objects, err := s.AdoptArtifactObjects(actor, "new", "old", "req-again"); err != nil || pages != 0 || objects != 0 {
		t.Fatal("a second adoption:", pages, objects, err)
	}
	var audits, total, other int
	if err := s.pool.QueryRow(ctx, `SELECT count(*),COALESCE(sum(version),0) FROM gateway_control_audit WHERE action='artifacts.objects_adopted' AND target_id='old' AND actor='usr_admin'`).Scan(&audits, &total); err != nil || audits != 2 || total != 2700 {
		t.Fatal("adoption audit rows:", audits, total, err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_artifact_pending_objects WHERE store='other'`).Scan(&other); err != nil || other != 1 {
		t.Fatal("another store's object was adopted:", other, err)
	}
	if counts, err := s.ArtifactObjectsPending(ctx, "new"); err != nil || counts != (ArtifactObjectCounts{Pending: 1200, Orphaned: 1}) {
		t.Fatal("after the adoption:", counts, err)
	}
}
