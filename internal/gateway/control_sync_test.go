package gateway

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testservices"
)

// syncReplica is a second replica of the database at databaseURL, reached
// through a relay the test can cut, with its log and clock in the test's
// hands.
type syncReplica struct {
	*Server
	db    *store.Store
	proxy *testservices.Proxy
	logs  *lockedBuffer
	clock atomic.Int64
	ready http.Handler
}

func newSyncReplica(t *testing.T, databaseURL string) *syncReplica {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	proxy := testservices.NewProxy(t, testservices.Target(t, databaseURL))
	db, err := openTestStore(ctx, proxy.DatabaseURL(t, databaseURL))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	r := &syncReplica{Server: fixture(t, "http://127.0.0.1:1/v1"), db: db, proxy: proxy, logs: &lockedBuffer{}}
	r.log = slog.New(slog.NewJSONHandler(r.logs, nil))
	r.clock.Store(time.Now().UnixNano())
	r.controlSync.now = func() time.Time { return time.Unix(0, r.clock.Load()) }
	editLiveConfig(r.Server, func(c *config.Config) { c.Features["control_snapshot_metrics"] = true })
	r.SetStore(db, 0)
	r.ready = r.Handler()
	t.Cleanup(r.WaitControlSync)
	return r
}

func (r *syncReplica) advance(d time.Duration) { r.clock.Add(int64(d)) }

func (r *syncReplica) readiness() (int, string) {
	rec := httptest.NewRecorder()
	r.ready.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
	return rec.Code, rec.Body.String()
}

// dataPlane sends an unauthenticated data-plane request: a serving replica
// answers 401, a stale one 503 stale_config before reading the key.
func (r *syncReplica) dataPlane() *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.ready.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	return rec
}

func refusedStale(rec *httptest.ResponseRecorder) bool {
	return rec.Code == http.StatusServiceUnavailable && strings.Contains(rec.Body.String(), "stale_config") && rec.Header().Get("Retry-After") == "5"
}

func (r *syncReplica) metrics(t *testing.T) string {
	t.Helper()
	var b bytes.Buffer
	r.writeControlSnapshotMetrics(&b, r.config.Load())
	return b.String()
}

// restore lets the relay through again and waits until the replica's pool
// has replaced the connections the cut closed.
func (r *syncReplica) restore(t *testing.T, ctx context.Context) {
	t.Helper()
	r.proxy.Restore()
	for range 50 {
		if r.db.Ping(ctx) == nil {
			return
		}
	}
	t.Fatal("the replica's pool never reconnected")
}

// A replica whose sync fails keeps the configuration it last applied and
// logs the failure with its age; a few failures change nothing, and once it
// has not heard from the database for controlStaleAfter it refuses its data
// plane with 503 stale_config and Retry-After while its readiness stays up:
// in an outage every replica is in this state, and the load balancer keeps
// answering with the gateway's 503 instead of connection errors. One
// successful sync puts it back in service. Before, readiness was withdrawn
// (every replica out of the Service at once) and two syncs in a row were
// needed to come back, plus the probe period.
func TestControlSyncKeepsTheLastConfigurationAndRefusesItsDataPlaneWhenStalePostgres(t *testing.T) {
	_, databaseURL := isolatedPostgresStore(t)
	r := newSyncReplica(t, databaseURL)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r.SyncControl(ctx)
	if code, _ := r.readiness(); code != http.StatusOK || refusedStale(r.dataPlane()) {
		t.Fatal("a fresh replica is not serving", code)
	}
	version, applied := r.version.Load(), r.config.Load()
	r.proxy.Cut()
	for range 3 {
		r.advance(ControlSyncInterval)
		r.SyncControl(ctx)
	}
	if r.version.Load() != version || r.config.Load() != applied {
		t.Fatal("a failed sync replaced the applied configuration")
	}
	if !strings.Contains(r.logs.text(), `"msg":"configuration_sync_failed"`) || !strings.Contains(r.logs.text(), `"age_ms":15000`) {
		t.Fatal("a failed sync is not logged with its age", r.logs.text())
	}
	if refusedStale(r.dataPlane()) {
		t.Fatal("a few failed syncs refused the data plane")
	}
	r.advance(controlStaleAfter - 3*ControlSyncInterval + time.Second)
	r.SyncControl(ctx)
	if rec := r.dataPlane(); !refusedStale(rec) {
		t.Fatalf("a stale replica's data plane answered %d %q (Retry-After %q)", rec.Code, rec.Body.String(), rec.Header().Get("Retry-After"))
	}
	if code, body := r.readiness(); code != http.StatusOK {
		t.Fatalf("a stale replica withdrew readiness: %d %q", code, body)
	}
	if m := r.metrics(t); !strings.Contains(m, "gateway_control_stale 1\n") || !strings.Contains(m, "gateway_control_refresh_age_seconds 31\n") || !strings.Contains(m, "gateway_control_refresh_rejected 0\n") {
		t.Fatal("stale state not exported", m)
	}
	view := r.controlSyncView()
	if view["stale"] != true || view["refresh_rejected"] != false || view["age_seconds"] != 31.0 || view["propagation_bound_seconds"] != 36.0 || view["process_instance_id"] == "" {
		t.Fatal("console view", view)
	}
	if strings.Count(r.logs.text(), `"msg":"configuration_stale"`) != 1 {
		t.Fatal("staleness is not logged once", r.logs.text())
	}
	r.restore(t, ctx)
	r.advance(ControlSyncInterval)
	r.SyncControl(ctx)
	if rec := r.dataPlane(); rec.Code != http.StatusUnauthorized {
		t.Fatal("one successful sync did not put the replica back in service", rec.Code, rec.Body.String())
	}
	if !strings.Contains(r.logs.text(), `"msg":"configuration_fresh"`) || !strings.Contains(r.metrics(t), "gateway_control_stale 0\n") {
		t.Fatal("recovery not reported")
	}
}

// An emergency stop engaged while a replica's sync fails reaches it as
// soon as the sync recovers; meanwhile the replica keeps its configuration,
// shows how long a stop would take to reach it, and refuses its data plane
// once stale. The delay it took is logged, exported and shown.
func TestEmergencyStopReachesAReplicaWhoseSyncFailedPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	r := newSyncReplica(t, databaseURL)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r.SyncControl(ctx)
	r.proxy.Cut()
	_, engaged, err := db.SetPanic(ctx, true, "incident", "admin", "req-stop")
	if err != nil {
		t.Fatal(err)
	}
	r.clock.Store(engaged.At.UnixNano())
	r.advance(ControlSyncInterval)
	r.SyncControl(ctx)
	if r.Panicked() {
		t.Fatal("a replica whose sync failed applied a stop it could not read")
	}
	if bound, _ := r.controlSyncView()["propagation_bound_seconds"].(float64); bound < ControlSyncInterval.Seconds() {
		t.Fatal("the propagation bound is not shown", r.controlSyncView())
	}
	r.advance(controlStaleAfter)
	r.SyncControl(ctx)
	if !refusedStale(r.dataPlane()) {
		t.Fatal("a replica that cannot hear the stop kept serving its data plane")
	}
	r.restore(t, ctx)
	r.SyncControl(ctx)
	if !r.Panicked() {
		t.Fatal("the stop did not reach the replica once its sync recovered")
	}
	want := ControlSyncInterval + controlStaleAfter
	if !strings.Contains(r.logs.text(), `"propagation_ms":`+itoa64(want.Milliseconds())) {
		t.Fatal("the propagation delay is not logged", r.logs.text())
	}
	if !strings.Contains(r.metrics(t), "gateway_emergency_stop_propagation_seconds 35\n") {
		t.Fatal("the propagation delay is not exported", r.metrics(t))
	}
	stop, _ := r.controlSyncView()["emergency_stop"].(map[string]any)
	if stop == nil || stop["delay_seconds"] != want.Seconds() {
		t.Fatal("the propagation delay is not shown", r.controlSyncView())
	}
}

// A tick never outlives its bound: a database too slow for it, or a
// refresh waiting for the control lock that a slow console write holds,
// ends the tick, is logged and counted, and a tick never starts a second
// refresh beside one still running. The emergency stop still reaches the
// replica meanwhile: it is read on its own, never behind the control lock.
func TestControlSyncTripsAreBoundedAndLoggedPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	r := newSyncReplica(t, databaseURL)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r.SyncControl(ctx)
	r.controlSync.bound = 200 * time.Millisecond
	r.controlMu.Lock()
	started := time.Now()
	r.SyncControl(ctx)
	if _, _, err := db.SetPanic(ctx, true, "incident", "admin", "req-stop"); err != nil {
		t.Fatal(err)
	}
	r.SyncControl(ctx)
	elapsed := time.Since(started)
	stopped := r.Panicked()
	r.controlMu.Unlock()
	r.WaitControlSync()
	if elapsed > 2*time.Second {
		t.Fatalf("two ticks behind a held control lock took %s", elapsed)
	}
	if !stopped {
		t.Fatal("the emergency stop waited for the control lock")
	}
	text := r.logs.text()
	if !strings.Contains(text, `"reason":"refresh_running"`) || !strings.Contains(text, `"reason":"previous_refresh_running"`) {
		t.Fatal("lock-wait trips not logged", text)
	}
	r.proxy.SetDelay(300 * time.Millisecond)
	r.SyncControl(ctx)
	r.WaitControlSync()
	r.proxy.SetDelay(0)
	if !strings.Contains(r.logs.text(), `"reason":"deadline"`) {
		t.Fatal("a sync cut by its deadline is not logged", r.logs.text())
	}
	if m := r.metrics(t); !strings.Contains(m, "gateway_control_sync_trips_total 3\n") {
		t.Fatal("trips not counted", m)
	}
	if r.controlSyncView()["trips"] != int64(3) {
		t.Fatal("trips not shown", r.controlSyncView())
	}
}

// The emergency stop is read twice per sync (on its own, then in a full
// snapshot that may have been read earlier): a state read at an older
// control version never replaces a newer one, and a stop switched here
// before the database recorded it is not undone by a read from before.
func TestEmergencyStopNeverGoesBackToAnOlderVersion(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1/v1")
	s.version.Store(4)
	engaged := store.PanicState{Engaged: true, Reason: "incident", Actor: "admin", At: time.Now()}
	s.applyPanicAt(engaged, 5)
	s.applyPanicAt(store.PanicState{}, 4)
	if !s.Panicked() {
		t.Fatal("an older snapshot released a newer stop")
	}
	s.applyPanicAt(store.PanicState{}, 6)
	if s.Panicked() {
		t.Fatal("a newer release was ignored")
	}
	s.version.Store(6)
	s.applyPanic(engaged)
	s.applyPanicAt(store.PanicState{}, 6)
	if !s.Panicked() {
		t.Fatal("a read from before the local switch undid it")
	}
	s.applyPanicAt(store.PanicState{}, 7)
	if s.Panicked() {
		t.Fatal("the release recorded after the local switch was ignored")
	}
}

// A stop engaged on this replica while its full refresh lags behind the
// head read (the head read version 9, the snapshot applied is still 6)
// survives the next tick's head read at that same version, whether or not
// the database recorded it. Before, the local stop took version
// max(9, 6+1) = 9, and the next tick's read of 9 (not engaged: the write
// had failed or not committed) released it on the replica that engaged it.
func TestEmergencyStopEngagedHereSurvivesTheNextHeadReadAtTheSameVersion(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1/v1")
	s.version.Store(6)
	s.applyPanicAt(store.PanicState{}, 9)
	s.applyPanic(store.PanicState{Engaged: true, Reason: "incident", Actor: "admin", At: time.Now()})
	s.applyPanicAt(store.PanicState{}, 9)
	if !s.Panicked() {
		t.Fatal("the next head read at the version already seen released a stop engaged here")
	}
	// The write committed at the next version confirms it; a release
	// recorded after it is applied.
	s.applyPanicAt(store.PanicState{Engaged: true, Reason: "incident", Actor: "admin"}, 10)
	s.applyPanicAt(store.PanicState{}, 11)
	if s.Panicked() {
		t.Fatal("a release recorded after the stop was ignored")
	}
}

// Staleness is measured on the monotonic clock: a step of the wall clock
// (NTP) after a successful refresh neither withdraws readiness nor refuses
// the data plane. Before, the age was computed from a wall-clock timestamp
// and a 10-minute step made a fresh replica stale. Time that really passes
// without the database answering does make it stale; readiness stays up.
func TestStalenessFollowsTheMonotonicClockPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s := fixture(t, "http://127.0.0.1:1/v1")
	s.SetStore(db, 0)
	h := s.Handler()
	probe := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	// The wall clock jumps ten minutes past the last refresh.
	s.controlRefreshOK.Store(time.Now().Add(-10 * time.Minute).UnixNano())
	s.noteControlStaleness()
	if code := probe("/health/ready").Code; code != http.StatusOK {
		t.Fatal("a wall-clock step withdrew readiness", code)
	}
	if rec := probe("/v1/models"); refusedStale(rec) {
		t.Fatal("a wall-clock step refused the data plane")
	}
	// Thirty-one seconds really pass without the database answering.
	later := time.Now().Add(controlStaleAfter + time.Second)
	s.controlSync.now = func() time.Time { return later }
	s.noteControlStaleness()
	if rec := probe("/v1/models"); !refusedStale(rec) {
		t.Fatal("a replica silent for 31 s kept serving", rec.Code, rec.Body.String())
	}
	if code := probe("/health/ready").Code; code != http.StatusOK {
		t.Fatal("a stale replica withdrew readiness", code)
	}
}

// A refresh the database answers but this replica refuses (here a stored
// override under a retired flag id; in practice also a value a newer
// release wrote) is not an outage: the replica keeps serving the last valid
// configuration, says so (log, metric, console view), keeps reading the
// emergency stop, and accepts the next valid snapshot. Before, every
// replica refusing the same row went stale and left the Service together,
// although the database answered and the stop still propagated.
func TestARefusedRefreshKeepsTheReplicaServingPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	r := newSyncReplica(t, databaseURL)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r.SyncControl(ctx)
	applied := r.config.Load()
	admin, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	if _, err = admin.Exec(ctx, `INSERT INTO gateway_feature_overrides(id, enabled, updated_at) VALUES ('clickhouse_analytics', true, now()); UPDATE gateway_control_state SET version=version+1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	for range 8 {
		r.advance(ControlSyncInterval)
		r.SyncControl(ctx)
		r.WaitControlSync()
	}
	if r.config.Load() != applied {
		t.Fatal("a refused snapshot replaced the configuration")
	}
	if rec := r.dataPlane(); refusedStale(rec) {
		t.Fatal("a refused refresh refused the data plane")
	}
	if code, _ := r.readiness(); code != http.StatusOK {
		t.Fatal("a refused refresh withdrew readiness", code)
	}
	if m := r.metrics(t); !strings.Contains(m, "gateway_control_refresh_rejected 1\n") || !strings.Contains(m, "gateway_control_stale 0\n") {
		t.Fatal("the refusal is not exported", m)
	}
	if view := r.controlSyncView(); view["refresh_rejected"] != true || view["stale"] != false {
		t.Fatal("console view", view)
	}
	if strings.Count(r.logs.text(), `"msg":"configuration_refresh_rejected"`) != 1 {
		t.Fatal("the refusal is not logged once", r.logs.text())
	}
	if _, _, err = db.SetPanic(ctx, true, "incident", "admin", "req-stop"); err != nil {
		t.Fatal(err)
	}
	r.SyncControl(ctx)
	r.WaitControlSync()
	if !r.Panicked() {
		t.Fatal("the emergency stop did not reach a replica whose refresh is refused")
	}
	if _, err = admin.Exec(ctx, `DELETE FROM gateway_feature_overrides WHERE id='clickhouse_analytics'; UPDATE gateway_control_state SET version=version+1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	r.SyncControl(ctx)
	r.WaitControlSync()
	if m := r.metrics(t); !strings.Contains(m, "gateway_control_refresh_rejected 0\n") || !strings.Contains(r.logs.text(), `"msg":"configuration_refresh_accepted"`) {
		t.Fatal("the next valid snapshot was not accepted", m)
	}
}

// A tick of an unchanged configuration reads the emergency stop and the
// control version, not the whole snapshot: before, every tick read about
// fifty statements one round trip at a time (55 round trips measured), so
// against a database 150 ms away no tick fitted its bound and no replica
// heard an emergency stop. A changed configuration is still read in full and
// applied.
func TestControlSyncOfAnUnchangedConfigurationIsAFewRoundTripsPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	r := newSyncReplica(t, databaseURL)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r.SyncControl(ctx)
	r.SyncControl(ctx)
	for range 3 {
		r.proxy.ResetRoundTrips()
		r.SyncControl(ctx)
		if trips := r.proxy.RoundTrips(); trips > 3 {
			t.Fatalf("a tick of an unchanged configuration took %d round trips", trips)
		}
	}
	off := false
	if _, err := db.SetFeatureOverride(ctx, "control_snapshot_metrics", &off, r.version.Load(), "req-change"); err != nil {
		t.Fatal(err)
	}
	r.SyncControl(ctx)
	r.WaitControlSync()
	if r.config.Load().Features["control_snapshot_metrics"] {
		t.Fatal("a changed configuration was not applied")
	}
}

// A refresh reads the control snapshot outside the control lock: while a
// changed snapshot's read waits on the database (here a table lock held
// past the tick), console writes, which take the control lock without a
// deadline of their own, are not held behind it. Before, the refresh held
// the lock for its whole read, up to startup_timeout.
func TestARefreshReadsOutsideTheControlLockPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	r := newSyncReplica(t, databaseURL)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r.SyncControl(ctx)
	off := false
	if _, err := db.SetFeatureOverride(ctx, "control_snapshot_metrics", &off, r.version.Load(), "req-change"); err != nil {
		t.Fatal(err)
	}
	locker, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close(context.Background())
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `LOCK TABLE gateway_feature_overrides IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	r.controlSync.bound = 200 * time.Millisecond
	r.SyncControl(ctx)
	waitFor(t, "the refresh's snapshot read to wait on the table lock", func() bool {
		var waiting bool
		if err := locker.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE relation='gateway_feature_overrides'::regclass AND NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	locked := make(chan struct{})
	go func() {
		r.controlMu.Lock()
		close(locked)
		r.controlMu.Unlock()
	}()
	select {
	case <-locked:
	case <-time.After(3 * time.Second):
		_ = tx.Rollback(ctx)
		<-locked
		t.Fatal("the control lock was held while the refresh read the snapshot")
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	r.WaitControlSync()
	if r.config.Load().Features["control_snapshot_metrics"] {
		t.Fatal("the snapshot read after the lock was not applied")
	}
}

// The sync reads in the admission class: in a two-connection pool (one
// reserved for admission, one shared by everything else) whose shared
// connection a console step holds, a tick still reads the emergency stop
// and refreshes the configuration, and the metrics ping still reaches the
// database. Before, the tick's reads waited acquire_timeout for the shared
// connection and failed, and after 30 s the replica went stale while the
// reserved connection sat idle.
func TestControlSyncWithTheSharedConnectionsBusyPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, databaseURL := isolatedPostgresStore(t)
	db, err := store.OpenConfigured(ctx, databaseURL, config.Storage{Database: config.DatabaseConfig{MaxConns: 2, StartupTimeout: "30s", AcquireTimeout: "500ms"}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := fixture(t, "http://127.0.0.1:1/v1")
	logs := &lockedBuffer{}
	s.log = slog.New(slog.NewJSONHandler(logs, nil))
	editLiveConfig(s, func(c *config.Config) { c.Features["control_snapshot_metrics"] = true })
	s.SetStore(db, 0)
	t.Cleanup(s.WaitControlSync)
	s.SyncControl(ctx)
	before := s.controlRefreshOK.Load()
	s.databaseBounds.admin.Store(int64(20 * time.Second))
	locker, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close(context.Background())
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `LOCK TABLE gateway_usage_events IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	step, release := s.adminStoreContext(context.Background(), 20*time.Second)
	defer release()
	held := make(chan error, 1)
	go func() {
		_, err := db.CountEndUserData(step, "alpha", "alice@example.test")
		held <- err
	}()
	waitFor(t, "the console step to hold the shared connection", func() bool {
		var waiting bool
		if err := locker.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE relation='gateway_usage_events'::regclass AND NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	s.SyncControl(ctx)
	s.WaitControlSync()
	if s.controlRefreshOK.Load() == before || strings.Contains(logs.text(), "configuration_sync_failed") || strings.Contains(logs.text(), "configuration_sync_tripped") {
		t.Fatal("the sync waited for the shared connection", logs.text())
	}
	var b bytes.Buffer
	s.writeDatabaseMetrics(ctx, &b)
	if !strings.Contains(b.String(), "gateway_database_up 1\n") {
		t.Fatal("the metrics ping waited for the shared connection", b.String())
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-held; err != nil {
		t.Fatal(err)
	}
}

// A tick's emergency-stop read and its wait for the refresh share one
// bound, so a tick never outlasts the interval however slow the database:
// here the head read takes most of the bound and the refresh waits behind
// the control lock. Before, the tick waited a whole bound for the refresh
// after the head read, up to twice the bound (8 s for a 5 s interval).
func TestASyncTickStaysWithinItsBoundPostgres(t *testing.T) {
	_, databaseURL := isolatedPostgresStore(t)
	r := newSyncReplica(t, databaseURL)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r.SyncControl(ctx)
	r.controlSync.bound = 600 * time.Millisecond
	r.proxy.SetDelay(400 * time.Millisecond)
	r.controlMu.Lock()
	started := time.Now()
	r.SyncControl(ctx)
	elapsed := time.Since(started)
	r.controlMu.Unlock()
	r.proxy.SetDelay(0)
	r.WaitControlSync()
	if elapsed > 850*time.Millisecond {
		t.Fatalf("a tick with a 600ms bound took %s", elapsed)
	}
}
