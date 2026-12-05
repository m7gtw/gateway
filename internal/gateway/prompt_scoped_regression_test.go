package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

type promptScopedReviewFixture struct {
	s   *Server
	db  *store.Store
	url string
}

func newPromptScopedReviewFixture(t *testing.T) promptScopedReviewFixture {
	t.Helper()
	db, url := isolatedPostgresStore(t)
	s, _ := adminFixture(t)
	for _, flag := range []string{"console_users", "team_scoped_console", "team_admin_console", "granular_rbac", "prompt_registry", "prompt_management", "prompt_render", "prompt_scoped_read"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = true })
	}
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), []config.Key{{Team: "platform"}, {Team: "foreign"}, {Team: "inactive"}}); err != nil {
		t.Fatal(err)
	}
	return promptScopedReviewFixture{s, db, url}
}
func (f promptScopedReviewFixture) user(t *testing.T, role string, teams ...string) (store.ConsoleUser, string) {
	t.Helper()
	digest := sha256.Sum256([]byte(role + strings.Join(teams, ",") + corekit.RandomHex(5)))
	u, err := f.db.CreateConsoleUser(context.Background(), "Synthetic prompt reader", role, teams, digest[:], "test", "review-user")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.s.signSession(fmt.Sprintf("%d.%s.review-csrf", time.Now().Add(time.Hour).Unix(), u.ID), f.s.config.Load())
	return u, adminCookie + "=" + cookie
}
func (f promptScopedReviewFixture) save(t *testing.T, id, team string) config.PromptDefinition {
	t.Helper()
	p := managedPrompt()
	p.ID = id
	p.Team = team
	p.Name = "Name " + id
	p.Messages[0].Content = "PRIVATE_REVIEW_" + id + " {{name}}"
	if _, err := f.db.SavePrompt(context.Background(), p, 0, store.PromptBase{}, "private-review-audit-"+id); err != nil {
		t.Fatal(err)
	}
	return p
}
func reviewPromptStatus(t *testing.T, r *httptest.ResponseRecorder, want int) {
	t.Helper()
	if r.Code != want {
		t.Fatalf("status=%d want=%d body=%s", r.Code, want, r.Body.String())
	}
	if !strings.Contains(r.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("missing no-store: %q", r.Header().Get("Cache-Control"))
	}
}
func TestPromptScopedReviewRolesFourGETsAndNoRenderWithPostgres(t *testing.T) {
	f := newPromptScopedReviewFixture(t)
	f.save(t, "own", "platform")
	f.save(t, "foreign", "foreign")
	reads := []string{"", "/own", "/own/versions", "/own/versions/1"}
	foreign := []string{"/foreign", "/foreign/versions", "/foreign/versions/1"}
	for _, role := range []string{"user", "team_viewer", "team_admin"} {
		t.Run(role, func(t *testing.T) {
			_, cookie := f.user(t, role, "platform")
			for _, path := range reads {
				got := adminGet(f.s, "/api/v1/admin/prompts"+path, cookie)
				reviewPromptStatus(t, got, 200)
				if strings.Contains(got.Body.String(), "Name foreign") || strings.Contains(got.Body.String(), "PRIVATE_REVIEW_foreign") {
					t.Fatal("foreign prompt leaked")
				}
				if path == "/own/versions" || path == "/own/versions/1" {
					for _, field := range []string{`"actor"`, `"request_id"`, "private-review-audit"} {
						if strings.Contains(got.Body.String(), field) {
							t.Fatalf("scoped revision exposed administrative metadata %s", field)
						}
					}
				}
			}
			for _, path := range foreign {
				got := adminGet(f.s, "/api/v1/admin/prompts"+path, cookie)
				reviewPromptStatus(t, got, 404)
				for _, marker := range []string{"PRIVATE_REVIEW", "private-review-audit", "content_hash", "Name foreign"} {
					if strings.Contains(got.Body.String(), marker) {
						t.Fatalf("denial leaks %s", marker)
					}
				}
			}
			for _, mutation := range []struct{ method, path string }{{"PUT", "/own"}, {"DELETE", "/own"}, {"POST", "/own/publish"}, {"POST", "/own/render"}} {
				got := adminProviderRequest(f.s, mutation.method, "/api/v1/admin/prompts"+mutation.path, cookie, "review-csrf", `{"version":1,"revision":1,"variables":{"name":"private-runtime"}}`)
				// user and team_admin may author their team's
				// drafts once prompt_scoped_write is on; with it off (as here)
				// their writes are refused as disabled. Render stays global-only
				// and team_viewer never writes.
				want, code := 403, "role_forbidden"
				if (role == "user" || role == "team_admin") && mutation.path != "/own/render" {
					want, code = 404, "feature_disabled"
				}
				if got.Code != want || !strings.Contains(got.Body.String(), `"code":"`+code+`"`) {
					t.Fatalf("%s %s=%d %s", mutation.method, mutation.path, got.Code, got.Body.String())
				}
			}
		})
	}
	for _, role := range []string{"viewer", "operator"} {
		_, cookie := f.user(t, role)
		for _, path := range reads {
			if got := adminGet(f.s, "/api/v1/admin/prompts"+path, cookie); got.Code != 403 {
				t.Fatalf("%s read %s=%d", role, path, got.Code)
			}
		}
	}
	_, cookie := f.user(t, "user", "platform")
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["prompt_scoped_read"] = false })
	for _, path := range reads {
		if got := adminGet(f.s, "/api/v1/admin/prompts"+path, cookie); got.Code == 200 {
			t.Fatal("scoped flag off still reads")
		}
	}
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["prompt_scoped_read"] = true })
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["prompt_registry"] = false })
	if got := adminGet(f.s, "/api/v1/admin/prompts/own", cookie); got.Code == 200 {
		t.Fatal("registry flag off still reads")
	}
}

func TestPromptScopedReviewMergePaginationAndOwnerChangesWithPostgres(t *testing.T) {
	f := newPromptScopedReviewFixture(t)
	// Foreign IDs sort before every own ID and would consume the first page if
	// authorization happened after LIMIT or after the YAML/PostgreSQL merge.
	for i := 0; i < 55; i++ {
		f.save(t, fmt.Sprintf("a-foreign-%03d", i), "foreign")
	}
	for i := 0; i < 51; i++ {
		id := fmt.Sprintf("z-own-%03d", i)
		if i%2 == 0 {
			f.save(t, id, "platform")
		} else {
			p := managedPrompt()
			p.ID = id
			p.Name = "Name " + id
			editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Prompts = append(f.s.config.Load().Prompts, p) })
		}
	}
	_, cookie := f.user(t, "user", "platform")
	for _, page := range []struct {
		offset, count int
		more          bool
	}{{0, 50, true}, {50, 1, false}, {51, 0, false}} {
		got := adminGet(f.s, fmt.Sprintf("/api/v1/admin/prompts?offset=%d", page.offset), cookie)
		reviewPromptStatus(t, got, 200)
		var body struct {
			Items      []store.PromptState `json:"items"`
			HasMore    bool                `json:"has_more"`
			NextOffset int                 `json:"next_offset"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Items) != page.count || body.HasMore != page.more {
			t.Fatalf("page %+v: %s", page, got.Body.String())
		}
		for _, p := range body.Items {
			if p.Team != "platform" || !strings.HasPrefix(p.ID, "z-own-") {
				t.Fatalf("foreign entry=%+v", p)
			}
		}
	}
	// A current YAML owner must not grant access to old persisted content or
	// expose that new owner's declaration to the old owner through the merge:
	// the declaration is the new owner's own bare prompt, and the old owner's
	// stored prompt, made on the old base, stays hidden.
	p := managedPrompt()
	p.ID = "moved-owner"
	p.Name = "PRIVATE_NEW_OWNER_NAME"
	fp, _ := config.PromptFingerprint(p)
	base := store.PromptBase{Definition: &p, Fingerprint: fp, Declared: []store.PromptRef{{Team: p.Team, ID: p.ID}}}
	if _, err := f.db.PublishPrompt(context.Background(), p.ID, "", 0, 0, base, "old-owner-publication"); err != nil {
		t.Fatal(err)
	}
	p.Team = "foreign"
	p.Messages[0].Content = "PRIVATE_NEW_OWNER_CONTENT {{name}}"
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Prompts = append(f.s.config.Load().Prompts, p) })
	_, foreignCookie := f.user(t, "team_viewer", "foreign")
	for _, suffix := range []string{"/moved-owner", "/moved-owner/versions", "/moved-owner/versions/1"} {
		reviewPromptStatus(t, adminGet(f.s, "/api/v1/admin/prompts"+suffix, cookie), 404)
	}
	got := adminGet(f.s, "/api/v1/admin/prompts", cookie)
	reviewPromptStatus(t, got, 200)
	if strings.Contains(got.Body.String(), "moved-owner") || strings.Contains(got.Body.String(), "PRIVATE_NEW_OWNER") {
		t.Fatal("owner collision visible in inventory")
	}
	for _, suffix := range []string{"/moved-owner", "/moved-owner/versions"} {
		got := adminGet(f.s, "/api/v1/admin/prompts"+suffix, foreignCookie)
		reviewPromptStatus(t, got, 200)
		if !strings.Contains(got.Body.String(), "moved-owner") || strings.Contains(got.Body.String(), "PRIVATE_TEMPLATE_MARKER") || strings.Contains(got.Body.String(), `"team":"platform"`) {
			t.Fatal("the new owner reads more than its own declaration", suffix, got.Body.String())
		}
	}
	reviewPromptStatus(t, adminGet(f.s, "/api/v1/admin/prompts/moved-owner/versions/1", foreignCookie), 404)
}

func TestPromptScopedReviewMembershipDowngradeAndInactiveRecordsWithPostgres(t *testing.T) {
	f := newPromptScopedReviewFixture(t)
	f.save(t, "own", "platform")
	f.save(t, "foreign", "foreign")
	f.save(t, "inactive-owner", "inactive")
	f.save(t, "disabled", "platform")
	f.save(t, "deleted", "platform")
	conn, err := pgx.Connect(context.Background(), f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err = conn.Exec(context.Background(), `UPDATE gateway_prompt_states SET disabled=true WHERE id='disabled'; UPDATE gateway_prompt_states SET deleted=true WHERE id='deleted'; UPDATE gateway_teams SET deleted_at=now() WHERE id='inactive'`); err != nil {
		t.Fatal(err)
	}
	u, cookie := f.user(t, "team_admin", "platform")
	for _, id := range []string{"disabled", "deleted", "inactive-owner", "absent"} {
		for _, suffix := range []string{"", "/versions", "/versions/1"} {
			reviewPromptStatus(t, adminGet(f.s, "/api/v1/admin/prompts/"+id+suffix, cookie), 404)
		}
	}
	// The same already-issued cookie follows current membership and role rather
	// than retaining the grants present when it was signed.
	u, err = f.db.UpdateConsoleUser(context.Background(), u.ID, u.Name, "user", []string{"foreign"}, u.Version, "test", "move-membership")
	if err != nil {
		t.Fatal(err)
	}
	reviewPromptStatus(t, adminGet(f.s, "/api/v1/admin/prompts/own", cookie), 404)
	reviewPromptStatus(t, adminGet(f.s, "/api/v1/admin/prompts/foreign", cookie), 200)
	u, err = f.db.UpdateConsoleUser(context.Background(), u.ID, u.Name, "viewer", nil, u.Version, "test", "downgrade-global-reader")
	if err != nil {
		t.Fatal(err)
	}
	if got := adminGet(f.s, "/api/v1/admin/prompts/foreign", cookie); got.Code != 403 {
		t.Fatalf("downgraded read=%d %s", got.Code, got.Body.String())
	}
	if err = f.db.DisableConsoleUser(context.Background(), u.ID, "test", "disable-reader"); err != nil {
		t.Fatal(err)
	}
	if got := adminGet(f.s, "/api/v1/admin/prompts/foreign", cookie); got.Code != 401 {
		t.Fatalf("disabled read=%d", got.Code)
	}
}

// requireSession deliberately keeps a stable request snapshot. Prompt content
// reads must still revalidate the named actor inside the storage transaction;
// otherwise a downgrade after the first check would preserve access to content.
func TestPromptScopedReviewRechecksAlreadyAuthorizedRequestWithPostgres(t *testing.T) {
	for _, change := range []string{"role", "membership", "disable", "new-membership"} {
		t.Run(change, func(t *testing.T) {
			f := newPromptScopedReviewFixture(t)
			f.save(t, "own", "platform")
			f.save(t, "foreign", "foreign")
			u, cookie := f.user(t, "user", "platform")
			id := "own"
			if change == "new-membership" {
				id = "foreign"
			}
			r := httptest.NewRequest("GET", "http://localhost/api/v1/admin/prompts/"+id+"/versions/1", nil)
			r.Header.Set("Cookie", cookie)
			r.Pattern = "GET /api/admin/prompts/{id}/versions/{revision}"
			r.SetPathValue("id", id)
			r.SetPathValue("revision", "1")
			if !f.s.requireSession(httptest.NewRecorder(), r, false) {
				t.Fatal("preflight failed")
			}
			conn, err := pgx.Connect(context.Background(), f.url)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			tx, err := conn.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err = tx.Exec(context.Background(), `SELECT id FROM gateway_console_users WHERE id=$1 FOR UPDATE`, u.ID); err != nil {
				t.Fatal(err)
			}
			switch change {
			case "role":
				_, err = tx.Exec(context.Background(), `UPDATE gateway_console_users SET role='operator',version=version+1 WHERE id=$1`, u.ID)
			case "disable":
				_, err = tx.Exec(context.Background(), `UPDATE gateway_console_users SET disabled_at=now(),version=version+1 WHERE id=$1`, u.ID)
			case "membership", "new-membership":
				_, err = tx.Exec(context.Background(), `DELETE FROM gateway_console_user_teams WHERE user_id=$1`, u.ID)
				if err == nil {
					_, err = tx.Exec(context.Background(), `INSERT INTO gateway_console_user_teams(user_id,team_id) VALUES($1,'foreign')`, u.ID)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { w := httptest.NewRecorder(); f.s.promptsVersion(w, r); done <- w }()
			if err = tx.Commit(context.Background()); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-done:
				if got.Code != 403 && got.Code != 404 && got.Code != 401 {
					t.Fatalf("change=%s stale authorization returned %d %s", change, got.Code, got.Body.String())
				}
				if strings.Contains(got.Body.String(), "PRIVATE_REVIEW") || strings.Contains(got.Body.String(), "content_hash") {
					t.Fatal("stale request leaked prompt content")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("prompt read blocked after committed user change")
			}
		})
	}
}

func TestPromptScopedReviewChangedYAMLFingerprintFencesHistoryWithPostgres(t *testing.T) {
	f := newPromptScopedReviewFixture(t)
	p := managedPrompt()
	p.ID = "yaml-reviewed"
	p.Name = "Reviewed YAML"
	fp, err := config.PromptFingerprint(p)
	if err != nil {
		t.Fatal(err)
	}
	base := store.PromptBase{Definition: &p, Fingerprint: fp, Declared: []store.PromptRef{{Team: p.Team, ID: p.ID}}}
	if _, err = f.db.PublishPrompt(context.Background(), p.ID, "", 0, 0, base, "yaml-reviewed"); err != nil {
		t.Fatal(err)
	}
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Prompts = config.ClonePrompts([]config.PromptDefinition{p}) })
	_, cookie := f.user(t, "team_viewer", "platform")
	paths := []string{"/yaml-reviewed", "/yaml-reviewed/versions", "/yaml-reviewed/versions/1"}
	for _, suffix := range paths {
		reviewPromptStatus(t, adminGet(f.s, "/api/v1/admin/prompts"+suffix, cookie), 200)
	}
	changed := config.ClonePrompts([]config.PromptDefinition{p})[0]
	changed.Messages[0].Content = "PRIVATE_UNREVIEWED_YAML {{name}}"
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Prompts = []config.PromptDefinition{changed} })
	for _, suffix := range paths {
		reviewPromptStatus(t, adminGet(f.s, "/api/v1/admin/prompts"+suffix, cookie), 404)
	}
	got := adminGet(f.s, "/api/v1/admin/prompts", cookie)
	reviewPromptStatus(t, got, 200)
	if strings.Contains(got.Body.String(), p.ID) || strings.Contains(got.Body.String(), "base_changed") {
		t.Fatal("unreviewed YAML state leaked scoped")
	}
	// Restoring the reviewed definition restores visibility without changing or
	// deleting its immutable historical revision.
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Prompts = []config.PromptDefinition{p} })
	reviewPromptStatus(t, adminGet(f.s, "/api/v1/admin/prompts/yaml-reviewed/versions/1", cookie), 200)
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Prompts = nil })
	for _, suffix := range paths {
		reviewPromptStatus(t, adminGet(f.s, "/api/v1/admin/prompts"+suffix, cookie), 404)
	}
}

func TestPromptScopedReviewStoreNoImplicitActorAndConcurrentOwnerDeleteWithPostgres(t *testing.T) {
	f := newPromptScopedReviewFixture(t)
	f.save(t, "own", "platform")
	ctx := context.Background()
	for _, actor := range []string{"", "bootstrap_admin", "missing-reader"} {
		callCtx := ctx
		if actor != "" {
			callCtx = store.WithAuditActor(ctx, actor)
		}
		if _, err := f.db.ScopedPromptInventory(callCtx, []string{"platform"}, nil, nil); err == nil {
			t.Fatalf("actor %q acquired inventory", actor)
		}
		if _, _, err := f.db.ScopedPromptDetail(callCtx, "own", "", 1, []string{"platform"}, nil, nil); err == nil {
			t.Fatalf("actor %q acquired detail", actor)
		}
		if _, _, err := f.db.ScopedPromptVersions(callCtx, "own", "", []string{"platform"}, nil, nil); err == nil {
			t.Fatalf("actor %q acquired history", actor)
		}
	}
	team, err := f.db.CreateTeam(ctx, "Synthetic deletable prompt owner", "review-owner-create")
	if err != nil {
		t.Fatal(err)
	}
	f.save(t, "console-owned", team.ID)
	u, _ := f.user(t, "user", "platform", team.ID)
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Hold the reader's first lock. The public team deletion can commit while
	// that read is queued, without taking user locks in the opposite order.
	if _, err = tx.Exec(ctx, `SELECT id FROM gateway_console_users WHERE id=$1 FOR UPDATE`, u.ID); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, _, e := f.db.ScopedPromptDetail(store.WithAuditActor(ctx, u.ID), "console-owned", "", 1, []string{team.ID}, nil, nil)
		done <- e
	}()
	deleteCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err = f.db.DeleteTeam(deleteCtx, team.ID, "review-owner-delete"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if err == nil {
			t.Fatal("concurrent owner deletion exposed content")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("owner deletion and read deadlocked")
	}
}

func TestPromptScopedReviewStorageFailureAfterSessionSnapshotFailsClosedWithPostgres(t *testing.T) {
	f := newPromptScopedReviewFixture(t)
	f.save(t, "own", "platform")
	_, cookie := f.user(t, "user", "platform")
	// Capture authorization while PostgreSQL is healthy, then make only the
	// subsequent content lookup unavailable. It must not reuse a content cache.
	r := httptest.NewRequest("GET", "http://localhost/api/v1/admin/prompts/own/versions/1", nil)
	r.Header.Set("Cookie", cookie)
	r.Pattern = "GET /api/admin/prompts/{id}/versions/{revision}"
	r.SetPathValue("id", "own")
	r.SetPathValue("revision", "1")
	if !f.s.requireSession(httptest.NewRecorder(), r, false) {
		t.Fatal("preflight failed")
	}
	f.db.Close()
	w := httptest.NewRecorder()
	f.s.promptsVersion(w, r)
	reviewPromptStatus(t, w, 503)
	if strings.Contains(w.Body.String(), "PRIVATE_REVIEW") || strings.Contains(w.Body.String(), "content_hash") {
		t.Fatal("storage failure leaked prior content")
	}
}
