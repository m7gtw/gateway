package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/andybalholm/brotli"
)

// Options selects how the console page is delivered. The zero value
// is the delivery before this change: the page as built, Cache-Control: no-store.
type Options struct {
	// Compress sends the page Brotli- or gzip-encoded by Accept-Encoding
	// (console_compression).
	Compress bool
	// Revalidate sends Cache-Control: no-cache with an ETag of the page's
	// bytes instead of no-store, so a repeat visit gets 304 Not Modified
	// (console_revalidation).
	Revalidate bool
}

// The page is the same for every visitor of one build: it carries no
// session, user or request data , so compressing
// it cannot leak a secret through its size, and a validator of its bytes is
// safe to share. Session state lives in cookies and in the admin API, whose
// answers stay no-store.

// encodedPage is one representation of the page with its validator.
type encodedPage struct {
	body []byte
	etag string
}

func embeddedRoot() fs.FS {
	root, _ := fs.Sub(assets, "dist")
	return root
}

// pageDigest is the hex SHA-256 of the page as built, read once.
var digestOnce sync.Once
var compiledDigest string
var compiledDigestError error

func pageDigest() (string, error) {
	digestOnce.Do(func() {
		bundle, err := embeddedInline()
		if err != nil {
			compiledDigestError = err
			return
		}
		page, done, err := bundle.page(embeddedRoot())
		if err != nil {
			compiledDigestError = err
			return
		}
		defer done()
		sum := sha256.New()
		if _, err := io.Copy(sum, page); err != nil {
			compiledDigestError = err
			return
		}
		compiledDigest = hex.EncodeToString(sum.Sum(nil))
	})
	return compiledDigest, compiledDigestError
}

// The gzip copy is made once, synchronously, by the first caller (about
// 80 ms for the 4 MB page on one recent laptop core). Brotli at its best quality is
// about 21% smaller than gzip but costs about 4.4 s of one core, so it is
// made once in the background; until it is ready a client that accepts br
// gets gzip. Both copies stay on the heap for the life of the process
// (about 1.0 MB and 0.8 MB with today's bundle), the price of never
// compressing per request; the page itself is still read in place.
var gzipOnce, brotliOnce sync.Once
var compiledGzip, compiledBrotli encodedPage
var compiledGzipError error
var brotliReady = make(chan struct{})

// brotliQuality is Brotli's best quality: the copy is made once per process.
const brotliQuality = 11

func compressPage(encoding string, level int) (encodedPage, error) {
	digest, err := pageDigest()
	if err != nil {
		return encodedPage{}, err
	}
	bundle, err := embeddedInline()
	if err != nil {
		return encodedPage{}, err
	}
	page, done, err := bundle.page(embeddedRoot())
	if err != nil {
		return encodedPage{}, err
	}
	defer done()
	var out bytes.Buffer
	var w io.WriteCloser
	if encoding == "br" {
		w = brotli.NewWriterLevel(&out, level)
	} else if w, err = gzip.NewWriterLevel(&out, level); err != nil {
		return encodedPage{}, err
	}
	if _, err := io.Copy(w, page); err != nil {
		return encodedPage{}, err
	}
	if err := w.Close(); err != nil {
		return encodedPage{}, err
	}
	// The validator names the encoding: a cache never answers a gzip
	// client's If-None-Match with the Brotli bytes (RFC 9110, 8.8.3).
	return encodedPage{body: out.Bytes(), etag: `"` + digest[:32] + "-" + encoding + `"`}, nil
}

func gzipPage() (encodedPage, error) {
	gzipOnce.Do(func() { compiledGzip, compiledGzipError = compressPage("gzip", gzip.BestCompression) })
	return compiledGzip, compiledGzipError
}

// startBrotli makes the Brotli copy once, in the background.
func startBrotli() {
	brotliOnce.Do(func() {
		go func() {
			if page, err := compressPage("br", brotliQuality); err == nil {
				compiledBrotli = page
			}
			close(brotliReady)
		}()
	})
}

func brotliPage() (encodedPage, bool) {
	startBrotli()
	select {
	case <-brotliReady:
		return compiledBrotli, compiledBrotli.body != nil
	default:
		return encodedPage{}, false
	}
}

// Precompress makes the compressed copies of the console page at boot, so
// no request waits for them: gzip now, Brotli in the background. A request
// that finds them missing (the flag was switched on at run time) makes them
// the same way, once.
func Precompress() error {
	if _, err := gzipPage(); err != nil {
		return err
	}
	startBrotli()
	return nil
}

// serveEncoded writes a compressed copy with its exact Content-Length
// (http.ServeContent leaves the length out once Content-Encoding is set) and
// answers a matching If-None-Match with 304. It takes no Range: a range of a
// compressed copy is of no use to a browser loading the page, so it gets
// the whole copy (Accept-Ranges: none).
func serveEncoded(w http.ResponseWriter, r *http.Request, page encodedPage, revalidate bool) {
	h := w.Header()
	h.Set("Accept-Ranges", "none")
	if revalidate && (r.Method == http.MethodGet || r.Method == http.MethodHead) && noneMatch(r.Header.Get("If-None-Match"), page.etag) {
		h.Del("Content-Type")
		h.Del("Content-Encoding")
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(page.body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(page.body)
	}
}

// noneMatch reports whether If-None-Match names etag or is "*", comparing
// weakly as RFC 9110 (13.1.2) requires for this header.
func noneMatch(header, etag string) bool {
	for _, item := range strings.Split(header, ",") {
		item = strings.TrimPrefix(strings.TrimSpace(item), "W/")
		if item == "*" || item == etag {
			return true
		}
	}
	return false
}

// BrotliReady is closed once the background Brotli copy is made (or failed;
// gzip is then served to every client that accepts it).
func BrotliReady() <-chan struct{} { return brotliReady }

// acceptedEncodings reads Accept-Encoding (RFC 9110, 12.5.3): a coding
// listed with q=0 is refused, "*" stands for any coding not listed.
func acceptedEncodings(header string) (br, gz bool) {
	listed := map[string]bool{}
	star := false
	starListed := false
	for _, item := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(item), ";")
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		ok := true
		for _, param := range strings.Split(params, ";") {
			key, value, found := strings.Cut(strings.TrimSpace(param), "=")
			if found && strings.EqualFold(strings.TrimSpace(key), "q") {
				q, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				ok = err == nil && q > 0
			}
		}
		if name == "x-gzip" {
			name = "gzip"
		}
		if name == "*" {
			star, starListed = ok, true
			continue
		}
		listed[name] = ok
	}
	pick := func(name string) bool {
		if ok, found := listed[name]; found {
			return ok
		}
		return starListed && star
	}
	return pick("br"), pick("gzip")
}

// representation picks the page's encoding for a request: Brotli, then gzip,
// else the page as built (nil body: read in place).
func representation(acceptEncoding string, compress bool) (encodedPage, string, error) {
	if !compress {
		return encodedPage{}, "", nil
	}
	br, gz := acceptedEncodings(acceptEncoding)
	if br {
		if page, ok := brotliPage(); ok {
			return page, "br", nil
		}
	}
	if gz {
		page, err := gzipPage()
		if err != nil {
			return encodedPage{}, "", err
		}
		return page, "gzip", nil
	}
	return encodedPage{}, "", nil
}
