package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	bundledconfig "github.com/m7gtw/gateway/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/testdatabase"
	"github.com/m7gtw/gateway/internal/testservices"
	"go.yaml.in/yaml/v3"
)

// bootRetryProcessHelper is the child of the boot tests: the server itself,
// exiting with its own status.
func bootRetryProcessHelper() {
	os.Exit(run(nil, os.Getenv, os.Stdout, os.Stderr))
}

// bootChild is a gateway process started from this test binary against a
// database reached through a relay the test controls.
type bootChild struct {
	cmd    *exec.Cmd
	listen string
	mu     sync.Mutex
	out    strings.Builder
	exited chan error
}

// startBootChild starts the server with keys naming teams distinct teams,
// the given startup_timeout, and its database behind proxy.
func startBootChild(t *testing.T, ctx context.Context, databaseURL string, teams int, startupTimeout string) *bootChild {
	t.Helper()
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := reserved.Addr().String()
	reserved.Close()
	var keys strings.Builder
	for i := range teams {
		fmt.Fprintf(&keys, "  - {id: key-%03d, principal: synthetic, kind: virtual, sha256: %q, team: team-%03d, allowed_models: [public], scopes: [route:chat]}\n", i, fmt.Sprintf("%064x", i+1), i)
	}
	raw := fmt.Sprintf(`version: 1
listen: %q
features: {chat_completions: true}
lifecycle: {drain_delay: 0s, shutdown_timeout: 3s}
storage: {database_url_env: BOOT_RETRY_DATABASE, database: {startup_timeout: %s, tls: {mode: disable}}}
keys:
%sproviders: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", api_key_env: BOOT_RETRY_PROVIDER}]
models: [{id: public, capabilities: [chat], targets: [{provider: provider, model: exact-model}]}]
`, listen, startupTimeout, keys.String())
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run=^$")
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GATEWAY_CONFIG=") && !strings.HasPrefix(entry, "GATEWAY_DATABASE_AUTO_MIGRATE=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GATEWAY_BOOT_RETRY_HELPER=1", "GATEWAY_CONFIG="+path, "BOOT_RETRY_DATABASE="+databaseURL, "BOOT_RETRY_PROVIDER=synthetic")
	return startChild(t, cmd, listen)
}

// startChild starts a gateway child process listening on listen, collects
// its output and reports its exit, so a wait on it ends when the child
// exits first instead of at a wall-clock guess of how long a boot takes.
func startChild(t *testing.T, cmd *exec.Cmd, listen string) *bootChild {
	t.Helper()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	c := &bootChild{cmd: cmd, listen: listen, exited: make(chan error, 1)}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 1<<20), 1<<20)
		for scanner.Scan() {
			c.mu.Lock()
			c.out.WriteString(scanner.Text() + "\n")
			c.mu.Unlock()
		}
		_, _ = io.Copy(io.Discard, stdout)
		c.exited <- cmd.Wait()
	}()
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	})
	return c
}

func (c *bootChild) output() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.out.String()
}

// waitFor polls cond until it holds; the child exiting first or the
// deadline passing fails the test with the child's log.
func (c *bootChild) waitFor(t *testing.T, ctx context.Context, what string, cond func() bool) {
	t.Helper()
	for !cond() {
		select {
		case err := <-c.exited:
			c.exited <- err
			t.Fatalf("the gateway exited (%v) before %s:\n%s", err, what, c.output())
		case <-ctx.Done():
			t.Fatalf("never %s:\n%s", what, c.output())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// readiness answers the HTTP status of /health/ready, 0 when nothing
// listens yet.
func (c *bootChild) readiness() int {
	client := http.Client{Timeout: time.Second}
	resp, err := client.Get("http://" + c.listen + "/health/ready")
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

// stop sends SIGTERM and returns the exit error.
func (c *bootChild) stop(t *testing.T) error {
	t.Helper()
	if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	return <-c.exited
}

// exit waits for the child to end by itself.
func (c *bootChild) exit(t *testing.T, ctx context.Context) error {
	t.Helper()
	select {
	case err := <-c.exited:
		return err
	case <-ctx.Done():
		t.Fatalf("the gateway did not exit:\n%s", c.output())
		return nil
	}
}

func bootRetryDatabase(t *testing.T) (string, *testservices.Proxy) {
	t.Helper()
	clone := testdatabase.Clone(t, testservices.Database(t), gatewaytest.MigrateTestDatabase)
	proxy := testservices.NewProxy(t, testservices.Target(t, clone))
	return clone, proxy
}

// A database a few round trips away no longer stops the boot: 160 keys
// each with a team took one round trip each, past the fixed 5 s of the team
// step, and the replica exited and restarted in a loop.
func TestBootFinishesAgainstASlowDatabasePostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	clone, proxy := bootRetryDatabase(t)
	proxy.SetDelay(40 * time.Millisecond)
	child := startBootChild(t, ctx, proxy.DatabaseURL(t, clone), 160, "60s")
	child.waitFor(t, ctx, "became ready", func() bool { return child.readiness() == http.StatusOK })
	if err := child.stop(t); err != nil {
		t.Fatalf("the gateway did not stop cleanly: %v\n%s", err, child.output())
	}
}

// holdTeams takes an exclusive lock on the teams table on a direct
// connection, so the boot's team step waits for it, and returns once the
// boot is seen waiting; release ends the lock.
func holdTeams(t *testing.T, ctx context.Context, clone string) (release func()) {
	t.Helper()
	conn, err := pgx.Connect(ctx, clone)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `LOCK TABLE gateway_teams IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Fatal(err)
		}
	}
}

func bootWaitingOnTeams(ctx context.Context, clone string) bool {
	conn, err := pgconn.Connect(ctx, clone)
	if err != nil {
		return false
	}
	defer conn.Close(context.Background())
	result := conn.ExecParams(ctx, `SELECT count(*) FROM pg_locks l JOIN pg_class c ON c.oid=l.relation WHERE c.relname='gateway_teams' AND NOT l.granted`, nil, nil, nil, nil).Read()
	return result.Err == nil && len(result.Rows) == 1 && string(result.Rows[0][0]) != "0"
}

// The database is lost in the middle of the boot (after the schema step,
// while the declared teams are written) and comes back: the replica stays
// alive and not ready, retries with backoff, and serves once it can. Before,
// it exited at the first failed step.
func TestBootRetriesADatabaseLostMidStartupPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	clone, proxy := bootRetryDatabase(t)
	release := holdTeams(t, ctx, clone)
	child := startBootChild(t, ctx, proxy.DatabaseURL(t, clone), 3, "60s")
	child.waitFor(t, ctx, "waited for the teams", func() bool { return bootWaitingOnTeams(ctx, clone) })
	proxy.Cut()
	release()
	child.waitFor(t, ctx, "retried the team step", func() bool {
		return strings.Contains(child.output(), `"msg":"startup_step_retry"`) && strings.Contains(child.output(), `"stage":"team sync failed"`)
	})
	if child.readiness() != 0 {
		t.Fatal("a replica still retrying its boot answered readiness")
	}
	proxy.Restore()
	child.waitFor(t, ctx, "became ready", func() bool { return child.readiness() == http.StatusOK })
	if !strings.Contains(child.output(), `"msg":"startup_step_recovered"`) {
		t.Fatal("the recovery is not logged", child.output())
	}
	if err := child.stop(t); err != nil {
		t.Fatalf("the gateway did not stop cleanly: %v\n%s", err, child.output())
	}
}

// A database lost in the middle of the boot that does not come back within
// startup_timeout still stops the process with a non-zero status: the
// gateway never serves without its database. One that is never reachable
// stops it the same way.
func TestBootWithoutADatabaseStillExitsAfterTheBudgetPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	t.Run("lost and never back", func(t *testing.T) {
		clone, proxy := bootRetryDatabase(t)
		release := holdTeams(t, ctx, clone)
		child := startBootChild(t, ctx, proxy.DatabaseURL(t, clone), 3, "3s")
		child.waitFor(t, ctx, "waited for the teams", func() bool { return bootWaitingOnTeams(ctx, clone) })
		proxy.Cut()
		release()
		err := child.exit(t, ctx)
		out := child.output()
		if err == nil || !strings.Contains(out, `"msg":"startup_step_retry"`) || !strings.Contains(out, `"msg":"startup_failed","stage":"team sync failed"`) {
			t.Fatalf("exit %v:\n%s", err, out)
		}
	})
	t.Run("never reachable", func(t *testing.T) {
		clone, proxy := bootRetryDatabase(t)
		proxy.Cut()
		started := time.Now()
		child := startBootChild(t, ctx, proxy.DatabaseURL(t, clone), 3, "2s")
		err := child.exit(t, ctx)
		if out := child.output(); err == nil || !strings.Contains(out, `"stage":"database unavailable"`) {
			t.Fatalf("exit %v:\n%s", err, out)
		}
		if elapsed := time.Since(started); elapsed < 2*time.Second {
			t.Fatalf("gave up after %s, before startup_timeout", elapsed)
		}
	})
}

// The boot's database steps retry, with doubling backoff, only what waiting
// can fix, inside one shared startup_timeout, and return the last error at
// its end.
func TestBootBudgetRetriesOnlyWhatWaitingCanFix(t *testing.T) {
	var waits []time.Duration
	b := newBootBudget(time.Minute, nil)
	b.sleep = func(_ context.Context, d time.Duration) { waits = append(waits, d) }
	calls := 0
	var deadlines []time.Time
	err := b.run(bootStep{"transient", func(ctx context.Context) error {
		calls++
		deadline, _ := ctx.Deadline()
		deadlines = append(deadlines, deadline)
		if calls < 7 {
			return io.ErrUnexpectedEOF
		}
		return nil
	}})
	if err != nil || calls != 7 {
		t.Fatalf("a transient failure: %v after %d calls", err, calls)
	}
	want := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, 1600 * time.Millisecond, 2 * time.Second}
	if fmt.Sprint(waits) != fmt.Sprint(want) {
		t.Fatalf("backoff %v, want %v", waits, want)
	}
	for _, d := range deadlines {
		if !d.Equal(b.deadline) {
			t.Fatal("an attempt did not get the shared budget")
		}
	}
	calls = 0
	refused := errors.New("YAML references 1 unknown console user(s)")
	if err = b.run(bootStep{"definite", func(context.Context) error { calls++; return refused }}); !errors.Is(err, refused) || calls != 1 {
		t.Fatalf("a definite answer was retried: %v after %d calls", err, calls)
	}
	short := newBootBudget(300*time.Millisecond, nil)
	calls = 0
	started := time.Now()
	err = short.run(bootStep{"lost", func(context.Context) error { calls++; return pgconn.ErrConnClosed }})
	if !errors.Is(err, pgconn.ErrConnClosed) || calls < 2 || time.Since(started) > 2*time.Second {
		t.Fatalf("an exhausted budget: %v after %d calls in %s", err, calls, time.Since(started))
	}
}

func TestAllFlagsBootWithShippedAndEmptyCatalogPostgres(t *testing.T) {
	dsn := testservices.Database(t)
	for _, profile := range []string{"shipped", "empty catalog"} {
		t.Run(profile, func(t *testing.T) {
			database := testdatabase.Clone(t, dsn, gatewaytest.MigrateTestDatabase)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			address := listener.Addr().String()
			if err := listener.Close(); err != nil {
				t.Fatal(err)
			}
			var settings map[string]any
			if err := yaml.Unmarshal(bundledconfig.YAML(), &settings); err != nil {
				t.Fatal(err)
			}
			settings["listen"] = address
			settings["lifecycle"] = map[string]any{"drain_delay": "0s", "shutdown_timeout": "3s"}
			if profile == "empty catalog" {
				for _, key := range []string{"providers", "models", "keys", "team_policies"} {
					delete(settings, key)
				}
			}
			raw, err := yaml.Marshal(settings)
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(t.TempDir(), "gateway.yaml")
			if err := os.WriteFile(file, raw, 0600); err != nil {
				t.Fatal(err)
			}
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^$")
			cmd.Env = append(os.Environ(),
				"GATEWAY_BOOT_RETRY_HELPER=1", "GATEWAY_CONFIG="+file, "GATEWAY_DATABASE_URL="+database,
				"GATEWAY_UI_ADMIN_SHA256="+strings.Repeat("a", 64), "GATEWAY_UI_SESSION_KEY="+strings.Repeat("b", 40),
				"GATEWAY_PROVIDER_ENCRYPTION_KEY="+strings.Repeat("c", 64), "GATEWAY_UI_VIEWER_SHA256=",
				"GATEWAY_CLIENT_KEY_SHA256=", "OPENAI_API_KEY=", "GATEWAY_SETUP_TOKEN=", "GATEWAY_SCIM_SHA256=",
				"GATEWAY_CONTENT_ENCRYPTION_KEY=", "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=",
				"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT=")
			child := startChild(t, cmd, address)
			child.waitFor(t, ctx, "the all-on profile to become ready", func() bool {
				return child.readiness() == http.StatusOK
			})
			defer func() {
				if err := child.stop(t); err != nil {
					t.Error(err)
				}
			}()
			child.waitFor(t, ctx, "missing endpoint and licence diagnostics", func() bool {
				out := child.output()
				return strings.Contains(out, "Set telemetry.otlp.logs_endpoint") &&
					strings.Contains(out, "Needs an Enterprise licence")
			})
		})
	}
}
