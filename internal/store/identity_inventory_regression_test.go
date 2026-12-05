package store

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type inventoryReviewQueryKey struct{}
type inventoryReviewCountBarrier struct {
	counted chan struct{}
	resume  chan struct{}
	once    atomic.Bool
}

func (b *inventoryReviewCountBarrier) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, inventoryReviewQueryKey{}, d.SQL)
}
func (b *inventoryReviewCountBarrier) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	query, _ := ctx.Value(inventoryReviewQueryKey{}).(string)
	if strings.HasPrefix(query, "SELECT count(*) FROM gateway_teams t WHERE") && b.once.CompareAndSwap(false, true) {
		close(b.counted)
		select {
		case <-b.resume:
		case <-ctx.Done():
		}
	}
}

// Exercise the public list method with a committed writer placed precisely
// between its count and row selection. Testing a standalone BEGIN alone would
// not detect the list accidentally moving one of its queries outside the tx.
func TestIdentityInventoryReviewActualListKeepsCountAndPageSnapshotPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES('review_original','Original','console')`); err != nil {
		t.Fatal(err)
	}
	barrier := &inventoryReviewCountBarrier{counted: make(chan struct{}), resume: make(chan struct{})}
	pc := s.pool.Config()
	pc.ConnConfig.Tracer = barrier
	old := s.pool
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		t.Fatal(err)
	}
	s.pool = pool
	old.Close()
	type outcome struct {
		page InventoryPage[TeamInventoryItem]
		err  error
	}
	done := make(chan outcome, 1)
	go func() { p, e := s.ListTeamInventory(ctx, InventoryFilter{Limit: 10}, nil); done <- outcome{p, e} }()
	select {
	case <-barrier.counted:
	case <-time.After(5 * time.Second):
		t.Fatal("list did not reach actual count barrier")
	}
	_, err = s.pool.Exec(ctx, `DELETE FROM gateway_teams WHERE id='review_original'; INSERT INTO gateway_teams(id,name,source) VALUES('review_new_one','New one','console'),('review_new_two','New two','console')`)
	close(barrier.resume)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err != nil || got.page.Total != 1 || len(got.page.Items) != 1 || got.page.Items[0].ID != "review_original" {
			t.Fatalf("count/page mixed committed snapshots: %+v %v", got.page, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("inventory did not resume")
	}
	after, err := s.ListTeamInventory(ctx, InventoryFilter{Limit: 10}, nil)
	if err != nil || after.Total != 2 || len(after.Items) != 2 {
		t.Fatalf("new read did not observe writer: %+v %v", after, err)
	}
}

func TestIdentityInventoryReviewEmptyScopeAndLiteralSearchCannotWidenPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES('reviewowned','literal %_\','console'),('reviewforeign','literal anything','console'),('reviewother','unrelated','yaml')`); err != nil {
		t.Fatal(err)
	}
	for _, filter := range []InventoryFilter{{Limit: 1}, {Limit: 1, Search: "%"}, {Limit: 1, Search: "_"}, {Limit: 1, Search: "\\"}, {Limit: 1, TeamID: "reviewforeign"}, {Limit: 1, Status: "all"}} {
		for _, scope := range [][]string{{}, {"missing_membership"}} {
			p, e := s.ListTeamInventory(ctx, filter, scope)
			if e != nil || p.Total != 0 || len(p.Items) != 0 || p.Items == nil || p.Truncated {
				t.Fatalf("deny-all scope widened: %+v %v", p, e)
			}
		}
	}
	for _, search := range []string{"%", "_", "\\", "%_\\", "LITERAL %_"} {
		p, e := s.ListTeamInventory(ctx, InventoryFilter{Limit: 10, Search: search}, nil)
		if e != nil || p.Total != 1 || len(p.Items) != 1 || p.Items[0].ID != "reviewowned" {
			t.Fatalf("search %q interpreted as pattern: %+v %v", search, p, e)
		}
	}
	p, e := s.ListTeamInventory(ctx, InventoryFilter{Limit: 1, Search: "literal", Offset: 2}, nil)
	if e != nil || p.Total != 2 || len(p.Items) != 0 || p.Truncated {
		t.Fatalf("past end metadata wrong: %+v %v", p, e)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_teams SET deleted_at=now() WHERE id='reviewowned'`); err != nil {
		t.Fatal(err)
	}
	p, e = s.ListTeamInventory(ctx, InventoryFilter{Limit: 10, Search: "%", Status: "deleted"}, nil)
	if e != nil || p.Total != 1 || p.Items[0].DeletedAt == nil {
		t.Fatalf("explicit deleted positive failed: %+v %v", p, e)
	}
	p, e = s.ListTeamInventory(ctx, InventoryFilter{Limit: 10, Search: "%", Status: "all"}, nil)
	if e != nil || p.Total != 0 {
		t.Fatalf("current-all resurrected deleted identity: %+v %v", p, e)
	}
}
