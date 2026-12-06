package store

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testservices"
)

// fillControlState writes n rows into each multi-row table the control
// snapshot reads, the way the console's writes leave them.
func fillControlState(t *testing.T, ctx context.Context, s *Store, n int) {
	t.Helper()
	bodies := map[string]func(id string) any{
		"gateway_model_overrides": func(id string) any { return config.Model{ID: id} },
		"gateway_mcp_overrides": func(id string) any {
			return config.MCPServer{ID: id, Name: id, Transport: "streamable_http", URL: "https://example.org/" + id}
		},
		"gateway_rate_policy_overrides":      func(id string) any { return config.RatePolicy{ID: id} },
		"gateway_guardrail_overrides":        func(id string) any { return config.Guardrail{ID: id} },
		"gateway_agent_overrides":            func(id string) any { return agentRow{Agent: config.Agent{ID: id}, SecretEnv: "AGENT_" + id} },
		"gateway_access_group_overrides":     func(id string) any { return config.AccessGroup{ID: id} },
		"gateway_alert_channel_overrides":    func(id string) any { return config.AlertChannel{ID: id} },
		"gateway_guardrail_policy_overrides": func(id string) any { return config.GuardrailPolicy{ID: id} },
	}
	for table, body := range bodies {
		for i := range n {
			id := fmt.Sprintf("row-%03d", i)
			raw, err := json.Marshal(body(id))
			if err != nil {
				t.Fatal(err)
			}
			insert := `INSERT INTO ` + table + ` (id,body) VALUES ($1,$2)`
			if table == "gateway_alert_channel_overrides" {
				insert = `INSERT INTO ` + table + ` (id,body,url_ciphertext) VALUES ($1,$2,'\x00')`
			}
			if _, err := s.pool.Exec(ctx, insert, id, raw); err != nil {
				t.Fatal(table, err)
			}
		}
	}
	for i := range n {
		id := fmt.Sprintf("provider-%03d", i)
		raw, _ := json.Marshal(config.Provider{ID: id, Protocol: "openai", BaseURL: "https://example.org/" + id})
		if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_provider_overrides (id,body,secret) VALUES ($1,$2,$3)`, id, raw, []byte("cipher-"+id)); err != nil {
			t.Fatal(err)
		}
	}
	// Catalog approvals, in effect and scheduled: their read depends on the
	// database clock read before it.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_catalog_drafts (id,source,source_url,status,entries,created_by,request_id) VALUES ('draft-1','test','https://example.org','closed',0,'test','test')`); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		at := "now() - interval '1 day'"
		if i%2 == 1 {
			at = "now() + interval '1 day'"
		}
		if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_catalog_archive (kind,provider_id,model_id,input_per_million,output_per_million,effective_from,source,source_url,draft_id,entry,approved_by,request_id) VALUES ('price','openai',$1,'1','2',`+at+`,'test','https://example.org','draft-1',$2,'test','test')`, fmt.Sprintf("model-%03d", i), i); err != nil {
			t.Fatal(err)
		}
	}
	features := 0
	for _, f := range config.FeatureCatalog {
		if features == n {
			break
		}
		if config.RuntimeMutableFeature(f.ID) {
			if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_feature_overrides (id,enabled) VALUES ($1,$2)`, f.ID, features%2 == 0); err != nil {
				t.Fatal(err)
			}
			features++
		}
	}
}

// controlSnapshotRead is one measured control snapshot read.
type controlSnapshotRead struct {
	trips int64
	took  time.Duration
	snap  ControlSnapshot
	store *Store
	proxy *testservices.Proxy
	ctx   context.Context
}

// firstControlSnapshotRead measures the first control snapshot read of a
// store whose one connection has prepared none of the snapshot's
// statements yet (a replica's first read), on a database holding n rows
// per table, delay away.
func firstControlSnapshotRead(t *testing.T, n int, delay time.Duration) controlSnapshotRead {
	t.Helper()
	s, proxy, ctx := proxiedSeedingStore(t)
	fillControlState(t, ctx, s, n)
	r := controlSnapshotRead{store: s, proxy: proxy, ctx: ctx}
	r.measure(t, delay)
	if len(r.snap.Models) != n || len(r.snap.Providers) != n || len(r.snap.Agents) != n || len(r.snap.Features) != n || len(r.snap.CatalogArchive) != n {
		t.Fatal("the snapshot misses rows", len(r.snap.Models), len(r.snap.Providers), len(r.snap.Agents), len(r.snap.Features), len(r.snap.CatalogArchive))
	}
	return r
}

func (r *controlSnapshotRead) measure(t *testing.T, delay time.Duration) {
	t.Helper()
	r.proxy.SetDelay(delay)
	defer r.proxy.SetDelay(0)
	r.proxy.ResetRoundTrips()
	start := time.Now()
	snap, err := r.store.ControlSnapshot(r.ctx)
	r.took = time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	r.trips = r.proxy.RoundTrips()
	r.snap = snap
}

// sequentialControlSnapshot reads the snapshot the way it was read before
// the batches: every reader in order on the transaction itself.
func sequentialControlSnapshot(t *testing.T, ctx context.Context, s *Store) ControlSnapshot {
	t.Helper()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var snap ControlSnapshot
	for _, step := range controlSnapshotSteps {
		if err := step(ctx, tx, &snap); err != nil {
			t.Fatal(err)
		}
	}
	return snap
}

// The first full read of the control snapshot is a handful of round trips
// however many rows it holds. It read some forty tables one statement at a
// time: 86 round trips on a connection that had not prepared them (13.1 s
// against a database 150 ms away, past the default startup_timeout of
// 10 s; the boot measured about 130 with its other reads).
func TestControlSnapshotFirstReadIsAFewRoundTripsPostgres(t *testing.T) {
	small := firstControlSnapshotRead(t, 2, 0)
	large := firstControlSnapshotRead(t, 20, 0)
	t.Logf("first read: %d round trips with 2 rows per table, %d with 20", small.trips, large.trips)
	if small.trips > 10 || large.trips != small.trips {
		t.Fatalf("the first control snapshot read took %d round trips with 2 rows per table and %d with 20; want at most 10 and no growth", small.trips, large.trips)
	}
	// The batched read answers what the readers answer one statement at a
	// time.
	if want := sequentialControlSnapshot(t, large.ctx, large.store); !reflect.DeepEqual(large.snap, want) {
		t.Fatalf("the batched snapshot differs from the sequential one:\n%+v\n%+v", large.snap, want)
	}
	// A later read starts from the queries the last one fetched.
	large.measure(t, 0)
	t.Logf("later read: %d round trips", large.trips)
	if large.trips > 6 {
		t.Fatalf("a later control snapshot read took %d round trips", large.trips)
	}

	// 150 ms away, the first read fits the default startup_timeout (10 s)
	// several times over.
	far := firstControlSnapshotRead(t, 20, 150*time.Millisecond)
	t.Logf("first read 150 ms away: %s (%d round trips)", far.took.Round(time.Millisecond), far.trips)
	if far.took > 3*time.Second {
		t.Fatalf("the first control snapshot read took %s against a database 150 ms away", far.took)
	}
	far.measure(t, 150*time.Millisecond)
	t.Logf("later read 150 ms away: %s (%d round trips)", far.took.Round(time.Millisecond), far.trips)
}

// A snapshot read answers a query from what the batch fetched for the same
// statement and arguments: two different argument lists never share a key,
// and equal values do whatever their address. Before, arguments were
// rendered with %v, so []string{"a b"} and []string{"a", "b"} collided (a
// reader would get another's rows) and a pointer never matched itself.
func TestSnapshotKeyIsUnambiguous(t *testing.T) {
	const sql = `SELECT 1 WHERE $1::text[] IS NOT NULL`
	if snapshotKey(sql, []any{[]string{"a b"}}) == snapshotKey(sql, []any{[]string{"a", "b"}}) {
		t.Fatal("two different lists share a key")
	}
	if snapshotKey(sql, []any{"a", "b c"}) == snapshotKey(sql, []any{"a b", "c"}) {
		t.Fatal("two different argument lists share a key")
	}
	one, other := "team", "team"
	if snapshotKey(sql, []any{&one}) != snapshotKey(sql, []any{&other}) {
		t.Fatal("equal values behind two pointers do not share a key")
	}
	at := time.Now()
	if snapshotKey(sql, []any{at}) != snapshotKey(sql, []any{at.Round(0)}) {
		t.Fatal("a time keyed with its monotonic reading")
	}
	if snapshotKey(sql, []any{int64(1)}) == snapshotKey(sql, []any{"1"}) {
		t.Fatal("values of two types share a key")
	}
}
