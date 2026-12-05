package web

import (
	"crypto/sha256"
	"encoding/base64"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// DocsSiteHandler serves the built documentation site from dir at
// /docs/. The pages are static and built from the repository, but they share
// the console's origin: inline scripts run only by hash, and the directory is
// opened as an os.Root, so neither ".." nor a symlink reaches outside it.
func DocsSiteHandler(dir string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		root, err := os.OpenRoot(dir)
		if err != nil {
			http.Error(w, "Documentation site not built", http.StatusServiceUnavailable)
			return
		}
		defer root.Close()
		serveDocsSite(w, r, root.FS())
	})
}

func serveDocsSite(w http.ResponseWriter, r *http.Request, site fs.FS) {
	name := strings.TrimPrefix(r.URL.Path, "/docs/")
	if name == "" || strings.HasSuffix(name, "/") {
		name += "index.html"
	}
	if !fs.ValidPath(name) {
		http.NotFound(w, r)
		return
	}
	status := http.StatusOK
	body, err := fs.ReadFile(site, name)
	if err != nil {
		if _, e := fs.Stat(site, "index.html"); e != nil {
			http.Error(w, "Documentation site not built", http.StatusServiceUnavailable)
			return
		}
		status, name = http.StatusNotFound, "404.html"
		if body, err = fs.ReadFile(site, name); err != nil {
			http.NotFound(w, r)
			return
		}
	}
	w.Header().Set("Content-Type", docsContentType(name))
	w.Header().Set("Content-Security-Policy", docsSitePolicy(name, body))
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(body) // #nosec G705 -- static site file built from the repository, served under its own CSP
}

// Plain text without a charset is read as Latin-1, which garbles accents in
// llms.txt and the per-page Markdown.
func docsContentType(name string) string {
	switch path.Ext(name) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".md":
		return "text/markdown; charset=utf-8"
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".yaml":
		return "application/yaml; charset=utf-8"
	case ".wasm":
		return "application/wasm"
	}
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}

var inlineScript = lazyregexp.New(`(?s)<script(\s[^>]*)?>(.*?)</script>`)

// docsSitePolicy allows the page's own inline scripts by hash and the search
// index's WebAssembly; nothing loads from another origin.
func docsSitePolicy(name string, body []byte) string {
	scripts := "'self' 'wasm-unsafe-eval'"
	if path.Ext(name) == ".html" {
		for _, m := range inlineScript.FindAllSubmatch(body, -1) {
			if strings.Contains(string(m[1]), "src=") || len(m[2]) == 0 {
				continue
			}
			sum := sha256.Sum256(m[2])
			scripts += " 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
		}
	}
	return "default-src 'none'; script-src " + scripts + "; script-src-attr 'none'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self'; manifest-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'; object-src 'none'"
}
