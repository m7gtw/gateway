package store

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testdatabase"
	"github.com/m7gtw/gateway/internal/testservices"
)

// boundsStore opens a migrated clone through OpenConfigured, the way the
// gateway opens its application pool, with database as storage.database.
func boundsStore(t *testing.T, database config.DatabaseConfig, query url.Values) (*Store, string) {
	t.Helper()
	clone := testdatabase.Clone(t, testservices.Database(t), migrateTestDatabase)
	if len(query) > 0 {
		u, err := url.Parse(clone)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		for k, v := range query {
			q[k] = v
		}
		u.RawQuery = q.Encode()
		clone = u.String()
	}
	database.StartupTimeout, database.MigrationTimeout = "30s", "1m"
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	s, err := OpenConfigured(ctx, clone, config.Storage{Database: database})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, clone
}

func show(t *testing.T, ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, name string) string {
	t.Helper()
	var v string
	if err := q.QueryRow(ctx, `SELECT current_setting($1)`, name).Scan(&v); err != nil {
		t.Fatal(name, err)
	}
	return v
}

// The application pool's sessions carry lock_timeout, derived as twice the
// largest value a step bound may take (2 × 30 s), next to
// statement_timeout and idle_in_transaction_session_timeout. Before, no
// lock_timeout was set: a lock wait whose client was gone held its place in
// the lock queue until statement_timeout.
func TestApplicationPoolCarriesTheDerivedLockTimeoutPostgres(t *testing.T) {
	s, _ := boundsStore(t, config.DatabaseConfig{}, nil)
	ctx := context.Background()
	for name, want := range map[string]string{"lock_timeout": "1min", "statement_timeout": "1min", "idle_in_transaction_session_timeout": "1min"} {
		if got := show(t, ctx, s.pool, name); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	applied, ok := s.PoolSettingsObservation()
	if !ok || applied.LockTimeout != time.Minute || applied.LockSession.Source != "policy" || applied.LockSession.Value != time.Minute {
		t.Fatal("the captured lock_timeout", applied.LockTimeout, applied.LockSession, ok)
	}
}

// An explicit lock_timeout replaces the derived one, "0" disables it, a
// raised step bound leaves the derived one alone (it already covers the
// largest bound allowed), and a value the connection URL pins wins over all
// of them (source connection).
func TestLockTimeoutExplicitDisabledDerivedAndPinnedPostgres(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		database config.DatabaseConfig
		query    url.Values
		want     string
		source   string
	}{
		{"explicit", config.DatabaseConfig{LockTimeout: "750ms"}, nil, "750ms", "policy"},
		{"disabled", config.DatabaseConfig{LockTimeout: "0"}, nil, "0", "policy"},
		{"not raised by a raised bound", config.DatabaseConfig{AdminTimeout: "12s"}, nil, "1min", "policy"},
		{"pinned by the URL", config.DatabaseConfig{LockTimeout: "750ms"}, url.Values{"lock_timeout": {"1500"}}, "1500ms", "connection"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := boundsStore(t, tc.database, tc.query)
			if got := show(t, ctx, s.pool, "lock_timeout"); got != tc.want {
				t.Fatal("lock_timeout", got, "want", tc.want)
			}
			if applied, _ := s.PoolSettingsObservation(); applied.LockSession.Source != tc.source {
				t.Fatal("source", applied.LockSession)
			}
		})
	}
}

// Migrations, rollup rebuilds and chain verification lift every
// database-side ceiling of the application pool for their transaction; a
// migration step's own lock_timeout set after it still applies.
func TestRelaxedTransactionsDropTheApplicationCeilingsPostgres(t *testing.T) {
	s, _ := boundsStore(t, config.DatabaseConfig{LockTimeout: "750ms"}, nil)
	ctx := context.Background()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err = relaxStatementTimeout(ctx, tx); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"lock_timeout", "statement_timeout", "idle_in_transaction_session_timeout"} {
		if got := show(t, ctx, tx, name); got != "0" {
			t.Error(name, "in a relaxed transaction", got)
		}
	}
	if _, err = tx.Exec(ctx, `SET LOCAL lock_timeout=2000`); err != nil || show(t, ctx, tx, "lock_timeout") != "2s" {
		t.Fatal("a migration step's own lock_timeout", err)
	}
}

// The connection shares: request admission may take any connection, every
// other step only max_connections minus the reservation, and console and
// background steps at most their cap; a step's further connections share
// what its first one took, so it never waits on itself. Every wait counts
// inside the acquisition's bound, and everything is given back.
func TestConnectionSharesReserveAdmissionAndCapStepsPostgres(t *testing.T) {
	reserved, adminCap, backgroundCap := int32(1), int32(1), int32(1)
	s, _ := boundsStore(t, config.DatabaseConfig{MaxConns: 3, AdmissionReservedConnections: &reserved, AdminMaxConnections: &adminCap, BackgroundMaxConnections: &backgroundCap}, nil)
	acquire := func(class StepClass, step context.Context, within time.Duration) (*pgxpool.Conn, error) {
		if step == nil {
			step = context.Background()
			if class != 0 {
				step = WithStepClass(step, class)
			}
		}
		ctx, cancel := context.WithTimeout(step, within)
		defer cancel()
		return s.pool.Acquire(ctx)
	}
	must := func(c *pgxpool.Conn, err error) *pgxpool.Conn {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	refused := func(what string, c *pgxpool.Conn, err error) {
		t.Helper()
		if err == nil {
			c.Release()
			t.Fatal(what, "got a connection beyond its share")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(what, err)
		}
	}
	second := time.Second
	short := 300 * time.Millisecond

	// Two ordinary steps fill the unreserved share; a third waits until its
	// bound ends, while admission still gets the reserved connection.
	c1, c2 := must(acquire(0, nil, second)), must(acquire(0, nil, second))
	start := time.Now()
	c, err := acquire(0, nil, short)
	refused("an ordinary step", c, err)
	if waited := time.Since(start); waited < short-50*time.Millisecond || waited > 2*short {
		t.Fatal("the wait for a share is the acquisition's bound", waited)
	}
	admission := must(acquire(StepAdmission, nil, short))
	// With every connection held, admission's bound includes its wait.
	start = time.Now()
	c, err = acquire(StepAdmission, nil, short)
	refused("admission with the pool exhausted", c, err)
	if time.Since(start) > 2*short {
		t.Fatal("admission waited past its bound")
	}
	admission.Release()
	c2.Release()

	// One console step: its first connection takes the console cap and an
	// unreserved slot; a query inside it (a second connection of the same
	// step) shares them. Another console step waits for the cap, and a
	// background step for the unreserved share, now full.
	step := WithStepClass(context.Background(), StepAdmin)
	a1 := must(acquire(0, step, second))
	a2 := must(acquire(0, step, second))
	c, err = acquire(StepAdmin, nil, short)
	refused("a second console step", c, err)
	c, err = acquire(StepBackground, nil, short)
	refused("a background step with the unreserved share full", c, err)
	c1.Release()
	b := must(acquire(StepBackground, nil, second))
	c, err = acquire(StepBackground, nil, short)
	refused("a second background step", c, err)
	b.Release()
	a1.Release()
	c, err = acquire(StepAdmin, nil, short)
	refused("another console step while the first still holds a connection", c, err)
	a2.Release()
	must(acquire(StepAdmin, nil, second)).Release()

	shares := s.pool.Config().ConnConfig.Tracer.(*acquireDeadlineTracer).shares
	if len(shares.shared) != 0 || len(shares.admin) != 0 || len(shares.background) != 0 {
		t.Fatal("shares not given back", len(shares.shared), len(shares.admin), len(shares.background))
	}
	if side := sidePoolConfig(s.pool).ConnConfig.Tracer.(*acquireDeadlineTracer); side.shares != nil || side.timeout != 2*time.Second {
		t.Fatal("a side pool must keep the acquisition bound and no share", side.shares, side.timeout)
	}
}

// A store method works within its caller's bound: the dry runs and
// previews behind a raised admin_timeout, and the analytics queries whose
// caller sets no Timeout or one above 30 s, all finish a read that a lock
// holds for 5.5 s. Before, a fixed 5 s inside the store (and the silent
// clamp of a Timeout above 30 s to 5 s) refused every one of them.
func TestStoreStepsWorkWithinTheCallersBoundPostgres(t *testing.T) {
	s, clone := boundsStore(t, config.DatabaseConfig{}, nil)
	locker, err := pgx.Connect(context.Background(), clone)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close(context.Background())
	tx, err := locker.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(context.Background(), `LOCK TABLE gateway_usage_events IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	// The rollback runs on the timer's goroutine and still reads the
	// locker's reply after the steps see the lock gone: wait for it before
	// the deferred Close uses the same connection.
	rolledBack := make(chan struct{})
	time.AfterFunc(5500*time.Millisecond, func() {
		defer close(rolledBack)
		_ = tx.Rollback(context.Background())
	})
	defer func() { <-rolledBack }()
	now := time.Now()
	steps := map[string]func(context.Context) error{
		"CountEndUserData": func(ctx context.Context) error {
			_, err := s.CountEndUserData(ctx, "alpha", "alice@example.test")
			return err
		},
		"CountCustomerMemberData": func(ctx context.Context) error {
			_, err := s.CountCustomerMemberData(ctx, "alpha", "acme", "alice")
			return err
		},
		"PreviewRetention": func(ctx context.Context) error {
			_, err := s.PreviewRetention(ctx, config.MetadataRetentionConfig{Revision: 1, RetainDays: 7})
			return err
		},
		"UsageQuery without a Timeout": func(ctx context.Context) error {
			_, err := s.UsageQuery(ctx, UsageQuery{From: now.Add(-time.Hour), To: now, Metrics: []string{"requests"}, Limit: 10})
			return err
		},
		"UsageQuery with a Timeout above 30 s": func(ctx context.Context) error {
			_, err := s.UsageQuery(ctx, UsageQuery{From: now.Add(-time.Hour), To: now, Metrics: []string{"requests"}, Limit: 10, Timeout: 31 * time.Second})
			return err
		},
	}
	failed := make(chan string, len(steps))
	done := make(chan struct{}, len(steps))
	for name, step := range steps {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			if err := step(ctx); err != nil {
				failed <- name + ": " + err.Error()
			}
			done <- struct{}{}
		}()
	}
	for range steps {
		<-done
	}
	close(failed)
	for f := range failed {
		t.Error("a step inside its caller's 8 s bound did not outlast a 5.5 s lock:", f)
	}
}

// The batches' server-side statement_timeout is what remains of the
// caller's bound, and their deliberate short lock wait stays.
func TestStepBoundsFollowTheCallersDeadlinePostgres(t *testing.T) {
	s, _ := boundsStore(t, config.DatabaseConfig{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err = setLocalStepBounds(ctx, tx, backgroundLockWait); err != nil {
		t.Fatal(err)
	}
	var statement time.Duration
	var ms int64
	if err = tx.QueryRow(ctx, `SELECT (extract(epoch FROM current_setting('statement_timeout')::interval)*1000)::bigint`).Scan(&ms); err != nil {
		t.Fatal(err)
	}
	statement = time.Duration(ms) * time.Millisecond
	if statement <= 2*time.Second || statement > 3*time.Second || show(t, ctx, tx, "lock_timeout") != "200ms" {
		t.Fatal("statement_timeout from the caller's deadline", statement, show(t, ctx, tx, "lock_timeout"))
	}
	unbounded, err := s.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer unbounded.Rollback(context.Background())
	if err = setLocalStepBounds(context.Background(), unbounded, 0); err != nil || show(t, context.Background(), unbounded, "statement_timeout") != "1min" {
		t.Fatal("a caller without a deadline keeps the pool's statement_timeout", err)
	}
}

func TestCallerBoundAndQueryTimeout(t *testing.T) {
	bounded, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()
	if ctx, stop := callerBound(bounded); ctx != bounded {
		t.Fatal("a caller's deadline was replaced")
	} else {
		stop()
	}
	ctx, stop := callerBound(context.Background())
	defer stop()
	if d, ok := ctx.Deadline(); !ok || time.Until(d) > unboundedCallerStep {
		t.Fatal("a caller without a deadline got none")
	}
	for _, tc := range []struct {
		name               string
		ctx                context.Context
		requested, minimum time.Duration
		maximum            time.Duration
	}{
		{"requested within the deadline", bounded, 2 * time.Second, 2 * time.Second, 2 * time.Second},
		{"requested past the deadline", bounded, 31 * time.Second, 6 * time.Second, 7 * time.Second},
		{"none: the deadline", bounded, 0, 6 * time.Second, 7 * time.Second},
		{"none and no deadline: the fallback", context.Background(), 0, usageQueryFallback, usageQueryFallback},
		{"above 30 s without a deadline: kept", context.Background(), 45 * time.Second, 45 * time.Second, 45 * time.Second},
		{"never below 100 ms", context.Background(), time.Millisecond, 100 * time.Millisecond, 100 * time.Millisecond},
	} {
		if got := queryTimeout(tc.ctx, tc.requested, usageQueryFallback); got < tc.minimum || got > tc.maximum {
			t.Error(tc.name, got)
		}
	}
}

// The store's SET LOCAL bounds and detached writes come from the caller's
// bound, never from a fixed bound of the store's own: statement_timeout is
// what remains of the caller's deadline (capped only where a step must stay
// short), and a write that outlives a cancelled caller (a claim's release,
// a rollup's queue) gets the budget the caller gave the whole step.
func TestStepBoundsSQLAndDetachedSteps(t *testing.T) {
	bounded, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	milliseconds := func(sql, name string) int64 {
		t.Helper()
		for _, part := range strings.Split(sql, "; ") {
			if v, ok := strings.CutPrefix(part, "SET LOCAL "+name+"="); ok {
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil {
					t.Fatal(sql, err)
				}
				return n
			}
		}
		return -1
	}
	if sql := stepBoundsSQL(bounded, 0, 0); milliseconds(sql, "statement_timeout") < 11000 || milliseconds(sql, "statement_timeout") > 12000 || milliseconds(sql, "lock_timeout") != -1 {
		t.Fatal("statement_timeout is not what remains of the caller's 12 s", sql)
	}
	if sql := stepBoundsSQL(bounded, 4*time.Second, time.Second); milliseconds(sql, "statement_timeout") != 4000 || milliseconds(sql, "lock_timeout") != 1000 {
		t.Fatal("a step capped below its caller's bound", sql)
	}
	short, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	if sql := stepBoundsSQL(short, 4*time.Second, 0); milliseconds(sql, "statement_timeout") > 2000 {
		t.Fatal("the cap stretched the caller's 2 s", sql)
	}
	if sql := stepBoundsSQL(context.Background(), 0, 0); sql != "" {
		t.Fatal("no deadline and no cap: the pool's statement_timeout stays", sql)
	}
	if sql := stepBoundsSQL(context.Background(), 0, backgroundLockWait); sql != "SET LOCAL lock_timeout=200" {
		t.Fatal(sql)
	}
	if b := stepBudget(bounded); b < 11*time.Second || b > 12*time.Second {
		t.Fatal("the step's budget is not the caller's", b)
	}
	if b := stepBudget(context.Background()); b != unboundedCallerStep {
		t.Fatal("a caller without a deadline", b)
	}
	gone, end := context.WithCancel(bounded)
	end()
	detached, release := detachedStep(gone, 12*time.Second)
	defer release()
	if detached.Err() != nil {
		t.Fatal("a detached write ended with its caller")
	}
	if d, ok := detached.Deadline(); !ok || time.Until(d) < 11*time.Second {
		t.Fatal("a detached write did not get the caller's budget", d, ok)
	}
}

// The cost the connection shares add to one acquisition and release of an
// idle application-pool connection, the request path's hottest store step.
func BenchmarkApplicationPoolAcquirePostgres(b *testing.B) {
	s, _ := benchmarkBoundsStore(b)
	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{"ordinary", context.Background()},
		{"admission", WithStepClass(context.Background(), StepAdmission)},
		{"admin", WithStepClass(context.Background(), StepAdmin)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				c, err := s.pool.Acquire(tc.ctx)
				if err != nil {
					b.Fatal(err)
				}
				c.Release()
			}
		})
	}
}

func benchmarkBoundsStore(b *testing.B) (*Store, string) {
	clone := testdatabase.Clone(b, testservices.Database(b), migrateTestDatabase)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	s, err := OpenConfigured(ctx, clone, config.Storage{Database: config.DatabaseConfig{StartupTimeout: "30s", MigrationTimeout: "1m"}})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(s.Close)
	return s, clone
}

// The shares' accounting, without a database: a step marked inside a step
// stays in the outer step's share (whatever class it asks for), so it never
// waits for a second slot while the outer one holds its connection; an
// explicit admission mark always applies; a request step takes one
// unreserved slot and no class cap; everything is given back. Before, every
// WithStepClass made a share of its own and a nested step with a cap of one
// waited on its outer step until its bound ended.
func TestNestedStepsReuseTheOuterShare(t *testing.T) {
	p := newPoolShares(config.ConnectionShares{Max: 3, Reserved: 1, Admin: 1, Background: 1})
	take := func(ctx context.Context) (*acquisition, bool) {
		bounded, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		a := &acquisition{}
		p.take(bounded, a)
		return a, a.step != nil || a.shared || ctx.Value(stepKey{}) == admissionStep
	}
	outer := WithStepClass(context.Background(), StepAdmin)
	first, ok := take(outer)
	if !ok {
		t.Fatal("the outer console step")
	}
	for _, class := range []StepClass{StepAdmin, StepBackground, StepRequest} {
		nested, ok := take(WithStepClass(outer, class))
		if !ok || nested.step != first.step {
			t.Fatal("a step nested in a console step did not reuse its share", class)
		}
		p.give(nested)
	}
	if _, ok := take(WithStepClass(context.Background(), StepAdmin)); ok {
		t.Fatal("a second console step got a slot beyond the cap")
	}
	if a, ok := take(WithStepClass(outer, StepAdmission)); !ok || a.step != nil || a.shared {
		t.Fatal("an explicit admission mark inside a console step did not apply")
	}
	// A request step: one unreserved slot, no console cap.
	request, ok := take(WithStepClass(context.Background(), StepRequest))
	if !ok || len(p.admin) != 1 || len(p.shared) != 2 {
		t.Fatal("a request step's share", ok, len(p.admin), len(p.shared))
	}
	if _, ok := take(WithStepClass(context.Background(), StepRequest)); ok {
		t.Fatal("a request step got a slot beyond the unreserved share")
	}
	p.give(request)
	p.give(first)
	if len(p.admin) != 0 || len(p.background) != 0 || len(p.shared) != 0 {
		t.Fatal("shares not given back", len(p.admin), len(p.background), len(p.shared))
	}
}
