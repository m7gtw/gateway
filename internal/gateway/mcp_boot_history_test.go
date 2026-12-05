package gateway

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestMCPBootDiscoveryHistoryPostgres(t *testing.T) {
	s, cookie, csrf := scheduledFixture(t)
	var variant atomic.Int32
	countingUpstream(t, s, &variant)
	c := s.config.Load()
	c.MCPExecution.Servers[0].Tools = append(c.MCPExecution.Servers[0].Tools, config.MCPToolGrant{Name: "retired", AllowedTeamIDs: []string{"platform"}})
	check := func() {
		t.Helper()
		if got := adminWrite(s, "/api/admin/mcp/servers/internal/health", cookie, csrf, ""); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	// Flag off: checks record nothing and the routes do not exist.
	check()
	if got := adminGet(s, "/api/admin/mcp/boot-servers/internal/snapshots", cookie); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	c.Features["mcp_boot_discovery_history"] = true
	list := func() []store.MCPBootSnapshotSummary {
		t.Helper()
		got := adminGet(s, "/api/admin/mcp/boot-servers/internal/snapshots", cookie)
		var body struct {
			Data  []store.MCPBootSnapshotSummary `json:"data"`
			Trust string                         `json:"trust"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &body) != nil || body.Trust != "boot" {
			t.Fatal(got.Code, got.Body.String())
		}
		return body.Data
	}
	if len(list()) != 0 {
		t.Fatal("a check with the flag off was recorded")
	}
	check()
	check() // unchanged: not appended again
	snaps := list()
	if len(snaps) != 1 || snaps[0].Source != "test" || snaps[0].Tools != 2 || snaps[0].Unsupported != 1 || snaps[0].ParentID != nil || snaps[0].ProtocolVersion != "2025-11-25" {
		t.Fatalf("%+v", snaps)
	}
	// The schema changes; a scheduled check records it with its parent.
	variant.Store(1)
	on := true
	s.base.MCPExecution.Servers[0].ScheduledHealth = &on
	s.runMCPScheduledHealth(context.Background())
	snaps = list()
	if len(snaps) != 2 || snaps[0].Source != "scheduled" || snaps[0].ParentID == nil || *snaps[0].ParentID != snaps[1].ID {
		t.Fatalf("%+v", snaps)
	}
	diff := adminGet(s, "/api/admin/mcp/boot-servers/internal/snapshots/diff", cookie)
	var d struct {
		From          int64                     `json:"from"`
		To            int64                     `json:"to"`
		Changes       []store.MCPSnapshotChange `json:"changes"`
		Unchanged     int                       `json:"unchanged"`
		MissingGrants []string                  `json:"missing_grants"`
	}
	if diff.Code != 200 || json.Unmarshal(diff.Body.Bytes(), &d) != nil || d.From != snaps[1].ID || d.To != snaps[0].ID || len(d.Changes) != 1 || d.Changes[0].Name != "lookup" || d.Changes[0].Change != "schema_changed" || d.Unchanged != 2 || len(d.MissingGrants) != 1 || d.MissingGrants[0] != "retired" {
		t.Fatal(diff.Body.String())
	}
	// Descriptions are upstream text and are never kept, only their hash.
	raw := adminGet(s, "/api/admin/mcp/boot-servers/internal/snapshots/diff?from="+strconv.FormatInt(snaps[1].ID, 10)+"&to="+strconv.FormatInt(snaps[0].ID, 10), cookie)
	if raw.Code != 200 || strings.Contains(raw.Body.String(), "Untrusted tool description") {
		t.Fatal(raw.Body.String())
	}
	for _, path := range []string{"/api/admin/mcp/boot-servers/nope/snapshots", "/api/admin/mcp/boot-servers/internal/snapshots/diff?to=999999"} {
		if got := adminGet(s, path, cookie); got.Code != 404 {
			t.Fatal(path, got.Code)
		}
	}
	if got := adminGet(s, "/api/admin/mcp/boot-servers/internal/snapshots?limit=0", cookie); got.Code != 400 {
		t.Fatal("limit", got.Code)
	}
	// History is read-only: grants and trust are untouched.
	if len(s.base.MCPExecution.Servers[0].Tools) != 2 {
		t.Fatal("boot grants changed")
	}
}
