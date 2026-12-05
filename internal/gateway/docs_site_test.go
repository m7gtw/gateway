package gateway

import (
	"crypto/sha256"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The documentation site is published apart from the gateway;
// an operator build in docs_site.dir is served at /docs/, the Swagger UI stays
// at /docs/swagger/, and nothing outside the directory is reachable.
func TestDocsSiteServedBesideTheConsole(t *testing.T) {
	s := fixture(t)
	for _, path := range []string{"/docs/", "/llms.txt"} {
		if got := call(s, "GET", path, "", ""); got.Code != 404 {
			t.Fatal("site without ui", path, got.Code)
		}
	}
	c := s.config.Load()
	c.Features["ui"] = true

	// Without a directory the binary has no site to serve (it is no longer
	// embedded), and says so; Swagger ships with the console and stays.
	for _, path := range []string{"/docs/", "/docs/guias/evals/", "/llms.txt", "/llms-full.txt", "/docs/_astro/page.js"} {
		if got := call(s, "GET", path, "", ""); got.Code != 404 || !strings.Contains(got.Body.String(), "docs_site_not_served") {
			t.Fatal("site without a directory", path, got.Code, got.Body.String())
		}
	}
	if got := call(s, "GET", "/docs/swagger/", "", ""); got.Code != 200 || got.Body.Len() == 0 {
		t.Fatal("swagger without a site", got.Code)
	}
	// A published address alone serves nothing here either: it is where links go.
	c.DocsSite.URL = "https://docs.example.com/"
	if got := call(s, "GET", "/docs/", "", ""); got.Code != 404 {
		t.Fatal("published address served locally", got.Code)
	}
	c.DocsSite.URL = ""

	parent := t.TempDir()
	dir := filepath.Join(parent, "site")
	inline := `document.documentElement.dataset.theme="dark";`
	for name, body := range map[string]string{
		"index.html":             `<html><script>` + inline + `</script><script type="module" src="/docs/_astro/a.js"></script></html>`,
		"404.html":               `<html>not here</html>`,
		"guias/evals/index.html": `<html>evals</html>`,
		"llms.txt":               "Avaliação",
		"llms-full.txt":          "Tudo",
		"guias/trust/index.html": `<html>trust</html>`,
		"pagefind/pagefind.wasm": "\x00asm",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(parent, "secret.txt")
	if err := os.WriteFile(secret, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "leak.txt")); err != nil {
		t.Fatal(err)
	}
	c.DocsSite.Dir = dir

	got := call(s, "GET", "/docs/", "", "")
	sum := sha256.Sum256([]byte(inline))
	csp := got.Header().Get("Content-Security-Policy")
	if got.Code != 200 || !strings.Contains(got.Body.String(), inline) || !strings.Contains(csp, "'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'") {
		t.Fatal("home", got.Code, csp)
	}
	// Only the page's own inline script runs: no blanket inline allowance.
	if strings.Contains(csp, "script-src 'self' 'unsafe-inline'") || strings.Contains(csp, "unsafe-eval'") && !strings.Contains(csp, "wasm-unsafe-eval") || got.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("policy", csp)
	}
	// One address per page and no redirects: a page path without its slash
	// answers the site's 404 page, and /docs the gateway's plain 404.
	for _, path := range []string{"/docs/guias/evals", "/docs/guias"} {
		if got := call(s, "GET", path, "", ""); got.Code != 404 || got.Body.String() != "<html>not here</html>" {
			t.Fatal("page without slash", path, got.Code)
		}
	}
	if got := call(s, "GET", "/docs", "", ""); got.Code != 404 {
		t.Fatal("/docs", got.Code)
	}
	if got := call(s, "GET", "/docs/guias/evals/", "", ""); got.Code != 200 || got.Body.String() != "<html>evals</html>" {
		t.Fatal("page", got.Code)
	}
	if got := call(s, "GET", "/docs/llms.txt", "", ""); got.Header().Get("Content-Type") != "text/plain; charset=utf-8" || got.Body.String() != "Avaliação" {
		t.Fatal("llms.txt", got.Header().Get("Content-Type"))
	}
	if got := call(s, "GET", "/docs/pagefind/pagefind.wasm", "", ""); got.Header().Get("Content-Type") != "application/wasm" {
		t.Fatal("wasm type", got.Header().Get("Content-Type"))
	}
	if got := call(s, "GET", "/docs/nope/", "", ""); got.Code != 404 || got.Body.String() != "<html>not here</html>" {
		t.Fatal("missing page", got.Code, got.Body.String())
	}
	// The trust page has one address, inside the site; llms.txt is also
	// served at the root.
	if got := call(s, "GET", "/docs/guias/trust/", "", ""); got.Code != 200 || got.Body.String() != "<html>trust</html>" {
		t.Fatal("trust page", got.Code, got.Body.String())
	}
	for _, path := range []string{"/trust", "/trust/"} {
		if got := call(s, "GET", path, "", ""); got.Code != 404 {
			t.Fatal("trust outside the site", path, got.Code)
		}
	}
	if got := call(s, "GET", "/llms.txt", "", ""); got.Code != 200 || got.Body.String() != "Avaliação" || got.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatal("root llms.txt", got.Code)
	}
	if got := call(s, "GET", "/llms-full.txt", "", ""); got.Body.String() != "Tudo" {
		t.Fatal("root llms-full.txt", got.Code)
	}
	// No docs path answers with a redirect, whatever its form.
	for _, path := range []string{"/docs", "/docs/", "/docs/guias", "/docs/guias/evals", "/docs/guias/evals/", "/docs/llms.txt", "/docs/nope", "/docs/swagger"} {
		if got := call(s, "GET", path, "", ""); got.Code >= 300 && got.Code < 400 {
			t.Fatal("redirect on a docs path", path, got.Code, got.Header().Get("Location"))
		}
	}
	// A symlink out of the directory and an escaped ".." both stay inside.
	for _, path := range []string{"/docs/leak.txt", "/docs/%2e%2e/secret.txt", "/docs/..%2fsecret.txt"} {
		if got := call(s, "GET", path, "", ""); strings.Contains(got.Body.String(), "outside") {
			t.Fatal("escaped the site", path, got.Code)
		}
	}
	// A configured site that was never built says so, instead of a blank 404.
	c.DocsSite.Dir = filepath.Join(parent, "missing")
	if got := call(s, "GET", "/docs/", "", ""); got.Code != 503 {
		t.Fatal("missing site", got.Code)
	}
	// An empty mount (the volume exists, the build was not copied) too.
	c.DocsSite.Dir = t.TempDir()
	if got := call(s, "GET", "/docs/", "", ""); got.Code != 503 {
		t.Fatal("empty site", got.Code)
	}
	// The setting survives the config clone that every override goes through.
	c.DocsSite.Dir, c.DocsSite.URL = dir, "https://docs.example.com/"
	clone, err := cloneConfig(c)
	if err != nil || clone.DocsSite != c.DocsSite {
		t.Fatal("clone dropped docs_site", err)
	}
}
