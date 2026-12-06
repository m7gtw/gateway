package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testdatabase"
	"github.com/m7gtw/gateway/internal/testservices"
)

func boundOf(t *testing.T, ctx context.Context) time.Duration {
	t.Helper()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("no bound")
	}
	return time.Until(deadline)
}

// adminStoreContext floors a step at admin_timeout, which admission_timeout
// no longer raises; backgroundStoreContext floors it at
// background_timeout, which neither other bound raises; the boot's steps
// take startup_timeout. Before, every administrative step took
// admission_timeout when larger, and background work had no bound of its
// own.
func TestDatabaseStepHelpersFollowTheirOwnBounds(t *testing.T) {
	s := &Server{}
	s.databaseBounds.admission.Store(int64(20 * time.Second))
	s.databaseBounds.admin.Store(int64(5 * time.Second))
	s.databaseBounds.background.Store(int64(4 * time.Second))
	s.databaseBounds.startup.Store(int64(45 * time.Second))
	for _, tc := range []struct {
		name string
		make func() (context.Context, context.CancelFunc)
		want time.Duration
	}{
		{"an admin step below admin_timeout", func() (context.Context, context.CancelFunc) {
			return s.adminStoreContext(context.Background(), 3*time.Second)
		}, 5 * time.Second},
		{"an admin step above admin_timeout", func() (context.Context, context.CancelFunc) {
			return s.adminStoreContext(context.Background(), 8*time.Second)
		}, 8 * time.Second},
		{"a background step below background_timeout", func() (context.Context, context.CancelFunc) {
			return s.backgroundStoreContext(context.Background(), time.Second)
		}, 4 * time.Second},
		{"a background step above background_timeout", func() (context.Context, context.CancelFunc) {
			return s.backgroundStoreContext(context.Background(), 9*time.Second)
		}, 9 * time.Second},
		{"admission", func() (context.Context, context.CancelFunc) { return s.admissionContext(context.Background()) }, 20 * time.Second},
		{"startup", func() (context.Context, context.CancelFunc) { return s.StartupStoreContext(context.Background()) }, 45 * time.Second},
	} {
		ctx, cancel := tc.make()
		if got := boundOf(t, ctx); !within(got, tc.want) {
			t.Error(tc.name, got, tc.want)
		}
		cancel()
	}
	// Raising the other bounds never raises background work's.
	s.databaseBounds.admin.Store(int64(25 * time.Second))
	ctx, cancel := s.backgroundStoreContext(context.Background(), time.Second)
	defer cancel()
	if got := boundOf(t, ctx); !within(got, 4*time.Second) {
		t.Fatal("background_timeout was raised by another bound", got)
	}
	// A Server built without New keeps every default.
	bare := &Server{}
	for name, got := range map[string]time.Duration{"admin": bare.adminBound(), "background": bare.backgroundBound(), "admission": bare.admissionBound()} {
		if want := map[string]time.Duration{"admin": 5 * time.Second, "background": 5 * time.Second, "admission": 2 * time.Second}[name]; got != want {
			t.Error("default", name, got)
		}
	}
	startup, stop := bare.StartupStoreContext(context.Background())
	defer stop()
	if got := boundOf(t, startup); !within(got, 10*time.Second) {
		t.Fatal("default startup bound", got)
	}
	// The Enterprise host reaches the same helpers.
	host := serverHost{s}
	if c, done := host.AdminStoreContext(context.Background(), time.Second); !within(boundOf(t, c), 25*time.Second) {
		t.Fatal("host admin bound")
	} else {
		done()
	}
	if c, done := host.BackgroundStoreContext(context.Background(), time.Second); !within(boundOf(t, c), 4*time.Second) {
		t.Fatal("host background bound")
	} else {
		done()
	}
}

// The helpers mark each step's class, and the pool keeps the shares: with
// one console connection allowed, a second console step waits until its
// bound ends while a background step, a request's admission and an
// ordinary step still get a connection. Before, nothing marked the steps
// and the second console step took a connection like any other.
func TestDatabaseStepHelpersDrawOnTheirPoolSharesPostgres(t *testing.T) {
	clone := testdatabase.Clone(t, testservices.Database(t), gatewaytest.MigrateTestDatabase)
	one, adminCap, backgroundCap := int32(0), int32(1), int32(1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db, err := store.OpenConfigured(ctx, clone, config.Storage{Database: config.DatabaseConfig{MaxConns: 3, AdmissionReservedConnections: &one, AdminMaxConnections: &adminCap, BackgroundMaxConnections: &backgroundCap, StartupTimeout: "30s"}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &Server{store: db}
	s.databaseBounds.admin.Store(int64(400 * time.Millisecond))
	s.databaseBounds.background.Store(int64(5 * time.Second))
	s.databaseBounds.admission.Store(int64(5 * time.Second))

	locker, err := pgx.Connect(ctx, clone)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close(context.Background())
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `LOCK TABLE gateway_usage_events IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	// A console step that holds its connection behind the lock.
	held, release := s.adminStoreContext(context.Background(), 10*time.Second)
	defer release()
	blocked := make(chan error, 1)
	go func() {
		_, err := db.CountEndUserData(held, "alpha", "alice@example.test")
		blocked <- err
	}()
	waitFor(t, "the console step's query to wait on the lock", func() bool {
		var waiting bool
		if err := locker.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE relation='gateway_usage_events'::regclass AND NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	second, stop := s.adminStoreContext(context.Background(), 0)
	err = db.Ping(second)
	stop()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("a second console step got a connection beyond the console's share", err)
	}
	background, stop := s.backgroundStoreContext(context.Background(), 0)
	if err = db.Ping(background); err != nil {
		t.Fatal("a background step", err)
	}
	stop()
	admission, stop := s.admissionContext(context.Background())
	if err = db.Ping(admission); err != nil {
		t.Fatal("admission", err)
	}
	stop()
	if err = db.Ping(context.Background()); err != nil {
		t.Fatal("an ordinary step", err)
	}
	_ = tx.Rollback(ctx)
	if err = <-blocked; err != nil {
		t.Fatal("the first console step", err)
	}
	release()
	again, stop := s.adminStoreContext(context.Background(), 0)
	defer stop()
	if err = db.Ping(again); err != nil {
		t.Fatal("the console's share was not given back", err)
	}
}

// The classes of the steps that must not starve, and of nested steps. With
// the unreserved share full (two ordinary steps behind a lock, in a pool of
// three with one connection reserved for admission): a step before the
// provider (admissionStepContext) and the usage write take the reserved
// connection, while a request step (span ingest, trace reads) and an
// ordinary one wait. With the console's single slot held by one step, a
// step nested in it (a helper called with its context) reuses that slot,
// and so does a console helper nested in a request step. Before, the first
// two waited in the unreserved share while the reserved connection sat
// idle, and each nested step asked for a slot of its own and waited on its
// outer step until its bound ended.
func TestStepClassesForAdmissionUsageAndNestedStepsPostgres(t *testing.T) {
	clone := testdatabase.Clone(t, testservices.Database(t), gatewaytest.MigrateTestDatabase)
	reserved, adminCap, backgroundCap := int32(1), int32(1), int32(1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db, err := store.OpenConfigured(ctx, clone, config.Storage{Database: config.DatabaseConfig{MaxConns: 3, AdmissionReservedConnections: &reserved, AdminMaxConnections: &adminCap, BackgroundMaxConnections: &backgroundCap, StartupTimeout: "30s", AcquireTimeout: "400ms"}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &Server{store: db}
	for _, b := range []*atomic.Int64{&s.databaseBounds.admin, &s.databaseBounds.background, &s.databaseBounds.admission} {
		b.Store(int64(500 * time.Millisecond))
	}
	locker, err := pgx.Connect(ctx, clone)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close(context.Background())
	hold := func(steps ...context.Context) func() {
		t.Helper()
		tx, err := locker.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `LOCK TABLE gateway_usage_events IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, len(steps))
		for _, step := range steps {
			go func() {
				_, err := db.CountEndUserData(step, "alpha", "alice@example.test")
				done <- err
			}()
		}
		waitFor(t, "the held steps to wait on the lock", func() bool {
			var waiting int
			if err := locker.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE relation='gateway_usage_events'::regclass AND NOT granted`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting == len(steps)
		})
		return func() {
			t.Helper()
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			for range steps {
				if err := <-done; err != nil {
					t.Fatal("a held step", err)
				}
			}
		}
	}
	ping := func(ctx context.Context, cancel context.CancelFunc) error {
		defer cancel()
		return db.Ping(ctx)
	}
	long := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 20*time.Second)
	}

	// The unreserved share full of ordinary steps.
	first, stopFirst := long()
	second, stopSecond := long()
	release := hold(first, second)
	if err := ping(s.admissionStepContext(context.Background(), "test_step", 0)); err != nil {
		t.Fatal("a step before the provider did not get the reserved connection", err)
	}
	if err := ping(s.usageWriteContext(context.Background())); err != nil {
		t.Fatal("the usage write did not get the reserved connection", err)
	}
	if err := ping(s.requestStoreContext(context.Background(), 0)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("a request step took the admission reserve", err)
	}
	release()
	stopFirst()
	stopSecond()

	// The console's one slot held by a step: a step nested in it reuses
	// the slot, while another console step waits.
	outer, stopOuter := s.adminStoreContext(context.Background(), 20*time.Second)
	release = hold(outer)
	if err := ping(s.adminStoreContext(outer, 0)); err != nil {
		t.Fatal("a console step nested in another waited for a second slot", err)
	}
	if err := ping(s.backgroundStoreContext(outer, 0)); err != nil {
		t.Fatal("a background helper nested in a console step waited for a slot", err)
	}
	if err := ping(s.adminStoreContext(context.Background(), 0)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("a second console step got a connection beyond the console's share", err)
	}
	release()
	stopOuter()

	// A request step (an upload holding its transaction) and a console
	// helper inside it: one slot, and the console's share untouched.
	upload, stopUpload := s.requestStoreContext(context.Background(), 20*time.Second)
	console, stopConsole := s.adminStoreContext(context.Background(), 20*time.Second)
	release = hold(upload, console)
	if err := ping(s.adminStoreContext(upload, 0)); err != nil {
		t.Fatal("a console helper nested in a request step waited for a slot", err)
	}
	release()
	stopUpload()
	stopConsole()
}

// The database settings API: the three step bounds saved now and adopted
// at the next restart (reload_to_apply on every row), validated whole,
// written under the configuration version (a second identical write is a
// conflict and records nothing), reverted to the YAML, and only with
// boot_settings_management; read-only rows for the pool's lock_timeout and
// shares. Precedence at a restart: the override (with the flag on), then
// the YAML, then the default.
func TestDatabaseSettingsPostgresSaveRestartRevertAndGuards(t *testing.T) {
	db, dsn := isolatedPostgresStore(t)
	one, cookie := adminFixture(t)
	c := one.base
	t.Setenv("TEST_DATABASE_SETTINGS", dsn)
	c.Storage.DatabaseURLEnv = "TEST_DATABASE_SETTINGS"
	c.Features["boot_settings_management"] = true
	c.Storage.Database.AdmissionTimeout, c.Storage.Database.AdminTimeout, c.Storage.Database.BackgroundTimeout = "3s", "", ""
	var err error
	if c.Server, err = (config.ServerConfig{}).Capture(nil); err != nil {
		t.Fatal(err)
	}
	restart := func() *Server {
		t.Helper()
		s := New(c, nil)
		s.SetStore(db, 0)
		if err := s.RefreshControl(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AdoptBootSettings(); err != nil {
			t.Fatal(err)
		}
		return s
	}
	one = restart()
	csrf := strings.Split(cookie, ".")[1]
	write := func(s *Server, method, body, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/admin/database-settings", strings.NewReader(body))
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", token)
		r.Header.Set("X-Request-Id", "database-settings")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	type view struct {
		Version        int64                         `json:"version"`
		Override       *config.DatabaseStepBounds    `json:"override"`
		Manageable     bool                          `json:"manageable"`
		Settings       []config.DatabaseSetting      `json:"settings"`
		Warnings       []config.DatabaseBoundWarning `json:"warnings"`
		PendingRestart bool                          `json:"pending_restart"`
	}
	read := func(s *Server) (view, map[string]config.DatabaseSetting) {
		t.Helper()
		w := adminGet(s, "/api/v1/admin/database-settings", cookie)
		if w.Code != 200 || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("view %d %s", w.Code, w.Body.String())
		}
		var v view
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		rows := map[string]config.DatabaseSetting{}
		for _, r := range v.Settings {
			if !r.ReloadToApply {
				t.Fatal("a database setting that applies without a restart", r.Key)
			}
			rows[strings.TrimPrefix(r.Key, "storage.database.")] = r
		}
		return v, rows
	}
	initial, rows := read(one)
	if initial.Override != nil || initial.PendingRestart || !initial.Manageable || len(initial.Settings) != 7 {
		t.Fatal("initial", initial)
	}
	if r := rows["admission_timeout"]; r.Value != "3s" || r.Source != "yaml" || !r.Editable {
		t.Fatal("admission row", r)
	}
	if r := rows["admin_timeout"]; r.Value != "5s" || r.Source != "default" || r.Minimum != "250ms" || r.Maximum != "30s" {
		t.Fatal("admin row", r)
	}
	if r := rows["admission_reserved_connections"]; r.Editable || r.Source != "derived" || r.Kind != "integer" {
		t.Fatal("reservation row", r)
	}

	body := func(version int64, database string) string {
		return fmt.Sprintf(`{"version":%d,"database":%s}`, version, database)
	}
	good := `{"admission_timeout":"4s","admin_timeout":"12s","background_timeout":"6s"}`
	version := one.version.Load()
	for _, bad := range []string{
		`{}`, fmt.Sprintf(`{"version":%d}`, version), body(version, `null`),
		body(version, `{"admission_timeout":"4s","admin_timeout":"12s"}`),
		body(version, `{"admission_timeout":"0s","admin_timeout":"12s","background_timeout":"6s"}`),
		body(version, `{"admission_timeout":"-1s","admin_timeout":"12s","background_timeout":"6s"}`),
		body(version, `{"admission_timeout":"4s","admin_timeout":"100ms","background_timeout":"6s"}`),
		body(version, `{"admission_timeout":"4s","admin_timeout":"12s","background_timeout":"31s"}`),
		body(version, `{"admission_timeout":"4s","admin_timeout":"12s","background_timeout":"soon"}`),
		body(version, `{"admission_timeout":"4s","admin_timeout":"12s","background_timeout":"6s","lock_timeout":"1s"}`),
		fmt.Sprintf(`{"version":%d,"database":%s,"server":{}}`, version, good),
		fmt.Sprintf(`{"version":-1,"database":%s}`, good),
	} {
		// Every refusal names the same problem, an unknown field inside
		// database included (it answered invalid_request).
		if w := write(one, "PUT", bad, csrf); w.Code != 400 || !strings.Contains(w.Body.String(), `"invalid_database_settings"`) {
			t.Fatalf("invalid %s: %d %s", bad, w.Code, w.Body.String())
		}
	}
	if w := write(one, "PUT", body(version, good), "invalid"); w.Code != 403 {
		t.Fatal("CSRF", w.Code)
	}
	if one.version.Load() != version {
		t.Fatal("a refused write changed the version")
	}

	// Saved now, applied at the next restart.
	w := write(one, "PUT", body(version, good), csrf)
	if w.Code != 200 {
		t.Fatalf("save %d %s", w.Code, w.Body.String())
	}
	saved, rows := read(one)
	if !saved.PendingRestart || saved.Override == nil || saved.Override.AdmissionTimeout != "4s" {
		t.Fatal("saved", saved)
	}
	if r := rows["admission_timeout"]; r.Value != "3s" || r.Source != "yaml" || r.Desired != "4s" || r.DesiredSource != "console" {
		t.Fatal("the running process changed, or the desired value is missing", r)
	}
	if one.admissionBound() != 3*time.Second || one.adminBound() != 5*time.Second {
		t.Fatal("a saved value applied before the restart")
	}
	// The same write again is a conflict and records nothing.
	if w := write(one, "PUT", body(version, good), csrf); w.Code != 409 {
		t.Fatal("a repeated write", w.Code)
	}
	var audits int
	if err = pgxCount(t, dsn, `SELECT count(*) FROM gateway_control_audit WHERE target_id='database_settings'`, &audits); err != nil || audits != 1 {
		t.Fatal("audit rows", audits, err)
	}

	// The next restart adopts the override.
	two := restart()
	if two.admissionBound() != 4*time.Second || two.adminBound() != 12*time.Second || two.backgroundBound() != 6*time.Second {
		t.Fatal("restart did not adopt", two.admissionBound(), two.adminBound(), two.backgroundBound())
	}
	adopted, rows := read(two)
	if adopted.PendingRestart || rows["admission_timeout"].Source != "console" || *rows["admission_timeout"].YAML != "3s" || rows["lock_timeout"].Value != "1m" {
		t.Fatal("adopted view", adopted)
	}
	if row := two.config.Load().Storage.Database.Settings().Configured[11]; row.Value != nil {
		t.Fatal("the legacy admission row must not claim a YAML source", row)
	}
	// With the flag off at a restart, the YAML applies.
	c.Features["boot_settings_management"] = false
	if off := restart(); off.admissionBound() != 3*time.Second || off.adminBound() != 5*time.Second {
		t.Fatal("an override adopted with boot_settings_management off")
	}
	c.Features["boot_settings_view"] = true
	viewOnly := restart()
	if v, _ := read(viewOnly); v.Manageable {
		t.Fatal("manageable without the flag")
	}
	if w := write(viewOnly, "PUT", body(viewOnly.version.Load(), good), csrf); w.Code != 404 {
		t.Fatal("a write without boot_settings_management", w.Code)
	}
	c.Features["boot_settings_view"] = false
	if adminGet(restart(), "/api/v1/admin/database-settings", cookie).Code != 404 {
		t.Fatal("visible without either flag")
	}
	c.Features["boot_settings_management"] = true

	// Revert: the YAML is desired again; a second revert finds nothing.
	if w := write(one, "DELETE", fmt.Sprintf(`{"version":%d,"database":%s}`, one.version.Load(), good), csrf); w.Code != 400 {
		t.Fatal("DELETE with a body", w.Code)
	}
	if w := write(one, "DELETE", fmt.Sprintf(`{"version":%d}`, one.version.Load()), csrf); w.Code != 200 {
		t.Fatal("revert", w.Code, w.Body.String())
	}
	if err = two.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v, rows := read(two); !v.PendingRestart || rows["admission_timeout"].Desired != "3s" || rows["admission_timeout"].DesiredSource != "yaml" {
		t.Fatal("after the revert", v)
	}
	if w := write(one, "DELETE", fmt.Sprintf(`{"version":%d}`, one.version.Load()), csrf); w.Code != 404 {
		t.Fatal("second revert", w.Code)
	}
	if three := restart(); three.admissionBound() != 3*time.Second {
		t.Fatal("the reverted YAML did not apply")
	}

	// A stored override this release refuses (a later release widened a
	// range and saved 45 s) is left out with a warning: the configuration
	// still refreshes, a replica still boots and applies the YAML, and the
	// view says the stored value is ignored. Before, the whole control
	// snapshot was refused: every replica's sync failed and every boot exited.
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err = conn.Exec(context.Background(), `INSERT INTO gateway_database_settings_override(id, body) VALUES (1, '{"admission_timeout":"45s","admin_timeout":"45s","background_timeout":"5s"}'); UPDATE gateway_control_state SET version=version+1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	four := restart()
	if four.admissionBound() != 3*time.Second {
		t.Fatal("an ignored override applied", four.admissionBound())
	}
	w = adminGet(four, "/api/v1/admin/database-settings", cookie)
	var ignored struct {
		Override        *config.DatabaseStepBounds    `json:"override"`
		DesiredWarnings []config.DatabaseBoundWarning `json:"desired_warnings"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &ignored); err != nil || w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	found := false
	for _, warning := range ignored.DesiredWarnings {
		found = found || warning.Check == "stored_override_invalid"
	}
	if ignored.Override != nil || !found {
		t.Fatal("the ignored override is not reported", w.Body.String())
	}
}

func pgxCount(t *testing.T, dsn, query string, out *int) error {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	return conn.QueryRow(context.Background(), query).Scan(out)
}

// The cost of one admission step's context, on every inference request.
func BenchmarkAdmissionContext(b *testing.B) {
	s := &Server{}
	b.ReportAllocs()
	for b.Loop() {
		_, cancel := s.admissionContext(context.Background())
		cancel()
	}
}

// An operator who raised admission_timeout and never set admin_timeout
// keeps console steps at least as long: admin_timeout is derived as the
// larger of 5 s and admission_timeout. A console step held 6 s behind a
// lock succeeds with admission_timeout 20 s; an explicit admin_timeout of
// 5 s still wins and ends the same step at 5 s.
func TestAdminTimeoutDerivedFromARaisedAdmissionBoundPostgres(t *testing.T) {
	clone := testdatabase.Clone(t, testservices.Database(t), gatewaytest.MigrateTestDatabase)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db, err := store.OpenConfigured(ctx, clone, config.Storage{Database: config.DatabaseConfig{StartupTimeout: "30s", AcquireTimeout: "30s"}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	locker, err := pgx.Connect(ctx, clone)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close(context.Background())
	step := func(admin string) (time.Duration, error) {
		t.Helper()
		c := &config.Config{Version: 1, Features: map[string]bool{}, Storage: config.Storage{Database: config.DatabaseConfig{AdmissionTimeout: "20s", AdminTimeout: admin}}}
		s := New(c, nil)
		s.store = db
		tx, err := locker.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `LOCK TABLE gateway_usage_events IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		// released is closed once the server answered the rollback that
		// ends the lock: it is gone before the next case takes it again.
		released := make(chan struct{})
		time.AfterFunc(6*time.Second, func() { _ = tx.Rollback(context.Background()); close(released) })
		bounded, stop := s.adminStoreContext(context.Background(), 2*time.Second)
		defer stop()
		start := time.Now()
		_, err = s.store.CountEndUserData(bounded, "alpha", "alice@example.test")
		took := time.Since(start)
		select {
		case <-released:
		case <-ctx.Done():
			t.Fatal("the lock was not released", ctx.Err())
		}
		return took, err
	}
	if took, err := step(""); err != nil {
		t.Fatal("a console step held 6 s under a derived 20 s admin_timeout", took, err)
	}
	took, err := step("5s")
	if err == nil || took < 4900*time.Millisecond || took > 5900*time.Millisecond {
		t.Fatal("an explicit admin_timeout of 5 s must end the step at 5 s", took, err)
	}
}
