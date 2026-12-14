package store

import (
	"encoding/json"
	"testing"
	"time"
)

// The operator's views of the object store read through indexes. The
// counts read only the pages of other stores (two ranges of
// gateway_artifacts_storage_store_idx), never those of the store configured
// now, nearly all of them; the list reads one page of the pending objects
// in the order of gateway_artifact_pending_objects_created_idx, with no
// sort. With 50,000 pages and 20,000 pending objects, as the executor
// counts them (EXPLAIN ANALYZE).
func TestArtifactObjectViewsUseIndexesPostgres(t *testing.T) {
	s, ctx := artifactWorld(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_artifacts(id,owner_user_id,organization_id,team_id,title,format,visibility,storage_key,storage_store,content_sha256,size_bytes)
SELECT 'art_'||lpad(to_hex(n),24,'0'),'usr_dave','org_globex','t_globex','Page '||n,'html','private','gw/artifacts/p'||n,
 CASE WHEN n<=2 THEN 'store-0' WHEN n<=5 THEN 'store-b' WHEN n<=8 THEN NULL ELSE 'store-a' END,repeat('a',64),1 FROM generate_series(1,50000) n;
INSERT INTO gateway_artifact_pending_objects(storage_key,reason,store,created_at)
SELECT 'gw/artifacts/o'||n,'replace',CASE WHEN n%100=0 THEN 'store-b' ELSE 'store-a' END,now()-n*interval '1 second' FROM generate_series(1,20000) n;
ANALYZE`); err != nil {
		t.Fatal(err)
	}
	explain := func(query string, args ...any) map[string]any {
		t.Helper()
		var raw []byte
		if err := s.pool.QueryRow(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+query, args...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plans []struct {
			Plan map[string]any `json:"Plan"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
			t.Fatal(err, string(raw))
		}
		return plans[0].Plan
	}
	// The counts: the five pages of other stores, one on each side of the
	// store configured now.
	plan := explain(artifactObjectsPendingSQL("store-a"), "store-a")
	if rows := relationRowsRead(plan, "gateway_artifacts"); rows > 20 {
		t.Errorf("the counts read %.0f rows of gateway_artifacts:\n%v", rows, plan)
	}
	if counts, err := s.ArtifactObjectsPending(ctx, "store-a"); err != nil || counts.OtherStorePages != 5 || counts.Orphaned != 200 || counts.Pending != 19800 {
		t.Fatal("the counts:", counts, err)
	}
	// The list: one page from the cursor on, in the index's order.
	plan = explain(artifactObjectListSQL, time.Time{}, "", 200)
	if rows := relationRowsRead(plan, "gateway_artifact_pending_objects"); rows > 400 || planHas(plan, "Sort") || planHas(plan, "Incremental Sort") {
		t.Errorf("the list read %.0f rows of gateway_artifact_pending_objects, or sorted them:\n%v", rows, plan)
	}
	if listed, err := s.ArtifactObjectList(ctx, time.Time{}, "", 200); err != nil || len(listed) != 200 || listed[0].StorageKey != "gw/artifacts/o20000" {
		t.Fatal("the list:", len(listed), err)
	}
}

// relationRowsRead is the rows the plan's nodes on relation read, as the
// executor counts them: returned and removed by a filter, in every loop.
func relationRowsRead(node map[string]any, relation string) float64 {
	read := 0.0
	if node["Relation Name"] == relation {
		number := func(key string) float64 { v, _ := node[key].(float64); return v }
		read = (number("Actual Rows") + number("Rows Removed by Filter") + number("Rows Removed by Index Recheck")) * max(number("Actual Loops"), 1)
	}
	children, _ := node["Plans"].([]any)
	for _, child := range children {
		if c, ok := child.(map[string]any); ok {
			read += relationRowsRead(c, relation)
		}
	}
	return read
}

// planHas reports whether a node of the plan is of kind.
func planHas(node map[string]any, kind string) bool {
	if node["Node Type"] == kind {
		return true
	}
	children, _ := node["Plans"].([]any)
	for _, child := range children {
		if c, ok := child.(map[string]any); ok && planHas(c, kind) {
			return true
		}
	}
	return false
}
