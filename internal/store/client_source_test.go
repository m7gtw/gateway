package store

import (
	"context"
	"net/netip"
	"testing"
	"time"
)

// TestClientSourceRetentionAndDuplicatesPostgres: duplicates keep the first
// observation, expired rows are neither read nor kept, and the bounds hold.
func TestClientSourceRetentionAndDuplicatesPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	first := ClientSource{RequestID: "r1", TraceID: "t1", KeyID: "k1", Team: "a", ClientIP: netip.MustParseAddr("::ffff:198.51.100.7"), ObservedAt: time.Now()}
	if err := s.RecordClientSource(ctx, first, 7); err != nil {
		t.Fatal(err)
	}
	dup := first
	dup.ClientIP = netip.MustParseAddr("203.0.113.1")
	if err := s.RecordClientSource(ctx, dup, 7); err != nil {
		t.Fatal(err)
	}
	for _, days := range []int{0, 31} {
		if err := s.RecordClientSource(ctx, first, days); err == nil {
			t.Fatal("retention bound accepted", days)
		}
	}
	key := ClientSourceKey{"r1", "t1", "k1"}
	got, err := s.ClientSourcesFor(ctx, []ClientSourceKey{key, {"r2", "t1", "k1"}})
	if err != nil || len(got) != 1 || got[key] != "198.51.100.7" {
		t.Fatalf("first observation, unmapped: %v %v", got, err)
	}
	if err := s.RecordClientSource(ctx, ClientSource{RequestID: "r2", TraceID: "t1", KeyID: "k1", ClientIP: netip.MustParseAddr("2001:db8::5"), ObservedAt: time.Now()}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_request_client_sources SET expires_at=now()-interval '1 second' WHERE request_id='r2'`); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ClientSourcesFor(ctx, []ClientSourceKey{{"r2", "t1", "k1"}}); len(got) != 0 {
		t.Fatal("expired address read", got)
	}
	n, err := s.PurgeExpiredClientSources(ctx, 1000)
	if err != nil || n != 1 {
		t.Fatal("purge", n, err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_request_client_sources(request_id,trace_id,key_id,client_ip,observed_at,expires_at) VALUES('r3','t','k','10.0.0.0/8',now(),now())`); err == nil {
		t.Fatal("a network was stored as an address")
	}
}
