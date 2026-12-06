package store

import (
	"context"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Rolling upgrade: a pre-rename replica still running after migrations
// 195 and 196 can write an override, or leave approved grants, under an old
// flag id. The snapshot loader then names the new id and the fix, and the
// next boot of this release (either mode) moves the rows. When both ids hold
// an override the newer one is kept, so the operator's latest change
// survives; each rename is audited (actor system) and bumps the control
// version. The read-only OpenVerifiedSchema and the maintenance
// OpenMaintenance never write.
func TestBootRenamesLateRetiredFeatureIDsPostgres(t *testing.T) {
	dsn, conn, schema := emptySchemaDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	storage := manualMigrations("120s")
	migrated, err := MigrateConfigured(ctx, dsn, storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := migrated.Boot().RenamedFeatureIDs; len(got) != 0 {
		t.Fatalf("a fresh database renamed %v", got)
	}
	migrated.Close()
	// A replica of this release that booted before the late writes.
	open, err := OpenConfigured(ctx, dsn, storage)
	if err != nil {
		t.Fatal(err)
	}

	// What late pre-rename writes leave behind:
	//   - clickhouse_analytics=false written an hour ago, while the operator
	//     set analytics_store_usage=true later: the new id is newer and wins;
	//   - metrics_endpoint=true an hour old, then a later pre-rename
	//     prometheus_metrics=false: the old id is newer and wins, so the
	//     operator's "off" is not undone;
	//   - clickhouse_request_logs alone moves.
	for _, sql := range []string{
		`INSERT INTO ` + schema + `.gateway_feature_overrides(id, enabled, updated_at) VALUES ('clickhouse_analytics', false, now()-interval '1 hour'), ('analytics_store_usage', true, now()-interval '1 minute'), ('metrics_endpoint', true, now()-interval '1 hour'), ('prometheus_metrics', false, now()), ('clickhouse_request_logs', true, now()), ('evaluators_v2', true, now())`,
		`INSERT INTO ` + schema + `.gateway_entitlement_base_approval(fingerprint, body, feature_grants, version) VALUES (repeat('a', 64), '{}', ARRAY['clickhouse_request_logs','evaluators_v2','metrics_endpoint','prometheus_metrics','usage_analytics'], 1)`,
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}

	// That replica refuses the snapshot naming the new id and the fix,
	// instead of an opaque unknown flag.
	_, err = open.ControlSnapshot(ctx)
	open.Close()
	if err == nil || !strings.Contains(err.Error(), " was renamed to ") || !strings.Contains(err.Error(), "gateway migrate") {
		t.Fatalf("loader refusal: %v", err)
	}

	// The read-only tool on a read-only session opens and writes nothing,
	// even with old ids waiting.
	before := featureRows(t, ctx, conn, schema)
	u, _ := url.Parse(dsn)
	q := u.Query()
	q.Set("default_transaction_read_only", "on")
	u.RawQuery = q.Encode()
	verified, err := OpenVerifiedSchema(ctx, u.String(), storage)
	if err != nil {
		t.Fatal("read-only verified open:", err)
	}
	if got := verified.Boot().RenamedFeatureIDs; len(got) != 0 {
		t.Fatalf("read-only open renamed %v", got)
	}
	var readOnly string
	if err := verified.pool.QueryRow(ctx, `SHOW default_transaction_read_only`).Scan(&readOnly); err != nil || readOnly != "on" {
		t.Fatalf("the session was not read-only: %q %v", readOnly, err)
	}
	verified.Close()
	if after := featureRows(t, ctx, conn, schema); after != before {
		t.Fatalf("read-only open changed overrides:\n%s\n%s", before, after)
	}
	// A maintenance command (source-of-truth --plan, reencrypt, ...) opens a
	// writable session but renames nothing either.
	maintenance, err := OpenMaintenance(ctx, dsn, storage)
	if err != nil {
		t.Fatal("maintenance open:", err)
	}
	if got := maintenance.Boot().RenamedFeatureIDs; len(got) != 0 {
		t.Fatalf("maintenance open renamed %v", got)
	}
	maintenance.Close()
	if after := featureRows(t, ctx, conn, schema); after != before {
		t.Fatalf("maintenance open changed overrides:\n%s\n%s", before, after)
	}
	var version int64
	if err := conn.QueryRow(ctx, `SELECT version FROM `+schema+`.gateway_control_state WHERE id=1`).Scan(&version); err != nil {
		t.Fatal(err)
	}

	// The next boot (verify mode: auto_migrate false) moves everything.
	booted, err := OpenConfigured(ctx, dsn, storage)
	if err != nil {
		t.Fatal(err)
	}
	defer booted.Close()
	got := booted.Boot().RenamedFeatureIDs
	var ids []string
	for _, r := range got {
		ids = append(ids, r.Old+"->"+r.New)
		switch r.Old {
		case "clickhouse_analytics":
			if r.Kept != "new" || r.Discarded == nil || *r.Discarded {
				t.Fatalf("%+v", r)
			}
		case "prometheus_metrics":
			if r.Kept != "old" || r.Discarded == nil || !*r.Discarded || !r.Grant {
				t.Fatalf("%+v", r)
			}
		case "clickhouse_request_logs":
			if r.Discarded != nil || !r.Grant || !r.Override {
				t.Fatalf("%+v", r)
			}
		}
	}
	if want := []string{"clickhouse_analytics->analytics_store_usage", "clickhouse_request_logs->analytics_store_request_logs", "evaluators_v2->evaluators", "prometheus_metrics->metrics_endpoint"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("renamed %v, want %v", ids, want)
	}
	snapshot, err := booted.ControlSnapshot(ctx)
	if err != nil {
		t.Fatal("snapshot after the boot rename:", err)
	}
	want := map[string]bool{"analytics_store_usage": true, "analytics_store_request_logs": true, "evaluators": true, "metrics_endpoint": false}
	if !reflect.DeepEqual(snapshot.Features, want) {
		t.Fatalf("overrides %v, want %v", snapshot.Features, want)
	}
	if snapshot.Version != version+1 {
		t.Fatalf("control version %d, want %d", snapshot.Version, version+1)
	}
	var grants []string
	if err := conn.QueryRow(ctx, `SELECT feature_grants FROM `+schema+`.gateway_entitlement_base_approval`).Scan(&grants); err != nil {
		t.Fatal(err)
	}
	slices.Sort(grants)
	if !reflect.DeepEqual(grants, []string{"analytics_store_request_logs", "evaluators", "metrics_endpoint", "usage_analytics"}) {
		t.Fatalf("grants %v", grants)
	}
	var audited int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM `+schema+`.gateway_control_audit WHERE action='feature.rename' AND actor='system' AND version=$1 AND target_id IN ('clickhouse_analytics->analytics_store_usage','clickhouse_request_logs->analytics_store_request_logs','prometheus_metrics->metrics_endpoint')`, version+1).Scan(&audited); err != nil || audited != 3 {
		t.Fatalf("audit rows %d %v", audited, err)
	}

	// Idempotent, and a clean database is not written: a further boot finds
	// nothing, and the control version stays.
	again, err := OpenConfigured(ctx, dsn, storage)
	if err != nil {
		t.Fatal(err)
	}
	renamed := again.Boot().RenamedFeatureIDs
	again.Close()
	var after int64
	if err := conn.QueryRow(ctx, `SELECT version FROM `+schema+`.gateway_control_state WHERE id=1`).Scan(&after); err != nil || len(renamed) != 0 || after != version+1 {
		t.Fatalf("second boot renamed %v, version %d %v", renamed, after, err)
	}
}

// featureRows renders the overrides and grants, to prove nothing changed.
func featureRows(t *testing.T, ctx context.Context, conn *pgx.Conn, schema string) string {
	t.Helper()
	var out string
	if err := conn.QueryRow(ctx, `SELECT coalesce(string_agg(id||'='||enabled||'@'||updated_at, ',' ORDER BY id),'')||'|'||coalesce((SELECT array_to_string(feature_grants,',') FROM `+schema+`.gateway_entitlement_base_approval),'') FROM `+schema+`.gateway_feature_overrides`).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// The boot's rename of retired flag ids waits for the control row like the
// migration lock wait does, within migration_timeout, not the pool's
// lock_timeout: a replica that boots while a console write holds the
// control row moves the rows once it is free. Before, the pass ran on a
// pool connection that carried the derived lock_timeout, failed with
// SQLSTATE 55P03 and the boot exited "database unavailable".
func TestBootRenameWaitsPastThePoolLockTimeoutPostgres(t *testing.T) {
	dsn, conn, schema := emptySchemaDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	storage := manualMigrations("120s")
	storage.Database.LockTimeout = "300ms"
	migrated, err := MigrateConfigured(ctx, dsn, storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	migrated.Close()
	if _, err = conn.Exec(ctx, `INSERT INTO `+schema+`.gateway_feature_overrides(id, enabled, updated_at) VALUES ('clickhouse_request_logs', true, now())`); err != nil {
		t.Fatal(err)
	}
	holder, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `SELECT version FROM `+schema+`.gateway_control_state WHERE id=1 FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	type opened struct {
		s   *Store
		err error
	}
	boot := make(chan opened, 1)
	go func() {
		s, err := OpenConfigured(ctx, dsn, storage)
		boot <- opened{s, err}
	}()
	// Held ten times the pool's lock_timeout: the boot must still be waiting.
	select {
	case o := <-boot:
		if o.s != nil {
			o.s.Close()
		}
		t.Fatal("the boot did not wait for the control row", o.err)
	case <-time.After(3 * time.Second):
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	o := <-boot
	if o.err != nil {
		t.Fatal("the boot after the control row was released", o.err)
	}
	defer o.s.Close()
	if got := o.s.Boot().RenamedFeatureIDs; len(got) != 1 || got[0].Old != "clickhouse_request_logs" {
		t.Fatalf("renamed %v", got)
	}
}
