package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
)

func TestAcceptedEncodings(t *testing.T) {
	for header, want := range map[string][2]bool{
		"":                           {false, false},
		"gzip, deflate, br, zstd":    {true, true},
		"gzip, deflate":              {false, true},
		"br;q=0, gzip":               {false, true},
		"BR;Q=0.5":                   {true, false},
		"gzip;q=0, br;q=0":           {false, false},
		"*":                          {true, true},
		"*;q=0":                      {false, false},
		"*, br;q=0":                  {false, true},
		"identity":                   {false, false},
		"x-gzip":                     {false, true},
		"gzip;q=nonsense":            {false, false},
		" gzip ; q=1.0 , br ; q=0.1": {true, true},
	} {
		br, gz := acceptedEncodings(header)
		if br != want[0] || gz != want[1] {
			t.Errorf("Accept-Encoding %q: br %v gzip %v, want %v", header, br, gz, want)
		}
	}
}

func builtPage(t *testing.T) []byte {
	t.Helper()
	bundle, err := prepareInlineBundle(embeddedRoot())
	if err != nil {
		t.Fatal(err)
	}
	return bundle.HTML
}

func serve(handler http.Handler, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest("GET", "/ui/", nil)
	for k, v := range headers {
		request.Header.Set(k, v)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// Each encoding decodes to the page that was built and hashed, with
// its own length and validator, the same CSP and Vary on every answer.
func TestCompressedPageDecodesToTheBuiltPage(t *testing.T) {
	if err := Precompress(); err != nil {
		t.Fatal(err)
	}
	<-BrotliReady()
	built := builtPage(t)
	bundle, _ := embeddedInline()
	handler := Handler()
	etags := map[string]string{}
	for _, accept := range []string{"gzip, deflate, br", "gzip", ""} {
		got := serve(handler, map[string]string{"Accept-Encoding": accept})
		h := got.Header()
		if got.Code != 200 || h.Get("Vary") != "Accept-Encoding" || h.Get("Cache-Control") != "no-cache" || h.Get("Content-Security-Policy") != bundle.CSP || !strings.HasPrefix(h.Get("Content-Type"), "text/html") || h.Get("Content-Length") != strconv.Itoa(got.Body.Len()) {
			t.Fatalf("%q: %d %v", accept, got.Code, h)
		}
		var body []byte
		var err error
		switch encoding := h.Get("Content-Encoding"); encoding {
		case "br":
			body, err = io.ReadAll(brotli.NewReader(got.Body))
		case "gzip":
			var r *gzip.Reader
			if r, err = gzip.NewReader(got.Body); err == nil {
				body, err = io.ReadAll(r)
			}
		case "":
			body = got.Body.Bytes()
		default:
			t.Fatalf("%q: encoding %q", accept, encoding)
		}
		if err != nil || !bytes.Equal(body, built) {
			t.Fatalf("%q (%s): decoded page differs from the built page: %v", accept, h.Get("Content-Encoding"), err)
		}
		script := regexp.MustCompile(`(?s)<script type="module">(.*?)</script>`).FindSubmatch(body)
		if len(script) != 2 || !strings.Contains(bundle.CSP, hashSource(script[1])) {
			t.Fatal("decoded inline script differs from the hashed bytes")
		}
		etags[h.Get("Content-Encoding")] = h.Get("ETag")
		t.Logf("%q: %s, %s bytes", accept, h.Get("Content-Encoding"), h.Get("Content-Length"))
	}
	if len(etags) != 3 || etags["br"] == etags["gzip"] || etags["br"] == etags[""] || !strings.HasSuffix(etags["br"], `-br"`) || !strings.HasSuffix(etags["gzip"], `-gzip"`) {
		t.Fatalf("validators per encoding: %v", etags)
	}
}

// A repeat visit gets 304 with no body while the build is the same; another
// encoding's or another build's validator gets the page.
func TestRevalidatedPageAnswersNotModified(t *testing.T) {
	if err := Precompress(); err != nil {
		t.Fatal(err)
	}
	<-BrotliReady()
	handler := Handler()
	for _, accept := range []string{"br", "gzip", ""} {
		first := serve(handler, map[string]string{"Accept-Encoding": accept})
		etag := first.Header().Get("ETag")
		again := serve(handler, map[string]string{"Accept-Encoding": accept, "If-None-Match": etag})
		if again.Code != http.StatusNotModified || again.Body.Len() != 0 || again.Header().Get("ETag") != etag || again.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("%q: revalidation answered %d with %d bytes, %v", accept, again.Code, again.Body.Len(), again.Header())
		}
		other := serve(handler, map[string]string{"Accept-Encoding": accept, "If-None-Match": `"0123456789abcdef0123456789abcdef"`})
		if other.Code != 200 || other.Body.Len() == 0 {
			t.Fatalf("%q: another build's validator answered %d", accept, other.Code)
		}
	}
	// A gzip client presenting the Brotli validator gets the gzip page.
	br := serve(handler, map[string]string{"Accept-Encoding": "br"}).Header().Get("ETag")
	crossed := serve(handler, map[string]string{"Accept-Encoding": "gzip", "If-None-Match": br})
	if crossed.Code != 200 || crossed.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("crossed validator answered %d %v", crossed.Code, crossed.Header())
	}
}

// With both flags off the page goes out as before this change: as built, no-store,
// no validator, whatever the client accepts.
func TestDeliveryFlagsOffKeepThePageAsBuilt(t *testing.T) {
	built := builtPage(t)
	got := serve(HandlerFor(Options{}), map[string]string{"Accept-Encoding": "gzip, br", "If-None-Match": `"0123456789abcdef0123456789abcdef"`})
	h := got.Header()
	if got.Code != 200 || h.Get("Cache-Control") != "no-store" || h.Get("ETag") != "" || h.Get("Vary") != "" || h.Get("Content-Encoding") != "" || !bytes.Equal(got.Body.Bytes(), built) {
		t.Fatalf("flags off: %d %v", got.Code, h)
	}
	// Each flag on its own.
	compressed := serve(HandlerFor(Options{Compress: true}), map[string]string{"Accept-Encoding": "gzip"})
	if compressed.Header().Get("Content-Encoding") != "gzip" || compressed.Header().Get("Cache-Control") != "no-store" || compressed.Header().Get("ETag") != "" {
		t.Fatalf("compression only: %v", compressed.Header())
	}
	revalidated := serve(HandlerFor(Options{Revalidate: true}), map[string]string{"Accept-Encoding": "gzip"})
	if revalidated.Header().Get("Content-Encoding") != "" || revalidated.Header().Get("Vary") != "" || revalidated.Header().Get("Cache-Control") != "no-cache" || revalidated.Header().Get("ETag") == "" || !bytes.Equal(revalidated.Body.Bytes(), built) {
		t.Fatalf("revalidation only: %v", revalidated.Header())
	}
}
