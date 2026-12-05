package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
)

const analyticsViewDefinition = `{"schema":1,"filters":{"range":"24h"},"widgets":[{"title":"Requests","measure":"requests","group_by":"time","chart":"line"}]}`

func viewIDs(page AnalyticsViewPage) map[string]AnalyticsView {
	out := map[string]AnalyticsView{}
	for _, v := range page.Items {
		out[v.ID] = v
	}
	return out
}

// Ownership, single-team sharing, revoke and owner downgrade,
// compare-and-set, moderation delete, audit and per-owner capacity.
func TestAnalyticsViewsLifecyclePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES('av_team','Team','console'),('av_other','Other','console')`); e != nil {
		t.Fatal(e)
	}
	user := func(name, role string, teams ...string) string {
		digest := sha256.Sum256([]byte("synthetic-analytics-view-" + name))
		u, e := s.CreateConsoleUser(ctx, name, role, teams, digest[:], "test", "av-"+name)
		if e != nil {
			t.Fatal(e)
		}
		return u.ID
	}
	ownerID := user("owner", "user", "av_team")
	peerID := user("peer", "team_viewer", "av_team")
	otherID := user("outsider", "user", "av_other")
	viewerID := user("globalviewer", "viewer")
	adminID := user("admin", "admin")
	operatorID := user("operator", "operator")
	owner, peer, other, viewer, admin, operator := WithAuditActor(ctx, ownerID), WithAuditActor(ctx, peerID), WithAuditActor(ctx, otherID), WithAuditActor(ctx, viewerID), WithAuditActor(ctx, adminID), WithAuditActor(ctx, operatorID)
	def := json.RawMessage(analyticsViewDefinition)

	if _, e := s.CreateAnalyticsView(operator, AnalyticsViewInput{Name: "x", Definition: def}, "av-op"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("operator saved a view", e)
	}
	if _, e := s.CreateAnalyticsView(owner, AnalyticsViewInput{Name: "x", Team: "av_other", Definition: def}, "av-foreign"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("shared to a foreign team", e)
	}
	if _, e := s.CreateAnalyticsView(admin, AnalyticsViewInput{Name: "x", Team: "missing", Definition: def}, "av-missing"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("shared to a missing team", e)
	}
	private, e := s.CreateAnalyticsView(owner, AnalyticsViewInput{Name: "Private", Definition: def}, "av-private")
	if e != nil || private.Version != 1 || !private.Own || !private.CanEdit || private.Team != nil || private.ShareEffective {
		t.Fatal("private create", e, private)
	}
	shared, e := s.CreateAnalyticsView(owner, AnalyticsViewInput{Name: "Shared", Team: "av_team", Definition: def}, "av-shared")
	if e != nil || shared.Team == nil || *shared.Team != "av_team" || !shared.ShareEffective {
		t.Fatal("shared create", e, shared)
	}
	// Visibility: owner sees both; a team member and global readers see the
	// share only; another team sees nothing.
	for name, c := range map[string]context.Context{"owner": owner, "peer": peer, "outsider": other, "viewer": viewer, "admin": admin} {
		page, e := s.AnalyticsViews(c)
		if e != nil {
			t.Fatal(name, e)
		}
		ids := viewIDs(page)
		_, hasPrivate := ids[private.ID]
		got, hasShared := ids[shared.ID]
		wantPrivate, wantShared := name == "owner", name != "outsider"
		if hasPrivate != wantPrivate || hasShared != wantShared {
			t.Fatal("visibility", name, hasPrivate, hasShared)
		}
		if hasShared && name != "owner" && (got.Own || got.CanEdit || got.CanDelete != (name == "admin")) {
			t.Fatal("foreign rights", name, got)
		}
	}
	if _, e := s.AnalyticsView(other, shared.ID); !errors.Is(e, ErrAnalyticsViewNotFound) {
		t.Fatal("outsider read", e)
	}
	if _, e := s.AnalyticsView(peer, private.ID); !errors.Is(e, ErrAnalyticsViewNotFound) {
		t.Fatal("peer read private", e)
	}
	// Only the owner edits; an unreadable view is not found, a readable one
	// is forbidden; a stale version conflicts.
	if _, e := s.UpdateAnalyticsView(peer, shared.ID, 1, AnalyticsViewInput{Name: "Hijack", Team: "av_team", Definition: def}, "av-peer-edit"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("peer edit", e)
	}
	if _, e := s.UpdateAnalyticsView(other, private.ID, 1, AnalyticsViewInput{Name: "Hijack", Definition: def}, "av-other-edit"); !errors.Is(e, ErrAnalyticsViewNotFound) {
		t.Fatal("outsider edit", e)
	}
	if _, e := s.UpdateAnalyticsView(owner, shared.ID, 7, AnalyticsViewInput{Name: "Stale", Team: "av_team", Definition: def}, "av-stale"); !errors.Is(e, ErrConflict) {
		t.Fatal("stale edit", e)
	}
	// Revoke: back to private hides it from the team at once.
	revoked, e := s.UpdateAnalyticsView(owner, shared.ID, 1, AnalyticsViewInput{Name: "Shared", Definition: def}, "av-revoke")
	if e != nil || revoked.Version != 2 || revoked.Team != nil {
		t.Fatal("revoke", e, revoked)
	}
	if _, e := s.AnalyticsView(peer, shared.ID); !errors.Is(e, ErrAnalyticsViewNotFound) {
		t.Fatal("revoked share still visible", e)
	}
	reshared, e := s.UpdateAnalyticsView(owner, shared.ID, 2, AnalyticsViewInput{Name: "Shared", Team: "av_team", Definition: def}, "av-reshare")
	if e != nil || reshared.Version != 3 || !reshared.ShareEffective {
		t.Fatal("reshare", e, reshared)
	}
	// A team plan ceiling narrows a scoped reader's and writer's teams.
	if _, e := s.AnalyticsView(WithAnalyticsViewTeamCeiling(peer, []string{"av_other"}), shared.ID); !errors.Is(e, ErrAnalyticsViewNotFound) {
		t.Fatal("share visible outside the plan ceiling", e)
	}
	if _, e := s.CreateAnalyticsView(WithAnalyticsViewTeamCeiling(owner, nil), AnalyticsViewInput{Name: "x", Team: "av_team", Definition: def}, "av-ceiling"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("shared outside the plan ceiling", e)
	}
	// The shared viewer token reads but never writes.
	if _, e := s.CreateAnalyticsView(WithAuditActor(ctx, "bootstrap_viewer"), AnalyticsViewInput{Name: "x", Definition: def}, "av-bv"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("bootstrap viewer saved a view", e)
	}
	if page, e := s.AnalyticsViews(WithAuditActor(ctx, "bootstrap_viewer")); e != nil || viewIDs(page)[shared.ID].ID == "" {
		t.Fatal("bootstrap viewer cannot read shares", e)
	}
	// Downgrade: the owner leaves the team; the share stops being effective
	// for the team and the owner sees why.
	ownerUser, e := s.GetActiveConsoleUser(ctx, ownerID)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.UpdateConsoleUser(ctx, ownerID, "owner", "user", []string{"av_other"}, ownerUser.Version, "test", "av-downgrade"); e != nil {
		t.Fatal(e)
	}
	if _, e := s.AnalyticsView(peer, shared.ID); !errors.Is(e, ErrAnalyticsViewNotFound) {
		t.Fatal("share survived owner downgrade", e)
	}
	if page, e := s.AnalyticsViews(viewer); e != nil || viewIDs(page)[shared.ID].ID != "" {
		t.Fatal("global reader sees ineffective share", e)
	}
	mine, e := s.AnalyticsView(owner, shared.ID)
	if e != nil || mine.ShareEffective || mine.Team == nil {
		t.Fatal("owner view after downgrade", e, mine)
	}
	// A save cannot re-share to a team the owner left.
	if _, e := s.UpdateAnalyticsView(owner, shared.ID, 3, AnalyticsViewInput{Name: "Shared", Team: "av_team", Definition: def}, "av-reshare-left"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("re-shared to a left team", e)
	}
	// Moderation: a global admin may delete a readable share; a viewer may not.
	adminShare, e := s.CreateAnalyticsView(admin, AnalyticsViewInput{Name: "Admin share", Team: "av_team", Definition: def}, "av-admin-share")
	if e != nil || !adminShare.ShareEffective {
		t.Fatal("admin share", e)
	}
	if e := s.DeleteAnalyticsView(viewer, adminShare.ID, 1, "av-viewer-delete"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("viewer deleted", e)
	}
	if e := s.DeleteAnalyticsView(peer, adminShare.ID, 1, "av-peer-delete"); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("peer deleted", e)
	}
	if e := s.DeleteAnalyticsView(admin, private.ID, 1, "av-admin-private"); !errors.Is(e, ErrAnalyticsViewNotFound) {
		t.Fatal("admin deleted an unreadable private view", e)
	}
	if e := s.DeleteAnalyticsView(owner, private.ID, 9, "av-owner-stale"); !errors.Is(e, ErrConflict) {
		t.Fatal("stale delete", e)
	}
	if e := s.DeleteAnalyticsView(owner, private.ID, 1, "av-owner-delete"); e != nil {
		t.Fatal("owner delete", e)
	}
	if e := s.DeleteAnalyticsView(admin, adminShare.ID, 1, "av-admin-delete"); e != nil {
		t.Fatal("admin delete", e)
	}
	// Every mutation is audited with its version.
	rows, e := s.pool.Query(ctx, `SELECT action,version FROM gateway_control_audit WHERE target_id LIKE 'analytics_view:%' ORDER BY id`)
	if e != nil {
		t.Fatal(e)
	}
	audit := []string{}
	for rows.Next() {
		var action string
		var version int64
		if e = rows.Scan(&action, &version); e != nil {
			t.Fatal(e)
		}
		audit = append(audit, fmt.Sprintf("%s@%d", action, version))
	}
	rows.Close()
	want := fmt.Sprint([]string{"analytics_view.create@1", "analytics_view.create@1", "analytics_view.update@2", "analytics_view.update@3", "analytics_view.create@1", "analytics_view.delete@1", "analytics_view.delete@1"})
	if fmt.Sprint(audit) != want {
		t.Fatal("audit", audit)
	}
	// Team deletion clears the share target and the share.
	if _, e := s.pool.Exec(ctx, `DELETE FROM gateway_teams WHERE id='av_team'`); e == nil {
		if v, e := s.AnalyticsView(owner, shared.ID); e != nil || v.Team != nil {
			t.Fatal("team removal", e, v)
		}
	}
}

func TestAnalyticsViewsCapacityPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	digest := sha256.Sum256([]byte("synthetic-analytics-view-capacity"))
	u, e := s.CreateConsoleUser(ctx, "capacity", "viewer", nil, digest[:], "test", "av-cap")
	if e != nil {
		t.Fatal(e)
	}
	owner := WithAuditActor(ctx, u.ID)
	def := json.RawMessage(analyticsViewDefinition)
	// Concurrent creates past the bound: exactly the bound succeeds.
	var wg sync.WaitGroup
	var mu sync.Mutex
	created, refused := 0, 0
	for i := 0; i < MaxAnalyticsViewsPerOwner+10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, e := s.CreateAnalyticsView(owner, AnalyticsViewInput{Name: fmt.Sprintf("v%d", i), Definition: def}, fmt.Sprintf("av-cap-%d", i))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case e == nil:
				created++
			case errors.Is(e, ErrAnalyticsViewCapacity):
				refused++
			default:
				t.Error(e)
			}
		}(i)
	}
	wg.Wait()
	page, e := s.AnalyticsViews(owner)
	if created != MaxAnalyticsViewsPerOwner || refused != 10 || e != nil || page.OwnCount != MaxAnalyticsViewsPerOwner || len(page.Items) != MaxAnalyticsViewsPerOwner {
		t.Fatal("capacity", created, refused, e, page.OwnCount)
	}
	// The bootstrap viewer is its own owner and starts empty.
	bootstrap := WithAuditActor(ctx, "bootstrap_viewer")
	if page, e := s.AnalyticsViews(bootstrap); e != nil || page.OwnCount != 0 {
		t.Fatal("bootstrap viewer", e, page.OwnCount)
	}
}
