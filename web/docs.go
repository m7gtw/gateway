package web

import (
	"html"
	"io/fs"
	"net/http"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

var swaggerDir = lazyregexp.New(`^swagger-[0-9]+\.[0-9]+\.[0-9]+$`)

// DocsPolicy is stricter than the console in one way and looser in one:
// scripts and styles only from this origin (no inline code at all), while
// Swagger UI's own stylesheet may set inline style attributes.
const DocsPolicy = "default-src 'none'; script-src 'self'; script-src-attr 'none'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'; object-src 'none'"

// DocsHandler serves the self-hosted Swagger UI for /openapi.yaml. It answers
// 503 when the build did not include the pinned Swagger UI copy.
func DocsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		root, _ := fs.Sub(assets, "dist")
		entries, _ := fs.ReadDir(root, ".")
		dir := ""
		for _, e := range entries {
			if e.IsDir() && swaggerDir.MatchString(e.Name()) {
				dir = e.Name()
			}
		}
		if dir == "" {
			http.Error(w, "API reference not built", http.StatusServiceUnavailable)
			return
		}
		base := "/ui/" + html.EscapeString(dir) + "/"
		page := strings.NewReplacer("{base}", base).Replace(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Gateway API reference</title>
<link rel="icon" href="/favicon.ico">
<link rel="stylesheet" href="{base}swagger-ui.css">
<link rel="stylesheet" href="/ui/api-docs.css">
</head>
<body>
<header class="api-docs-head"><span>Gateway API reference</span><a href="/ui/">Console</a></header>
<div id="swagger"></div>
<script src="{base}swagger-ui-bundle.js"></script>
<script src="/ui/api-docs.js"></script>
</body>
</html>
`)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", DocsPolicy)
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(page))
	})
}
