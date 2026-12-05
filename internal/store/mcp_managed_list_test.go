package store

import (
	"context"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type queryCounter struct{ n atomic.Int64 }

func (q *queryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	q.n.Add(1)
	return ctx
}
func (*queryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Listing managed MCP servers ran two more queries per server (N+1).
// The list is one statement and returns what GetMCPManaged returns.
func TestListMCPManagedSingleQueryMatchesDetail(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	// Empty list: still a JSON array, still one query.
	if got, err := s.ListMCPManaged(ctx); err != nil || got == nil || len(got) != 0 {
		t.Fatal("empty list", got, err)
	}
	for i := range 6 {
		id := fmt.Sprintf("srv-%d", i)
		if _, err := s.CreateMCPManaged(ctx, MCPManagedServer{ID: id, Name: id, EndpointURL: "https://mcp.example.test/" + id, Auth: "none", Source: "console", SubmittedBy: "admin"}, "req"); err != nil {
			t.Fatal(err)
		}
		// Server 0 has nothing; the others get snapshots, and odd ones approvals.
		for n := range i % 3 {
			if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_mcp_tool_snapshots(server_id,tools) VALUES($1,$2)`, id, fmt.Sprintf(`[{"name":"tool-%d","schema_sha256":"%064d"}]`, n, n)); err != nil {
				t.Fatal(err)
			}
		}
		if i%2 == 1 {
			for _, tool := range []string{"zeta", "alpha"} {
				if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_mcp_tool_approvals(server_id,tool_name,schema_sha256,allowed_team_ids) VALUES($1,$2,'abc',$3)`, id, tool, []string{"team-a", "team-b"}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_mcp_tool_approvals(server_id,tool_name,schema_sha256,allowed_team_ids) VALUES($1,'empty','abc','{}')`, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	counter := &queryCounter{}
	cfg := s.pool.Config()
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	counted := &Store{pool: pool}
	defer counted.Close()
	list, err := counted.ListMCPManaged(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := counter.n.Load(); n != 1 {
		t.Fatalf("listing %d servers ran %d queries, want 1", len(list), n)
	}
	if len(list) != 6 {
		t.Fatalf("listed %d servers", len(list))
	}
	for i, got := range list {
		if want := fmt.Sprintf("srv-%d", i); got.ID != want {
			t.Fatalf("order: %s at %d", got.ID, i)
		}
		want, err := s.GetMCPManaged(ctx, got.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("list and detail differ for %s:\n%#v\n%#v", got.ID, got, want)
		}
	}
	if list[0].LatestSnapshot != nil || len(list[0].Approvals) != 0 || list[0].Approvals == nil {
		t.Fatal("server without details", list[0])
	}
	if list[1].Approvals[0].Name != "alpha" || list[1].LatestSnapshot == nil || list[1].LatestSnapshot.Tools[0].Name != "tool-0" {
		t.Fatal("details of srv-1", list[1])
	}
	if list[2].LatestSnapshot == nil || list[2].LatestSnapshot.Tools[0].Name != "tool-1" {
		t.Fatal("latest snapshot of srv-2", list[2].LatestSnapshot)
	}
}
