package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/extensions"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

func jsUploadBody(m extensions.Manifest, source string, sig *extensions.Signature, extra string) string {
	b, _ := json.Marshal(map[string]any{"manifest": json.RawMessage(m.Canonical()), "source": source, "signature": sig})
	if extra != "" {
		return strings.TrimSuffix(string(b), "}") + "," + extra + "}"
	}
	return string(b)
}

// JavaScript guardrail plugins go through the same lifecycle,
// guardrail hook, fail-closed rules and audit as WebAssembly plugins, behind
// extension_javascript and extension_guardrails.
func TestJavaScriptGuardrailPluginLifecyclePostgres(t *testing.T) {
	example, err := os.ReadFile("../../extensions/examples/javascript-guardrail/plugin.js")
	if err != nil {
		t.Fatal(err)
	}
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
	s, _, admin := ownershipFixture(t, upstream.URL+"/v1")
	db, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	ctx := context.Background()
	csrf := strings.Split(admin, ".")[1]
	asAdmin := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	signer := newExtSigner(t)
	editLiveConfig(s, func(c *config.Config) {
		// A 10 s call ceiling: the heap-filling cases below need it.
		c.Extensions = config.ExtensionsConfig{TrustedKeys: []config.SkillTrustedKey{{ID: "release", PublicKey: signer.pub}}, MaxTimeoutMS: 10000}
		for _, f := range []string{"extensions", "extension_guardrails", "extension_submissions", "guardrails"} {
			c.Features[f] = true
		}
	})
	sign := func(m extensions.Manifest, source string) *extensions.Signature {
		sig := extensions.Sign(m, []byte(source), "release", signer.priv)
		return &sig
	}
	jsManifest := func(id, version string) extensions.Manifest {
		m := extManifest(id, version)
		m.Runtime = extensions.RuntimeJavaScript
		m.Limits.MemoryPages = 256
		return m
	}
	v1 := jsManifest("js-guard", "1.0.0")
	source := string(example)
	// Off until extension_javascript is on, even signed.
	if got := asAdmin("POST", "/api/v1/admin/extensions", jsUploadBody(v1, source, sign(v1, source), `"activate":true`)); got.Code != 404 {
		t.Fatal("flag off", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["extension_javascript"] = true })
	other := newExtSigner(t)
	badSig := extensions.Sign(v1, example, "release", other.priv)
	broken := "function guardrail( {"
	for name, tc := range map[string]struct {
		body string
		code int
	}{
		"module instead of source": {uploadBody(v1, example, sign(v1, source), ""), 400},
		"unsigned":                 {jsUploadBody(v1, source, nil, ""), 422},
		"untrusted":                {jsUploadBody(v1, source, &badSig, ""), 422},
		"tampered source":          {jsUploadBody(v1, source+"\n", sign(v1, source), ""), 422},
		"syntax error":             {jsUploadBody(v1, broken, sign(v1, broken), ""), 422},
		"wasm with source":         {jsUploadBody(extManifest("js-guard", "1.0.0"), source, sign(extManifest("js-guard", "1.0.0"), source), ""), 400},
	} {
		if got := asAdmin("POST", "/api/v1/admin/extensions", tc.body); got.Code != tc.code {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	if got := asAdmin("POST", "/api/v1/admin/extensions", jsUploadBody(v1, source, sign(v1, source), `"activate":true`)); got.Code != 201 {
		t.Fatal(got.Code, got.Body.String())
	}
	var blue store.Team
	json.Unmarshal(asAdmin("POST", "/api/admin/teams", `{"name":"Blue"}`).Body.Bytes(), &blue)
	editLiveConfig(s, func(c *config.Config) {
		c.Keys[0].Team = blue.ID
		c.Guardrails = []config.Guardrail{{ID: "tickets", Name: "Tickets", Mode: "block", Provider: &config.GuardrailProvider{Type: "extension", Extension: "js-guard"}}}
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
	if got := chat("see TCK-123456 please"); got.Code != 200 || !strings.Contains(last(), "[TICKET]") || strings.Contains(last(), "TCK-123456") {
		t.Fatal("redact", got.Code, last())
	}
	if got := chat("status of Project Bluebird"); got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_blocked") {
		t.Fatal("deny", got.Code)
	}
	// The inventory shows the runtime from the signed manifest, without
	// running anything.
	if got := asAdmin("GET", "/api/v1/admin/extensions", ""); !strings.Contains(got.Body.String(), `"runtime":"javascript"`) || !strings.Contains(got.Body.String(), `"signature_verdict":"verified"`) {
		t.Fatal(got.Body.String())
	}
	var runtimeOf string
	if err := db.QueryRow(ctx, `SELECT runtime||':'||verdict FROM gateway_extension_executions ORDER BY created_at DESC LIMIT 1`).Scan(&runtimeOf); err != nil || runtimeOf != "javascript:deny" {
		t.Fatal(runtimeOf, err)
	}

	// Version 2.0.0 (a team-shaped adversary) through submission and review:
	// a throw follows on_error, a loop, a heap bomb or a huge verdict fail
	// closed whatever on_error says, a verdict outside the schema follows
	// on_error.
	_, blueAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", blue.ID)
	as := func(cookie, method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, cookie, strings.Split(cookie, ".")[2], body)
	}
	adversary := `function guardrail(request) {
  const t = request.texts.join(" ");
  if (t.includes("loop")) for (;;) {}
  if (t.includes("bomb")) { const a = []; for (;;) a.push("x".repeat(1 << 16)); }
  if (t.includes("objects")) { let x = null; for (;;) x = { n: x }; }
  if (t.includes("flood")) return { action: "deny", reason: "x".repeat(1 << 17) };
  if (t.includes("throw")) throw new Error("bug");
  if (t.includes("extra")) return { action: "allow", extra: true };
  Object.prototype.polluted = true;
  return { action: "allow" };
}`
	tg := jsManifest("blue-js", "1.0.0")
	// 10 s instead of 500 ms: filling the heap takes longer than 500 ms under
	// the race detector and longer than 1 s on a 2-core CI runner
	// with it, and "bomb" or "objects" then timed out instead of
	// reaching the memory limit. The counts asserted below are unchanged:
	// "loop" alone ends at the deadline, now after 10 s.
	tg.Limits.TimeoutMS = 10000
	if got := as(blueAdmin, "POST", "/api/v1/admin/extensions/submissions", jsUploadBody(tg, adversary, nil, `"team_id":"`+blue.ID+`"`)); got.Code != 201 || !strings.Contains(got.Body.String(), `"pending_review"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	approve, _ := json.Marshal(map[string]any{"signature": sign(tg, adversary)})
	if got := asAdmin("POST", "/api/v1/admin/extensions/blue-js/versions/1.0.0/approve", string(approve)); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := asAdmin("POST", "/api/v1/admin/extensions/blue-js/activate", `{"version":"1.0.0"}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	editLiveConfig(s, func(c *config.Config) {
		c.Guardrails = []config.Guardrail{{ID: "blue", Name: "Blue", Mode: "block", Provider: &config.GuardrailProvider{Type: "extension", Extension: "blue-js", OnError: "allow"}}}
	})
	for text, want := range map[string]int{"throw": 200, "extra": 200, "loop": 503, "bomb": 503, "objects": 503, "flood": 503, "fine": 200} {
		if got := chat(text); got.Code != want {
			t.Fatal(text, got.Code, got.Body.String())
		}
	}
	editLiveConfig(s, func(c *config.Config) { c.Guardrails[0].Provider.OnError = "block" })
	for _, text := range []string{"throw", "extra"} {
		if got := chat(text); got.Code != 503 {
			t.Fatal(text, "with on_error block", got.Code)
		}
	}
	outcomes := map[string]int{}
	for _, x := range executionsFor(t, s, admin, csrf) {
		if x.ExtensionID == "blue-js" {
			if x.Runtime != "javascript" || x.TeamID != blue.ID {
				t.Fatalf("%+v", x)
			}
			outcomes[x.Outcome]++
		}
	}
	if outcomes["timeout"] != 1 || outcomes["memory_limit"] != 2 || outcomes["output_limit"] != 1 || outcomes["program_error"] != 2 {
		t.Fatal(outcomes)
	}

	// Turning the runtime off makes an active JavaScript version inert: it
	// does not run, and on_error decides.
	editLiveConfig(s, func(c *config.Config) { c.Features["extension_javascript"] = false })
	if got := chat("fine"); got.Code != 503 {
		t.Fatal("ran with the runtime off", got.Code)
	}
	if err := db.QueryRow(ctx, `SELECT outcome FROM gateway_extension_executions ORDER BY created_at DESC LIMIT 1`).Scan(&runtimeOf); err != nil || runtimeOf != "runtime_disabled" {
		t.Fatal(runtimeOf, err)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["extension_javascript"] = true })
	// A source edited in the database is refused on load.
	if _, err := db.Exec(ctx, `UPDATE gateway_extension_versions SET module=module||'\x0a'::bytea WHERE extension_id='blue-js'`); err != nil {
		t.Fatal(err)
	}
	s.extensionEngine().Unload(ctx, "blue-js", "")
	if got := chat("fine"); got.Code != 503 {
		t.Fatal("tampered source ran", got.Code)
	}
	if err := db.QueryRow(ctx, `SELECT outcome FROM gateway_extension_executions ORDER BY created_at DESC LIMIT 1`).Scan(&runtimeOf); err != nil || runtimeOf != "load_refused" {
		t.Fatal(runtimeOf, err)
	}
}
