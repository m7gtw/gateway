package web

import (
	"bytes"
	"io"
	"io/fs"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

func inlineFixture() fstest.MapFS {
	return fstest.MapFS{
		"index.html":          &fstest.MapFile{Data: []byte(`<!doctype html><html><head><script type="module" crossorigin src="/ui/assets/app-test.js"></script><link rel="stylesheet" crossorigin href="/ui/assets/app-test.css"></head><body><div id="root"></div></body></html>`)},
		"asset-manifest.json": &fstest.MapFile{Data: []byte(`{"index.html":{"file":"assets/app-test.js","css":["assets/app-test.css"],"isEntry":true}}`)},
		"assets/app-test.js":  &fstest.MapFile{Data: []byte(`document.querySelector("#root").textContent="trusted";`)},
		"assets/app-test.css": &fstest.MapFile{Data: []byte(`body{color:navy}`)},
	}
}

func TestInlineBundleHashesExactModuleAndCSSWithoutExternalFetch(t *testing.T) {
	fixture := inlineFixture()
	bundle, err := prepareInlineBundle(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(bundle.HTML), `src="/ui/assets/`) || strings.Contains(string(bundle.HTML), `href="/ui/assets/`) {
		t.Fatal("HTML still depends on another pod's asset version")
	}
	for _, name := range []string{"assets/app-test.js", "assets/app-test.css"} {
		if !strings.Contains(bundle.CSP, hashSource(fixture[name].Data)) {
			t.Fatal("CSP hash does not match exact inline bytes")
		}
	}
	if strings.Contains(bundle.CSP, "unsafe-inline") || strings.Contains(bundle.CSP, "unsafe-eval") || strings.Contains(bundle.CSP, "nonce-") {
		t.Fatal("CSP relaxed inline integrity")
	}
	changed := inlineFixture()
	changed["assets/app-test.js"].Data = append(changed["assets/app-test.js"].Data, ' ')
	next, err := prepareInlineBundle(changed)
	if err != nil || next.CSP == bundle.CSP {
		t.Fatal("asset mutation did not change CSP")
	}
}

func TestInlineBundleRejectsUnexpectedChunksTraversalAndUnsafeMarkup(t *testing.T) {
	for _, test := range []struct{ name, file, value string }{
		{"chunk", "asset-manifest.json", `{"index.html":{"file":"assets/app-test.js","css":["assets/app-test.css"],"isEntry":true,"dynamicImports":["chunk"]}}`},
		{"extra entry", "asset-manifest.json", `{"index.html":{},"extra.js":{}}`},
		{"traversal", "asset-manifest.json", `{"index.html":{"file":"../other.js","css":["assets/app-test.css"],"isEntry":true}}`},
		{"closing script", "assets/app-test.js", `console.log("</script><script>alert(1)</script>")`},
		{"closing style", "assets/app-test.css", `body{content:"</style>"}`},
		{"css import", "assets/app-test.css", `@import "https://evil.test/style.css";`},
		{"css asset", "assets/app-test.css", `body{background:url(/ui/assets/another.svg)}`},
		{"extra reference", "index.html", `<script type="module" crossorigin src="/ui/assets/app-test.js"></script><link rel="stylesheet" crossorigin href="/ui/assets/app-test.css"><img src="another.png">`},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := inlineFixture()
			fixture[test.file].Data = []byte(test.value)
			if _, err := prepareInlineBundle(fixture); err == nil {
				t.Fatal("accepted unsafe or incomplete bundle")
			}
		})
	}
}

func TestEmbeddedBundleIsClosedAndServedWithMatchingCSP(t *testing.T) {
	root, err := fs.Sub(assets, "dist")
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := prepareInlineBundle(root)
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	HandlerFor(Options{}).ServeHTTP(recorder, httptest.NewRequest("GET", "/ui", nil))
	if recorder.Code != 200 || recorder.Header().Get("Cache-Control") != "no-store" || recorder.Header().Get("Content-Security-Policy") != bundle.CSP {
		t.Fatalf("HTML integrity headers: %d %v", recorder.Code, recorder.Header())
	}
	script := regexp.MustCompile(`(?s)<script type="module">(.*?)</script>`).FindSubmatch(recorder.Body.Bytes())
	style := regexp.MustCompile(`(?s)<style>(.*?)</style>`).FindSubmatch(recorder.Body.Bytes())
	if len(script) != 2 || len(style) != 2 || !strings.Contains(bundle.CSP, hashSource(script[1])) || !strings.Contains(bundle.CSP, hashSource(style[1])) {
		t.Fatal("served inline bytes differ from hashed bytes")
	}
}

// The served page is read in place from the bundle and is byte for
// byte the page that was built and hashed, whole and by any range.
func TestInlinePageInPlaceSpellsBuiltHTML(t *testing.T) {
	for _, swap := range []bool{false, true} {
		fixture := inlineFixture()
		if swap { // stylesheet before the script
			fixture["index.html"].Data = []byte(`<!doctype html><html><head><link rel="stylesheet" crossorigin href="/ui/assets/app-test.css"><script type="module" crossorigin src="/ui/assets/app-test.js"></script></head><body></body></html>`)
		}
		bundle, err := prepareInlineBundle(fixture)
		if err != nil {
			t.Fatal(err)
		}
		if bundle.parts == nil {
			t.Fatal("fixture was not laid out in place")
		}
		page, done, err := inlineBundle{CSP: bundle.CSP, parts: bundle.parts}.page(fixture)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(page)
		if err != nil || !bytes.Equal(got, bundle.HTML) {
			t.Fatalf("in-place page differs from built HTML: %v\n%s\n%s", err, got, bundle.HTML)
		}
		reader := page.(io.ReaderAt)
		for off := 0; off <= len(bundle.HTML); off++ {
			for _, n := range []int{1, 7, 64, len(bundle.HTML)} {
				buf := make([]byte, n)
				read, err := reader.ReadAt(buf, int64(off))
				want := bundle.HTML[off:min(off+n, len(bundle.HTML))]
				if !bytes.Equal(buf[:read], want) || (read < n) != (err == io.EOF) {
					t.Fatalf("ReadAt(%d, %d) = %q, %v; want %q", n, off, buf[:read], err, want)
				}
			}
		}
		done()
	}
}

// Whatever cannot be proven equal keeps the page as built: a normalized
// member, or a stylesheet tag that also occurs inside the script.
func TestInlinePageFallsBackToBuiltHTML(t *testing.T) {
	crlf := inlineFixture()
	crlf["assets/app-test.js"].Data = []byte("document.title=\"a\";\r\ndocument.title=\"b\";")
	echo := inlineFixture()
	echo["assets/app-test.js"].Data = []byte(`const tag='<link rel="stylesheet" crossorigin href="/ui/assets/app-test.css">';`)
	for name, fixture := range map[string]fstest.MapFS{"normalized": crlf, "tag inside script": echo} {
		bundle, err := prepareInlineBundle(fixture)
		if err != nil {
			t.Fatal(name, err)
		}
		if bundle.parts != nil {
			t.Fatalf("%s: laid out in place", name)
		}
		page, done, err := bundle.page(fixture)
		if err != nil {
			t.Fatal(name, err)
		}
		got, _ := io.ReadAll(page)
		done()
		if !bytes.Equal(got, bundle.HTML) {
			t.Fatalf("%s: served bytes differ from built HTML", name)
		}
	}
	changed := inlineFixture()
	bundle, err := prepareInlineBundle(changed)
	if err != nil || bundle.parts == nil {
		t.Fatal("fixture was not laid out in place", err)
	}
	changed["assets/app-test.js"].Data = append(changed["assets/app-test.js"].Data, ' ')
	if _, _, err := bundle.page(changed); err == nil {
		t.Fatal("served a member whose size changed after validation")
	}
}

// The memory effect: once validated, the embedded console page holds only
// the index fragments on the heap, not the ~2 MB inlined script and style.
func TestEmbeddedPageIsNotHeldOnTheHeap(t *testing.T) {
	bundle, err := embeddedInline()
	if err != nil {
		t.Fatal(err)
	}
	held := len(bundle.HTML)
	for _, p := range bundle.parts {
		held += len(p.data)
	}
	root, _ := fs.Sub(assets, "dist")
	built, err := prepareInlineBundle(root)
	if err != nil {
		t.Fatal(err)
	}
	if bundle.parts == nil || bundle.HTML != nil || held > 16<<10 {
		t.Fatalf("embedded page holds %d bytes on the heap (built page %d)", held, len(built.HTML))
	}
	recorder := httptest.NewRecorder()
	Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/ui/keys", nil))
	if recorder.Code != 200 || !bytes.Equal(recorder.Body.Bytes(), built.HTML) || recorder.Header().Get("Content-Length") != strconv.Itoa(len(built.HTML)) {
		t.Fatalf("served page differs from the built page: %d, %d bytes", recorder.Code, recorder.Body.Len())
	}
	ranged := httptest.NewRecorder()
	request := httptest.NewRequest("GET", "/ui", nil)
	request.Header.Set("Range", "bytes=100-199")
	Handler().ServeHTTP(ranged, request)
	if ranged.Code != 206 || !bytes.Equal(ranged.Body.Bytes(), built.HTML[100:200]) {
		t.Fatalf("range of the page: %d %q", ranged.Code, ranged.Body.Bytes())
	}
	t.Logf("built page %d bytes, held %d bytes", len(built.HTML), held)
}
