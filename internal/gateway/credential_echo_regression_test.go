package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// scrubWith runs the streaming scrubber once over in, byte by byte and whole,
// with the credential key sent through header. It returns the scrubbed text
// and fails if the two reads disagree.
func scrubWith(t *testing.T, header, key, in string) string {
	t.Helper()
	p := &config.Provider{ID: "p", Protocol: "openai", Auth: &config.ProviderAuth{Type: "header", Header: header}}
	echo := sentCredentials(http.Header{header: []string{key}}, p)
	whole, _ := io.ReadAll(&credentialScrubber{src: io.NopCloser(strings.NewReader(in)), echo: echo})
	split, _ := io.ReadAll(&credentialScrubber{src: io.NopCloser(iotest.OneByteReader(strings.NewReader(in))), echo: echo})
	if string(whole) != string(split) {
		t.Fatalf("whole %q != byte-by-byte %q", whole, split)
	}
	return string(whole)
}

// A credential that carries '/', '+' or '=' (a Bedrock-style secret access
// key) is redacted whole, separators included, instead of leaving the pieces
// around them visible ([redacted]/a0FQ+SUt/[redacted]==).
func TestCredentialWithSeparatorsRedactsWhole(t *testing.T) {
	key := "a0FQ+SUt/K9xLmNoPqRsTuVwXyZ01234567890abc="
	got := scrubWith(t, "X-Amz-Secret", key, `{"error":"the key `+key+` is not valid"}`)
	if got != `{"error":"the key [redacted] is not valid"}` {
		t.Fatalf("separator key not redacted whole: %s", got)
	}
	if leak := credentialFragment(got, "x"+key); leak != "" {
		t.Fatalf("a piece of the key survived: %q in %s", leak, got)
	}
	// A block that spans a separator is caught too, in a key long enough for
	// two blocks, even when only part of the key is echoed; a misaligned
	// piece is not, and neither is a piece of a key shorter than two blocks
	// (which is matched only whole).
	long := key + "Zq/8+Rt7Yw2Lp9Ns"
	part := scrubWith(t, "X-Amz-Secret", long, `{"error":"near `+long[:26]+` here"}`)
	if part != `{"error":"near [redacted] here"}` {
		t.Fatalf("separator-spanning block survived: %s", part)
	}
	for _, piece := range []string{long[1:25], long[4:40]} {
		if misaligned := `{"error":"near ` + piece + ` here"}`; scrubWith(t, "X-Amz-Secret", long, misaligned) != misaligned {
			t.Fatalf("a misaligned piece %q was redacted", piece)
		}
	}
	if short := `{"error":"near SUt/K9xLmNoPqRsT here"}`; scrubWith(t, "X-Amz-Secret", key, short) != short {
		t.Fatal("a piece of a key shorter than two blocks was redacted")
	}
}

// A dotted mask is recognized whatever the credential: the words on both
// sides of it go, and the dots stay.
func TestDottedMaskIsRedactedByShape(t *testing.T) {
	for _, key := range []string{"tenant-Q7x9Zr2mLp4Wv8NsKd3", "a0FQ+SUt/K9.xLmNoPqRsTuVwXyZ01234567890abc="} {
		if got := scrubWith(t, "X-Key", key, `{"m":"sk-proj-...Kd3x"}`); got != `{"m":"[redacted]...[redacted]"}` {
			t.Fatalf("dot mask under %q: %s", key[:6], got)
		}
	}
}

// A word next to a mask run is redacted by shape whatever the credential, so
// prose that looks like a mask ("is...ok") is redacted too; that is the
// accepted cost of never comparing a short word with the credential.
func TestMaskAdjacentWordsAreRedactedWhateverTheCredential(t *testing.T) {
	for _, key := range []string{"is-SyntheticTenantKey0123456789", "zz-SyntheticTenantKey0123456789"} {
		if got := scrubWith(t, "X-Key", key, `{"m":"this is...ok"}`); got != `{"m":"this [redacted]...[redacted]"}` {
			t.Fatalf("mask-adjacent words under %q: %s", key[:3], got)
		}
		if got := scrubWith(t, "X-Key", key, `{"m":"is-SyntheticT...6789"}`); got != `{"m":"[redacted]...[redacted]"}` {
			t.Fatalf("a real credential head and tail under %q: %s", key[:3], got)
		}
	}
}

// Every block of a credential with a public prefix holds sixteen characters
// past it, so a caller who knows only the documented prefix cannot probe the
// first secret characters by watching for [redacted].
func TestPublicPrefixDoesNotAnchorAWindow(t *testing.T) {
	key := echoTestKey // sk-proj-..., 54 characters: blocks [0,24) and [30,54)
	p := &config.Provider{ID: "p", Protocol: "openai"}
	echo := sentCredentials(http.Header{"Authorization": []string{"Bearer " + key}}, p)
	if len(echo.groups) != 1 || echo.groups[0].n != minSecretBlock || len(echo.groups[0].blocks) != 2 {
		t.Fatalf("blocks for a sk-proj- key: %+v", echo.groups)
	}
	for _, b := range []string{key[:24], key[30:]} {
		if _, found := echo.groups[0].blocks[b]; !found {
			t.Fatalf("block %q is not one of %v", b, echo.groups[0].blocks)
		}
	}
	for b := range echo.groups[0].blocks {
		if at := strings.Index(key, b); at < 0 || at+len(b)-max(at, len("sk-proj-")) < secretBlockMargin {
			t.Fatalf("block %q holds fewer than %d characters past the prefix", b, secretBlockMargin)
		}
	}
	for _, probe := range []string{"k-proj-" + string(key[8]), key[:19], key[1:20]} {
		out, _ := io.ReadAll(&credentialScrubber{src: io.NopCloser(strings.NewReader(`{"m":"value ` + probe + `"}`)), echo: echo})
		if strings.Contains(string(out), "[redacted]") {
			t.Fatalf("a piece shorter than the block was redacted: %s", out)
		}
	}
	// The ring that holds the rolling hashes is longer than any block and
	// any whole value, and no listed prefix is longer than the prefix bound
	// the block length assumes.
	if windowRing <= maxSecretBlock || windowRing <= maxWholeSecret || windowRing&(windowRing-1) != 0 {
		t.Fatalf("windowRing %d for blocks up to %d and whole values up to %d", windowRing, maxSecretBlock, maxWholeSecret)
	}
	for _, prefix := range publicKeyPrefixes {
		if len(prefix) > apparentPrefixScan {
			t.Fatalf("listed prefix %q is longer than %d", prefix, apparentPrefixScan)
		}
	}
}

// A compressed provider error on a real route is withheld and never reaches
// the client, with no fragment of the key (item 5).
func TestCompressedProviderErrorOnRoute(t *testing.T) {
	s := fixture(t, "https://provider.example/v1")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Capabilities = []string{"chat", "embeddings", "moderations"} })
	t.Setenv("TEST_PROVIDER_KEY", echoTestKey)
	answer := openAIInvalidKey(echoTestKey)
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 401, Header: http.Header{"Content-Type": []string{"application/json"}, "Content-Encoding": []string{"gzip"}}, Body: io.NopCloser(strings.NewReader(answer)), Request: r}, nil
	})
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"x"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	body := w.Body.String()
	if w.Code != 401 || !strings.Contains(body, "provider_error_encoded") {
		t.Fatalf("compressed error not withheld on route: %d %s", w.Code, body)
	}
	if leak := credentialFragment(body, echoTestKey); leak != "" {
		t.Fatalf("compressed route leaked %q: %s", leak, body)
	}
	if w.Header().Get("Content-Encoding") != "" {
		t.Fatalf("withheld body kept Content-Encoding")
	}
}

// A single long run of key characters is scrubbed in linear time: the held
// token is not rescanned byte by byte. A quadratic regression on four
// mebibytes delivered one byte at a time would run for minutes; linear work
// finishes in well under the cap (item 5).
func TestCredentialScrubberIsLinearOnALongRun(t *testing.T) {
	in := strings.Repeat("a", 4<<20) + " end"
	started := time.Now()
	out, err := io.ReadAll(&credentialScrubber{src: io.NopCloser(iotest.OneByteReader(strings.NewReader(in))), echo: &credentialEcho{}})
	if err != nil || string(out) != in {
		t.Fatalf("%v, %d bytes", err, len(out))
	}
	if elapsed := time.Since(started); elapsed > 20*time.Second {
		t.Fatalf("four mebibytes of one-byte reads took %v; the held token is being rescanned", elapsed)
	}
}
