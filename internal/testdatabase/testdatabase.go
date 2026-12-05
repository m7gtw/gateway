// Package testdatabase gives PostgreSQL integration tests a migrated database of
// their own without migrating it per test.
//
// With some 300 migrations, migrating a fresh schema per test took most of
// a test's time and, on a loaded machine (the full suite runs packages in
// parallel), outran the per-test budgets: "context deadline exceeded at step
// N". Instead, each test process migrates one template database once and
// every test gets a clone of it (CREATE DATABASE … TEMPLATE …), dropped when
// the test ends. Only tests importing this package link it.
package testdatabase

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// FromScratchBudget is the time one migration of an empty database or
// schema from version 0 may take: the template's, the fallback schema's and
// that of a test that exercises the migrations themselves. Every
// migration in one go is minutes of work on a busy host, not seconds.
const FromScratchBudget = 3 * time.Minute

// cloneBudget bounds creating one clone.
const cloneBudget = time.Minute

// dropBudget bounds dropping one clone. A drop asks the server for an
// immediate checkpoint, which waits behind every other clone's WAL on a
// loaded server (measured over a minute under parallel gates), so it gets the
// from-scratch budget: a slow server still fails the test, a busy one does not.
const dropBudget = FromScratchBudget

// staleTemplates is how old a template left by a killed test process must
// be before a new process drops it.
const staleTemplates = 6 * time.Hour

// Migrate brings the database at the URL to the current schema, and
// closes every connection it opened before returning.
type Migrate func(ctx context.Context, databaseURL string) error

type template struct {
	once  sync.Once
	name  string
	err   error
	owned bool
}

// inheritedTemplate names the template a test process made for the test
// binaries it starts itself (a crash or boot child re-running one test):
// they clone it instead of migrating their own, and never drop it, so a
// child killed on purpose leaves nothing behind.
const inheritedTemplate = "GATEWAY_TEST_DATABASE_TEMPLATE"

var (
	mu        sync.Mutex
	templates = map[string]*template{}
)

// Clone returns the URL of a new database, cloned from this process's
// template of baseURL's server (migrated once by migrate), dropped when the
// test ends. When the role may not create databases, it falls back to a
// fresh schema of baseURL's database migrated within FromScratchBudget.
func Clone(t testing.TB, baseURL string, migrate Migrate) string {
	t.Helper()
	tpl := templateFor(baseURL, migrate)
	if errors.Is(tpl.err, errNoCreateDB) {
		return freshSchema(t, baseURL, migrate)
	}
	if tpl.err != nil {
		t.Fatalf("test template database: %v", tpl.err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), cloneBudget)
	defer cancel()
	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	name := fmt.Sprintf("gw_t_%d_%s", time.Now().Unix(), randomHex(6))
	for attempt := 0; ; attempt++ {
		_, err = admin.Exec(ctx, `CREATE DATABASE `+name+` TEMPLATE `+tpl.name)
		// 55006: another session is connected to the template; none of ours
		// stays connected, so a moment later it is free.
		var pg *pgconn.PgError
		if err == nil || !errors.As(err, &pg) || pg.Code != "55006" || attempt >= 20 || ctx.Err() != nil {
			break
		}
		time.Sleep(time.Duration(50*(attempt+1)) * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("clone the test template: %v", err)
	}
	t.Cleanup(func() { dropDatabase(t, baseURL, name) })
	// The test's sessions do not wait for the WAL flush at commit.
	// Every clone writes some 9 MB of WAL and every drop forces a
	// checkpoint, so with parallel suites on one machine a commit waited up
	// to seconds for the disk, and the gateway's bounded database steps (a
	// request's admission, its receipt, an administrative write) failed
	// with 503 for the machine's sake. A committed row is still visible to
	// every session at once; only a crash of the test server could lose
	// it, and the server is thrown away with the run.
	if _, err = admin.Exec(ctx, `ALTER DATABASE `+name+` SET synchronous_commit = off`); err != nil {
		t.Fatalf("set up the test database: %v", err)
	}
	return databaseURL(baseURL, name)
}

// Prepare migrates the template of baseURL's server now, so the first test
// does not pay for it inside its own deadline; a package's TestMain calls
// it before m.Run. A failure is reported by the first Clone.
func Prepare(baseURL string, migrate Migrate) {
	templateFor(baseURL, migrate)
}

// DropTemplates drops the templates this process made; a package's
// TestMain calls it after m.Run.
func DropTemplates() {
	mu.Lock()
	defer mu.Unlock()
	for base, tpl := range templates {
		if !tpl.owned {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), cloneBudget)
		if admin, err := pgx.Connect(ctx, base); err == nil {
			_, _ = admin.Exec(ctx, `DROP DATABASE IF EXISTS `+tpl.name+` WITH (FORCE)`)
			_ = admin.Close(ctx)
		}
		cancel()
	}
}

var errNoCreateDB = errors.New("the test role may not create databases")

func templateFor(baseURL string, migrate Migrate) *template {
	mu.Lock()
	tpl := templates[baseURL]
	if tpl == nil {
		tpl = &template{}
		templates[baseURL] = tpl
	}
	mu.Unlock()
	tpl.once.Do(func() {
		if name := os.Getenv(inheritedTemplate); name != "" {
			tpl.name = name
			return
		}
		tpl.name, tpl.err = makeTemplate(baseURL, migrate)
		if tpl.err == nil {
			tpl.owned = true
			_ = os.Setenv(inheritedTemplate, tpl.name)
		}
	})
	return tpl
}

func makeTemplate(baseURL string, migrate Migrate) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), FromScratchBudget)
	defer cancel()
	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		return "", err
	}
	defer admin.Close(context.Background())
	dropStaleTemplates(ctx, admin)
	name := fmt.Sprintf("gw_tpl_%d_%s", time.Now().Unix(), randomHex(4))
	if _, err := admin.Exec(ctx, `CREATE DATABASE `+name); err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "42501" {
			return "", errNoCreateDB
		}
		return "", err
	}
	if err := migrate(ctx, databaseURL(baseURL, name)); err != nil {
		_, _ = admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
		return "", fmt.Errorf("migrate %s: %w", name, err)
	}
	// No one connects to a template again: a stray session would make
	// every clone wait.
	if _, err := admin.Exec(ctx, `ALTER DATABASE `+name+` WITH ALLOW_CONNECTIONS false`); err != nil {
		_, _ = admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
		return "", err
	}
	return name, nil
}

// dropStaleTemplates drops templates and clones left by test processes
// that were killed (a -timeout panic, a signal) before their cleanups ran.
func dropStaleTemplates(ctx context.Context, admin *pgx.Conn) {
	rows, err := admin.Query(ctx, `SELECT datname FROM pg_database WHERE datname LIKE 'gw\_tpl\_%' OR datname LIKE 'gw\_t\_%'`)
	if err != nil {
		return
	}
	var stale []string
	for rows.Next() {
		var name string
		if rows.Scan(&name) != nil {
			continue
		}
		parts := strings.Split(name, "_")
		if len(parts) != 4 {
			continue
		}
		// gw_tpl_<unix>_<hex> and gw_t_<unix>_<hex>
		if at, err := strconv.ParseInt(parts[2], 10, 64); err == nil && time.Since(time.Unix(at, 0)) > staleTemplates {
			stale = append(stale, name)
		}
	}
	rows.Close()
	for _, name := range stale {
		_, _ = admin.Exec(ctx, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
	}
}

func dropDatabase(t testing.TB, baseURL, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), dropBudget)
	defer cancel()
	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Errorf("drop test database: %v", err)
		return
	}
	defer admin.Close(context.Background())
	if _, err := admin.Exec(ctx, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`); err != nil {
		t.Errorf("drop test database: %v", err)
	}
}

// freshSchema is the fallback without CREATEDB: a new schema of the base
// database, migrated from version 0 within FromScratchBudget (migrate must
// not cap it lower).
func freshSchema(t testing.TB, baseURL string, migrate Migrate) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), FromScratchBudget)
	defer cancel()
	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	schema := "gw_test_" + randomHex(8)
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		_ = admin.Close(ctx)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), cloneBudget)
		defer stop()
		if _, err := admin.Exec(cleanup, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
		_ = admin.Close(cleanup)
	})
	u := SearchPath(baseURL, schema)
	if err := migrate(ctx, u); err != nil {
		t.Fatalf("migrate the test schema: %v", err)
	}
	return u
}

// SearchPath returns the URL with search_path set to the schema.
func SearchPath(databaseURL, schema string) string {
	u, err := url.Parse(databaseURL)
	if err != nil {
		return databaseURL
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// databaseURL points the base URL at another database of the same server,
// without a search_path the base may carry.
func databaseURL(baseURL, name string) string {
	u, err := url.Parse(baseURL)
	if err != nil {
		return baseURL
	}
	u.Path = "/" + name
	q := u.Query()
	q.Del("search_path")
	u.RawQuery = q.Encode()
	return u.String()
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
