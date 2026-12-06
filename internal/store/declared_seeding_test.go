package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testdatabase"
	"github.com/m7gtw/gateway/internal/testservices"
)

// proxiedSeedingStore opens a store on a migrated database of the test's
// own, through a relay that counts the round trips, with one connection so
// every statement goes through the same session.
func proxiedSeedingStore(t *testing.T) (*Store, *testservices.Proxy, context.Context) {
	t.Helper()
	clone := testdatabase.Clone(t, testservices.Database(t), migrateTestDatabase)
	proxy := testservices.NewProxy(t, testservices.Target(t, clone))
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	minimum := int32(1)
	s, err := OpenConfigured(ctx, proxy.DatabaseURL(t, clone), config.Storage{Database: config.DatabaseConfig{MaxConns: 1, MinConns: &minimum}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, proxy, ctx
}

// seedingRoundTrips runs prepare, then counts the round trips of seed on a
// fresh database, from the first statement to the commit.
func seedingRoundTrips(t *testing.T, prepare, seed func(context.Context, *Store) error) int64 {
	t.Helper()
	s, proxy, ctx := proxiedSeedingStore(t)
	if prepare != nil {
		if err := prepare(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	proxy.ResetRoundTrips()
	if err := seed(ctx, s); err != nil {
		t.Fatal(err)
	}
	return proxy.RoundTrips()
}

// Every boot step that seeds the declared configuration takes the same
// number of round trips for a small and for a large declaration: against
// a database 150 ms away, one round trip per YAML key ran 34 keys past the
// boot step's old 5 s bound and stopped the gateway.
func TestDeclaredSeedingRoundTripsDoNotGrowPostgres(t *testing.T) {
	teams := func(prefix string, n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("%s-%03d", prefix, i)
		}
		return out
	}
	createTeams := func(ids []string) func(context.Context, *Store) error {
		return func(ctx context.Context, s *Store) error {
			_, err := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) SELECT id,id,'console' FROM unnest($1::text[]) id`, ids)
			return err
		}
	}
	cases := []struct {
		name    string
		prepare func(n int) func(context.Context, *Store) error
		seed    func(n int) func(context.Context, *Store) error
	}{
		{"teams", nil, func(n int) func(context.Context, *Store) error {
			keys := []config.Key{}
			for _, team := range teams("team", n) {
				keys = append(keys, config.Key{Team: team}, config.Key{Team: team})
			}
			return func(ctx context.Context, s *Store) error { return s.EnsureDeclaredTeams(ctx, keys) }
		}},
		{"organizations", func(n int) func(context.Context, *Store) error {
			// Every declared team starts in another organization, so each
			// one is moved and audited.
			origin := []config.Organization{{ID: "origin", Name: "Origin", Teams: teams("team", 2*n)}}
			return func(ctx context.Context, s *Store) error { return s.EnsureDeclaredOrganizations(ctx, origin) }
		}, func(n int) func(context.Context, *Store) error {
			orgs := []config.Organization{}
			all := teams("team", 2*n)
			for i := range n {
				orgs = append(orgs, config.Organization{ID: fmt.Sprintf("org-%03d", i), Name: fmt.Sprintf("Org %d", i), AllowedModels: []string{"gpt"}, JITEmailDomains: []string{"example.com"},
					Teams: all[2*i : 2*i+2], ModelAliases: []config.OrganizationModelAlias{{ID: "fast", AliasOf: "gpt"}, {ID: "slow", AliasOf: "gpt", Disabled: true}}})
			}
			return func(ctx context.Context, s *Store) error { return s.EnsureDeclaredOrganizations(ctx, orgs) }
		}},
		{"vector stores", func(n int) func(context.Context, *Store) error {
			return createTeams(teams("team", n))
		}, func(n int) func(context.Context, *Store) error {
			stores := []config.DeclaredVectorStore{}
			for i, team := range teams("team", n) {
				stores = append(stores, config.DeclaredVectorStore{ID: fmt.Sprintf("vs-%03d", i), Name: "docs", Team: team, EmbeddingModel: "embed", SharedWith: []string{}})
			}
			return func(ctx context.Context, s *Store) error { return s.EnsureDeclaredVectorStores(ctx, stores) }
		}},
		{"workloads", nil, func(n int) func(context.Context, *Store) error {
			c := &config.Config{}
			for i, team := range teams("team", n) {
				c.Workloads = append(c.Workloads, config.Workload{ID: fmt.Sprintf("wl-%03d", i), Team: team, Name: "job", Disabled: i%2 == 0})
			}
			return func(ctx context.Context, s *Store) error { return s.EnsureDeclaredWorkloads(ctx, c) }
		}},
		{"prompt delegations", func(n int) func(context.Context, *Store) error {
			return createTeams(teams("team", n))
		}, func(n int) func(context.Context, *Store) error {
			base := config.PromptDelegations{}
			for _, team := range teams("team", n) {
				base = append(base, config.PromptDelegation{Team: team, Actions: []string{"prompts:write"}})
			}
			return func(ctx context.Context, s *Store) error { return s.EnsurePromptDelegationBase(ctx, base) }
		}},
		{"custom role bindings", func(n int) func(context.Context, *Store) error {
			return func(ctx context.Context, s *Store) error {
				_, err := s.pool.Exec(ctx, `INSERT INTO gateway_console_users(id,name,role,token_sha256) SELECT 'usr_'||lpad(to_hex(i),32,'0'),'user','team_admin',decode(lpad(to_hex(i),8,'0'),'hex') FROM generate_series(1,$1::int) i`, n)
				return err
			}
		}, func(n int) func(context.Context, *Store) error {
			role := config.CustomRole{ID: "key-operator", Name: "Key operator", BaseRole: "team_admin", Permissions: []string{"session:read", "config:read", "keys:read"}}
			base := config.CustomRolesConfig{Roles: []config.CustomRole{role}}
			for i := 1; i <= n; i++ {
				base.Bindings = append(base.Bindings, config.CustomRoleBinding{UserID: fmt.Sprintf("usr_%032x", i), RoleID: role.ID})
			}
			return func(ctx context.Context, s *Store) error { return s.EnsureCustomRoleBase(ctx, base) }
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			measure := func(n int) int64 {
				var prepare func(context.Context, *Store) error
				if c.prepare != nil {
					prepare = c.prepare(n)
				}
				return seedingRoundTrips(t, prepare, c.seed(n))
			}
			small, large := measure(2), measure(60)
			if small == 0 || large != small {
				t.Fatalf("round trips grow with the declaration: %d for 2 entries, %d for 60", small, large)
			}
		})
	}
}

// The batched seeding records what the per-row one did: the moved teams,
// one audit trail per move, the aliases, and nothing again on a second run.
func TestDeclaredOrganizationsBatchedKeepsMovesAndAuditPostgres(t *testing.T) {
	s, _, ctx := proxiedSeedingStore(t)
	if err := s.EnsureDeclaredOrganizations(ctx, []config.Organization{{ID: "origin", Name: "Origin", Teams: []string{"red", "blue"}}}); err != nil {
		t.Fatal(err)
	}
	declared := []config.Organization{
		{ID: "origin", Name: "Origin", Teams: []string{"red"}},
		{ID: "target", Name: "Target", Teams: []string{"blue", "green"}, ModelAliases: []config.OrganizationModelAlias{{ID: "fast", AliasOf: "gpt"}}},
	}
	for run := range 2 {
		if err := s.EnsureDeclaredOrganizations(ctx, declared); err != nil {
			t.Fatal(run, err)
		}
		rows := map[string]string{}
		for _, team := range []string{"red", "blue", "green"} {
			var organization string
			if err := s.pool.QueryRow(ctx, `SELECT organization_id FROM gateway_teams WHERE id=$1`, team).Scan(&organization); err != nil {
				t.Fatal(team, err)
			}
			rows[team] = organization
		}
		if rows["red"] != "origin" || rows["blue"] != "target" || rows["green"] != "target" {
			t.Fatalf("run %d: teams in %v", run, rows)
		}
		var moves, leaves, departures, aliases int
		if err := s.pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM gateway_identity_audit WHERE action='team.organization_move' AND target_id='blue/origin/target'),
			(SELECT count(*) FROM gateway_identity_audit WHERE action='team.organization_leave' AND target_id='blue' AND organization_id='origin'),
			(SELECT count(*) FROM gateway_team_departures WHERE team_id='blue' AND organization_id='origin'),
			(SELECT count(*) FROM gateway_organization_model_aliases WHERE organization_id='target' AND alias='fast' AND source='yaml')`).Scan(&moves, &leaves, &departures, &aliases); err != nil {
			t.Fatal(err)
		}
		// One move of blue, recorded once however many runs; green was new.
		if moves != 1 || leaves != 1 || departures != 1 || aliases != 1 {
			t.Fatalf("run %d: moves %d leaves %d departures %d aliases %d", run, moves, leaves, departures, aliases)
		}
	}
	if err := s.EnsureDeclaredOrganizations(ctx, []config.Organization{{ID: "a", Name: "A", Teams: []string{"x"}}, {ID: "b", Name: "B", Teams: []string{"x"}}}); err == nil {
		t.Fatal("a team declared in two organizations was accepted")
	}
}

// A second boot with the same declared vector stores writes nothing: the
// version of an unchanged store stays, a changed one moves once.
func TestDeclaredVectorStoresSecondRunWritesNothingPostgres(t *testing.T) {
	s, _, ctx := proxiedSeedingStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES('docs','docs','console'),('other','other','console')`); err != nil {
		t.Fatal(err)
	}
	stores := []config.DeclaredVectorStore{{ID: "vs-a", Name: "A", Team: "docs", EmbeddingModel: "embed"}, {ID: "vs-b", Name: "B", Team: "docs", EmbeddingModel: "embed", SharedWith: []string{"other"}}}
	version := func(id string) int64 {
		var v int64
		if err := s.pool.QueryRow(ctx, `SELECT version FROM gateway_vector_stores WHERE id=$1`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if err := s.EnsureDeclaredVectorStores(ctx, stores); err != nil {
		t.Fatal(err)
	}
	a, b := version("vs-a"), version("vs-b")
	if err := s.EnsureDeclaredVectorStores(ctx, stores); err != nil {
		t.Fatal(err)
	}
	if version("vs-a") != a || version("vs-b") != b {
		t.Fatalf("an unchanged declaration wrote: %d->%d, %d->%d", a, version("vs-a"), b, version("vs-b"))
	}
	stores[1].Name = "B renamed"
	if err := s.EnsureDeclaredVectorStores(ctx, stores); err != nil {
		t.Fatal(err)
	}
	if version("vs-a") != a || version("vs-b") != b+1 {
		t.Fatal("a changed declaration did not move its version once")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_vector_stores SET chunk_count=1 WHERE id='vs-a'`); err != nil {
		t.Fatal(err)
	}
	stores[0].EmbeddingModel = "other-embed"
	if err := s.EnsureDeclaredVectorStores(ctx, stores); err == nil {
		t.Fatal("a store holding vectors changed its embedding model")
	}
}

// Replicas that boot together seed the same declaration at the same time:
// rows are locked in id order, so neither deadlocks nor fails, and the
// result is what one boot alone writes, each move audited once.
func TestDeclaredSeedingConcurrentBootsPostgres(t *testing.T) {
	clone := testdatabase.Clone(t, testservices.Database(t), migrateTestDatabase)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	open := func() *Store {
		s, err := OpenConfigured(ctx, clone, config.Storage{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	replicas := []*Store{open(), open(), open()}
	if _, err := replicas[0].pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) SELECT 'team-'||lpad(i::text,3,'0'),'t','console' FROM generate_series(0,39) i`); err != nil {
		t.Fatal(err)
	}
	keys := []config.Key{}
	c := &config.Config{}
	orgs := []config.Organization{}
	stores := []config.DeclaredVectorStore{}
	for i := range 40 {
		team := fmt.Sprintf("team-%03d", i)
		keys = append(keys, config.Key{Team: team})
		c.Workloads = append(c.Workloads, config.Workload{ID: fmt.Sprintf("wl-%03d", i), Team: team, Name: "job"})
		stores = append(stores, config.DeclaredVectorStore{ID: fmt.Sprintf("vs-%03d", i), Name: "docs", Team: team, EmbeddingModel: "embed"})
	}
	for i := range 20 {
		orgs = append(orgs, config.Organization{ID: fmt.Sprintf("org-%03d", i), Name: fmt.Sprintf("Org %d", i), Teams: []string{fmt.Sprintf("team-%03d", 2*i), fmt.Sprintf("team-%03d", 2*i+1)}})
	}
	errs := make(chan error, len(replicas))
	for _, s := range replicas {
		go func() {
			err := s.EnsureDeclaredTeams(ctx, keys)
			if err == nil {
				err = s.EnsureDeclaredOrganizations(ctx, orgs)
			}
			if err == nil {
				err = s.EnsureDeclaredVectorStores(ctx, stores)
			}
			if err == nil {
				err = s.EnsureDeclaredWorkloads(ctx, c)
			}
			errs <- err
		}()
	}
	for range replicas {
		if err := <-errs; err != nil {
			t.Fatal("a concurrent boot failed its seeding", err)
		}
	}
	var teams, moved, workloads, vectors, audits int
	if err := replicas[0].pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM gateway_teams WHERE id LIKE 'team-%'),
		(SELECT count(*) FROM gateway_teams WHERE organization_id LIKE 'org-%'),
		(SELECT count(*) FROM gateway_workloads WHERE source='yaml' AND deleted_at IS NULL),
		(SELECT count(*) FROM gateway_vector_stores WHERE source='config'),
		(SELECT count(*) FROM gateway_identity_audit WHERE action='team.organization_move')`).Scan(&teams, &moved, &workloads, &vectors, &audits); err != nil {
		t.Fatal(err)
	}
	// Each team left its first organization once: one move audited per
	// team, not one per replica.
	if teams != 40 || moved != 40 || workloads != 40 || vectors != 40 || audits != 40 {
		t.Fatalf("teams %d moved %d workloads %d vector stores %d moves audited %d", teams, moved, workloads, vectors, audits)
	}
}
