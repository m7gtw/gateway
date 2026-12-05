package gateway

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/extensions"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

var (
	extBuildOnce sync.Once
	extBuildErr  error
	extModules   = map[string][]byte{}
)

// extModule builds a test plugin with the standard Go toolchain.
func extModule(t *testing.T, name string) []byte {
	t.Helper()
	extBuildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "m7gtw-gw-ext-")
		if err != nil {
			extBuildErr = err
			return
		}
		defer os.RemoveAll(dir)
		for name, pkg := range map[string]string{"adversary": "../extensions/testdata/adversary", "guardrail": "../../extensions/examples/go-guardrail"} {
			out := filepath.Join(dir, name+".wasm")
			cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-o", out, pkg)
			cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
			if b, err := cmd.CombinedOutput(); err != nil {
				extBuildErr = fmt.Errorf("build %s: %v\n%s", name, err, b)
				return
			}
			if extModules[name], extBuildErr = os.ReadFile(out); extBuildErr != nil {
				return
			}
		}
	})
	if extBuildErr != nil {
		t.Fatal(extBuildErr)
	}
	return extModules[name]
}

type extSigner struct {
	pub  string
	priv ed25519.PrivateKey
}

func newExtSigner(t *testing.T) extSigner {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return extSigner{base64.StdEncoding.EncodeToString(pub), priv}
}

func extManifest(id, version string, egress ...string) extensions.Manifest {
	m := extensions.Manifest{ID: id, Version: version, Name: id, Kind: extensions.KindGuardrail, ABI: extensions.ABI, HostFunctions: []string{}, Egress: []string{}, Secrets: []string{},
		Limits: extensions.Limits{MemoryPages: 512, TimeoutMS: 500, MaxOutputBytes: 64 << 10}}
	if len(egress) > 0 {
		m.HostFunctions, m.Egress, m.Secrets, m.Limits.MaxHTTPCalls = []string{extensions.HostHTTPCall}, egress, []string{"API_TOKEN"}, 1
	}
	return m
}

func uploadBody(m extensions.Manifest, module []byte, sig *extensions.Signature, extra string) string {
	b, _ := json.Marshal(map[string]any{"manifest": json.RawMessage(m.Canonical()), "module_base64": base64.StdEncoding.EncodeToString(module), "signature": sig})
	if extra != "" {
		return strings.TrimSuffix(string(b), "}") + "," + extra + "}"
	}
	return string(b)
}

func TestExtensionLifecycleGuardrailAndTenantIsolationPostgres(t *testing.T) {
	guard := extModule(t, "guardrail")
	adversary := extModule(t, "adversary")
	var mu sync.Mutex
	var upstreamSaw []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		upstreamSaw = append(upstreamSaw, string(b))
		mu.Unlock()
		w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	var auths []string
	egress := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.URL.Path == "/echo" {
			w.Write([]byte(r.Header.Get("Authorization")))
			return
		}
		w.Write([]byte("pong"))
	}))
	defer egress.Close()
	s, _, admin := ownershipFixture(t, upstream.URL+"/v1")
	db, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	csrf := strings.Split(admin, ".")[1]
	asAdmin := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	signer := newExtSigner(t)
	t.Setenv("TEST_EXT_RING", strings.Repeat("ab", 32))
	editLiveConfig(s, func(c *config.Config) {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_EXT_RING"
		c.Extensions = config.ExtensionsConfig{TrustedKeys: []config.SkillTrustedKey{{ID: "release", PublicKey: signer.pub}}, HTTP: config.ExtensionHTTPConfig{AllowLoopback: true}}
	})
	sign := func(m extensions.Manifest, module []byte) *extensions.Signature {
		sig := extensions.Sign(m, module, "release", signer.priv)
		return &sig
	}
	v1 := extManifest("ticket-guard", "1.0.0")
	if got := asAdmin("GET", "/api/v1/admin/extensions", ""); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	editLiveConfig(s, func(c *config.Config) {
		for _, f := range []string{"extensions", "extension_guardrails", "extension_submissions", "guardrails"} {
			c.Features[f] = true
		}
	})
	// Unsigned, untrusted and tampered uploads are refused before storage.
	other := newExtSigner(t)
	badSig := extensions.Sign(v1, guard, "release", other.priv)
	for name, body := range map[string]string{
		"unsigned": uploadBody(v1, guard, nil, ""),
		"other":    uploadBody(v1, guard, &badSig, ""),
		"tampered": uploadBody(v1, append(append([]byte{}, guard...), 0), sign(v1, guard), ""),
	} {
		if got := asAdmin("POST", "/api/v1/admin/extensions", body); got.Code != 422 {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	if got := asAdmin("POST", "/api/v1/admin/extensions", uploadBody(v1, guard, sign(v1, guard), `"activate":true`)); got.Code != 201 {
		t.Fatal(got.Code, got.Body.String())
	}
	var blue, red store.Team
	json.Unmarshal(asAdmin("POST", "/api/admin/teams", `{"name":"Blue"}`).Body.Bytes(), &blue)
	json.Unmarshal(asAdmin("POST", "/api/admin/teams", `{"name":"Red"}`).Body.Bytes(), &red)
	editLiveConfig(s, func(c *config.Config) {
		c.Keys[0].Team = blue.ID
		c.Guardrails = []config.Guardrail{{ID: "tickets", Name: "Tickets", Mode: "block", Provider: &config.GuardrailProvider{Type: "extension", Extension: "ticket-guard"}}}
	})
	chat := func(text string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"model": "public", "messages": []map[string]string{{"role": "user", "content": text}}})
		return call(s, "POST", "/v1/chat/completions", testToken, string(body))
	}
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		return upstreamSaw[len(upstreamSaw)-1]
	}
	if got := chat("hello"); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	// Redact rewrites the text before it leaves; deny answers 400.
	if got := chat("see TCK-123456 please"); got.Code != 200 || !strings.Contains(last(), "[TICKET]") || strings.Contains(last(), "TCK-123456") {
		t.Fatal("redact", got.Code, last())
	}
	if got := chat("status of Project Bluebird"); got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_blocked") {
		t.Fatal("deny", got.Code)
	}
	// Hot upgrade to 2.0.0 (allows everything), then rollback, no restart.
	v2 := extManifest("ticket-guard", "2.0.0")
	if got := asAdmin("POST", "/api/v1/admin/extensions", uploadBody(v2, adversary, sign(v2, adversary), `"activate":true`)); got.Code != 422 {
		t.Fatal("adversary imports http_call without the grant", got.Code, got.Body.String())
	}
	v2 = extManifest("ticket-guard", "2.0.0", egress.URL)
	if got := asAdmin("POST", "/api/v1/admin/extensions", uploadBody(v2, adversary, sign(v2, adversary), `"activate":true`)); got.Code != 201 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := chat("status of Project Bluebird"); got.Code != 200 {
		t.Fatal("upgrade not live", got.Code)
	}
	if got := asAdmin("POST", "/api/v1/admin/extensions/ticket-guard/rollback", ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"active_version":"1.0.0"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := chat("status of Project Bluebird"); got.Code != 400 {
		t.Fatal("rollback not live", got.Code)
	}
	// A tampered stored module is refused on load and fails closed.
	ctx := context.Background()
	if _, err := db.Exec(ctx, `UPDATE gateway_extension_versions SET module=module||'\x00'::bytea WHERE extension_id='ticket-guard' AND version='1.0.0'`); err != nil {
		t.Fatal(err)
	}
	s.extensionEngine().Unload(ctx, "ticket-guard", "")
	if got := chat("hello"); got.Code != 503 {
		t.Fatal("tampered module ran", got.Code)
	}
	var verdict string
	if err := db.QueryRow(ctx, `SELECT outcome FROM gateway_extension_executions ORDER BY created_at DESC LIMIT 1`).Scan(&verdict); err != nil || verdict != "load_refused" {
		t.Fatal(verdict, err)
	}
	// Every execution is audited with team, plugin, version and outcome.
	var executions struct {
		Data []store.ExtensionExecution `json:"data"`
	}
	json.Unmarshal(asAdmin("GET", "/api/v1/admin/extensions/executions?hook=guardrail_input", "").Body.Bytes(), &executions)
	seen := map[string]int{}
	for _, x := range executions.Data {
		if x.TeamID != blue.ID || x.ExtensionID != "ticket-guard" || x.Version == "" || x.KeyID != "test" {
			t.Fatalf("%+v", x)
		}
		seen[x.Version+"/"+x.Verdict]++
	}
	if seen["1.0.0/redact"] != 1 || seen["1.0.0/deny"] != 2 || seen["2.0.0/allow"] != 1 {
		t.Fatal(seen)
	}

	// Team submissions: only for an administered team, unsigned, reviewed
	// by a global administrator with a trusted signature.
	_, blueAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", blue.ID)
	_, redAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", red.ID)
	_, viewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	as := func(cookie, method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, cookie, strings.Split(cookie, ".")[2], body)
	}
	tg := extManifest("blue-guard", "1.0.0", egress.URL)
	submit := uploadBody(tg, adversary, nil, `"team_id":"`+blue.ID+`"`)
	if got := as(redAdmin, "POST", "/api/v1/admin/extensions/submissions", submit); got.Code != 403 {
		t.Fatal("submitted for another team", got.Code)
	}
	if got := as(viewer, "POST", "/api/v1/admin/extensions/submissions", submit); got.Code != 403 {
		t.Fatal("viewer submitted", got.Code)
	}
	if got := as(blueAdmin, "POST", "/api/v1/admin/extensions/submissions", uploadBody(tg, adversary, sign(tg, adversary), `"team_id":"`+blue.ID+`"`)); got.Code != 403 {
		t.Fatal("team signed its own submission", got.Code)
	}
	if got := as(blueAdmin, "POST", "/api/v1/admin/extensions/submissions", submit); got.Code != 201 || !strings.Contains(got.Body.String(), `"pending_review"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	for _, path := range []string{"/api/v1/admin/extensions/blue-guard/versions/1.0.0/approve", "/api/v1/admin/extensions/blue-guard/activate"} {
		if got := as(blueAdmin, "POST", path, `{}`); got.Code != 403 {
			t.Fatal("team admin reviewed", path, got.Code)
		}
	}
	if got := asAdmin("POST", "/api/v1/admin/extensions/blue-guard/activate", `{"version":"1.0.0"}`); got.Code != 409 {
		t.Fatal("pending version activated", got.Code)
	}
	wrong := extensions.Sign(tg, adversary, "release", other.priv)
	approve := func(sig extensions.Signature) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]any{"signature": sig, "notes": "reviewed"})
		return asAdmin("POST", "/api/v1/admin/extensions/blue-guard/versions/1.0.0/approve", string(b))
	}
	if got := approve(wrong); got.Code != 422 {
		t.Fatal("approved with an untrusted signature", got.Code)
	}
	// A signature over a wider manifest cannot approve the submitted one.
	wider := tg
	wider.Egress = []string{egress.URL, "https://elsewhere.example"}
	if got := approve(extensions.Sign(wider, adversary, "release", signer.priv)); got.Code != 422 {
		t.Fatal("approval broadened the manifest", got.Code)
	}
	if got := approve(*sign(tg, adversary)); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := asAdmin("POST", "/api/v1/admin/extensions/blue-guard/activate", `{"version":"1.0.0"}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	// The red administrator neither sees nor binds the blue plugin.
	var inventory struct {
		Data []extensionView `json:"data"`
	}
	json.Unmarshal(as(redAdmin, "GET", "/api/v1/admin/extensions", "").Body.Bytes(), &inventory)
	for _, e := range inventory.Data {
		if e.ID == "blue-guard" || len(e.Bindings) > 0 {
			t.Fatal("red sees blue", e.ID)
		}
	}
	if got := as(redAdmin, "PUT", "/api/v1/admin/extensions/blue-guard/bindings/"+red.ID, `{"egress":[]}`); got.Code != 404 {
		t.Fatal("red bound a blue plugin", got.Code)
	}
	if got := as(redAdmin, "PUT", "/api/v1/admin/extensions/blue-guard/bindings/"+blue.ID, `{"egress":[]}`); got.Code != 403 {
		t.Fatal("red managed blue", got.Code)
	}
	if got := as(blueAdmin, "PUT", "/api/v1/admin/extensions/blue-guard/bindings/"+blue.ID, `{"egress":["https://elsewhere.example"]}`); got.Code != 400 {
		t.Fatal("binding widened egress", got.Code)
	}
	if got := as(blueAdmin, "PUT", "/api/v1/admin/extensions/blue-guard/bindings/"+blue.ID, `{"egress":["`+egress.URL+`"]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := as(blueAdmin, "PUT", "/api/v1/admin/extensions/blue-guard/bindings/"+blue.ID+"/secrets/OTHER", `{"value":"x"}`); got.Code != 400 {
		t.Fatal("secret outside the manifest", got.Code)
	}
	if got := as(blueAdmin, "PUT", "/api/v1/admin/extensions/blue-guard/bindings/"+blue.ID+"/secrets/API_TOKEN", `{"value":"blue-secret-value"}`); got.Code != 204 {
		t.Fatal(got.Code, got.Body.String())
	}
	// The secret never appears in the inventory; only its name.
	if got := as(blueAdmin, "GET", "/api/v1/admin/extensions", ""); strings.Contains(got.Body.String(), "blue-secret-value") || !strings.Contains(got.Body.String(), `"API_TOKEN"`) {
		t.Fatal("inventory secret view", got.Body.String())
	}
	editLiveConfig(s, func(c *config.Config) {
		c.Guardrails = []config.Guardrail{{ID: "blue", Name: "Blue", Mode: "block", Provider: &config.GuardrailProvider{Type: "extension", Extension: "blue-guard"}}}
	})
	instruction := func(path string) string {
		b, _ := json.Marshal(map[string]string{"mode": "http", "url": egress.URL + path, "secret": "API_TOKEN"})
		return string(b)
	}
	// Blue's call carries blue's secret by reference; the plugin sees only
	// the answer.
	got := chat(instruction("/ping"))
	if got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_blocked") || auths[len(auths)-1] != "Bearer blue-secret-value" {
		t.Fatal(got.Code, got.Body.String(), auths)
	}
	// An upstream that echoes the secret is refused before the plugin sees it.
	calls := len(auths)
	chat(instruction("/echo"))
	if len(auths) != calls+1 {
		t.Fatal("echo not sent", len(auths))
	}
	var reason string
	db.QueryRow(ctx, `SELECT verdict||':'||http_denied FROM gateway_extension_executions ORDER BY created_at DESC LIMIT 1`).Scan(&reason)
	if reason != "deny:1" {
		t.Fatal(reason)
	}
	// Revoking the binding cuts egress at once; a red request never runs
	// the blue plugin at all.
	if got := as(blueAdmin, "DELETE", "/api/v1/admin/extensions/blue-guard/bindings/"+blue.ID, ""); got.Code != 204 {
		t.Fatal(got.Code)
	}
	calls = len(auths)
	chat(instruction("/ping"))
	if len(auths) != calls {
		t.Fatal("egress after revocation")
	}
	editLiveConfig(s, func(c *config.Config) { c.Keys[0].Team = red.ID })
	before := len(executionsFor(t, s, admin, csrf))
	if got := chat(instruction("/ping")); got.Code != 200 {
		t.Fatal("team plugin applied to another team", got.Code)
	}
	if len(executionsFor(t, s, admin, csrf)) != before {
		t.Fatal("blue plugin executed for red")
	}
	// Viewer reads but cannot change anything.
	if got := as(viewer, "GET", "/api/v1/admin/extensions", ""); got.Code != 200 {
		t.Fatal(got.Code)
	}
	if got := as(viewer, "POST", "/api/v1/admin/extensions/ticket-guard/rollback", ""); got.Code != 403 {
		t.Fatal("viewer rolled back", got.Code)
	}
	// What the client can force (a deadline here) fails closed even with
	// on_error: allow.
	editLiveConfig(s, func(c *config.Config) {
		c.Keys[0].Team = blue.ID
		c.Guardrails[0].Provider.OnError = "allow"
	})
	if got := chat(`{"mode":"loop"}`); got.Code != 503 {
		t.Fatal("timeout failed open", got.Code)
	}
	if got := chat("hello"); got.Code != 200 {
		t.Fatal(got.Code)
	}
	// A stored manifest edited while the version is loaded on this replica
	// is refused: egress comes from the verified manifest only.
	editLiveConfig(s, func(c *config.Config) { c.Guardrails[0].Provider.OnError = "block" })
	if _, err := db.Exec(ctx, `UPDATE gateway_extension_versions SET manifest=jsonb_set(manifest,'{egress}','["https://evil.example"]') WHERE extension_id='blue-guard'`); err != nil {
		t.Fatal(err)
	}
	if got := chat("hello"); got.Code != 503 {
		t.Fatal("edited manifest used", got.Code)
	}
}

func executionsFor(t *testing.T, s *Server, admin, csrf string) []store.ExtensionExecution {
	t.Helper()
	var out struct {
		Data []store.ExtensionExecution `json:"data"`
	}
	json.Unmarshal(adminProviderRequest(s, "GET", "/api/v1/admin/extensions/executions", admin, csrf, "").Body.Bytes(), &out)
	return out.Data
}
