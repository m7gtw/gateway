package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/m7gtw/gateway/internal/testdatabase"
)

func TestIdentityInventoryBounds(t *testing.T) {
	base := InventoryFilter{Limit: 100, Offset: 10000}
	for _, kind := range []string{"keys", "teams", "users"} {
		if err := ValidateInventoryFilter(kind, base); err != nil {
			t.Fatal(kind, err)
		}
	}
	tests := []InventoryFilter{{Limit: 0}, {Limit: 101}, {Limit: 1, Offset: -1}, {Limit: 1, Offset: 10001}, {Limit: 1, Search: strings.Repeat("x", 129)}, {Limit: 1, Search: "\x00"}, {Limit: 1, Search: string([]byte{0xff})}, {Limit: 1, Status: "active|deleted"}, {Limit: 1, Status: "active|revoked"}, {Limit: 1, Status: "bogus"}, {Limit: 1, TeamID: strings.Repeat("x", 129)}, {Limit: 1, Kind: "unknown"}}
	for _, f := range tests {
		if !errors.Is(ValidateInventoryFilter("keys", f), ErrInventoryFilter) {
			t.Fatalf("accepted invalid filter: %#v", f)
		}
	}
	if err := ValidateInventoryFilter("unknown", base); err == nil {
		t.Fatal("unknown inventory accepted")
	}
	if err := ValidateInventoryFilter("teams", InventoryFilter{Limit: 1, Role: "admin"}); err == nil {
		t.Fatal("foreign filter ignored")
	}
	// Bounds must be checked before acquiring any database connection.
	if _, err := (*Store)(nil).ListTeamInventory(context.Background(), InventoryFilter{}, nil); !errors.Is(err, ErrInventoryFilter) {
		t.Fatal(err)
	}
	if got := inventorySearch(`50%_\`); got != `%50\%\_\\%` {
		t.Fatalf("literal search escaping: %q", got)
	}
}

// inventoryTestStore opens a store on a database of the test's own,
// cloned from the package's migrated template (internal/testdatabase).
func inventoryTestStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set GATEWAY_TEST_DATABASE_URL for real PostgreSQL inventory tests")
	}
	clone := testdatabase.Clone(t, dsn, migrateTestDatabase)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	cfg, err := pgxpool.ParseConfig(clone)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{pool: pool}
	t.Cleanup(s.Close)
	// Already at the current version: verifies and returns.
	if err = s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return s, ctx
}

// migrateTestDatabase migrates the package's template from version 0
// within testdatabase.FromScratchBudget, and closes its pool.
func migrateTestDatabase(ctx context.Context, databaseURL string) error {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	return (&Store{pool: pool}).migrate(ctx)
}

// TestMain drops the package's template database after the run.
func TestMain(m *testing.M) {
	// The template is migrated before any test starts its own clock.
	if dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL"); dsn != "" {
		testdatabase.Prepare(dsn, migrateTestDatabase)
	}
	code := m.Run()
	testdatabase.DropTemplates()
	os.Exit(code)
}

func TestIdentityInventoryPostgresScopeFiltersAndSecrets(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	// Equal creation timestamps exercise the second, stable ordering key. The
	// fixture exceeds the legacy 500-row limit and puts literal wildcards last.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source,created_at) SELECT 'team_'||lpad(n::text,3,'0'),CASE WHEN n=1 THEN '50%_\' ELSE 'team '||n END,'console','2025-01-01'::timestamptz FROM generate_series(1,505) n`); err != nil {
		t.Fatal(err)
	}
	f := InventoryFilter{Limit: 100}
	page, err := s.ListTeamInventory(ctx, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 505 || len(page.Items) != 100 || !page.Truncated || page.Items[0].ID != "team_505" || page.Items[99].ID != "team_406" {
		t.Fatalf("unexpected first page: total=%d,len=%d,head=%s", page.Total, len(page.Items), page.Items[0].ID)
	}
	f.Offset = 500
	page, err = s.ListTeamInventory(ctx, f, nil)
	if err != nil || page.Total != 505 || len(page.Items) != 5 || page.Truncated {
		t.Fatal("last page", page, err)
	}
	f.Offset = 10000
	page, err = s.ListTeamInventory(ctx, f, nil)
	if err != nil || page.Total != 505 || len(page.Items) != 0 || page.Items == nil || page.Truncated {
		t.Fatal("empty offset preserves count", page, err)
	}
	f = InventoryFilter{Limit: 10, Search: `%_\`}
	page, err = s.ListTeamInventory(ctx, f, nil)
	if err != nil || page.Total != 1 || page.Items[0].ID != "team_001" {
		t.Fatal("wildcards expanded", page, err)
	}
	for _, scope := range [][]string{{}, {"team_002"}} {
		f = InventoryFilter{Limit: 10, TeamID: "team_001"}
		page, err = s.ListTeamInventory(ctx, f, scope)
		if err != nil || page.Total != 0 || len(page.Items) != 0 {
			t.Fatal("scope bypass", page, err)
		}
	}
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_teams SET deleted_at=now() WHERE id='team_505'`); err != nil {
		t.Fatal(err)
	}
	page, err = s.ListTeamInventory(ctx, InventoryFilter{Limit: 10, Status: "deleted"}, nil)
	if err != nil || page.Total != 1 || page.Items[0].DeletedAt == nil || page.Items[0].Status != "deleted" {
		t.Fatal("deleted teams", page, err)
	}
	page, err = s.ListTeamInventory(ctx, InventoryFilter{Limit: 10, Status: "all", Source: "yaml"}, nil)
	if err != nil || page.Total != 0 {
		t.Fatal("source filter", page, err)
	}
	for i, status := range []string{"active", "revoked", "expired", "deleted"} {
		digest := sha256.Sum256([]byte("synthetic inventory secret " + status))
		_, err = s.pool.Exec(ctx, `INSERT INTO gateway_managed_keys(id,alias,kind,principal,team_id,secret_sha256,allowed_models,scopes,created_at,expires_at,revoked_at,deleted_at) VALUES($1,$2,$3,'50%_\','team_001',$4,ARRAY['chat'],ARRAY['route:chat'],'2025-01-01',CASE WHEN $2='expired' THEN now()-interval '1 second' ELSE NULL END,CASE WHEN $2='revoked' THEN now() ELSE NULL END,CASE WHEN $2='deleted' THEN now() ELSE NULL END)`, fmt.Sprintf("key_%d", i), status, []string{"virtual", "service_account"}[i%2], digest[:])
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, status := range []string{"active", "revoked", "expired", "deleted"} {
		kp, err := s.ListManagedKeyInventory(ctx, InventoryFilter{Limit: 10, Status: status}, []string{"team_001"})
		if err != nil || kp.Total != 1 || kp.Items[0].Status != status {
			t.Fatal(status, kp, err)
		}
		if status == "deleted" && kp.Items[0].DeletedAt == nil {
			t.Fatal("missing tombstone")
		}
	}
	keys, err := s.ListManagedKeyInventory(ctx, InventoryFilter{Limit: 10, Status: "all", Search: `%_\`}, nil)
	if err != nil || keys.Total != 3 {
		t.Fatal("default deleted exclusion/search", keys, err)
	}
	denied, err := s.ListManagedKeyInventory(ctx, InventoryFilter{Limit: 10}, []string{})
	if err != nil || denied.Total != 0 {
		t.Fatal("empty key scope opened global", denied, err)
	}
	selected, err := s.ListManagedKeyInventory(ctx, InventoryFilter{Limit: 10, Kind: "service_account"}, nil)
	if err != nil || selected.Total != 1 {
		t.Fatal("key kind", selected, err)
	}
	body, err := json.Marshal(keys)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"secret_sha256", "synthetic inventory secret", "credential", "generation"} {
		if strings.Contains(string(body), forbidden) {
			t.Fatal("secret/rotation material escaped DTO")
		}
	}
	digest := sha256.Sum256([]byte("synthetic user token"))
	u, err := s.CreateConsoleUser(ctx, `name 50%_\`, "viewer", []string{"team_001", "team_002"}, digest[:], "test", "test-request")
	if err != nil {
		t.Fatal(err)
	}
	users, err := s.ListConsoleUserInventory(ctx, InventoryFilter{Limit: 10, Search: `%_\`, Role: "viewer", TeamID: "team_001"})
	if err != nil || users.Total != 1 || users.Items[0].ID != u.ID || len(users.Items[0].TeamIDs) != 2 {
		t.Fatal("user membership/name", users, err)
	}
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_teams SET deleted_at=now() WHERE id='team_002'; UPDATE gateway_console_users SET disabled_at=now()`); err != nil {
		t.Fatal(err)
	}
	users, err = s.ListConsoleUserInventory(ctx, InventoryFilter{Limit: 10, Status: "disabled"})
	if err != nil || users.Total != 1 || len(users.Items[0].TeamIDs) != 1 {
		t.Fatal("disabled/active memberships", users, err)
	}
	users, err = s.ListConsoleUserInventory(ctx, InventoryFilter{Limit: 10, TeamID: "team_002"})
	if err != nil || users.Total != 0 {
		t.Fatal("deleted membership filter", users, err)
	}
	users, err = s.ListConsoleUserInventory(ctx, InventoryFilter{Limit: 10, Status: "active"})
	if err != nil || users.Total != 0 {
		t.Fatal("disabled exclusion", users, err)
	}

	// Every inventory must page beyond the former 500-row cap, not only teams.
	if _, err = s.pool.Exec(ctx, `INSERT INTO gateway_managed_keys(id,alias,kind,principal,team_id,secret_sha256,allowed_models,scopes,created_at) SELECT 'bulk_key_'||lpad(n::text,3,'0'),'bulk','virtual','bulk','team_001',decode(md5('key'||n)||md5('key'||n),'hex'),ARRAY['chat'],ARRAY['route:chat'],'2025-01-01'::timestamptz FROM generate_series(1,505) n`); err != nil {
		t.Fatal(err)
	}
	keys, err = s.ListManagedKeyInventory(ctx, InventoryFilter{Limit: 100, Offset: 500, Search: "bulk_key_"}, nil)
	if err != nil || keys.Total != 505 || len(keys.Items) != 5 || keys.Truncated || keys.Items[0].ID != "bulk_key_005" {
		t.Fatal("keys beyond legacy cap", keys, err)
	}
	if _, err = s.pool.Exec(ctx, `INSERT INTO gateway_console_users(id,name,role,token_sha256,created_at) SELECT 'bulk_user_'||lpad(n::text,3,'0'),'bulk','viewer',decode(md5('user'||n)||md5('user'||n),'hex'),'2025-01-01'::timestamptz FROM generate_series(1,505) n`); err != nil {
		t.Fatal(err)
	}
	users, err = s.ListConsoleUserInventory(ctx, InventoryFilter{Limit: 100, Offset: 500, Search: "bulk_user_"})
	if err != nil || users.Total != 505 || len(users.Items) != 5 || users.Truncated || users.Items[0].ID != "bulk_user_005" {
		t.Fatal("users beyond legacy cap", users, err)
	}
	page, err = s.ListTeamInventory(ctx, InventoryFilter{Limit: 1, Search: "' OR true --"}, nil)
	if err != nil || page.Total != 0 {
		t.Fatal("query text escaped parameter", page, err)
	}
	body, _ = json.Marshal(u)
	if strings.Contains(string(body), "token") || strings.Contains(string(body), "sha256") {
		t.Fatal("user token escaped DTO")
	}
}

func TestIdentityInventoryRepeatableReadSnapshot(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	// A second connection commits a new row after count. The same inventory
	// transaction must not see it during page selection.
	page, err := inventoryRead(ctx, s, InventoryFilter{Limit: 10}, func(tx pgx.Tx, p *InventoryPage[Team]) error {
		if e := tx.QueryRow(ctx, `SELECT count(*) FROM gateway_teams`).Scan(&p.Total); e != nil {
			return e
		}
		if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(name,source) VALUES('concurrent writer','console')`); e != nil {
			return e
		}
		var count int64
		if e := tx.QueryRow(ctx, `SELECT count(*) FROM gateway_teams`).Scan(&count); e != nil {
			return e
		}
		if count != p.Total {
			return fmt.Errorf("count/page mixed snapshots: %d vs %d", p.Total, count)
		}
		return nil
	})
	if err != nil || page.Total != 0 {
		t.Fatal(page, err)
	}
	after, err := s.ListTeamInventory(ctx, InventoryFilter{Limit: 10}, nil)
	if err != nil || after.Total != 1 {
		t.Fatal("new snapshot not visible", after, err)
	}
}
