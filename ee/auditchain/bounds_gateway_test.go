package auditchain

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// A sealing batch ran under a fixed statement_timeout of 10 s; it now runs
// within its background step, storage.database.background_timeout (its
// own 10 s or the configured bound, the larger), and the database ends it
// when that bound ends. Its lock wait stays 200 ms on purpose (a sealer
// gives way), so the batch is slowed by a statement instead: a trigger
// makes the genesis checkpoint's insert take 10.5 s. With the fixture's
// generous 30 s background bound the chain still starts; the fixed 10 s
// statement_timeout cancelled the insert and nothing was sealed.
func TestAuditChainStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	s, _, _ := gatewaytest.OwnershipFixture(t, gateway.New, "http://127.0.0.1:1")
	gatewaytest.Running(s).Features["audit_tamper_evidence"] = true
	ctx := context.Background()
	sql, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer sql.Close(ctx)
	if _, err := sql.Exec(ctx, `CREATE FUNCTION bounds_test_slow_insert() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(10.5); RETURN NEW; END $$;
		CREATE TRIGGER bounds_test_slow_insert BEFORE INSERT ON gateway_audit_chain_checkpoints FOR EACH ROW EXECUTE FUNCTION bounds_test_slow_insert()`); err != nil {
		t.Fatal(err)
	}
	m := &module{h: gatewaytest.Host(s)}
	start := time.Now()
	m.runAuditChainSeal(ctx)
	took := time.Since(start)
	var genesis int
	if err := sql.QueryRow(ctx, `SELECT count(*) FROM gateway_audit_chain_checkpoints WHERE kind='genesis'`).Scan(&genesis); err != nil {
		t.Fatal(err)
	}
	if genesis != 1 {
		t.Fatal("a sealing batch slowed 10.5 s under a 30 s background bound did not start the chain", took)
	}
	if took < 10*time.Second {
		t.Fatal("the batch was not slowed: the test proves nothing", took)
	}
}
