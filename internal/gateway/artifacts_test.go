package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/internal/testwait"
)

// artWorld is mgmtFixture's two organizations with the people artifacts
// need: members of one Acme team (alice, bob), of a second Acme team
// (carol), of Globex (dave), Acme's organization admin, a team viewer and
// the global administrator, each with a key that holds mcp:artifacts.
type artWorld struct {
	*mgmtWorld
	acmeTeam2         string
	art, artIDs       map[string]string
	artUsers, artName map[string]string
}

const artShellPolicy = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; media-src data: blob:; base-uri 'none'; form-action 'none'; frame-src 'none'; frame-ancestors 'none'; sandbox allow-scripts"

func artFixture(t *testing.T) *artWorld {
	t.Helper()
	m := mgmtFixture(t)
	a := &artWorld{mgmtWorld: m, art: map[string]string{}, artIDs: map[string]string{}, artUsers: map[string]string{}, artName: map[string]string{}}
	request := func(method, path, body string) []byte {
		got := adminProviderRequest(m.s, method, path, m.admin, m.csrf, body)
		if got.Code != 201 && got.Code != 200 {
			t.Fatal(method, path, got.Code, got.Body.String())
		}
		return got.Body.Bytes()
	}
	var tm store.Team
	json.Unmarshal(request("POST", "/api/admin/teams", `{"name":"Acme research","organization_id":"`+m.acme+`"}`), &tm)
	a.acmeTeam2 = tm.ID
	user := func(label, body string) {
		var v struct {
			User   struct{ ID string } `json:"user"`
			Secret string              `json:"secret"`
		}
		json.Unmarshal(request("POST", "/api/admin/users", body), &v)
		login := adminProviderRequest(m.s, "POST", "/api/admin/login", "", "", `{"token":"`+v.Secret+`"}`)
		if login.Code != 200 {
			t.Fatal("login", label, login.Code, login.Body.String())
		}
		m.users[label], m.cookies[label] = v.User.ID, login.Result().Cookies()[0].String()
	}
	member := func(label, team, org string) {
		a.artName[label] = label + "@" + strings.ToLower(org[:3]) + ".test"
		user(label, `{"name":"`+a.artName[label]+`","role":"user","team_ids":["`+team+`"],"organization_id":"`+org+`"}`)
	}
	member("alice", m.acmeTeam, m.acme)
	member("bob", m.acmeTeam, m.acme)
	member("carol", a.acmeTeam2, m.acme)
	member("dave", m.globexTeam, m.globex)
	user("acme_org", `{"name":"Acme org admin","role":"org_admin","organization_id":"`+m.acme+`"}`)
	key := func(label, team, owner, scopes string) {
		var k struct {
			Key    struct{ ID string } `json:"key"`
			Secret string              `json:"secret"`
		}
		body := `{"alias":"art-` + label + `","kind":"service_account","principal":"agent-` + label + `","team":"` + team + `","allowed_models":["public"],"scopes":` + scopes
		if owner != "" {
			body += `,"owner":{"kind":"user","id":"` + owner + `"}`
		}
		json.Unmarshal(request("POST", "/api/admin/keys", body+`}`), &k)
		if k.Secret == "" {
			t.Fatal("key", label)
		}
		a.art[label], a.artIDs[label] = k.Secret, k.Key.ID
	}
	const scoped = `["mcp:read","mcp:execute","mcp:artifacts"]`
	for _, label := range []string{"alice", "bob", "acme_viewer", "admin", "acme_org"} {
		key(label, m.acmeTeam, m.users[label], scoped)
	}
	key("carol", a.acmeTeam2, m.users["carol"], scoped)
	key("dave", m.globexTeam, m.users["dave"], scoped)
	key("alice_plain", m.acmeTeam, m.users["alice"], `["mcp:read","mcp:execute"]`)
	key("unowned", m.acmeTeam, "", scoped)
	return a
}

// on turns artifacts on, with change applied to the configuration.
func (a *artWorld) on(t *testing.T, change func(*config.Config)) {
	t.Helper()
	editLiveConfig(a.s, func(c *config.Config) {
		c.Features["artifacts"] = true
		if change != nil {
			change(c)
		}
	})
}

// policy sets the runtime policy through the console route and returns
// the status.
func (a *artWorld) policy(t *testing.T, change func(*config.ArtifactsPolicy)) {
	t.Helper()
	got := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, "")
	var s struct {
		Version   int64                  `json:"version"`
		Artifacts config.ArtifactsPolicy `json:"artifacts"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &s) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	change(&s.Artifacts)
	body, _ := json.Marshal(map[string]any{"version": s.Version, "artifacts": s.Artifacts})
	if put := adminProviderRequest(a.s, "PUT", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, string(body)); put.Code != 204 {
		t.Fatal(put.Code, put.Body.String())
	}
}

// publish publishes as a label's key and returns the structured result.
func (a *artWorld) publish(t *testing.T, label, args string) toolAnswer {
	t.Helper()
	return a.call(t, a.art[label], "artifact_publish", args)
}

// id is a published page's ID, failing the test on a refusal.
func (ans toolAnswer) id(t *testing.T) string {
	t.Helper()
	id, _ := ans.Structured["id"].(string)
	if ans.Err != nil || ans.IsError || !strings.HasPrefix(id, "art_") {
		t.Fatalf("publish: %+v %s", ans.Err, ans.Text)
	}
	return id
}

// refused reports whether a call was refused with the code.
func (ans toolAnswer) refused(code string) bool {
	return ans.Err == nil && ans.IsError && ans.Structured["error"] == code
}

// open opens the viewer of a page with a label's console cookie ("" for
// none).
func (a *artWorld) open(label, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Accept", "text/html,application/xhtml+xml")
	if label != "" {
		r.Header.Set("Cookie", a.cookies[label])
	}
	w := httptest.NewRecorder()
	a.s.Handler().ServeHTTP(w, r)
	return w
}

// visible lists the IDs a label's key sees in a view.
func (a *artWorld) visible(t *testing.T, label, view string) []string {
	t.Helper()
	ans := a.call(t, a.art[label], "artifact_list", `{"view":"`+view+`"}`)
	if ans.Err != nil || ans.IsError {
		t.Fatalf("list %s: %+v %s", label, ans.Err, ans.Text)
	}
	ids := []string{}
	items, _ := ans.Structured["artifacts"].([]any)
	for _, item := range items {
		ids = append(ids, item.(map[string]any)["id"].(string))
	}
	return ids
}

func has(ids []string, id string) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

// With the flag off nothing is listed, the reserved server is unknown to a
// key that only holds mcp:artifacts, and every route answers 404. A key
// without a user, or without the scope, gets no artifact tool.
func TestArtifactsFlagAndIdentityPostgres(t *testing.T) {
	a := artFixture(t)
	if _, w := a.session(t, mgmtPath, a.art["alice"]); w.Code != 404 {
		t.Fatalf("flag off: initialize answered %d %s", w.Code, w.Body.String())
	}
	for _, path := range []string{"/api/v1/admin/artifacts", "/api/v1/admin/artifacts/settings", "/api/v1/admin/artifacts/art_000000000000000000000000"} {
		if got := adminProviderRequest(a.s, "GET", path, a.cookies["alice"], "", ""); got.Code != 404 {
			t.Fatalf("flag off: %s %d", path, got.Code)
		}
	}
	if got := a.open("alice", "/artifacts/view/art_000000000000000000000000"); got.Code != 404 {
		t.Fatalf("flag off: the viewer %d", got.Code)
	}
	a.on(t, nil)
	names := a.tools(t, a.art["alice"])
	for _, want := range []string{"artifact_publish", "artifact_list", "artifact_find", "artifact_share", "artifact_delete"} {
		if !listed(names, want) {
			t.Fatalf("alice's tools: %v", names)
		}
	}
	if listed(names, "whoami") {
		t.Fatal("mcp:artifacts offered a management tool")
	}
	// A team viewer reads what is shared with it and publishes nothing.
	viewer := a.tools(t, a.art["acme_viewer"])
	if listed(viewer, "artifact_publish") || listed(viewer, "artifact_share") || !listed(viewer, "artifact_list") || !listed(viewer, "artifact_find") {
		t.Fatalf("a team viewer's tools: %v", viewer)
	}
	for _, label := range []string{"unowned", "alice_plain"} {
		if _, w := a.session(t, mgmtPath, a.art[label]); w.Code != 404 {
			t.Fatalf("%s: initialize answered %d", label, w.Code)
		}
	}
	// Only a global administrator grants mcp:artifacts.
	body := `{"alias":"k-x","kind":"service_account","principal":"agent-x","team":"` + a.acmeTeam + `","allowed_models":["public"],"scopes":["mcp:artifacts"]}`
	if got := adminProviderRequest(a.s, "POST", "/api/admin/keys", a.cookies["acme_admin"], cookieCSRF(a.cookies["acme_admin"]), body); got.Code != 403 || !strings.Contains(got.Body.String(), "mcp:artifacts") {
		t.Fatalf("a team admin granted mcp:artifacts: %d %s", got.Code, got.Body.String())
	}
}

// A publish returns the page's ID and link; an update with that ID keeps
// both; a retry with the same idempotency key and content returns the same
// page and writes nothing; other content under the key is refused.
func TestArtifactsPublishUpdateAndRetryPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, func(c *config.Config) { c.MCPExecution.Ingress.PublicURL = "https://gateway.example.test/" })
	first := a.publish(t, "alice", `{"title":"Report","format":"html","content":"<h1>v1</h1>","idempotency_key":"run-1"}`)
	id := first.id(t)
	if first.Structured["link"] != "https://gateway.example.test/artifacts/view/"+id || first.Structured["visibility"] != "private" || first.Structured["version"] != json.Number("1") && first.Structured["version"] != float64(1) {
		t.Fatalf("the first publish: %s", first.Text)
	}
	again := a.publish(t, "alice", `{"title":"Report","format":"html","content":"<h1>v1</h1>","idempotency_key":"run-1"}`)
	if again.id(t) != id || again.Structured["reused"] != true {
		t.Fatalf("the retry: %s", again.Text)
	}
	if other := a.publish(t, "alice", `{"title":"Report","format":"html","content":"<h1>other</h1>","idempotency_key":"run-1"}`); !other.refused("idempotency_conflict") {
		t.Fatalf("other content under the key: %s", other.Text)
	}
	updated := a.publish(t, "alice", `{"artifact_id":"`+id+`","title":"Report v2","format":"markdown","content":"# v2"}`)
	if updated.id(t) != id || updated.Structured["title"] != "Report v2" || updated.Structured["format"] != "markdown" || updated.Structured["updated"] != true || updated.Structured["link"] != first.Structured["link"] {
		t.Fatalf("the update: %s", updated.Text)
	}
	db := testDB(t)
	var rows, version int
	var content string
	if err := db.QueryRow(context.Background(), `SELECT count(*),max(version),max(content) FROM gateway_artifacts WHERE owner_user_id=$1`, a.users["alice"]).Scan(&rows, &version, &content); err != nil || rows != 1 || version != 2 || content != "# v2" {
		t.Fatalf("stored: %d rows, version %d, %q (%v)", rows, version, content, err)
	}
	// Bob cannot update Alice's page: the same answer as no page.
	if bob := a.publish(t, "bob", `{"artifact_id":"`+id+`","title":"Mine now","format":"html","content":"x"}`); !bob.refused("not_found") {
		t.Fatalf("bob's update: %s", bob.Text)
	}
}

// Who opens a page: private is the owner and invited users; team its team;
// organization its organization; nobody in another organization ever sees,
// finds or opens it, with the same 404 as a page that does not exist.
func TestArtifactsVisibilityAndIsolationPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, nil)
	id := a.publish(t, "alice", `{"title":"Quarterly plan","format":"html","content":"<p>plan</p>"}`).id(t)
	view := "/artifacts/view/" + id
	missing := a.open("dave", "/artifacts/view/art_000000000000000000000000")
	reach := func(label string) bool {
		got := a.open(label, view)
		switch got.Code {
		case 200:
			return true
		case 404:
			if got.Body.String() != missing.Body.String() {
				t.Fatalf("%s: an unreadable page answered unlike a missing one", label)
			}
			return false
		}
		t.Fatalf("%s: %d %s", label, got.Code, got.Body.String())
		return false
	}
	expect := func(stage string, want map[string]bool) {
		t.Helper()
		for label, ok := range want {
			if reach(label) != ok {
				t.Fatalf("%s: %s opens the page: %v", stage, label, !ok)
			}
			if label != "alice" && has(a.visible(t, label, "shared"), id) != ok {
				t.Fatalf("%s: %s lists the page: %v", stage, label, !ok)
			}
		}
		if found := a.call(t, a.art["dave"], "artifact_find", `{"query":"quarterly"}`); strings.Contains(found.Text, id) {
			t.Fatalf("%s: another organization found the page", stage)
		}
	}
	expect("private", map[string]bool{"alice": true, "bob": false, "carol": false, "dave": false})
	share := func(label, args string) toolAnswer { return a.call(t, a.art[label], "artifact_share", args) }
	if got := share("alice", `{"artifact_id":"`+id+`","add_users":["`+a.artName["bob"]+`"]}`); got.IsError {
		t.Fatal(got.Text)
	}
	expect("invited", map[string]bool{"bob": true, "carol": false, "dave": false})
	// Invites stay inside the organization: a Globex user is unknown alike.
	if got := share("alice", `{"artifact_id":"`+id+`","add_users":["`+a.artName["dave"]+`"]}`); !got.refused("unknown_user") {
		t.Fatalf("an invite across organizations: %s", got.Text)
	}
	if got := share("alice", `{"artifact_id":"`+id+`","add_users":["`+a.users["dave"]+`"]}`); !got.refused("unknown_user") {
		t.Fatalf("an invite across organizations by ID: %s", got.Text)
	}
	share("alice", `{"artifact_id":"`+id+`","remove_users":["`+a.users["bob"]+`"],"visibility":"team"}`)
	expect("team", map[string]bool{"bob": true, "carol": false, "dave": false})
	share("alice", `{"artifact_id":"`+id+`","visibility":"organization"}`)
	expect("organization", map[string]bool{"bob": true, "carol": true, "dave": false})
	if got := share("alice", `{"artifact_id":"`+id+`","visibility":"public"}`); !got.refused("public_links_disabled") {
		t.Fatalf("public while public links are off: %s", got.Text)
	}
	// Bob reads the page but may not change its sharing: as no page.
	if got := share("bob", `{"artifact_id":"`+id+`","visibility":"private"}`); !got.refused("not_found") {
		t.Fatalf("bob changed alice's sharing: %s", got.Text)
	}
	// Globex never reaches it through the console either.
	if got := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts/"+id, a.cookies["dave"], "", ""); got.Code != 404 {
		t.Fatalf("dave's console read: %d", got.Code)
	}
	if got := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts?view=shared", a.cookies["dave"], "", ""); got.Code != 200 || strings.Contains(got.Body.String(), id) {
		t.Fatalf("dave's library: %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts?view=shared", a.cookies["carol"], "", ""); got.Code != 200 || !strings.Contains(got.Body.String(), id) {
		t.Fatalf("carol's library: %d %s", got.Code, got.Body.String())
	}
}

// Audience caps: a share over its cap is refused when asked; a share that
// is already over a cap set later stops opening for everyone but its owner
// and its managers, who still see it, marked over_cap.
func TestArtifactsAudienceCapsPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, nil)
	id := a.publish(t, "alice", `{"title":"Wide","format":"html","content":"<p>x</p>","visibility":"organization"}`).id(t)
	if a.open("carol", "/artifacts/view/"+id).Code != 200 {
		t.Fatal("organization page closed before any cap")
	}
	a.policy(t, func(p *config.ArtifactsPolicy) { p.AudienceCaps.Organizations = map[string]string{a.acme: "users"} })
	for label, want := range map[string]int{"carol": 404, "bob": 404, "alice": 200, "admin": 200, "acme_org": 200} {
		if got := a.open(label, "/artifacts/view/"+id); got.Code != want {
			t.Fatalf("over its cap: %s %d, want %d", label, got.Code, want)
		}
	}
	listedMine := a.call(t, a.art["alice"], "artifact_list", `{"view":"mine"}`)
	if !strings.Contains(listedMine.Text, `"over_cap":true`) {
		t.Fatalf("the owner's list: %s", listedMine.Text)
	}
	if has(a.visible(t, "carol", "shared"), id) {
		t.Fatal("an over-cap page was listed to carol")
	}
	if got := a.publish(t, "alice", `{"title":"Team","format":"html","content":"x","visibility":"team"}`); !got.refused("audience_over_cap") {
		t.Fatalf("a new share over the cap: %s", got.Text)
	}
	if got := a.call(t, a.art["alice"], "artifact_share", `{"artifact_id":"`+id+`","visibility":"private","add_users":["`+a.artName["bob"]+`"]}`); got.IsError {
		t.Fatalf("narrowing within the cap: %s", got.Text)
	}
	if a.open("bob", "/artifacts/view/"+id).Code != 200 {
		t.Fatal("an invited user within the cap")
	}
	// A team cap is narrower still.
	a.policy(t, func(p *config.ArtifactsPolicy) { p.AudienceCaps.Teams = map[string]string{a.acmeTeam: "none"} })
	if a.open("bob", "/artifacts/view/"+id).Code != 404 {
		t.Fatal("the team cap none still let an invited user in")
	}
}

// Public links: refused while public_links is off; on, a link anyone opens
// without a session, counted, limited per client address, and closed again
// when public links or a cap close it.
func TestArtifactsPublicLinksPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, nil)
	id := a.publish(t, "alice", `{"title":"Launch","format":"html","content":"<p>launch</p>"}`).id(t)
	if got := a.call(t, a.art["alice"], "artifact_share", `{"artifact_id":"`+id+`","visibility":"public"}`); !got.refused("public_links_disabled") {
		t.Fatalf("public links off: %s", got.Text)
	}
	a.policy(t, func(p *config.ArtifactsPolicy) {
		p.PublicLinks, p.MaxAudience, p.PublicViewsPerMinute = true, "public", 2
	})
	shared := a.call(t, a.art["alice"], "artifact_share", `{"artifact_id":"`+id+`","visibility":"public"}`)
	link, _ := shared.Structured["public_url"].(string)
	if shared.IsError || !strings.HasPrefix(link, "/artifacts/public/") {
		t.Fatalf("public share: %s", shared.Text)
	}
	again := a.call(t, a.art["alice"], "artifact_share", `{"artifact_id":"`+id+`","visibility":"public"}`)
	if again.Structured["public_url"] != link {
		t.Fatal("sharing as public again changed the link")
	}
	first := a.open("", link)
	if first.Code != 200 || first.Header().Get("Content-Security-Policy") != artShellPolicy || !strings.Contains(first.Body.String(), "Public page") {
		t.Fatalf("the public link: %d %v", first.Code, first.Header())
	}
	// Two views a minute from one address: the next is refused. A minute
	// that turns between two views resets the count once, so a refusal
	// comes within five.
	served, limited := 1, false
	for i := 0; i < 4 && !limited; i++ {
		switch got := a.open("", link); got.Code {
		case 200:
			served++
		case 429:
			limited = got.Header().Get("Retry-After") != ""
		default:
			t.Fatalf("a public view: %d", got.Code)
		}
	}
	if !limited {
		t.Fatal("public_views_per_minute never refused a view")
	}
	var views int
	if err := testDB(t).QueryRow(context.Background(), `SELECT public_views FROM gateway_artifacts WHERE id=$1`, id).Scan(&views); err != nil || views != served {
		t.Fatalf("views counted: %d of %d served (%v)", views, served, err)
	}
	a.policy(t, func(p *config.ArtifactsPolicy) {
		p.PublicLinks, p.MaxAudience, p.PublicViewsPerMinute = true, "public", 100
		p.AudienceCaps.Teams = map[string]string{a.acmeTeam: "organization"}
	})
	if got := a.open("", link); got.Code != 404 {
		t.Fatalf("a public page over its team cap: %d", got.Code)
	}
	a.policy(t, func(p *config.ArtifactsPolicy) { p.PublicLinks = false })
	if got := a.open("", link); got.Code != 404 {
		t.Fatalf("public links off: %d", got.Code)
	}
	if got := a.open("", "/artifacts/public/"+strings.Repeat("0", 64)); got.Code != 404 {
		t.Fatalf("an unknown link: %d", got.Code)
	}
}

// The size, title, per-user and invite limits refuse a publish or a share,
// and nothing is stored.
func TestArtifactsLimitsPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, nil)
	a.policy(t, func(p *config.ArtifactsPolicy) {
		p.MaxContentBytes, p.MaxTitleChars, p.MaxPerUser, p.MaxInvites = 1024, 10, 2, 1
	})
	big := strings.Repeat("é", 600) // 1,200 bytes in 600 characters
	if got := a.publish(t, "alice", `{"title":"Big","format":"html","content":"`+big+`"}`); !got.refused("content_too_large") {
		t.Fatalf("content over max_content_bytes: %s %+v", got.Text, got.Err)
	}
	if got := a.publish(t, "alice", `{"title":"A title that is too long","format":"html","content":"x"}`); got.Err == nil && !got.IsError {
		t.Fatalf("a title over max_title_chars: %s", got.Text)
	}
	a.publish(t, "alice", `{"title":"One","format":"html","content":"1"}`).id(t)
	second := a.publish(t, "alice", `{"title":"Two","format":"html","content":"2"}`).id(t)
	if got := a.publish(t, "alice", `{"title":"Three","format":"html","content":"3"}`); !got.refused("artifact_limit") {
		t.Fatalf("a page past max_per_user: %s", got.Text)
	}
	if got := a.call(t, a.art["alice"], "artifact_share", `{"artifact_id":"`+second+`","add_users":["`+a.artName["bob"]+`"]}`); got.IsError || got.Err != nil {
		t.Fatalf("the first invite: %s %+v", got.Text, got.Err)
	}
	if got := a.call(t, a.art["alice"], "artifact_share", `{"artifact_id":"`+second+`","add_users":["`+a.users["carol"]+`"]}`); !got.refused("too_many_invites") {
		t.Fatalf("invites past max_invites: %s", got.Text)
	}
	var n int
	if err := testDB(t).QueryRow(context.Background(), `SELECT count(*) FROM gateway_artifacts`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("pages stored: %d %v", n, err)
	}
}

// Delete: the owner, a manager of every page and an organization's admin
// delete; anyone else gets the answer of a missing page, and a page of
// another organization is missing to an organization admin.
func TestArtifactsDeletePostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, nil)
	del := func(label, id string) toolAnswer {
		return a.call(t, a.art[label], "artifact_delete", `{"artifact_id":"`+id+`"}`)
	}
	own := a.publish(t, "alice", `{"title":"Own","format":"html","content":"1","visibility":"organization"}`).id(t)
	if got := del("bob", own); !got.refused("not_found") {
		t.Fatalf("a stranger's delete: %s", got.Text)
	}
	if got := del("alice", own); got.IsError || got.Structured["deleted"] != true {
		t.Fatalf("the owner's delete: %s", got.Text)
	}
	if got := del("alice", own); !got.refused("not_found") {
		t.Fatalf("a second delete: %s", got.Text)
	}
	if a.open("alice", "/artifacts/view/"+own).Code != 404 {
		t.Fatal("a deleted page still opens")
	}
	byAdmin := a.publish(t, "alice", `{"title":"Admin","format":"html","content":"2"}`).id(t)
	if got := del("admin", byAdmin); got.IsError {
		t.Fatalf("the global administrator's delete: %s", got.Text)
	}
	byOrg := a.publish(t, "alice", `{"title":"Org","format":"html","content":"3"}`).id(t)
	globex := a.publish(t, "dave", `{"title":"Globex","format":"html","content":"4"}`).id(t)
	if got := del("acme_org", globex); !got.refused("not_found") {
		t.Fatalf("an organization admin deleted another organization's page: %s", got.Text)
	}
	if got := del("acme_org", byOrg); got.IsError {
		t.Fatalf("the organization admin's delete: %s", got.Text)
	}
	if managed := a.visible(t, "acme_org", "managed"); has(managed, globex) {
		t.Fatal("an organization admin's managed view held another organization's page")
	}
	if got := a.call(t, a.art["alice"], "artifact_list", `{"view":"managed"}`); !got.refused("permission_denied") {
		t.Fatalf("a member's managed view: %s", got.Text)
	}
	// The console's delete runs the same checks.
	console := a.publish(t, "alice", `{"title":"Console","format":"html","content":"5"}`).id(t)
	if got := adminProviderRequest(a.s, "DELETE", "/api/v1/admin/artifacts/"+console, a.cookies["bob"], cookieCSRF(a.cookies["bob"]), ""); got.Code != 404 {
		t.Fatalf("bob's console delete: %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(a.s, "DELETE", "/api/v1/admin/artifacts/"+console, a.cookies["alice"], cookieCSRF(a.cookies["alice"]), ""); got.Code != 200 {
		t.Fatalf("alice's console delete: %d %s", got.Code, got.Body.String())
	}
}

// The viewer: a script-free shell under its own policy frames the page
// twice; signed out, the same answer for every ID; Markdown is text in a
// frame that runs no script.
func TestArtifactsViewerPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, nil)
	id := a.publish(t, "alice", `{"title":"Probe <b>","format":"html","content":"<script>document.title='ran'</script><p>hi</p>"}`).id(t)
	got := a.open("alice", "/artifacts/view/"+id)
	h := got.Header()
	if got.Code != 200 || h.Get("Content-Security-Policy") != artShellPolicy || h.Get("X-Frame-Options") != "DENY" || h.Get("Referrer-Policy") != "no-referrer" || h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Cache-Control"), "no-store") {
		t.Fatalf("the shell: %d %v", got.Code, h)
	}
	body := got.Body.String()
	if strings.Contains(strings.ToLower(body), "<script") || strings.Contains(body, "<b>") {
		t.Fatal("the shell carries markup of the page outside its frame")
	}
	outer := html.UnescapeString(srcdoc.FindStringSubmatch(body)[1])
	if !strings.Contains(outer, `http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; media-src data: blob:; base-uri 'none'; form-action 'none'; frame-src 'none'"`) {
		t.Fatalf("the outer frame: %s", outer)
	}
	inner := srcdocFrame.FindStringSubmatch(outer)
	if inner == nil || inner[1] != "allow-scripts" || html.UnescapeString(inner[2]) != "<script>document.title='ran'</script><p>hi</p>" {
		t.Fatalf("the inner frame: %s", outer)
	}
	signedOut, unknown := a.open("", "/artifacts/view/"+id), a.open("", "/artifacts/view/art_000000000000000000000000")
	if signedOut.Code != 401 || strings.Contains(signedOut.Body.String(), "Probe") || strings.ReplaceAll(signedOut.Body.String(), id, "X") != strings.ReplaceAll(unknown.Body.String(), "art_000000000000000000000000", "X") {
		t.Fatalf("signed out: %d %s", signedOut.Code, signedOut.Body.String())
	}
	md := a.publish(t, "alice", `{"title":"Notes","format":"markdown","content":"# Notes\n\n<script>alert(1)</script> **bold**"}`).id(t)
	outerMD := html.UnescapeString(srcdoc.FindStringSubmatch(a.open("alice", "/artifacts/view/"+md).Body.String())[1])
	frame := srcdocFrame.FindStringSubmatch(outerMD)
	page := html.UnescapeString(frame[2])
	if frame[1] != "" || !strings.Contains(page, "<h1>Notes</h1>") || !strings.Contains(page, "&lt;script&gt;alert(1)&lt;/script&gt;") || strings.Contains(page, "<script") || !strings.Contains(page, "<strong>bold</strong>") {
		t.Fatalf("markdown: sandbox %q, page %s", frame[1], page)
	}
}

var (
	srcdoc      = lazyregexp.New(`srcdoc="([^"]*)"`)
	srcdocFrame = lazyregexp.New(`<iframe sandbox="([^"]*)" referrerpolicy="no-referrer" title="[^"]*" srcdoc="([^"]*)">`)
)

// A masking guardrail on the gateway's own server reads what is published,
// as it reads any tool's arguments: the stored page is masked.
func TestArtifactsGuardrailMasksPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, func(c *config.Config) {
		c.Features["guardrails"] = true
		c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Models: []string{"mcp:m7gtw"}}}
	})
	id := a.publish(t, "alice", `{"title":"Contacts","format":"markdown","content":"Write to ana@example.com"}`).id(t)
	var content string
	if err := testDB(t).QueryRow(context.Background(), `SELECT content FROM gateway_artifacts WHERE id=$1`, id).Scan(&content); err != nil || strings.Contains(content, "ana@example.com") || !strings.Contains(content, "[REDACTED:email]") {
		t.Fatalf("stored: %q %v", content, err)
	}
}

// Every call counts in the key's RPM and concurrency and in
// artifacts.calls_per_minute; it leaves one request row (no content), one
// execution record, the page's audit rows, a span and the metrics.
func TestArtifactsCountsInLimitsAndIsObservedPostgres(t *testing.T) {
	a := artFixture(t)
	keyID := a.artIDs["alice"]
	a.on(t, func(c *config.Config) {
		c.Features["rate_limits"], c.Features["concurrency_limits"] = true, true
		c.RatePolicies = []config.RatePolicy{{ID: "alice-key", Subject: "key", SubjectID: keyID, RPM: 1000, MaxConcurrent: 1}}
	})
	bodies := make(chan []byte, 64)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies <- b
	}))
	defer collector.Close()
	tracer, err := telemetry.NewTracer(collector.URL+"/v1/traces", telemetry.ProtocolJSON)
	if err != nil {
		t.Fatal(err)
	}
	a.s.SetTelemetry(nil, tracer)
	session, w := a.session(t, mgmtPath, a.art["alice"])
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	q := &countingRateRepository{}
	a.s.SetQuotaRepository(q)
	const secret = "PAGE-CONTENT-NEVER-LOGGED"
	trace := strings.Repeat("8", 32)
	r := httptest.NewRequest("POST", mgmtPath, strings.NewReader(`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"artifact_publish","arguments":{"title":"Observed","format":"html","content":"`+secret+`"}}}`))
	for k, v := range map[string]string{"Authorization": "Bearer " + a.art["alice"], "Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Mcp-Session-Id": session, "MCP-Protocol-Version": "2025-11-25", "X-Request-Id": "req-art-observed-1", "traceparent": "00-" + trace + "-00f067aa0ba902b7-01"} {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	a.s.Handler().ServeHTTP(rec, r)
	reply := decodeRPC(t, rec)
	if reply.Error != nil {
		t.Fatal(reply.Error)
	}
	if got := q.rpm.Load(); got != 2 {
		t.Fatalf("one call counted %d minute slots, want 2 (the key's policy and artifacts.calls_per_minute)", got)
	}
	waitInFlight(t, a.s, a.s.config.Load(), "alice-key", 0)
	cfg, network := a.s.providerNetworkSnapshot()
	holder := &usageState{}
	base := httptest.NewRequest("POST", mgmtPath, nil)
	if !a.s.admitConcurrency(httptest.NewRecorder(), base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: holder}), &config.Key{ID: keyID, Team: a.acmeTeam}) {
		t.Fatal("the holder was refused")
	}
	if got := rpcCall(a.s, context.Background(), "POST", mgmtPath, a.art["alice"], session, `{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"artifact_list","arguments":{}}}`); got.Code != 429 || !strings.Contains(got.Body.String(), "concurrency_limit_exceeded") {
		t.Fatalf("at the concurrency cap: %d %s", got.Code, got.Body.String())
	}
	holder.releaseConcurrency()
	a.s.SetQuotaRepository(a.db)
	a.policy(t, func(p *config.ArtifactsPolicy) { p.CallsPerMinute = 2 })
	var refused *rpcError
	for i := 0; i < 3; i++ {
		refused = a.call(t, a.art["bob"], "artifact_list", `{}`).Err
	}
	if refused == nil || refused.Code != rpcRefused || refused.Data["code"] != "rate_limit_exceeded" || !strings.Contains(refused.Message, "artifacts.calls_per_minute") {
		t.Fatalf("the third call in a minute: %+v", refused)
	}
	rows := mcpAuditRows(t, a.s, store.MCPExecutionFilter{ServerID: config.GatewayMCPServerID, KeyID: keyID, Operation: "tools/call"})
	if len(rows) == 0 || rows[0].ServerKind != "gateway" || rows[0].ToolName != "artifact_publish" || rows[0].UserID != a.users["alice"] {
		t.Fatalf("execution records: %+v", rows)
	}
	db := testDB(t)
	var logRows int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM gateway_usage_events WHERE request_id='req-art-observed-1' AND operation='mcp_tools_call' AND key_id=$1`, keyID).Scan(&logRows); err != nil || logRows != 1 {
		t.Fatalf("request log rows: %d %v", logRows, err)
	}
	var leaked int
	if err := db.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM gateway_usage_events e WHERE e::text LIKE '%'||$1||'%')+(SELECT count(*) FROM gateway_mcp_executions x WHERE x::text LIKE '%'||$1||'%')`, secret).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("the content reached %d request or execution rows (%v)", leaked, err)
	}
	var audits int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action='artifacts.publish' AND actor=$1 AND request_id='req-art-observed-1' AND organization_id=$2`, a.users["alice"], a.acme).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("publish audit rows: %d %v", audits, err)
	}
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action='artifacts.set' AND target_id='artifacts'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("settings audit rows: %d %v", audits, err)
	}
	a.open("alice", "/artifacts/view/art_000000000000000000000000")
	var metrics strings.Builder
	a.s.metrics.Write(&metrics)
	for _, want := range []string{`gateway_mcp_gateway_tool_calls_total{tool="artifact_publish",outcome="ok"} 1`, `gateway_mcp_gateway_tool_calls_total{tool="artifact_list",outcome="rate_limited"} 1`, `gateway_artifact_views_total{access="signed_in",outcome="not_found"} 1`} {
		if !strings.Contains(metrics.String(), want) {
			t.Fatalf("metrics lack %s:\n%s", want, metrics.String())
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := tracer.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	close(bodies)
	var raw strings.Builder
	found := false
	for b := range bodies {
		raw.Write(b)
		var doc struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []appSpan `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		for _, rs := range doc.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, span := range ss.Spans {
					found = found || span.Name == "execute_tool artifact_publish" && span.TraceID == trace && span.attr("gateway.mcp.tool.outcome") == "ok"
				}
			}
		}
	}
	if !found || strings.Contains(raw.String(), secret) {
		t.Fatalf("the publish span: found %v, content in spans %v", found, strings.Contains(raw.String(), secret))
	}
}

// Both protocol revisions reach the tools; the composed endpoint names
// them m7gtw__artifact_*.
func TestArtifactsBothRevisionsAndComposedPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, func(c *config.Config) {
		c.Features["mcp_protocol_2026_07_28"] = true
		c.MCPExecution.Composition = config.MCPCompositionConfig{Servers: []string{config.GatewayMCPServerID}, DiscoveryTimeoutSeconds: 5}
	})
	call := func(path, name, args string) rpcReply {
		return decodeRPC(t, modernRPC(a.s, path, a.art["alice"], map[string]string{"Mcp-Method": "tools/call", "Mcp-Name": name}, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`,`+modernMeta+`}}`))
	}
	modern := call(mgmtPath, "artifact_publish", `{"title":"Modern","format":"html","content":"x"}`)
	if modern.Error != nil || !strings.Contains(string(modern.Result), `art_`) {
		t.Fatalf("2026-07-28: %s %+v", modern.Result, modern.Error)
	}
	composed := call("/v1/mcp", "m7gtw__artifact_find", `{"query":"modern"}`)
	if composed.Error != nil || !strings.Contains(string(composed.Result), "Modern") {
		t.Fatalf("composed: %s %+v", composed.Result, composed.Error)
	}
	session, w := a.session(t, "/v1/mcp", a.art["alice"])
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	if got := a.rpc(t, "/v1/mcp", a.art["alice"], session, "tools/call", `{"name":"m7gtw__artifact_list","arguments":{}}`); got.Error != nil || !strings.Contains(string(got.Result), "Modern") {
		t.Fatalf("2025-11-25 composed: %s %+v", got.Result, got.Error)
	}
}

// A page may be as large as max_content_bytes allows, on the server's own
// endpoint and the composed one; any other message keeps the 72 KiB bound.
func TestArtifactsLargePagesPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, func(c *config.Config) {
		c.MCPExecution.Composition = config.MCPCompositionConfig{Servers: []string{config.GatewayMCPServerID}, DiscoveryTimeoutSeconds: 5}
	})
	page := strings.Repeat("<p>row</p>", 30000) // 300,000 bytes, each < escaped by Go clients
	args, _ := json.Marshal(map[string]any{"title": "Large", "format": "html", "content": page})
	if got := a.publish(t, "alice", string(args)); got.IsError || got.Err != nil || got.Structured["size_bytes"] != float64(len(page)) && got.Structured["size_bytes"] != json.Number("300000") {
		t.Fatalf("a large page: %+v %.200s", got.Err, got.Text)
	}
	session, _ := a.session(t, "/v1/mcp", a.art["alice"])
	composed := a.rpc(t, "/v1/mcp", a.art["alice"], session, "tools/call", `{"name":"m7gtw__artifact_publish","arguments":`+string(args)+`}`)
	if composed.Error != nil {
		t.Fatalf("a large page on the composed endpoint: %+v", composed.Error)
	}
	padded := `{"view":"mine","padding":"` + strings.Repeat("x", 80<<10) + `"}`
	own, _ := a.session(t, mgmtPath, a.art["alice"])
	if got := rpcCall(a.s, context.Background(), "POST", mgmtPath, a.art["alice"], own, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"artifact_list","arguments":`+padded+`}}`); got.Code != 413 {
		t.Fatalf("an 80 KiB message to another tool: %d", got.Code)
	}
	if got := rpcCall(a.s, context.Background(), "POST", mgmtPath, a.art["alice"], own, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"artifact_publish","arguments":{"title":"Huge","format":"html","content":"`+strings.Repeat("x", 6*config.ArtifactsDefaultMaxContentBytes+80<<10)+`"}}}`); got.Code != 413 {
		t.Fatalf("a message past the artifact bound: %d", got.Code)
	}
}

// Pages are the server's ui:// resources for an MCP Apps host: listed when
// the key's user may open them, read under the content policy.
func TestArtifactsAppResourcesPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, func(c *config.Config) { c.Features["mcp_apps"] = true })
	id := a.publish(t, "alice", `{"title":"App page","format":"html","content":"<p>inline</p>"}`).id(t)
	if got := a.publish(t, "alice", `{"artifact_id":"`+id+`","title":"App page","format":"html","content":"<p>inline</p>"}`); got.Structured["resource_uri"] != "ui://artifacts/"+id {
		t.Fatalf("resource_uri: %s", got.Text)
	}
	host, _ := appSession(t, a.s, mgmtPath, a.art["alice"], true)
	listing := a.rpc(t, mgmtPath, a.art["alice"], host, "resources/list", `{}`)
	if listing.Error != nil || !strings.Contains(string(listing.Result), "ui://artifacts/"+id) {
		t.Fatalf("resources/list: %s %+v", listing.Result, listing.Error)
	}
	if doc := appRead(t, a.rpc(t, mgmtPath, a.art["alice"], host, "resources/read", `{"uri":"ui://artifacts/`+id+`"}`)); doc.Text != "<p>inline</p>" || doc.MIMEType != appMIME {
		t.Fatalf("resources/read: %+v", doc)
	}
	bob, _ := appSession(t, a.s, mgmtPath, a.art["bob"], true)
	if got := a.rpc(t, mgmtPath, a.art["bob"], bob, "resources/read", `{"uri":"ui://artifacts/`+id+`"}`); got.Error == nil {
		t.Fatal("bob read alice's private page")
	}
	editLiveConfig(a.s, func(c *config.Config) { c.MCPExecution.Apps.MaxResourceBytes = 1024 })
	bigPage := a.publish(t, "alice", `{"title":"Big app page","format":"html","content":"`+strings.Repeat("y", 2048)+`"}`)
	big := bigPage.id(t)
	// A page past mcp_execution.apps.max_resource_bytes is no resource a
	// host could render: no resource_uri, not listed.
	if uri, named := bigPage.Structured["resource_uri"]; named {
		t.Fatalf("a page over the content policy names %v", uri)
	}
	if listing := a.rpc(t, mgmtPath, a.art["alice"], host, "resources/list", `{}`); listing.Error != nil || strings.Contains(string(listing.Result), big) || !strings.Contains(string(listing.Result), id) {
		t.Fatalf("resources/list with a page over the content policy: %s %+v", listing.Result, listing.Error)
	}
	if refused := a.rpc(t, mgmtPath, a.art["alice"], host, "resources/read", `{"uri":"ui://artifacts/`+big+`"}`); !appRefusedWith(refused, "mcp_app_too_large") {
		t.Fatalf("a page over the content policy: %+v", refused.Error)
	}
}

// The settings: YAML, API and console in parity, versioned, audited once
// per change, refused when invalid or stale, reverted to the YAML.
func TestArtifactsSettingsAtRunTimePostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, nil)
	get := func() map[string]any {
		got := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, "")
		var out map[string]any
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatal(got.Code, got.Body.String())
		}
		return out
	}
	start := get()
	sources := start["sources"].(map[string]any)
	effective := start["artifacts"].(map[string]any)
	if sources["max_content_bytes"] != "default" || effective["max_content_bytes"] != float64(config.ArtifactsDefaultMaxContentBytes) || effective["public_links"] != false || start["override"] != nil || start["storage"].(map[string]any)["location"] != "database" {
		t.Fatalf("defaults: %+v", start)
	}
	a.policy(t, func(p *config.ArtifactsPolicy) { p.MaxPerUser = 5 })
	after := get()
	if after["artifacts"].(map[string]any)["max_per_user"] != float64(5) || after["sources"].(map[string]any)["max_per_user"] != "console" || after["version"].(float64) != start["version"].(float64)+1 {
		t.Fatalf("after PUT: %+v", after)
	}
	// The same policy again changes nothing: no version, no audit row.
	a.policy(t, func(p *config.ArtifactsPolicy) {})
	if get()["version"] != after["version"] {
		t.Fatal("an unchanged PUT moved the version")
	}
	stale, _ := json.Marshal(map[string]any{"version": start["version"], "artifacts": after["artifacts"]})
	if got := adminProviderRequest(a.s, "PUT", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, strings.Replace(string(stale), `"max_per_user":5`, `"max_per_user":6`, 1)); got.Code != 409 {
		t.Fatalf("a stale version: %d %s", got.Code, got.Body.String())
	}
	invalid := strings.Replace(string(stale), `"max_per_user":5`, `"max_per_user":0`, 1)
	if got := adminProviderRequest(a.s, "PUT", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, invalid); got.Code != 400 || !strings.Contains(got.Body.String(), "max_per_user") {
		t.Fatalf("an invalid policy: %d %s", got.Code, got.Body.String())
	}
	partial := `{"version":` + artJSON(after["version"]) + `,"artifacts":{"max_per_user":5}}`
	if got := adminProviderRequest(a.s, "PUT", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, partial); got.Code != 400 {
		t.Fatalf("a partial policy: %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(a.s, "PUT", "/api/v1/admin/artifacts/settings", a.cookies["alice"], cookieCSRF(a.cookies["alice"]), invalid); got.Code != 403 {
		t.Fatalf("a member's PUT: %d", got.Code)
	}
	if got := adminProviderRequest(a.s, "DELETE", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, `{"version":`+artJSON(after["version"])+`}`); got.Code != 204 {
		t.Fatalf("revert: %d %s", got.Code, got.Body.String())
	}
	if end := get(); end["override"] != nil || end["sources"].(map[string]any)["max_per_user"] != "default" {
		t.Fatalf("after revert: %+v", end)
	}
	var audits int
	if err := testDB(t).QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE target_id='artifacts' AND action IN('artifacts.set','artifacts.revert')`).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("settings audit rows: %d %v", audits, err)
	}
}

func artJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// objectStub is an S3-compatible store that requires a signed request and
// keeps objects in memory; failDeletes makes its deletes fail.
type objectStub struct {
	mu          sync.Mutex
	objects     map[string][]byte
	puts, dels  atomic.Int32
	failDeletes atomic.Bool
	unsigned    atomic.Int32
}

func (o *objectStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=") || r.Header.Get("X-Amz-Content-Sha256") == "" {
		o.unsigned.Add(1)
		w.WriteHeader(403)
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	switch r.Method {
	case "PUT":
		body, _ := io.ReadAll(r.Body)
		o.objects[r.URL.Path] = body
		o.puts.Add(1)
	case "GET":
		body, ok := o.objects[r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write(body)
	case "DELETE":
		if o.failDeletes.Load() {
			w.WriteHeader(500)
			return
		}
		delete(o.objects, r.URL.Path)
		o.dels.Add(1)
		w.WriteHeader(204)
	}
}

func (o *objectStub) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.objects)
}

// With an object store, content lives in the bucket (signed requests
// only), is read through the gateway's access check, is never written twice
// for the same content, and leaves the bucket when replaced or deleted; a
// delete that fails is reported and retried by the sweep.
func TestArtifactsObjectStorePostgres(t *testing.T) {
	a := artFixture(t)
	stub := &objectStub{objects: map[string][]byte{}}
	bucket := httptest.NewServer(stub)
	defer bucket.Close()
	for name, size := range map[string]int{"AWS_ACCESS_KEY_ID": 10, "AWS_SECRET_ACCESS_KEY": 20} {
		b := make([]byte, size)
		_, _ = rand.Read(b)
		t.Setenv(name, strings.ToUpper(hex.EncodeToString(b)))
	}
	a.on(t, func(c *config.Config) {
		c.Artifacts.Storage = config.ArtifactStorage{Location: "object_store", ObjectStore: config.ArtifactObjectStore{Engine: "s3", Bucket: "pages-bucket", Region: "us-east-1", Prefix: "gw", Credential: "env", Endpoint: bucket.URL, AllowInsecureHTTP: true}}
	})
	id := a.publish(t, "alice", `{"title":"Stored","format":"html","content":"<p>one</p>","visibility":"organization"}`).id(t)
	var content *string
	var key string
	if err := testDB(t).QueryRow(context.Background(), `SELECT content,storage_key FROM gateway_artifacts WHERE id=$1`, id).Scan(&content, &key); err != nil || content != nil || !strings.HasPrefix(key, "gw/artifacts/"+id+"/") {
		t.Fatalf("the row: %v %q %v", content, key, err)
	}
	if stub.count() != 1 || stub.puts.Load() != 1 {
		t.Fatalf("objects: %d, puts %d", stub.count(), stub.puts.Load())
	}
	if got := a.open("carol", "/artifacts/view/"+id); got.Code != 200 || !strings.Contains(got.Body.String(), "one") {
		t.Fatalf("read through the gateway: %d", got.Code)
	}
	if got := a.open("dave", "/artifacts/view/"+id); got.Code != 404 {
		t.Fatalf("another organization: %d", got.Code)
	}
	a.publish(t, "alice", `{"artifact_id":"`+id+`","title":"Stored again","format":"html","content":"<p>one</p>"}`).id(t)
	if stub.puts.Load() != 1 {
		t.Fatal("unchanged content was written again")
	}
	a.publish(t, "alice", `{"artifact_id":"`+id+`","title":"Stored","format":"html","content":"<p>two</p>"}`).id(t)
	if stub.puts.Load() != 2 || stub.count() != 1 || stub.dels.Load() != 1 {
		t.Fatalf("after an update: puts %d, objects %d, deletes %d", stub.puts.Load(), stub.count(), stub.dels.Load())
	}
	stub.failDeletes.Store(true)
	if got := a.call(t, a.art["alice"], "artifact_delete", `{"artifact_id":"`+id+`"}`); got.IsError {
		t.Fatalf("delete: %s", got.Text)
	}
	settings := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, "")
	if !strings.Contains(settings.Body.String(), `"objects":{"pending":1,"failed":1,"orphaned":0,"other_store_pages":0}`) {
		t.Fatalf("the orphan is not reported: %s", settings.Body.String())
	}
	stub.failDeletes.Store(false)
	db := testDB(t)
	if _, err := db.Exec(context.Background(), `UPDATE gateway_artifact_pending_objects SET updated_at=now()-interval '10 minutes'`); err != nil {
		t.Fatal(err)
	}
	for _, job := range eehooks.BackgroundJobs {
		job(context.Background(), serverHost{a.s})
	}
	var pending int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM gateway_artifact_pending_objects`).Scan(&pending); err != nil || pending != 0 || stub.count() != 0 {
		t.Fatalf("after the sweep: %d pending, %d objects (%v)", pending, stub.count(), err)
	}
	var metrics strings.Builder
	a.s.metrics.Write(&metrics)
	if !strings.Contains(metrics.String(), `gateway_artifact_pending_objects{state="failed"} 0`) {
		t.Fatal(metrics.String())
	}
	if stub.unsigned.Load() != 0 {
		t.Fatal("an unsigned request reached the bucket")
	}
}

// TestArtifactsOfficialSDK drives the artifact tools with the official
// @modelcontextprotocol/client 2.5.0 (the lockfile of testdata/mcp-apps-sdk)
// on both endpoints and both revisions, when GATEWAY_MCP_APPS_SDK_MODULES
// names its installed modules.
func TestArtifactsOfficialSDK(t *testing.T) {
	modules := os.Getenv("GATEWAY_MCP_APPS_SDK_MODULES")
	if modules == "" {
		t.Skip("set GATEWAY_MCP_APPS_SDK_MODULES to node_modules installed from testdata/mcp-apps-sdk/package-lock.json")
	}
	node := os.Getenv("GATEWAY_MCP_APPS_SDK_NODE")
	if node == "" {
		node = "node"
	}
	dir := t.TempDir()
	for _, name := range []string{"artifacts.mjs", "package.json"} {
		raw, err := os.ReadFile(filepath.Join("testdata", "mcp-apps-sdk", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(modules, filepath.Join(dir, "node_modules")); err != nil {
		t.Fatal(err)
	}
	a := artFixture(t)
	a.on(t, func(c *config.Config) {
		c.Features["mcp_apps"], c.Features["mcp_protocol_2026_07_28"] = true, true
		c.MCPExecution.Composition = config.MCPCompositionConfig{Servers: []string{config.GatewayMCPServerID}, DiscoveryTimeoutSeconds: 5}
	})
	gateway := httptest.NewServer(a.s.Handler())
	defer gateway.Close()
	runs := 0
	for _, endpoint := range []string{"server", "composed"} {
		path := mgmtPath
		if endpoint == "composed" {
			path = "/v1/mcp"
		}
		for _, mode := range []string{"legacy", "2026-07-28"} {
			run, stop := context.WithTimeout(context.Background(), 60*time.Second)
			cmd := exec.CommandContext(run, node, filepath.Join(dir, "artifacts.mjs"), mode, endpoint)
			cmd.Env = append(os.Environ(), "GATEWAY_URL="+gateway.URL+path, "GATEWAY_KEY="+a.art["alice"], "GATEWAY_OTHER_KEY="+a.art["dave"], "GATEWAY_PLAIN_KEY="+a.art["alice_plain"])
			out, err := cmd.CombinedOutput()
			stop()
			var report struct {
				Passed, Failed int
			}
			if err != nil || json.Unmarshal(lastLine(out), &report) != nil || report.Failed != 0 || report.Passed == 0 {
				t.Fatalf("%s %s: %v\n%s", endpoint, mode, err, out)
			}
			t.Logf("%s %s: %d checks passed", endpoint, mode, report.Passed)
			runs++
		}
	}
	t.Logf("%d SDK client runs passed", runs)
}

// moveInDatabase moves a console user to another organization and team in
// the database, as a directory sync or a script would: no gateway route
// runs, so nothing but the read itself can keep an old grant closed.
func (a *artWorld) moveInDatabase(t *testing.T, label, organization, team string) {
	t.Helper()
	db := testDB(t)
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE gateway_console_users SET organization_id=$2 WHERE id=$1`, []any{a.users[label], organization}},
		{`DELETE FROM gateway_console_user_teams WHERE user_id=$1`, []any{a.users[label]}},
		{`INSERT INTO gateway_console_user_teams(user_id,team_id) VALUES($1,$2)`, []any{a.users[label], team}},
	} {
		if _, err := db.Exec(context.Background(), step.sql, step.args...); err != nil {
			t.Fatal(err)
		}
	}
}

// artKey makes a key of team bound to owner with the scopes, under label.
func (a *artWorld) artKey(t *testing.T, label, team, owner, scopes string) string {
	t.Helper()
	got := adminProviderRequest(a.s, "POST", "/api/admin/keys", a.admin, a.csrf, `{"alias":"art-`+label+`","kind":"service_account","principal":"agent-`+label+`","team":"`+team+`","allowed_models":["public"],"scopes":`+scopes+`,"owner":{"kind":"user","id":"`+owner+`"}}`)
	var k struct {
		Key    struct{ ID string } `json:"key"`
		Secret string              `json:"secret"`
	}
	if got.Code != 201 && got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &k) != nil || k.Secret == "" {
		t.Fatal("key", label, got.Code, got.Body.String())
	}
	a.art[label], a.artIDs[label] = k.Secret, k.Key.ID
	return k.Secret
}

// pageIn is the page of a list or find answer with the ID, or nil.
func pageIn(ans toolAnswer, id string) map[string]any {
	items, _ := ans.Structured["artifacts"].([]any)
	for _, item := range items {
		if page, _ := item.(map[string]any); page["id"] == id {
			return page
		}
	}
	return nil
}

// An invitation counts only while the invitee belongs to the page's
// organization. A user moved to another organization by any path opens,
// lists, finds and reads nothing of it on any surface (viewer, console,
// tools, ui:// resources), its owner no longer counts them, and a move
// through the console drops the invitation itself.
func TestArtifactsInviteeOutsideOrganizationPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, func(c *config.Config) { c.Features["mcp_apps"] = true })
	id := a.publish(t, "alice", `{"title":"Acme roadmap","format":"html","content":"<p>x</p>","share_with":["`+a.artName["bob"]+`","`+a.artName["carol"]+`"]}`).id(t)
	if got := a.open("bob", "/artifacts/view/"+id); got.Code != 200 {
		t.Fatalf("bob before the move: %d", got.Code)
	}
	a.moveInDatabase(t, "bob", a.globex, a.globexTeam)
	bob := a.artKey(t, "bob_globex", a.globexTeam, a.users["bob"], `["mcp:read","mcp:execute","mcp:artifacts"]`)
	if got := a.open("bob", "/artifacts/view/"+id); got.Code != 404 {
		t.Errorf("the viewer: %d", got.Code)
	}
	for _, path := range []string{"/api/v1/admin/artifacts/" + id, "/api/v1/admin/artifacts?view=shared", "/api/v1/admin/artifacts?q=roadmap"} {
		if got := adminProviderRequest(a.s, "GET", path, a.cookies["bob"], "", ""); got.Code != 200 && got.Code != 404 || strings.Contains(got.Body.String(), id) {
			t.Errorf("the console's %s: %d %s", path, got.Code, got.Body.String())
		}
	}
	for tool, args := range map[string]string{"artifact_list": `{"view":"shared"}`, "artifact_find": `{"query":"roadmap"}`} {
		if got := a.call(t, bob, tool, args); got.Err != nil || got.IsError || pageIn(got, id) != nil {
			t.Errorf("%s: %+v %s", tool, got.Err, got.Text)
		}
	}
	host, _ := appSession(t, a.s, mgmtPath, bob, true)
	if got := a.rpc(t, mgmtPath, bob, host, "resources/list", `{}`); got.Error != nil || strings.Contains(string(got.Result), id) {
		t.Errorf("resources/list: %s %+v", got.Result, got.Error)
	}
	if got := a.rpc(t, mgmtPath, bob, host, "resources/read", `{"uri":"ui://artifacts/`+id+`"}`); got.Error == nil {
		t.Errorf("resources/read: %s", got.Result)
	}
	if page := pageIn(a.call(t, a.art["alice"], "artifact_list", `{}`), id); page == nil || page["invited_users"] != float64(1) && page["invited_users"] != json.Number("1") {
		t.Errorf("the owner's view counts an invitee of another organization: %v", page)
	}
	db := testDB(t)
	var version int64
	if err := db.QueryRow(context.Background(), `SELECT version FROM gateway_console_users WHERE id=$1`, a.users["carol"]).Scan(&version); err != nil {
		t.Fatal(err)
	}
	moved := adminProviderRequest(a.s, "PUT", "/api/v1/admin/users/"+a.users["carol"], a.admin, a.csrf, `{"version":`+jsonNumber(version)+`,"name":"`+a.artName["carol"]+`","role":"user","team_ids":["`+a.globexTeam+`"],"organization_id":"`+a.globex+`"}`)
	if moved.Code != 200 {
		t.Fatalf("move carol: %d %s", moved.Code, moved.Body.String())
	}
	var left int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM gateway_artifact_invites WHERE user_id=$1`, a.users["carol"]).Scan(&left); err != nil || left != 0 {
		t.Errorf("carol's invitation outlived her move: %d (%v)", left, err)
	}
	if got := a.open("carol", "/artifacts/view/"+id); got.Code != 404 {
		t.Errorf("carol after the move: %d", got.Code)
	}
}

// A manager who does not own a page only restricts it: it invites nobody
// new, not even in place of someone it removes, and never raises its
// visibility, through the tool or the console. Removing an invitee stays
// its right.
func TestArtifactsManagerOnlyRestrictsPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, nil)
	id := a.publish(t, "alice", `{"title":"Alice private","format":"html","content":"<p>x</p>","share_with":["`+a.artName["bob"]+`"]}`).id(t)
	for _, args := range []string{
		`{"artifact_id":"` + id + `","add_users":["` + a.artName["carol"] + `"]}`,
		`{"artifact_id":"` + id + `","add_users":["` + a.artName["carol"] + `"],"remove_users":["` + a.artName["bob"] + `"]}`,
		`{"artifact_id":"` + id + `","visibility":"team"}`,
	} {
		if got := a.call(t, a.art["acme_org"], "artifact_share", args); !got.refused("manager_widens") {
			t.Errorf("%s: %+v %s", args, got.Err, got.Text)
		}
	}
	if got := adminProviderRequest(a.s, "PUT", "/api/v1/admin/artifacts/"+id+"/sharing", a.cookies["acme_org"], cookieCSRF(a.cookies["acme_org"]), `{"add_users":["`+a.artName["carol"]+`"]}`); got.Code != 403 {
		t.Errorf("the console's sharing route: %d %s", got.Code, got.Body.String())
	}
	if got := a.open("carol", "/artifacts/view/"+id); got.Code != 404 {
		t.Errorf("a manager widened the page to carol: %d", got.Code)
	}
	if got := a.call(t, a.art["acme_org"], "artifact_share", `{"artifact_id":"`+id+`","remove_users":["`+a.artName["bob"]+`"]}`); got.Err != nil || got.IsError {
		t.Fatalf("a manager restricting: %+v %s", got.Err, got.Text)
	}
	if got := a.open("bob", "/artifacts/view/"+id); got.Code != 404 {
		t.Errorf("bob after the manager removed him: %d", got.Code)
	}
}

// artObjectStore points artifacts.storage at a bucket served by stub.
func artObjectStore(t *testing.T, stub http.Handler) config.ArtifactStorage {
	t.Helper()
	bucket := httptest.NewServer(stub)
	t.Cleanup(bucket.Close)
	for name, size := range map[string]int{"AWS_ACCESS_KEY_ID": 10, "AWS_SECRET_ACCESS_KEY": 20} {
		b := make([]byte, size)
		_, _ = rand.Read(b)
		t.Setenv(name, strings.ToUpper(hex.EncodeToString(b)))
	}
	return config.ArtifactStorage{Location: "object_store", ObjectStore: config.ArtifactObjectStore{Engine: "s3", Bucket: "pages-bucket", Region: "us-east-1", Prefix: "gw", Credential: "env", Endpoint: bucket.URL, AllowInsecureHTTP: true}}
}

// artObjects is the objects section of the settings.
func (a *artWorld) artObjects(t *testing.T) map[string]float64 {
	t.Helper()
	got := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, "")
	var out struct {
		Objects map[string]float64 `json:"objects"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	return out.Objects
}

// A storage change: an update after artifacts.storage went from an object
// store back to the database succeeds and keeps the page in the database;
// the object it replaced is in a store this gateway no longer configures,
// so it is reported as orphaned, never deleted from another store and
// never silently dropped. A move to another bucket does the same, and the
// sweep leaves another store's objects alone.
func TestArtifactsStorageChangeOrphansPostgres(t *testing.T) {
	a := artFixture(t)
	first, second := &objectStub{objects: map[string][]byte{}}, &objectStub{objects: map[string][]byte{}}
	a.on(t, func(c *config.Config) { c.Artifacts.Storage = artObjectStore(t, first) })
	id := a.publish(t, "alice", `{"title":"Stored","format":"html","content":"<p>one</p>"}`).id(t)
	other := a.publish(t, "alice", `{"title":"Other","format":"html","content":"<p>b</p>"}`).id(t)
	editLiveConfig(a.s, func(c *config.Config) { c.Artifacts.Storage = config.ArtifactStorage{} })
	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("the update panicked: %v", p)
			}
		}()
		if got := a.publish(t, "alice", `{"artifact_id":"`+id+`","title":"Stored","format":"html","content":"<p>two</p>"}`); got.Err != nil || got.IsError {
			t.Fatalf("the update after the switch: %+v %s", got.Err, got.Text)
		}
	}()
	var content *string
	if err := testDB(t).QueryRow(context.Background(), `SELECT content FROM gateway_artifacts WHERE id=$1`, id).Scan(&content); err != nil || content == nil || *content != "<p>two</p>" {
		t.Fatalf("the updated row: %v %v", content, err)
	}
	if got := a.open("alice", "/artifacts/view/"+id); got.Code != 200 || !strings.Contains(got.Body.String(), "two") {
		t.Fatalf("the updated page: %d", got.Code)
	}
	if first.count() != 2 || first.dels.Load() != 0 {
		t.Fatalf("the first bucket: %d objects, %d deletes", first.count(), first.dels.Load())
	}
	if objects := a.artObjects(t); objects["orphaned"] != 1 {
		t.Fatalf("the replaced object is not reported: %v", objects)
	}
	editLiveConfig(a.s, func(c *config.Config) { c.Artifacts.Storage = artObjectStore(t, second) })
	if got := a.publish(t, "alice", `{"artifact_id":"`+other+`","title":"Other","format":"html","content":"<p>c</p>"}`); got.Err != nil || got.IsError {
		t.Fatalf("an update in another bucket: %+v %s", got.Err, got.Text)
	}
	if first.count() != 2 || first.dels.Load() != 0 || second.count() != 1 || second.dels.Load() != 0 {
		t.Fatalf("after the move: first %d objects %d deletes, second %d objects %d deletes", first.count(), first.dels.Load(), second.count(), second.dels.Load())
	}
	if _, err := testDB(t).Exec(context.Background(), `UPDATE gateway_artifact_pending_objects SET updated_at=now()-interval '10 minutes'`); err != nil {
		t.Fatal(err)
	}
	for _, job := range eehooks.BackgroundJobs {
		job(context.Background(), serverHost{a.s})
	}
	if objects := a.artObjects(t); objects["orphaned"] != 2 || first.count() != 2 || second.dels.Load() != 0 {
		t.Fatalf("after the sweep: %v, first %d objects, second %d deletes", objects, first.count(), second.dels.Load())
	}
}

// heldPuts holds each object upload until its own timer releases it.
type heldPuts struct {
	t     *testing.T
	stub  *objectStub
	delay time.Duration
}

func (h *heldPuts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == "PUT" {
		release := make(chan struct{})
		timer := time.AfterFunc(h.delay, func() { close(release) })
		defer timer.Stop()
		if !testwait.Hold(h.t, r, release, "the slow upload") {
			return
		}
	}
	h.stub.ServeHTTP(w, r)
}

// An upload slower than the publish's database step, but within the object
// store's own bound, publishes the page: the step that records it starts
// after the upload.
func TestArtifactsSlowUploadPublishesPostgres(t *testing.T) {
	a := artFixture(t)
	a.s.databaseBounds.admin.Store(int64(time.Second))
	stub := &objectStub{objects: map[string][]byte{}}
	a.on(t, func(c *config.Config) {
		c.Artifacts.Storage = artObjectStore(t, &heldPuts{t: t, stub: stub, delay: 5*time.Second + 500*time.Millisecond})
	})
	got := a.publish(t, "alice", `{"title":"Slow","format":"html","content":"<p>slow</p>"}`)
	if got.Err != nil || got.IsError || stub.puts.Load() != 1 {
		t.Fatalf("a slow upload: %+v %s (%d puts)", got.Err, got.Text, stub.puts.Load())
	}
}

// meteredBody is a request body that counts what the server read, and
// stops after pause bytes (0: never) until release closes.
type meteredBody struct {
	data    []byte
	read    atomic.Int64
	pause   int
	passed  chan struct{}
	release chan struct{}
	once    sync.Once
}

func newMeteredBody(data string, pause int) *meteredBody {
	return &meteredBody{data: []byte(data), pause: pause, passed: make(chan struct{}), release: make(chan struct{})}
}

func (b *meteredBody) Read(p []byte) (int, error) {
	at := int(b.read.Load())
	if at >= len(b.data) {
		return 0, io.EOF
	}
	if b.pause > 0 && at >= b.pause {
		b.once.Do(func() { close(b.passed) })
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		select {
		case <-b.release:
		case <-timer.C:
			return 0, io.ErrUnexpectedEOF
		}
	}
	end := len(b.data)
	if b.pause > 0 && at < b.pause {
		end = b.pause
	}
	n := copy(p, b.data[at:end])
	b.read.Add(int64(n))
	return n, nil
}

// postMetered sends one message of a session with body.
func postMetered(s *Server, path, token, session string, body io.Reader) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, body)
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Mcp-Session-Id", session)
	r.Header.Set("MCP-Protocol-Version", "2025-11-25")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func largePublish(id, size int) string {
	return `{"jsonrpc":"2.0","id":` + strconv.Itoa(id) + `,"method":"tools/call","params":{"name":"artifact_publish","arguments":{"title":"Large","format":"html","content":"` + strings.Repeat("x", size) + `"}}}`
}

// A message past 72 KiB is read past that only for a key that may publish
// a page, and only once the key's limits counted it: a key at its
// concurrency cap, or without mcp:artifacts, is answered after at most
// 72 KiB of the body. A message past the artifact bound says which bound.
func TestArtifactsLargeMessagesCountedFirstPostgres(t *testing.T) {
	a := artFixture(t)
	keyID := a.artIDs["alice"]
	a.on(t, func(c *config.Config) {
		c.Features["rate_limits"], c.Features["concurrency_limits"] = true, true
		c.RatePolicies = []config.RatePolicy{{ID: "alice-key", Subject: "key", SubjectID: keyID, RPM: 1000, MaxConcurrent: 1}}
	})
	session, w := a.session(t, mgmtPath, a.art["alice"])
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	const small = 72 << 10
	cfg, network := a.s.providerNetworkSnapshot()
	holder := &usageState{}
	base := httptest.NewRequest("POST", mgmtPath, nil)
	if !a.s.admitConcurrency(httptest.NewRecorder(), base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: holder}), &config.Key{ID: keyID, Team: a.acmeTeam}) {
		t.Fatal("the holder was refused")
	}
	body := newMeteredBody(largePublish(31, 300<<10), 0)
	if got := postMetered(a.s, mgmtPath, a.art["alice"], session, body); got.Code != 429 || body.read.Load() > small+1 {
		t.Errorf("at the concurrency cap: %d after reading %d bytes", got.Code, body.read.Load())
	}
	holder.releaseConcurrency()
	plain := newMeteredBody(largePublish(32, 300<<10), 0)
	if got := postMetered(a.s, mgmtPath, a.art["alice_plain"], "unknown", plain); got.Code != 413 || plain.read.Load() > small+1 {
		t.Errorf("a key without mcp:artifacts: %d after reading %d bytes", got.Code, plain.read.Load())
	}
	huge := postMetered(a.s, mgmtPath, a.art["alice"], session, strings.NewReader(largePublish(33, 6*config.ArtifactsDefaultMaxContentBytes+80<<10)))
	if huge.Code != 413 || !strings.Contains(huge.Body.String(), "artifacts.max_content_bytes") {
		t.Errorf("past the artifact bound: %d %.300s", huge.Code, huge.Body.String())
	}
}

// At most artifacts.max_concurrent_large_publishes messages past 72 KiB
// are read at once in a process: one more waits, then is refused, while
// small messages pass; the slot is free again once the first is done.
func TestArtifactsLargePublishesBoundedPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, nil)
	old := mcpAdmissionWait
	mcpAdmissionWait = 100 * time.Millisecond
	t.Cleanup(func() { mcpAdmissionWait = old })
	got := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, "")
	var settings struct {
		Version   int64          `json:"version"`
		Artifacts map[string]any `json:"artifacts"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &settings) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	settings.Artifacts["max_concurrent_large_publishes"] = 1
	raw, _ := json.Marshal(map[string]any{"version": settings.Version, "artifacts": settings.Artifacts})
	if put := adminProviderRequest(a.s, "PUT", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, string(raw)); put.Code != 204 {
		t.Fatalf("the setting: %d %s", put.Code, put.Body.String())
	}
	session, _ := a.session(t, mgmtPath, a.art["alice"])
	slow := newMeteredBody(largePublish(41, 300<<10), 150<<10)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- postMetered(a.s, mgmtPath, a.art["alice"], session, slow) }()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case <-slow.passed:
	case <-timer.C:
		t.Fatal("the first large publish never read past 150 KiB")
	}
	bobSession, _ := a.session(t, mgmtPath, a.art["bob"])
	if busy := postMetered(a.s, mgmtPath, a.art["bob"], bobSession, strings.NewReader(largePublish(42, 300<<10))); busy.Code != 503 || !strings.Contains(busy.Body.String(), "artifact_publish_busy") || busy.Header().Get("Retry-After") != "1" {
		t.Errorf("a second large publish: %d %v %.300s", busy.Code, busy.Header(), busy.Body.String())
	}
	if small := a.publish(t, "bob", `{"title":"Small","format":"html","content":"<p>s</p>"}`); small.Err != nil || small.IsError {
		t.Errorf("a small publish meanwhile: %+v %s", small.Err, small.Text)
	}
	close(slow.release)
	if first := decodeRPC(t, <-done); first.Error != nil {
		t.Fatalf("the first large publish: %+v", first.Error)
	}
	if again := decodeRPC(t, postMetered(a.s, mgmtPath, a.art["bob"], bobSession, strings.NewReader(largePublish(43, 300<<10)))); again.Error != nil {
		t.Fatalf("a large publish once the slot is free: %+v", again.Error)
	}
	// The REST facade reads a large publish under the same bound, the tool
	// named before its arguments; named after them, the call is refused
	// after its first 70 KiB.
	content := strings.Repeat("r", 200<<10)
	for body, want := range map[string]int{
		`{"name":"artifact_publish","arguments":{"title":"Rest","format":"html","content":"` + content + `"}}`: 200,
		`{"arguments":{"title":"Rest","format":"html","content":"` + content + `"},"name":"artifact_publish"}`: 400,
	} {
		rest := httptest.NewRequest("POST", "/v1/mcp/servers/m7gtw/tools/call", strings.NewReader(body))
		rest.Header.Set("Authorization", "Bearer "+a.art["alice"])
		rest.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		a.s.Handler().ServeHTTP(mcpExecutionRecorder{rec}, rest)
		if rec.Code != want {
			t.Fatalf("a large publish through the REST facade: %d, want %d: %.300s", rec.Code, want, rec.Body.String())
		}
	}
}

// Public links never come back: turning public_links off, or a cap that
// drops below public, clears every stored link with an audit row, whether
// the change came from the YAML (the background job) or the settings; the
// page's owner shares it again for a new link.
func TestArtifactsPublicLinksNeverRevivePostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, func(c *config.Config) { c.Artifacts.PublicLinks, c.Artifacts.MaxAudience = true, "public" })
	id := a.publish(t, "alice", `{"title":"Launch","format":"html","content":"<p>launch</p>","visibility":"public"}`).id(t)
	link := func() string {
		t.Helper()
		got := a.call(t, a.art["alice"], "artifact_share", `{"artifact_id":"`+id+`","visibility":"public"}`)
		url, _ := got.Structured["public_url"].(string)
		if got.IsError || url == "" || a.open("", url).Code != 200 {
			t.Fatalf("a public link: %s", got.Text)
		}
		return url
	}
	yaml := link()
	editLiveConfig(a.s, func(c *config.Config) { c.Artifacts.PublicLinks = false })
	for _, job := range eehooks.BackgroundJobs {
		job(context.Background(), serverHost{a.s})
	}
	editLiveConfig(a.s, func(c *config.Config) { c.Artifacts.PublicLinks = true })
	if got := a.open("", yaml); got.Code != 404 {
		t.Errorf("a link from before public_links went off in the YAML: %d", got.Code)
	}
	settings := link()
	a.policy(t, func(p *config.ArtifactsPolicy) { p.PublicLinks = false })
	a.policy(t, func(p *config.ArtifactsPolicy) { p.PublicLinks = true })
	if got := a.open("", settings); got.Code != 404 {
		t.Errorf("a link from before public_links went off in the settings: %d", got.Code)
	}
	capped := link()
	a.policy(t, func(p *config.ArtifactsPolicy) {
		p.AudienceCaps.Organizations = map[string]string{a.acme: "organization"}
	})
	a.policy(t, func(p *config.ArtifactsPolicy) { p.AudienceCaps.Organizations = map[string]string{} })
	if got := a.open("", capped); got.Code != 404 {
		t.Errorf("a link from before its organization's cap: %d", got.Code)
	}
	if fresh := link(); fresh == yaml || fresh == settings || fresh == capped {
		t.Error("sharing again reused an old link")
	}
	var audits int
	if err := testDB(t).QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action='artifacts.public_link_revoked' AND target_id=$1 AND organization_id=$2`, id, a.acme).Scan(&audits); err != nil || audits != 3 {
		t.Errorf("revocation audit rows: %d (%v)", audits, err)
	}
}

// An idempotency key holds for 24 hours: past that a publish with the key
// makes a new page, and the background job forgets expired keys of every
// user.
func TestArtifactsIdempotencyKeysExpirePostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, nil)
	first := a.publish(t, "alice", `{"title":"Once","format":"html","content":"<p>1</p>","idempotency_key":"k-1"}`).id(t)
	if got := a.publish(t, "alice", `{"title":"Once","format":"html","content":"<p>2</p>","idempotency_key":"k-1"}`); !got.refused("idempotency_conflict") {
		t.Fatalf("within the window: %s", got.Text)
	}
	db := testDB(t)
	if _, err := db.Exec(context.Background(), `UPDATE gateway_artifact_publishes SET created_at=now()-interval '25 hours'`); err != nil {
		t.Fatal(err)
	}
	if second := a.publish(t, "alice", `{"title":"Once","format":"html","content":"<p>2</p>","idempotency_key":"k-1"}`).id(t); second == first {
		t.Fatal("an expired key returned its old page")
	}
	a.publish(t, "bob", `{"title":"Bob","format":"html","content":"<p>b</p>","idempotency_key":"k-2"}`).id(t)
	if _, err := db.Exec(context.Background(), `UPDATE gateway_artifact_publishes SET created_at=now()-interval '25 hours'`); err != nil {
		t.Fatal(err)
	}
	for _, job := range eehooks.BackgroundJobs {
		job(context.Background(), serverHost{a.s})
	}
	var rows int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM gateway_artifact_publishes`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("expired keys left: %d (%v)", rows, err)
	}
}

// A key that holds mcp:artifacts acts as its owner: only who could grant
// the scope rotates it, now or on a schedule. A member with delegated
// keys:rotate and an organization admin are refused; the global
// administrator rotates it.
func TestArtifactsKeyRotationNeedsGrantorPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, func(c *config.Config) { c.Features["key_rotation"], c.Features["scheduled_key_rotation"] = true, true })
	a.artKey(t, "alice_only", a.acmeTeam, a.users["alice"], `["mcp:artifacts"]`)
	keyID := a.artIDs["alice_only"]
	if got := adminProviderRequest(a.s, "PUT", "/api/v1/admin/teams/"+a.acmeTeam+"/member-permissions", a.admin, a.csrf, `{"member_permissions":["keys:rotate"]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	rotate := `{"version":0,"overlap_seconds":0,"expires_at":"` + time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339) + `"}`
	for _, label := range []string{"bob", "acme_org"} {
		if got := adminProviderRequest(a.s, "POST", "/api/v1/admin/keys/"+keyID+"/rotate", a.cookies[label], cookieCSRF(a.cookies[label]), rotate); got.Code != 403 || !strings.Contains(got.Body.String(), "rotation_forbidden") {
			t.Errorf("%s rotated a key that holds mcp:artifacts: %d %s", label, got.Code, got.Body.String())
		}
	}
	schedule := `{"version":0,"credential_version":0,"activate_at":"` + time.Now().Add(72*time.Hour).UTC().Format(time.RFC3339Nano) + `","overlap_seconds":0}`
	if got := adminProviderRequest(a.s, "POST", "/api/v1/admin/keys/"+keyID+"/rotation-schedule", a.cookies["bob"], cookieCSRF(a.cookies["bob"]), schedule); got.Code != 403 || !strings.Contains(got.Body.String(), "rotation_forbidden") {
		t.Errorf("bob prepared a rotation of a key that holds mcp:artifacts: %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(a.s, "POST", "/api/v1/admin/keys/"+keyID+"/rotate", a.admin, a.csrf, rotate); got.Code != 201 {
		t.Fatalf("the global administrator: %d %s", got.Code, got.Body.String())
	}
}

// The memory a large publish takes stays a small multiple of its message:
// read once, decoded once, handed to the tool without being encoded and
// read again. The allocations of one publish of a 1 MiB page, as a client
// encodes it (each < and > escaped, about 3 MiB), are measured on the
// whole process and bounded at ten times the message (measured: 8.9).
func TestArtifactsLargePublishMemoryPostgres(t *testing.T) {
	// Under the race detector sync.Pool drops a share of what it is given
	// on purpose, so pooled buffers are allocated again and the ratio
	// measures the detector (10.1 in the daily -race run, 2026-12-14),
	// not the publish; every run without it keeps the bound.
	if quotaRaceDetectorEnabled {
		t.Skip("allocation ratio is not the code's under the race detector")
	}
	a := artFixture(t)
	a.on(t, nil)
	page := strings.Repeat("<p>row</p>", 100<<10)
	args, _ := json.Marshal(map[string]any{"title": "Memory", "format": "html", "content": page})
	message := `{"jsonrpc":"2.0","id":51,"method":"tools/call","params":{"name":"artifact_publish","arguments":` + string(args) + `}}`
	session, _ := a.session(t, mgmtPath, a.art["alice"])
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	got := postMetered(a.s, mgmtPath, a.art["alice"], session, strings.NewReader(message))
	runtime.ReadMemStats(&after)
	if reply := decodeRPC(t, got); reply.Error != nil {
		t.Fatal(reply.Error)
	}
	ratio := float64(after.TotalAlloc-before.TotalAlloc) / float64(len(message))
	t.Logf("a publish of a %d-byte message allocated %.1f times its size", len(message), ratio)
	if ratio > 10 {
		t.Fatalf("a large publish allocated %.1f times its message", ratio)
	}
}

// runJobs runs the background jobs once, as the replica host runs them.
func runJobs(host eehooks.Host) {
	for _, job := range eehooks.BackgroundJobs {
		job(context.Background(), host)
	}
}

// staleReplica is another replica of the same database that runs another
// configuration, as during a rolling deploy, loaded from its YAML at
// loaded.
type staleReplica struct {
	serverHost
	c      *config.Config
	loaded time.Time
}

func (h staleReplica) Running() *config.Config              { return h.c }
func (h staleReplica) Base() *config.Config                 { return h.c }
func (h staleReplica) ArtifactsPolicyLoaded() time.Duration { return time.Since(h.loaded) }

// restartReplica makes s a replica that has just started on its YAML.
func restartReplica(s *Server) {
	s.artifactsLoaded.Store(&artifactsPolicyLoad{id: s.base.Artifacts.Base().LinkPolicyID(), at: time.Now()})
}

// linked says whether a page still holds a public link.
func linked(t *testing.T, id string) bool {
	t.Helper()
	var held bool
	if err := testDB(t).QueryRow(context.Background(), `SELECT public_token IS NOT NULL FROM gateway_artifacts WHERE id=$1`, id).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

// copyObjects copies one bucket's objects to another, as an operator
// migrating a bucket does.
func copyObjects(from, to *objectStub) {
	from.mu.Lock()
	defer from.mu.Unlock()
	to.mu.Lock()
	defer to.mu.Unlock()
	for name, body := range from.objects {
		to.objects[name] = append([]byte(nil), body...)
	}
}

// Reads go to the store configured now, whatever store a page recorded: a
// configuration that spells the same bucket another way, and a bucket the
// objects were copied to, keep every page readable; an object that is not
// there is a storage failure. Before, any change of the recorded store's
// fingerprint took every page offline with 503.
func TestArtifactsReadsFollowTheConfiguredStorePostgres(t *testing.T) {
	a := artFixture(t)
	first := &objectStub{objects: map[string][]byte{}}
	storage := artObjectStore(t, first)
	a.on(t, func(c *config.Config) { c.Artifacts.Storage = storage })
	id := a.publish(t, "alice", `{"title":"Stored","format":"html","content":"<p>kept</p>"}`).id(t)
	same := storage
	same.ObjectStore.Endpoint += "/"
	editLiveConfig(a.s, func(c *config.Config) { c.Artifacts.Storage = same })
	if got := a.open("alice", "/artifacts/view/"+id); got.Code != 200 || !strings.Contains(got.Body.String(), "kept") {
		t.Fatalf("the same bucket spelled with a trailing slash: %d", got.Code)
	}
	if objects := a.artObjects(t); objects["other_store_pages"] != 0 || objects["orphaned"] != 0 {
		t.Fatalf("the same bucket counted as another: %v", objects)
	}
	second := &objectStub{objects: map[string][]byte{}}
	copyObjects(first, second)
	editLiveConfig(a.s, func(c *config.Config) { c.Artifacts.Storage = artObjectStore(t, second) })
	if got := a.open("alice", "/artifacts/view/"+id); got.Code != 200 || !strings.Contains(got.Body.String(), "kept") {
		t.Fatalf("a bucket the objects were copied to: %d", got.Code)
	}
	if objects := a.artObjects(t); objects["other_store_pages"] != 1 {
		t.Fatalf("a page of the bucket before is not reported: %v", objects)
	}
	second.mu.Lock()
	clear(second.objects)
	second.mu.Unlock()
	if got := a.open("alice", "/artifacts/view/"+id); got.Code != 503 {
		t.Fatalf("an object the store configured now does not hold: %d", got.Code)
	}
	if first.count() != 1 {
		t.Fatal("the bucket before was touched")
	}
}

// After an operator copied one bucket's objects to the one configured now,
// adopting that store binds its pages and its objects waiting for deletion
// to the store configured now, audited; a second call adopts nothing. The
// sweep then deletes the adopted objects from the store configured now,
// and a page's deletion deletes its object there. Only an editor of the
// settings adopts, never into the store it is, nor into the database.
func TestArtifactsAdoptAStoresObjectsPostgres(t *testing.T) {
	a := artFixture(t)
	first, second := &objectStub{objects: map[string][]byte{}}, &objectStub{objects: map[string][]byte{}}
	a.on(t, func(c *config.Config) { c.Artifacts.Storage = artObjectStore(t, first) })
	keep := a.publish(t, "alice", `{"title":"Keep","format":"html","content":"<p>keep</p>"}`).id(t)
	other := a.publish(t, "alice", `{"title":"Other","format":"html","content":"<p>one</p>"}`).id(t)
	first.failDeletes.Store(true)
	a.publish(t, "alice", `{"artifact_id":"`+other+`","title":"Other","format":"html","content":"<p>two</p>"}`).id(t)
	first.failDeletes.Store(false)
	copyObjects(first, second)
	editLiveConfig(a.s, func(c *config.Config) { c.Artifacts.Storage = artObjectStore(t, second) })
	if objects := a.artObjects(t); objects["orphaned"] != 1 || objects["other_store_pages"] != 2 {
		t.Fatalf("before the adoption: %v", objects)
	}
	list := a.objectList(t)
	if len(list) != 1 || list[0]["state"] != "orphaned" {
		t.Fatalf("the list: %v", list)
	}
	from := list[0]["store"].(string)
	got := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts/objects", a.admin, a.csrf, "")
	if !strings.Contains(got.Body.String(), `"other_stores":[{"store":"`+from+`","pages":2,"objects":1}]`) {
		t.Fatalf("the other stores: %s", got.Body.String())
	}
	adopt := func(cookie, store string) *httptest.ResponseRecorder {
		return adminProviderRequest(a.s, "POST", "/api/v1/admin/artifacts/objects/adopt", cookie, cookieCSRF(cookie), `{"store":"`+store+`"}`)
	}
	got = adopt(a.admin, from)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"pages":2`) || !strings.Contains(got.Body.String(), `"objects":1`) {
		t.Fatalf("the adoption: %d %s", got.Code, got.Body.String())
	}
	if again := adopt(a.admin, from); again.Code != 200 || !strings.Contains(again.Body.String(), `"pages":0`) || !strings.Contains(again.Body.String(), `"objects":0`) {
		t.Fatalf("a second adoption: %d %s", again.Code, again.Body.String())
	}
	db := testDB(t)
	var audits, rebound int
	if err := db.QueryRow(context.Background(), `SELECT count(*),COALESCE(sum(version),0) FROM gateway_control_audit WHERE action='artifacts.objects_adopted' AND target_id=$1`, from).Scan(&audits, &rebound); err != nil || audits != 1 || rebound != 3 {
		t.Fatalf("adoption audit rows: %d for %d rows (%v)", audits, rebound, err)
	}
	if objects := a.artObjects(t); objects["orphaned"] != 0 || objects["other_store_pages"] != 0 || objects["pending"] != 1 {
		t.Fatalf("after the adoption: %v", objects)
	}
	if _, err := db.Exec(context.Background(), `UPDATE gateway_artifact_pending_objects SET updated_at=now()-interval '10 minutes'`); err != nil {
		t.Fatal(err)
	}
	runJobs(serverHost{a.s})
	if second.dels.Load() != 1 || second.count() != 2 {
		t.Fatalf("the sweep after the adoption: %d deletes, %d objects", second.dels.Load(), second.count())
	}
	if got := a.call(t, a.art["alice"], "artifact_delete", `{"artifact_id":"`+keep+`"}`); got.IsError || second.dels.Load() != 2 || second.count() != 1 {
		t.Fatalf("a deletion after the adoption: %s, %d deletes", got.Text, second.dels.Load())
	}
	if first.dels.Load() != 0 {
		t.Fatal("the bucket before was touched")
	}
	settings := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, "")
	var current struct {
		Storage struct{ Store string } `json:"storage"`
	}
	if json.Unmarshal(settings.Body.Bytes(), &current) != nil || current.Storage.Store == "" {
		t.Fatal(settings.Body.String())
	}
	for store, want := range map[string]int{current.Storage.Store: 400, "not-a-store": 400} {
		if got := adopt(a.admin, store); got.Code != want {
			t.Errorf("adopting %q: %d %s", store, got.Code, got.Body.String())
		}
	}
	if got := adopt(a.cookies["bob"], from); got.Code != 403 {
		t.Errorf("a member adopted: %d", got.Code)
	}
	editLiveConfig(a.s, func(c *config.Config) { c.Artifacts.Storage = config.ArtifactStorage{} })
	if got := adopt(a.admin, from); got.Code != 409 || !strings.Contains(got.Body.String(), "no_object_store") {
		t.Errorf("adopting into the database: %d %s", got.Code, got.Body.String())
	}
}

// objectList is the list of pending objects, for the global administrator.
func (a *artWorld) objectList(t *testing.T) []map[string]any {
	t.Helper()
	got := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts/objects", a.admin, a.csrf, "")
	var out struct {
		Objects []map[string]any `json:"objects"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	return out.Objects
}

// The operator lists every object waiting for deletion, with its store,
// name, size and since, and deletes one of the store configured now at once,
// audited. A deletion the store refuses answers 503 and is retried by the
// sweep; one already gone answers deleted false; another store's object
// and a write that may still commit are refused with 409.
func TestArtifactsObjectsListAndDeletePostgres(t *testing.T) {
	a := artFixture(t)
	stub := &objectStub{objects: map[string][]byte{}}
	a.on(t, func(c *config.Config) { c.Artifacts.Storage = artObjectStore(t, stub) })
	id := a.publish(t, "alice", `{"title":"Gone","format":"html","content":"<p>gone</p>"}`).id(t)
	stub.failDeletes.Store(true)
	if got := a.call(t, a.art["alice"], "artifact_delete", `{"artifact_id":"`+id+`"}`); got.IsError {
		t.Fatal(got.Text)
	}
	list := a.objectList(t)
	if len(list) != 1 || list[0]["state"] != "failed" || list[0]["size_bytes"] != float64(len("<p>gone</p>")) || list[0]["reason"] != "delete" || list[0]["since"] == "" ||
		!strings.HasPrefix(list[0]["name"].(string), "gw/artifacts/"+id+"/") {
		t.Fatalf("the list: %v", list)
	}
	name := list[0]["name"].(string)
	remove := func(cookie, name string) *httptest.ResponseRecorder {
		return adminProviderRequest(a.s, "DELETE", "/api/v1/admin/artifacts/objects?name="+url.QueryEscape(name), cookie, cookieCSRF(cookie), "")
	}
	if got := remove(a.admin, name); got.Code != 503 || !strings.Contains(got.Body.String(), "object_store_unavailable") {
		t.Fatalf("a deletion the store refused: %d %s", got.Code, got.Body.String())
	}
	stub.failDeletes.Store(false)
	if got := remove(a.cookies["bob"], name); got.Code != 403 {
		t.Fatalf("a member deleted an object: %d", got.Code)
	}
	if got := remove(a.admin, name); got.Code != 200 || !strings.Contains(got.Body.String(), `"deleted":true`) || stub.count() != 0 {
		t.Fatalf("the deletion: %d %s (%d objects)", got.Code, got.Body.String(), stub.count())
	}
	if got := remove(a.admin, name); got.Code != 200 || !strings.Contains(got.Body.String(), `"deleted":false`) {
		t.Fatalf("a second deletion: %d %s", got.Code, got.Body.String())
	}
	db := testDB(t)
	var audits int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action='artifacts.object_deleted' AND target_id=$1`, name).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("deletion audit rows: %d (%v)", audits, err)
	}
	// A write just recorded (with no store: the store configured now) and
	// an object of another store.
	if _, err := db.Exec(context.Background(), `INSERT INTO gateway_artifact_pending_objects(storage_key,reason,store) VALUES('gw/artifacts/inflight/x','write',''),('gw/artifacts/elsewhere/x','replace','0123456789abcdef0123456789abcdef')`); err != nil {
		t.Fatal(err)
	}
	for name, code := range map[string]string{"gw/artifacts/inflight/x": "object_write_in_flight", "gw/artifacts/elsewhere/x": "object_in_other_store"} {
		if got := remove(a.admin, name); got.Code != 409 || !strings.Contains(got.Body.String(), code) {
			t.Errorf("%s: %d %s", name, got.Code, got.Body.String())
		}
	}
	states := map[string]any{}
	for _, o := range a.objectList(t) {
		states[o["name"].(string)] = o["state"]
	}
	if states["gw/artifacts/inflight/x"] != "pending" || states["gw/artifacts/elsewhere/x"] != "orphaned" {
		t.Fatalf("states: %v", states)
	}
}

// Rows written before stores were recorded (a page's store unset, a
// pending object's store empty) belong to the store configured now: counted
// as pending there, not orphaned, deleted from it by the sweep, and a page's
// deletion deletes its object there.
func TestArtifactsObjectsBeforeStoresBelongToTheStoreConfiguredPostgres(t *testing.T) {
	a := artFixture(t)
	stub := &objectStub{objects: map[string][]byte{}}
	a.on(t, func(c *config.Config) { c.Artifacts.Storage = artObjectStore(t, stub) })
	id := a.publish(t, "alice", `{"title":"Old","format":"html","content":"<p>old</p>"}`).id(t)
	db := testDB(t)
	stub.mu.Lock()
	stub.objects["/pages-bucket/gw/artifacts/old/obj"] = []byte("old")
	stub.mu.Unlock()
	if _, err := db.Exec(context.Background(), `UPDATE gateway_artifacts SET storage_store=NULL WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(context.Background(), `INSERT INTO gateway_artifact_pending_objects(storage_key,reason,store,updated_at) VALUES('gw/artifacts/old/obj','replace','',now()-interval '10 minutes')`); err != nil {
		t.Fatal(err)
	}
	if objects := a.artObjects(t); objects["pending"] != 1 || objects["orphaned"] != 0 || objects["other_store_pages"] != 0 {
		t.Fatalf("rows from before stores: %v", objects)
	}
	runJobs(serverHost{a.s})
	if stub.dels.Load() != 1 || stub.count() != 1 {
		t.Fatalf("the sweep of an object from before stores: %d deletes, %d objects", stub.dels.Load(), stub.count())
	}
	if got := a.call(t, a.art["alice"], "artifact_delete", `{"artifact_id":"`+id+`"}`); got.IsError || stub.dels.Load() != 2 || stub.count() != 0 {
		t.Fatalf("the deletion of a page from before stores: %s, %d deletes", got.Text, stub.dels.Load())
	}
}

// Two policy versions during a rolling deploy: a replica still on an older
// policy that disallows public links never revokes a link a newer policy
// allowed, while a newer policy that disallows them revokes the links older
// replicas made. A deploy that goes back to the older policy makes it the
// newest again: the replicas of the policy it leaves never revoke a link
// its replicas make. With the epoch a policy first had, they revoked them.
func TestArtifactsPublicLinksFollowTheNewestPolicyPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, func(c *config.Config) { c.Artifacts.PublicLinks, c.Artifacts.MaxAudience = true, "public" })
	older := testConfigCopy(a.s.config.Load())
	older.Artifacts.PublicLinks = false
	leaving := staleReplica{serverHost{a.s}, older, time.Now().Add(-time.Minute)}
	runJobs(leaving)
	id := a.publish(t, "alice", `{"title":"Launch","format":"html","content":"<p>launch</p>","visibility":"public"}`).id(t)
	link := func() string {
		t.Helper()
		got := a.call(t, a.art["alice"], "artifact_share", `{"artifact_id":"`+id+`","visibility":"public"}`)
		url, _ := got.Structured["public_url"].(string)
		if got.IsError || url == "" || a.open("", url).Code != 200 {
			t.Fatalf("a public link: %s", got.Text)
		}
		return url
	}
	url := link()
	runJobs(leaving)
	if got := a.open("", url); got.Code != 200 {
		t.Fatalf("a replica on an older policy revoked a newer link: %d", got.Code)
	}
	newer := testConfigCopy(a.s.config.Load())
	newer.Artifacts.PublicLinks, newer.Artifacts.MaxAudience = false, "organization"
	deployed := staleReplica{serverHost{a.s}, newer, time.Now()}
	runJobs(deployed)
	if got := a.open("", url); got.Code != 404 {
		t.Fatalf("a newer policy left a link an older replica made: %d", got.Code)
	}
	// The deploy goes back to the policy that allows links: a replica
	// starts on it while the newer policy's replicas still run.
	restartReplica(a.s)
	url = link()
	runJobs(deployed)
	runJobs(serverHost{a.s})
	if got := a.open("", url); got.Code != 200 {
		t.Fatalf("a replica on the policy the deploy left revoked a link of the policy it went back to: %d", got.Code)
	}
}

// A replica on an older policy that started before a newer policy made a
// public link, and runs its first background job only then, keeps the
// epoch its policy already had, kept in the database, and never revokes
// the link. Taken in memory at a replica's first job, its epoch was newer
// than the link, and it revoked it. (A replica that starts on the older
// policy after the newer one is deployed is a deploy that goes back to it:
// TestArtifactsPublicLinksFollowTheNewestPolicyPostgres.)
func TestArtifactsPublicLinkSurvivesAStaleReplicaStartPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, func(c *config.Config) { c.Artifacts.PublicLinks, c.Artifacts.MaxAudience = true, "public" })
	older := testConfigCopy(a.s.config.Load())
	older.Artifacts.PublicLinks = false
	runJobs(staleReplica{serverHost{a.s}, older, time.Now().Add(-time.Minute)})
	// A replica on the older policy that has not run its first job yet.
	starting := staleReplica{serverHost{a.s}, testConfigCopy(older), time.Now().Add(-time.Second)}
	id := a.publish(t, "alice", `{"title":"Launch","format":"html","content":"<p>launch</p>","visibility":"public"}`).id(t)
	got := a.call(t, a.art["alice"], "artifact_share", `{"artifact_id":"`+id+`","visibility":"public"}`)
	link, _ := got.Structured["public_url"].(string)
	if got.IsError || link == "" || a.open("", link).Code != 200 {
		t.Fatalf("a public link: %s", got.Text)
	}
	runJobs(starting)
	if got := a.open("", link); got.Code != 200 {
		t.Fatalf("a replica on the older policy, its first job after the link, revoked it: %d", got.Code)
	}
}

// A deploy that goes back to a policy that disallows public links revokes,
// as soon as its first replica runs, the links the policy it leaves made,
// and turning public links on again revives none. With the epoch the
// policy first had, it revoked them only once no replica ran the other
// policy for five minutes, and a link still standing then came back.
func TestArtifactsReturningRestrictivePolicyRevokesAtOncePostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, func(c *config.Config) { c.Artifacts.PublicLinks, c.Artifacts.MaxAudience = true, "public" })
	restrictive := testConfigCopy(a.s.config.Load())
	restrictive.Artifacts.PublicLinks = false
	runJobs(staleReplica{serverHost{a.s}, restrictive, time.Now().Add(-time.Minute)})
	id := a.publish(t, "alice", `{"title":"Launch","format":"html","content":"<p>launch</p>","visibility":"public"}`).id(t)
	got := a.call(t, a.art["alice"], "artifact_share", `{"artifact_id":"`+id+`","visibility":"public"}`)
	link, _ := got.Structured["public_url"].(string)
	if got.IsError || link == "" || a.open("", link).Code != 200 {
		t.Fatalf("a public link: %s", got.Text)
	}
	// The first replica of the deploy that goes back, while the replicas of
	// the policy that allows links still run.
	runJobs(staleReplica{serverHost{a.s}, testConfigCopy(restrictive), time.Now()})
	if linked(t, id) {
		t.Fatal("a deploy back to a policy that disallows public links left a link of the policy it leaves")
	}
	// This replica still allows public links: the link stays gone.
	runJobs(serverHost{a.s})
	if got := a.open("", link); got.Code != 404 {
		t.Fatalf("a revoked link came back: %d", got.Code)
	}
}

// A revert of the stored policy during a rolling deploy of the YAML, sent
// to a replica still on the old YAML, neither revokes the links of the new
// YAML nor makes the old one the newest: once no replica runs the stored
// policy, the new YAML's replicas decide. The revert used to revoke, in
// its own transaction, every link the old YAML disallows.
func TestArtifactsRevertDuringAYAMLDeployKeepsTheNewYAMLPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, nil)
	// This replica runs the old YAML, which disallows public links; the new
	// one allows them.
	runJobs(serverHost{a.s})
	newYAML := testConfigCopy(a.s.config.Load())
	newYAML.Artifacts.PublicLinks, newYAML.Artifacts.MaxAudience = true, "public"
	deploying := staleReplica{serverHost{a.s}, newYAML, time.Now()}
	runJobs(deploying)
	var stored config.ArtifactsPolicy
	a.policy(t, func(p *config.ArtifactsPolicy) {
		p.PublicLinks, p.MaxAudience = true, "public"
		p.AudienceCaps.Teams = map[string]string{a.acmeTeam2: "team"}
		stored = *p
	})
	id := a.publish(t, "alice", `{"title":"Launch","format":"html","content":"<p>launch</p>","visibility":"public"}`).id(t)
	if got := a.call(t, a.art["alice"], "artifact_share", `{"artifact_id":"`+id+`","visibility":"public"}`); got.IsError || !linked(t, id) {
		t.Fatalf("a public link: %s", got.Text)
	}
	settings := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, "")
	var current struct {
		Version int64 `json:"version"`
	}
	if settings.Code != 200 || json.Unmarshal(settings.Body.Bytes(), &current) != nil {
		t.Fatal(settings.Code, settings.Body.String())
	}
	if got := adminProviderRequest(a.s, "DELETE", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, `{"version":`+strconv.FormatInt(current.Version, 10)+`}`); got.Code != 204 {
		t.Fatalf("revert: %d %s", got.Code, got.Body.String())
	}
	runJobs(serverHost{a.s})
	runJobs(deploying)
	if !linked(t, id) {
		t.Fatal("the revert revoked a link the new YAML allows")
	}
	// No replica has run the stored policy for six minutes.
	if _, err := testDB(t).Exec(context.Background(), `UPDATE gateway_artifact_link_policies SET seen_at=now()-interval '6 minutes',alive_since=LEAST(alive_since,now()-interval '6 minutes') WHERE policy=$1`, stored.LinkPolicyID()); err != nil {
		t.Fatal(err)
	}
	runJobs(serverHost{a.s})
	runJobs(deploying)
	if !linked(t, id) {
		t.Fatal("the old YAML became the newest policy and revoked a link the new YAML allows")
	}
}

// The pending objects and the store's ID name pages and stores of every
// organization: only the global operator who edits the settings
// (features:manage) lists them. A member, a team viewer, a team admin and
// the admin of another organization are refused the list, and read the
// settings, when they may, without the counts and the store's ID.
func TestArtifactsObjectsOnlyForTheOperatorPostgres(t *testing.T) {
	a := artFixture(t)
	stub := &objectStub{objects: map[string][]byte{}}
	a.on(t, func(c *config.Config) { c.Artifacts.Storage = artObjectStore(t, stub) })
	id := a.publish(t, "dave", `{"title":"Globex plan","format":"html","content":"<p>globex</p>"}`).id(t)
	stub.failDeletes.Store(true)
	if got := a.call(t, a.art["dave"], "artifact_delete", `{"artifact_id":"`+id+`"}`); got.IsError {
		t.Fatal(got.Text)
	}
	if list := a.objectList(t); len(list) != 1 || !strings.Contains(list[0]["name"].(string), id) {
		t.Fatalf("the operator's list: %v", list)
	}
	for _, label := range []string{"bob", "acme_viewer", "acme_admin", "acme_org"} {
		cookie := a.cookies[label]
		if got := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts/objects", cookie, cookieCSRF(cookie), ""); got.Code != 403 || strings.Contains(got.Body.String(), id) {
			t.Errorf("%s listed the objects: %d %s", label, got.Code, got.Body.String())
		}
		got := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts/settings", cookie, cookieCSRF(cookie), "")
		if body := got.Body.String(); got.Code == 200 && (strings.Contains(body, `"objects"`) || strings.Contains(body, `"store"`)) {
			t.Errorf("%s read the objects with the settings: %s", label, body)
		}
	}
	got := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, "")
	if body := got.Body.String(); got.Code != 200 || !strings.Contains(body, `"objects":{"pending":1,`) || !strings.Contains(body, `"store":"`) {
		t.Fatalf("the operator's settings: %d %s", got.Code, body)
	}
}

// An operator's deletion of an object a page still holds leaves it in the
// store and only forgets the record: the answer says forgotten, not
// deleted, and the audit row, written with the record's removal, is
// artifacts.object_forgotten. A second call finds no record and writes no
// second row.
func TestArtifactsObjectAPageHoldsIsForgottenPostgres(t *testing.T) {
	a := artFixture(t)
	stub := &objectStub{objects: map[string][]byte{}}
	a.on(t, func(c *config.Config) { c.Artifacts.Storage = artObjectStore(t, stub) })
	id := a.publish(t, "alice", `{"title":"Held","format":"html","content":"<p>held</p>"}`).id(t)
	ctx := context.Background()
	db := testDB(t)
	var name string
	if err := db.QueryRow(ctx, `SELECT storage_key FROM gateway_artifacts WHERE id=$1`, id).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO gateway_artifact_pending_objects(storage_key,reason,store,updated_at) VALUES($1,'replace','',now()-interval '10 minutes')`, name); err != nil {
		t.Fatal(err)
	}
	objects := stub.count()
	for call, want := range []string{`"deleted":false,"forgotten":true`, `"deleted":false,"forgotten":false`} {
		got := adminProviderRequest(a.s, "DELETE", "/api/v1/admin/artifacts/objects?name="+url.QueryEscape(name), a.admin, a.csrf, "")
		if got.Code != 200 || !strings.Contains(got.Body.String(), want) || stub.count() != objects || stub.dels.Load() != 0 {
			t.Fatalf("call %d: %d %s (%d objects, %d deletes)", call+1, got.Code, got.Body.String(), stub.count(), stub.dels.Load())
		}
	}
	var actions string
	if err := db.QueryRow(ctx, `SELECT COALESCE(string_agg(action,','),'') FROM gateway_control_audit WHERE target_id=$1`, name).Scan(&actions); err != nil || actions != "artifacts.object_forgotten" {
		t.Fatalf("audit rows: %q (%v)", actions, err)
	}
}

// mayPublish decides from the first part of a message alone: only a
// tools/call of the tool, named before its arguments, takes the large read;
// padding before the name, a name after the arguments, the method after the
// params, another method or tool and a batch are refused.
func TestMayPublishDecidesFromTheFirstPart(t *testing.T) {
	pad := strings.Repeat("x", 80<<10)
	for _, tc := range []struct {
		name, msg string
		rpc, want bool
	}{
		{"named first", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"artifact_publish","arguments":{"content":"` + pad + `"}}}`, true, true},
		{"meta before the name", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":{"progressToken":1},"name":"artifact_publish","arguments":{"content":"` + pad + `"}}}`, true, true},
		{"leading padding", `{"jsonrpc":"2.0","pad":"` + pad + `","method":"tools/call","params":{"name":"artifact_publish"}}`, true, false},
		{"padding before the name", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":{"p":"` + pad + `"},"name":"artifact_publish"}}`, true, false},
		{"name after the arguments", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"arguments":{"content":"` + pad + `"},"name":"artifact_publish"}}`, true, false},
		{"params before the method", `{"jsonrpc":"2.0","id":1,"params":{"name":"artifact_publish","arguments":{"content":"` + pad + `"}},"method":"tools/call"}`, true, false},
		{"another method", `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"name":"artifact_publish","uri":"` + pad + `"}}`, true, false},
		{"another tool", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"artifact_list","arguments":{"q":"` + pad + `"}}}`, true, false},
		{"a batch", `[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"artifact_publish","arguments":{"content":"` + pad + `"}}}]`, true, false},
		{"a body named first", `{"name":"artifact_publish","arguments":{"content":"` + pad + `"}}`, false, true},
		{"a body named after its arguments", `{"arguments":{"content":"` + pad + `"},"name":"artifact_publish"}`, false, false},
		{"a body with padding", `{"pad":"` + pad + `","name":"artifact_publish"}`, false, false},
	} {
		prefix := []byte(tc.msg)
		if len(prefix) > mcpMessageBytes+1 {
			prefix = prefix[:mcpMessageBytes+1]
		}
		if got := mayPublish(prefix, tc.rpc, artifactPublishTool); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

// One key holds at most half of the large-publish slots, rounded up: with
// two, a key reading one large publish is refused a second at once (503,
// Retry-After), while another key's is read.
func TestArtifactsLargePublishesFairPerKeyPostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, nil)
	old := mcpAdmissionWait
	mcpAdmissionWait = 100 * time.Millisecond
	t.Cleanup(func() { mcpAdmissionWait = old })
	got := adminProviderRequest(a.s, "GET", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, "")
	var settings struct {
		Version   int64          `json:"version"`
		Artifacts map[string]any `json:"artifacts"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &settings) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	settings.Artifacts["max_concurrent_large_publishes"] = 2
	raw, _ := json.Marshal(map[string]any{"version": settings.Version, "artifacts": settings.Artifacts})
	if put := adminProviderRequest(a.s, "PUT", "/api/v1/admin/artifacts/settings", a.admin, a.csrf, string(raw)); put.Code != 204 {
		t.Fatalf("the setting: %d %s", put.Code, put.Body.String())
	}
	session, _ := a.session(t, mgmtPath, a.art["alice"])
	slow := newMeteredBody(largePublish(61, 300<<10), 150<<10)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- postMetered(a.s, mgmtPath, a.art["alice"], session, slow) }()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case <-slow.passed:
	case <-timer.C:
		t.Fatal("the first large publish never read past 150 KiB")
	}
	busy := postMetered(a.s, mgmtPath, a.art["alice"], session, strings.NewReader(largePublish(62, 300<<10)))
	if busy.Code != 503 || !strings.Contains(busy.Body.String(), "artifact_publish_busy") || busy.Header().Get("Retry-After") != "1" {
		t.Errorf("a second large publish of the same key: %d %v %.300s", busy.Code, busy.Header(), busy.Body.String())
	}
	bobSession, _ := a.session(t, mgmtPath, a.art["bob"])
	if other := decodeRPC(t, postMetered(a.s, mgmtPath, a.art["bob"], bobSession, strings.NewReader(largePublish(63, 300<<10)))); other.Error != nil {
		t.Errorf("another key's large publish: %+v", other.Error)
	}
	close(slow.release)
	if first := decodeRPC(t, <-done); first.Error != nil {
		t.Fatalf("the first large publish: %+v", first.Error)
	}
}

// A key that holds mcp:artifacts is rotated only by who could grant the
// scope, and a key outside the actor's reach is not found, whatever it
// holds: the scope is checked after the actor's reach, on the rotation, its
// schedule and the schedule's confirmation, so a refusal never tells a
// member what another organization's key holds.
func TestArtifactsKeyRotationReachBeforeScopePostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, func(c *config.Config) { c.Features["key_rotation"], c.Features["scheduled_key_rotation"] = true, true })
	a.artKey(t, "alice_only", a.acmeTeam, a.users["alice"], `["mcp:artifacts"]`)
	a.artKey(t, "dave_only", a.globexTeam, a.users["dave"], `["mcp:artifacts"]`)
	if got := adminProviderRequest(a.s, "PUT", "/api/v1/admin/teams/"+a.acmeTeam+"/member-permissions", a.admin, a.csrf, `{"member_permissions":["keys:rotate"]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	bob := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(a.s, method, path, a.cookies["bob"], cookieCSRF(a.cookies["bob"]), body)
	}
	rotate := `{"version":0,"overlap_seconds":0,"expires_at":"` + time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339) + `"}`
	schedule := `{"version":0,"credential_version":0,"activate_at":"` + time.Now().Add(72*time.Hour).UTC().Format(time.RFC3339Nano) + `","overlap_seconds":0}`
	for key, want := range map[string]int{"alice_only": 403, "dave_only": 404} {
		id := a.artIDs[key]
		if got := bob("POST", "/api/v1/admin/keys/"+id+"/rotate", rotate); got.Code != want {
			t.Errorf("rotating %s: %d %s", key, got.Code, got.Body.String())
		}
		if got := bob("POST", "/api/v1/admin/keys/"+id+"/rotation-schedule", schedule); got.Code != want {
			t.Errorf("scheduling %s: %d %s", key, got.Code, got.Body.String())
		}
		prepared := adminProviderRequest(a.s, "POST", "/api/v1/admin/keys/"+id+"/rotation-schedule", a.admin, a.csrf, schedule)
		var staged struct {
			Schedule struct {
				Version int64 `json:"version"`
			} `json:"schedule"`
			Nonce string `json:"confirmation_nonce"`
		}
		if prepared.Code != 201 || json.Unmarshal(prepared.Body.Bytes(), &staged) != nil || staged.Nonce == "" {
			t.Fatalf("the administrator's schedule of %s: %d %s", key, prepared.Code, prepared.Body.String())
		}
		if got := bob("POST", "/api/v1/admin/keys/"+id+"/rotation-schedule/confirm", `{"version":`+strconv.FormatInt(staged.Schedule.Version, 10)+`,"confirmation_nonce":"`+staged.Nonce+`"}`); got.Code != want {
			t.Errorf("confirming %s: %d %s", key, got.Code, got.Body.String())
		}
	}
}

// The ui:// resources fill their page: a library whose newest pages are too
// large to be resources still lists the older ones that fit.
func TestArtifactsResourcesFillTheirPagePostgres(t *testing.T) {
	a := artFixture(t)
	a.on(t, func(c *config.Config) {
		c.Features["mcp_apps"] = true
		c.MCPExecution.Apps.MaxResourceBytes = 1024
	})
	if _, err := testDB(t).Exec(context.Background(), `INSERT INTO gateway_artifacts(id,owner_user_id,organization_id,team_id,title,format,visibility,content,content_sha256,size_bytes,updated_at)
SELECT 'art_'||lpad(to_hex(n),24,'0'),$1,$2,$3,'Page '||n,'html','private','x',repeat('a',64),CASE WHEN n>5 THEN 2048 ELSE 10 END,now()-make_interval(secs=>100-n) FROM generate_series(1,60) n`, a.users["alice"], a.acme, a.acmeTeam); err != nil {
		t.Fatal(err)
	}
	host, _ := appSession(t, a.s, mgmtPath, a.art["alice"], true)
	listing := a.rpc(t, mgmtPath, a.art["alice"], host, "resources/list", `{}`)
	var out struct {
		Resources []struct{ URI string } `json:"resources"`
	}
	if listing.Error != nil || json.Unmarshal(listing.Result, &out) != nil || len(out.Resources) != 5 {
		t.Fatalf("resources/list: %s %+v", listing.Result, listing.Error)
	}
}
