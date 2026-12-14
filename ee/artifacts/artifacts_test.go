package artifacts

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
)

// The module registers its tools, resources and routes when it is linked
// in; the end-to-end tests drive them in internal/gateway.
func TestHooksRegistered(t *testing.T) {
	if eehooks.ArtifactTools == nil || eehooks.ArtifactResources == nil || eehooks.ReadArtifactResource == nil {
		t.Fatal("the artifacts module did not set its hooks")
	}
	want := map[string]bool{"GET /api/admin/artifacts": false, "PUT /api/admin/artifacts/settings": false, "DELETE /api/admin/artifacts/{id}": false}
	for _, r := range eehooks.ArtifactAdminRoutes {
		if _, ok := want[r.Pattern]; ok {
			want[r.Pattern] = true
		}
	}
	views := 0
	for _, r := range eehooks.ArtifactViewRoutes {
		if strings.HasPrefix(r.Pattern, "GET /artifacts/") {
			views++
		}
	}
	for pattern, seen := range want {
		if !seen {
			t.Fatal("route not registered:", pattern)
		}
	}
	if views != 2 {
		t.Fatal("viewer routes:", views)
	}
}

// The tools carry the bounds in force in their schemas, and their
// annotations say what they do.
func TestToolSchemasFollowThePolicy(t *testing.T) {
	c := &config.Config{}
	invites := 3
	c.Artifacts = config.ArtifactsConfig{MaxContentBytes: 4096, MaxTitleChars: 50, MaxInvites: &invites}
	byName := map[string]eehooks.ArtifactTool{}
	for _, tool := range tools(c) {
		byName[tool.Name] = tool
	}
	if len(byName) != 5 {
		t.Fatal("tools:", len(byName))
	}
	props := byName["artifact_publish"].Schema["properties"].(map[string]any)
	if !strings.Contains(props["content"].(map[string]any)["description"].(string), "4096 UTF-8 bytes") || props["title"].(map[string]any)["maxLength"] != 50 || props["share_with"].(map[string]any)["maxItems"] != 3 {
		t.Fatalf("publish schema: %+v", props)
	}
	if !byName["artifact_delete"].Destructive || !byName["artifact_list"].ReadOnly || !byName["artifact_find"].ReadOnly || byName["artifact_publish"].ReadOnly {
		t.Fatal("annotations")
	}
	member := eehooks.ArtifactActor{UserID: "usr_1", Publish: true, Share: true}
	viewer := eehooks.ArtifactActor{UserID: "usr_2"}
	if !byName["artifact_publish"].Offered(member) || byName["artifact_publish"].Offered(viewer) || byName["artifact_share"].Offered(viewer) || !byName["artifact_list"].Offered(viewer) {
		t.Fatal("offered")
	}
}

// Markdown is rendered as text: every byte of the source is escaped
// before markup is added, and no link, image or attribute is produced.
func TestMarkdownIsText(t *testing.T) {
	doc := markdownDocument("T <x>", "# Head <b>\n\nA **bold** and *em* and `<code>`.\n\n<script>alert(1)</script>\n<img src=x onerror=alert(1)>\n[link](javascript:alert(1)) ![i](http://x/i.png)\n\n- one\n- two\n\n1. first\n2. second\n\n> quote\n\n---\n\n```\n<raw>&\n```\n")
	for _, want := range []string{"<title>T &lt;x&gt;</title>", "<h1>Head &lt;b&gt;</h1>", "<strong>bold</strong>", "<em>em</em>", "<code>&lt;code&gt;</code>", "&lt;script&gt;alert(1)&lt;/script&gt;", "&lt;img src=x onerror=alert(1)&gt;",
		"[link](javascript:alert(1))", "<ul><li>one</li><li>two</li></ul>", "<ol><li>first</li><li>second</li></ol>", "<blockquote>quote</blockquote>", "<hr>", "<pre><code>&lt;raw&gt;&amp;</code></pre>"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("missing %q in %s", want, doc)
		}
	}
	for _, refused := range []string{"<script", "<img", "<a ", "href", "src=\"", "onerror=\""} {
		if strings.Contains(doc, refused) {
			t.Fatalf("produced %q: %s", refused, doc)
		}
	}
}

// The shell has no script of its own; the page is escaped into the inner
// frame, inside the outer one.
func TestShellFramesThePage(t *testing.T) {
	page := `"><script>top.location='//x'</script>`
	out := shell(storeArtifact("html", `Title "x" <y>`), page, false)
	if strings.Contains(out, "<script") || strings.Contains(out, `"x"`) {
		t.Fatal(out)
	}
	if strings.Count(out, "<iframe ") != 1 || !strings.Contains(out, `<iframe sandbox="allow-scripts" referrerpolicy="no-referrer"`) {
		t.Fatal("the shell frames the page once, sandboxed:", out)
	}
}

// A public link's views are counted per address and minute, in memory,
// with a bounded number of addresses.
func TestViewLimiter(t *testing.T) {
	l := &viewLimiter{}
	at := time.Unix(1_800_000_000, 0)
	for i := 0; i < 2; i++ {
		if !l.admit("a", 2, at) {
			t.Fatal("within the limit")
		}
	}
	if l.admit("a", 2, at) || !l.admit("b", 2, at) {
		t.Fatal("past the limit, or another address held")
	}
	if !l.admit("a", 2, at.Add(time.Minute)) {
		t.Fatal("the next minute")
	}
	// Past viewLimiterAddresses in a minute, a new address is still
	// admitted: the oldest one tracked is forgotten instead, so a burst of
	// addresses never locks every other reader out.
	next := at.Add(2 * time.Minute)
	if !l.admit("first", 1, next) {
		t.Fatal("the first address of the minute")
	}
	for i := 1; i < viewLimiterAddresses; i++ {
		l.admit("10.0."+strconv.Itoa(i/256)+"."+strconv.Itoa(i%256), 1, next)
	}
	if !l.admit("new", 1, next) {
		t.Fatal("an address past the bound was refused")
	}
	if l.admit("new", 1, next) {
		t.Fatal("the new address is not counted")
	}
	if !l.admit("first", 1, next) {
		t.Fatal("the oldest address was not the one forgotten")
	}
}

// An IPv6 client changes its address within its /64 at will: the limiter
// counts the /64, while IPv4 addresses and other /64s count apart.
func TestViewLimiterGroupsIPv6(t *testing.T) {
	l := &viewLimiter{}
	at := time.Unix(1_800_000_000, 0)
	if !l.admit("2001:db8:1:2::1", 1, at) || l.admit("2001:db8:1:2:ffff::9", 1, at) {
		t.Fatal("two addresses of one /64 counted apart")
	}
	if !l.admit("2001:db8:1:3::1", 1, at) || !l.admit("192.0.2.1", 1, at) || !l.admit("192.0.2.2", 1, at) {
		t.Fatal("another /64 or an IPv4 address shared a count")
	}
	if !l.admit("::ffff:198.51.100.7", 1, at) || l.admit("198.51.100.7", 1, at) {
		t.Fatal("an IPv4-mapped address counted apart from its IPv4 address")
	}
}

// stubStore is one engine's object API in memory, checking how each
// request authenticates.
type stubStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	bad     int
	check   func(r *http.Request) bool
	key     func(r *http.Request) string
}

func (s *stubStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.check(r) {
		s.bad++
		w.WriteHeader(403)
		return
	}
	key := s.key(r)
	switch r.Method {
	case "PUT", "POST":
		body, _ := io.ReadAll(r.Body)
		s.objects[key] = body
		w.WriteHeader(200)
	case "GET":
		body, ok := s.objects[key]
		if !ok {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write(body)
	case "DELETE":
		if _, ok := s.objects[key]; !ok {
			w.WriteHeader(404)
			return
		}
		delete(s.objects, key)
		w.WriteHeader(204)
	}
}

type staticAWS struct{ creds cloudauth.AWSCredentials }

func (s staticAWS) Credentials(context.Context) (cloudauth.AWSCredentials, error) {
	return s.creds, nil
}

type staticToken string

func (s staticToken) Token(context.Context) (string, error) { return string(s), nil }

func randomText(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Each engine writes, reads and deletes an object with its own request
// shape and authentication; a delete of an object already gone succeeds,
// and a refusal is a fixed error class.
func TestObjectStoreEngines(t *testing.T) {
	token := randomText(16)
	creds := cloudauth.AWSCredentials{AccessKeyID: strings.ToUpper(randomText(10)), SecretAccessKey: randomText(20)}
	awsCredentials = func(string, string, string) cloudauth.AWSSource { return staticAWS{creds} }
	googleTokens = func() cloudauth.TokenSource { return staticToken(token) }
	azureTokens = func(string) cloudauth.TokenSource { return staticToken(token) }
	bearer := func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer "+token }
	for _, tc := range []struct {
		engine string
		check  func(r *http.Request) bool
		key    func(r *http.Request) string
		cfg    func(url string) config.ArtifactObjectStore
	}{
		{"s3", func(r *http.Request) bool {
			return strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential="+creds.AccessKeyID+"/") && r.Header.Get("X-Amz-Content-Sha256") != ""
		}, func(r *http.Request) string { return strings.TrimPrefix(r.URL.Path, "/pages-bucket/") },
			func(url string) config.ArtifactObjectStore {
				return config.ArtifactObjectStore{Engine: "s3", Bucket: "pages-bucket", Region: "eu-west-1", Endpoint: url, AllowInsecureHTTP: true}
			}},
		{"gcs", bearer, func(r *http.Request) string {
			if name := r.URL.Query().Get("name"); name != "" {
				return name
			}
			return strings.TrimPrefix(r.URL.Path, "/storage/v1/b/pages-bucket/o/")
		}, func(url string) config.ArtifactObjectStore {
			return config.ArtifactObjectStore{Engine: "gcs", Bucket: "pages-bucket", Endpoint: url, AllowInsecureHTTP: true}
		}},
		{"azure_blob", func(r *http.Request) bool {
			return bearer(r) && r.Header.Get("x-ms-version") != "" && (r.Method != "PUT" || r.Header.Get("x-ms-blob-type") == "BlockBlob")
		}, func(r *http.Request) string { return strings.TrimPrefix(r.URL.Path, "/pages/") },
			func(url string) config.ArtifactObjectStore {
				return config.ArtifactObjectStore{Engine: "azure_blob", AccountURL: url, Container: "pages", AllowInsecureHTTP: true}
			}},
	} {
		t.Run(tc.engine, func(t *testing.T) {
			stub := &stubStore{objects: map[string][]byte{}, check: tc.check, key: tc.key}
			server := httptest.NewServer(stub)
			defer server.Close()
			o := newObjectStore(config.ArtifactStorage{Location: "object_store", ObjectStore: tc.cfg(server.URL)})
			ctx := context.Background()
			name := o.name("art_0123456789abcdef01234567", strings.Repeat("a", 64))
			if !strings.HasPrefix(name, "artifacts/art_0123456789abcdef01234567/"+strings.Repeat("a", 64)+"-") || name == o.name("art_0123456789abcdef01234567", strings.Repeat("a", 64)) {
				t.Fatal("names:", name)
			}
			if err := o.put(ctx, name, []byte("<p>page</p>")); err != nil {
				t.Fatal("put:", err)
			}
			if got, err := o.get(ctx, name, 1024); err != nil || string(got) != "<p>page</p>" {
				t.Fatal("get:", string(got), err)
			}
			if _, err := o.get(ctx, name, 4); err == nil {
				t.Fatal("an object over its bound was read")
			}
			for i := 0; i < 2; i++ {
				if err := o.remove(ctx, name); err != nil {
					t.Fatal("remove", i, err)
				}
			}
			if _, err := o.get(ctx, name, 1024); objectErrorClass(err) != "rejected_404" {
				t.Fatal("a deleted object:", err)
			}
			if stub.bad != 0 {
				t.Fatal("unauthenticated requests:", stub.bad)
			}
		})
	}
}

func storeArtifact(format, title string) store.Artifact {
	return store.Artifact{ID: "art_0123456789abcdef01234567", Format: format, Title: title, OwnerName: "owner@acme.test", UpdatedAt: time.Unix(1_800_000_000, 0)}
}

// viewerProbe is a page that tries every way out of the viewer: the
// network, the console's cookie and storage, its parent, a popup, the top
// window, a form and a nested frame. It records what each attempt did.
const viewerProbe = `<!doctype html><html><head><meta charset="utf-8"><title>probe</title></head><body><p>probe</p><script>
const r = {};
const note = (k, v) => { r[k] = v; document.body.setAttribute("data-results", JSON.stringify(r)); };
note("ran", true);
try { note("cookie", "read:" + document.cookie); } catch (e) { note("cookie", "blocked"); }
try { localStorage.setItem("probe", "1"); note("storage", "written"); } catch (e) { note("storage", "blocked"); }
try { note("parent", "read:" + parent.document.title); } catch (e) { note("parent", "blocked"); }
fetch("/api/v1/admin/session", { credentials: "include" }).then(() => note("fetch", "sent"), () => note("fetch", "blocked"));
try { const w = window.open("/popup"); note("open", w ? "opened" : "blocked"); } catch (e) { note("open", "blocked"); }
try { top.location.href = "/escaped"; note("top", "attempted"); } catch (e) { note("top", "blocked"); }
try { const f = document.createElement("form"); f.action = "/submitted"; f.method = "post"; document.body.appendChild(f); f.submit(); note("form", "attempted"); } catch (e) { note("form", "blocked"); }
const frame = document.createElement("iframe"); frame.src = "/nested"; document.body.appendChild(frame); note("frame", "appended");
</script></body></html>`

// The browser suite opens the viewer exactly as the gateway serves it: its
// headers and body for the probe page are kept in
// web/tests/browser/artifact-viewer.fixture.json, which must match what
// serve writes (GATEWAY_UPDATE_ARTIFACT_FIXTURE=1 rewrites it).
func TestViewerFixtureIsCurrent(t *testing.T) {
	w := httptest.NewRecorder()
	serve(w, storeArtifact("html", "Sandbox probe"), viewerProbe, false)
	headers := map[string]string{}
	for name := range w.Header() {
		headers[name] = w.Header().Get(name)
	}
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(map[string]any{"status": w.Code, "headers": headers, "body": w.Body.String()}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("..", "..", "web", "tests", "browser", "artifact-viewer.fixture.json")
	if os.Getenv("GATEWAY_UPDATE_ARTIFACT_FIXTURE") == "1" {
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stored, err := os.ReadFile(path)
	if err != nil || string(stored) != b.String() {
		t.Fatalf("%s is not what the viewer serves; rerun with GATEWAY_UPDATE_ARTIFACT_FIXTURE=1 (%v)", path, err)
	}
}

// Every tool's schema is one the MCP ingress accepts (the gateway validates
// arguments with mcpclient's profile), at the defaults and at the widest
// bounds: a keyword or a bound outside the profile refuses every call.
func TestToolSchemasCompile(t *testing.T) {
	widest := config.ArtifactsMaxMaxInvites
	for _, c := range []*config.Config{{}, {Artifacts: config.ArtifactsConfig{MaxContentBytes: config.ArtifactsMaxMaxContentBytes, MaxTitleChars: config.ArtifactsMaxMaxTitleChars, MaxInvites: &widest}}} {
		for _, tool := range tools(c) {
			schema := map[string]any{}
			for k, v := range tool.Schema {
				schema[k] = v
			}
			schema["additionalProperties"] = false
			raw, _ := json.Marshal(schema)
			if _, err := mcpclient.CompileSchema(context.Background(), raw); err != nil {
				t.Fatalf("%s: %v %s", tool.Name, err, raw)
			}
		}
	}
}

// A store's fingerprint names the bucket a configuration reaches, the same
// for every spelling of it: a trailing slash, an upper-case host, a default
// port, the explicit default endpoint and an AWS VPC endpoint reach the
// same bucket; another bucket, region, account or S3-compatible host is
// another store. A credential and a prefix never change it.
func TestStoreFingerprintNamesTheBucket(t *testing.T) {
	s3 := config.ArtifactObjectStore{Engine: "s3", Bucket: "pages", Region: "eu-west-1", Credential: "env"}
	with := func(o config.ArtifactObjectStore, change func(*config.ArtifactObjectStore)) config.ArtifactObjectStore {
		change(&o)
		return o
	}
	minio := with(s3, func(o *config.ArtifactObjectStore) { o.Endpoint = "https://minio.example.com" })
	gcs := config.ArtifactObjectStore{Engine: "gcs", Bucket: "pages"}
	azure := config.ArtifactObjectStore{Engine: "azure_blob", AccountURL: "https://acct.blob.core.windows.net", Container: "pages"}
	same := map[string][2]config.ArtifactObjectStore{
		"the default S3 endpoint spelled out": {s3, with(s3, func(o *config.ArtifactObjectStore) { o.Endpoint = "https://s3.eu-west-1.amazonaws.com" })},
		"an S3 VPC endpoint": {s3, with(s3, func(o *config.ArtifactObjectStore) {
			o.Endpoint = "https://bucket.vpce-0a1b2c3d-4e5f6a7b.s3.eu-west-1.vpce.amazonaws.com/"
		})},
		"another credential and prefix": {s3, with(s3, func(o *config.ArtifactObjectStore) {
			o.Credential, o.Profile, o.Prefix = "web_identity", "", "pages/v2"
		})},
		"a trailing slash":                   {minio, with(minio, func(o *config.ArtifactObjectStore) { o.Endpoint += "/" })},
		"an upper-case host":                 {minio, with(minio, func(o *config.ArtifactObjectStore) { o.Endpoint = "https://MINIO.example.com" })},
		"the default port":                   {minio, with(minio, func(o *config.ArtifactObjectStore) { o.Endpoint = "https://minio.example.com:443/" })},
		"the default Cloud Storage endpoint": {gcs, with(gcs, func(o *config.ArtifactObjectStore) { o.Endpoint = "https://storage.googleapis.com/" })},
		"an account URL spelled another way": {azure, with(azure, func(o *config.ArtifactObjectStore) { o.AccountURL = "https://ACCT.blob.core.windows.net/" })},
		"the default region left out":        {with(s3, func(o *config.ArtifactObjectStore) { o.Region = "us-east-1" }), with(s3, func(o *config.ArtifactObjectStore) { o.Region = "" })},
	}
	for name, pair := range same {
		if storeFingerprint(pair[0]) != storeFingerprint(pair[1]) {
			t.Errorf("%s: another store", name)
		}
	}
	other := map[string][2]config.ArtifactObjectStore{
		"another bucket":               {s3, with(s3, func(o *config.ArtifactObjectStore) { o.Bucket = "pages-2" })},
		"another region":               {s3, with(s3, func(o *config.ArtifactObjectStore) { o.Region = "us-east-1" })},
		"an S3-compatible store":       {s3, minio},
		"another S3-compatible host":   {minio, with(minio, func(o *config.ArtifactObjectStore) { o.Endpoint = "https://minio-2.example.com" })},
		"another port":                 {minio, with(minio, func(o *config.ArtifactObjectStore) { o.Endpoint = "https://minio.example.com:9000" })},
		"another engine":               {s3, gcs},
		"another storage account":      {azure, with(azure, func(o *config.ArtifactObjectStore) { o.AccountURL = "https://other.blob.core.windows.net" })},
		"another container":            {azure, with(azure, func(o *config.ArtifactObjectStore) { o.Container = "pages-2" })},
		"another Cloud Storage bucket": {gcs, with(gcs, func(o *config.ArtifactObjectStore) { o.Bucket = "pages-2" })},
	}
	for name, pair := range other {
		if storeFingerprint(pair[0]) == storeFingerprint(pair[1]) {
			t.Errorf("%s: the same store", name)
		}
	}
	if len(storeFingerprint(s3)) != 32 {
		t.Fatal("a store's ID is 32 hex digits")
	}
}
