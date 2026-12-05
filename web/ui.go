package web

import (
	"bytes"
	"embed"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:embed dist
var assets embed.FS

// Handler serves the console with the shipped delivery: compressed and
// revalidated (the console-preview binary of the browser tests uses it).
func Handler() http.Handler { return HandlerFor(Options{Compress: true, Revalidate: true}) }

// HandlerFor serves the console with the given delivery of its page.
func HandlerFor(options Options) http.Handler {
	root, _ := fs.Sub(assets, "dist")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/ui/")
		if r.URL.Path == "/ui" || r.URL.Path == "/ui/" {
			name = "index.html"
		}
		if name == "" || strings.Contains(name, "..") {
			http.NotFound(w, r)
			return
		}
		if _, err := fs.Stat(root, name); err != nil {
			// Client-side routes resolve to the SPA entry point.
			if !strings.Contains(path.Base(name), ".") {
				name = "index.html"
			} else {
				http.NotFound(w, r)
				return
			}
		}
		body, err := fs.ReadFile(root, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		var content io.ReadSeeker = bytes.NewReader(body)
		if name == "index.html" {
			bundle, err := embeddedInline()
			if err != nil {
				http.Error(w, "UI bundle failed integrity validation", http.StatusInternalServerError)
				return
			}
			encoded, encoding, err := representation(r.Header.Get("Accept-Encoding"), options.Compress)
			if err != nil {
				http.Error(w, "UI bundle failed integrity validation", http.StatusInternalServerError)
				return
			}
			if encoded.body != nil {
				w.Header().Set("Content-Encoding", encoding)
			} else {
				page, done, err := bundle.page(root)
				if err != nil {
					http.Error(w, "UI bundle failed integrity validation", http.StatusInternalServerError)
					return
				}
				defer done()
				content = page
			}
			if options.Compress {
				w.Header().Add("Vary", "Accept-Encoding")
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Security-Policy", bundle.CSP)
			if options.Revalidate {
				// The page holds no session data and its bytes change only
				// with the build, so a browser may keep it and ask again on
				// every visit (no-cache), getting 304 while the build is the
				// same: about 0.8 MB less per repeat visit. Another version's
				// pod has another validator, so a rolling upgrade still sends
				// the new page. A page restored from the back/forward cache
				// reloads (main.tsx), as no-store made it do, so a session
				// that ended meanwhile never shows a stale screen.
				etag := encoded.etag
				if etag == "" {
					digest, err := pageDigest()
					if err != nil {
						http.Error(w, "UI bundle failed integrity validation", http.StatusInternalServerError)
						return
					}
					etag = `"` + digest[:32] + `"`
				}
				w.Header().Set("ETag", etag)
				w.Header().Set("Cache-Control", "no-cache")
			} else {
				w.Header().Set("Cache-Control", "no-store")
			}
			if encoded.body != nil {
				serveEncoded(w, r, encoded, options.Revalidate)
				return
			}
		} else if strings.HasPrefix(name, "assets/") || swaggerDir.MatchString(strings.SplitN(name, "/", 2)[0]) {
			// Hashed bundles and the versioned Swagger copy never change in place.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		info, _ := fs.Stat(root, name)
		modTime := time.Time{}
		if info != nil {
			modTime = info.ModTime()
		}
		http.ServeContent(w, r, name, modTime, content)
	})
}
