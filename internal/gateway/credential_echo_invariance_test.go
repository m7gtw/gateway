package gateway

import (
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"time"
	"unsafe"

	"github.com/m7gtw/gateway/internal/config"
)

// The scrubber's output for text a client chose and a provider reflected must
// not depend on the credential, except where the text carries a unit of the
// credential long enough that no client can guess it.
// These tests state that property directly, for random credentials and random
// reflected strings, and pin the genuine quotes it must still redact.

// invarianceTemplate is a provider error that reflects one client value, the
// way OpenAI quotes an invalid field.
func reflectedError(value string) string {
	return `{"error":{"message":"Invalid value: '` + value + `'. Supported values are 'system', 'user'.","type":"invalid_request_error","code":"invalid_value"}}`
}

// keyEcho is the credential echo of a call that sent key on a custom header.
func keyEcho(key string) *credentialEcho {
	p := &config.Provider{ID: "p", Protocol: "openai", Auth: &config.ProviderAuth{Type: "header", Header: "X-Key"}}
	return sentCredentials(http.Header{"X-Key": []string{key}}, p)
}

// unevenReader hands out data in the given read sizes, cycling through them.
type unevenReader struct {
	data  []byte
	sizes []int
	i     int
}

func (r *unevenReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := r.sizes[r.i%len(r.sizes)]
	r.i++
	n = min(n, len(p), len(r.data))
	copy(p, r.data[:n])
	r.data = r.data[n:]
	return n, nil
}

// scrubKey scrubs in under key read whole, one byte at a time and in uneven
// chunks, and fails if the reads disagree: the output never depends on how
// the provider's bytes arrive.
func scrubKey(t testing.TB, key, in string) string {
	t.Helper()
	return scrubEcho(t, keyEcho(key), in)
}

// scrubEcho is scrubKey for the credentials of any call.
func scrubEcho(t testing.TB, echo *credentialEcho, in string) string {
	t.Helper()
	read := func(r io.Reader) string {
		out, err := io.ReadAll(&credentialScrubber{src: io.NopCloser(r), echo: echo})
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	whole := read(strings.NewReader(in))
	if split := read(iotest.OneByteReader(strings.NewReader(in))); split != whole {
		t.Fatalf("whole read %q != byte-by-byte %q", whole, split)
	}
	if chunked := read(&unevenReader{data: []byte(in), sizes: []int{3, 1, 7, 2, 5}}); chunked != whole {
		t.Fatalf("whole read %q != chunked %q", whole, chunked)
	}
	return whole
}

// testKeyPrefixes are documented public key starts the property test draws
// keys from, and testKnownPrefixes every listed start a sample must not
// create by accident (a word that starts with one is redacted by shape).
var (
	testKeyPrefixes   = []string{"", "sk-proj-", "sk-ant-api03-", "AIza", "gsk_", "xai-", "tenant-"}
	testKnownPrefixes = []string{"sk-", "AIza", "gsk_", "xai-", "fw_", "hf_", "r8_", "pplx-", "nvapi-", "csk-", "eyJ", "ABSK", "bedrock-api-key-"}
)

// testWindow is the documented block length for key: 24, or its public
// prefix plus 16 when that is longer. The public prefix is the longest listed
// prefix it starts with, or, when longer, the key up to its last '-' or '_'
// within the first 16 characters ("tenant-" counts as public, 7 characters).
func testWindow(key string) int {
	longest := 0
	for _, prefix := range []string{"sk-proj-", "sk-svcacct-", "sk-admin-", "sk-ant-api03-", "sk-ant-admin01-", "sk-ant-", "sk-or-v1-", "sk-", "AIza", "gsk_", "xai-", "fw_", "hf_", "r8_", "pplx-", "nvapi-", "csk-", "ABSK"} {
		if strings.HasPrefix(key, prefix) {
			longest = max(longest, len(prefix))
		}
	}
	if i := strings.LastIndexAny(key[:min(len(key), 16)], "-_"); i >= 0 {
		longest = max(longest, i+1)
	}
	return max(24, longest+16)
}

const (
	lowerLetters = "abcdefghijklmnopqrstuvwxyz"
	upperLetters = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	digits       = "0123456789"
)

// randomKey draws a credential: an optional public prefix, then random
// alphanumerics, with '/', '+', '=' or '.' separators when asked.
func randomKey(rng *rand.Rand, prefix string, separators bool) string {
	alphabet := lowerLetters + upperLetters + digits
	var b strings.Builder
	b.WriteString(prefix)
	length := 24 + rng.IntN(40)
	for b.Len() < length {
		if separators && rng.IntN(6) == 0 {
			b.WriteByte("/+=."[rng.IntN(4)])
			continue
		}
		b.WriteByte(alphabet[rng.IntN(len(alphabet))])
	}
	return b.String()
}

// sameShape returns a string with the shape of key[at:at+len(frag)] that is
// not that fragment: every letter and digit past the public prefix replaced by
// a different one of the same kind; the public prefix and the separators
// stay, since they carry no secret and the shape rules read them.
func sameShape(rng *rand.Rand, frag string, at, public int) string {
	out := []byte(frag)
	for i := range out {
		if at+i < public {
			continue
		}
		for _, set := range []string{lowerLetters, upperLetters, digits} {
			if strings.IndexByte(set, out[i]) >= 0 {
				for {
					c := set[rng.IntN(len(set))]
					if c != out[i] {
						out[i] = c
						break
					}
				}
			}
		}
	}
	return string(out)
}

// reflections are what a provider makes of a reflected value: as is, with its
// own text before or after it, in another case, truncated, or masked.
var reflections = map[string]func(string) string{
	"identity":     func(g string) string { return g },
	"append":       func(g string) string { return g + "-latest" },
	"prepend":      func(g string) string { return "model-" + g },
	"prepend_":     func(g string) string { return "model_" + g },
	"upper":        strings.ToUpper,
	"lower":        strings.ToLower,
	"truncate":     func(g string) string { return g[:(len(g)+1)/2] },
	"tail":         func(g string) string { return g[len(g)/2:] },
	"stars before": func(g string) string { return "***" + g },
	"stars after":  func(g string) string { return g + "***" },
	"four stars":   func(g string) string { return "****" + g },
	"stars inside": func(g string) string { return g[:len(g)/2] + "***" + g[len(g)/2:] },
	"ellipsis":     func(g string) string { return "…" + g },
	"ellipsis cut": func(g string) string { return g + "…" },
	"bullets":      func(g string) string { return "•••" + g },
	"two dots":     func(g string) string { return ".." + g },
	"dots cut":     func(g string) string { return g + "...more" },
	"escaped mask": func(g string) string { return `\u2026` + g },
	"star concat":  func(g string) string { return g + "***-latest" },
	"circles":      func(g string) string { return "●●●" + g },
	"middle dots":  func(g string) string { return "··" + g },
	"middle dot":   func(g string) string { return g[:len(g)/2] + "·" + g[len(g)/2:] },
	"operators":    func(g string) string { return "∙∙" + g },
	"hashes":       func(g string) string { return "##" + g },
	"hashes after": func(g string) string { return g + "####" },
	"escaped dot":  func(g string) string { return `·` + g },
	"jwt dot":      func(g string) string { return "eyJhbGciOiJSUzI1NiJ9." + g },
}

func knownPrefixes(s string) string {
	var found []string
	for _, prefix := range testKnownPrefixes {
		if strings.Contains(s, prefix) {
			found = append(found, prefix)
		}
	}
	return strings.Join(found, ",")
}

// classesOf maps every letter to 'a' and every digit to '0'. The right and
// the wrong fragment differ only in letters and digits of the same kind, so
// their answers have the same classes exactly when the same bytes were
// redacted: a guess redacted in part still compares.
func classesOf(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z':
			return 'a'
		case r >= '0' && r <= '9':
			return '0'
		}
		return r
	}, s)
}

// drawCredential draws one credential of a kind the gateway sends: a static
// key with or without a public prefix (with separators, or hex), or a
// structured token. public is how many leading characters sameShape keeps,
// and again draws another credential of the same kind.
func drawCredential(rng *rand.Rand) (key string, echo *credentialEcho, public int, again func() *credentialEcho) {
	switch kind := rng.IntN(len(testKeyPrefixes) + 4); {
	case kind < len(testKeyPrefixes):
		prefix := testKeyPrefixes[kind]
		separators := rng.IntN(2) == 0
		key = randomKey(rng, prefix, separators)
		return key, keyEcho(key), len(prefix), func() *credentialEcho { return keyEcho(randomKey(rng, prefix, separators)) }
	case kind == len(testKeyPrefixes):
		// A hex key, bare or behind a listed prefix.
		prefix := []string{"", "sk-or-v1-", "sk-"}[rng.IntN(3)]
		draw := func() string { return prefix + drawFrom(rng, hexDigits, 32+rng.IntN(40)) }
		key = draw()
		return key, keyEcho(key), len(prefix), func() *credentialEcho { return keyEcho(draw()) }
	default:
		names := []string{"bedrock short-term key", "entra token", "jwt as a static key", "google adc token", "basic with a known user"}
		sample := credentialSamples[names[rng.IntN(len(names))]]
		key = sample.draw(rng)
		return key, sample.echo(key), 0, func() *credentialEcho { return sample.echo(sample.draw(rng)) }
	}
}

// longestUnitFree is the longest fragment of key that may contain no unit of
// echo: for a static key with blocks of N, 2N-2 plus the leftover
// characters between the two halves (from one character into a block to one
// character before the end of the next, across the gap); for a key matched
// only whole, all of it but one character.
func longestUnitFree(key string, echo *credentialEcho) int {
	if len(echo.groups) == 0 {
		return len(key) - 1
	}
	n := echo.groups[0].n
	return min(len(key)-1, 2*n-2+len(key)%n)
}

// containsUnit reports whether s contains a block or a whole value of echo.
// The text is read as the scrubber reads it, JSON escapes as the characters
// they stand for: a provider's "A" before a fragment that starts one
// character into a block completes it (found by the fuzzer).
func containsUnit(s string, echo *credentialEcho) bool {
	var text strings.Builder
	for b := []byte(s); len(b) > 0; {
		u, _ := readUnit(b, true)
		if u.value == 0 {
			text.WriteByte(' ')
		} else {
			text.WriteByte(u.value)
		}
		b = b[u.size:]
	}
	blocks, wholes := echoUnits(echo)
	for _, u := range append(blocks, wholes...) {
		if strings.Contains(text.String(), u) {
			return true
		}
	}
	return false
}

// checkInvariance draws one credential and a few reflected fragments of it,
// up to the longest fragment that may hold no unit, and fails when a
// fragment that holds no block and no whole value (in what the provider
// prints) gets an answer that depends on the credential, in two ways: the
// answer to the fragment differs from the answer to a fragment of the same
// shape that is not part of the credential, or the same body comes out
// differently under the credential and under another one of its kind. shape,
// from the fuzzer, is more text around the reflected value: what comes
// before its first NUL byte goes before the value, the rest after it.
func checkInvariance(t *testing.T, rng *rand.Rand, shape []byte) {
	t.Helper()
	key, echo, public, again := drawCredential(rng)
	if len(echo.groups) > 0 && echo.groups[0].n != testWindow(key) {
		t.Fatalf("credential %q: blocks of %d characters, documented %d", key[:min(len(key), 40)], echo.groups[0].n, testWindow(key))
	}
	other := again()
	scrub := func(in string) string { return scrubEcho(t, echo, in) }
	shown := reflections
	if len(shape) > 0 {
		before, after, _ := strings.Cut(string(shape), "\x00")
		shown = map[string]func(string) string{"shaped": func(g string) string { return before + g + after }}
	}
	for range 3 {
		length := 1 + rng.IntN(longestUnitFree(key, echo))
		at := rng.IntN(len(key) - length + 1)
		right := key[at : at+length]
		wrong := sameShape(rng, right, at, public)
		if right == wrong {
			continue // all public: nothing to tell apart
		}
		for name, show := range shown {
			shownRight, shownWrong := show(right), show(wrong)
			if containsUnit(shownRight, echo) || containsUnit(shownRight, other) || containsUnit(shownWrong, other) {
				// The fragment, with the provider's own text, holds a unit:
				// a genuine quote, not a guess.
				continue
			}
			body := reflectedError(shownRight)
			if a, b := scrub(body), scrubEcho(t, other, body); a != b {
				t.Fatalf("credential %q, %s of %q (%d characters): the same body comes out differently under another credential:\n sent  %q\n other %q", key[:min(len(key), 40)], name, right, length, a, b)
			}
			if name == "shaped" || shownRight == shownWrong || knownPrefixes(shownRight) != knownPrefixes(shownWrong) {
				// Fuzzed text next to the value can make letters of one class
				// differ (an escape that a hex digit completes), and
				// replacement letters can spell a listed prefix: not a pair of
				// the same shape. The comparison above covers them.
				continue
			}
			a := classesOf(scrub(body))
			b := classesOf(scrub(reflectedError(shownWrong)))
			if a != b {
				t.Fatalf("credential %q, %s of %q (%d characters): the answer tells the right fragment from a wrong one:\n right %q -> %s\n wrong %q -> %s", key[:min(len(key), 40)], name, right, length, shownRight, a, shownWrong, b)
			}
		}
	}
}

// For random credentials, with and without a public prefix, with
// separators, hex keys and structured tokens, every reflected fragment that
// holds no unit (up to 2N-2 plus the leftover for a static key with blocks,
// all but one character of a key matched whole), in every reflection, gets
// the same answer as a fragment of the same shape that is not part of the
// credential, and the same answer under another credential of its kind.
func TestScrubberAnswerIsTheSameForAnyGuessBelowTheWindow(t *testing.T) {
	rng := rand.New(rand.NewPCG(97, 20261108))
	for range 160 {
		checkInvariance(t, rng, nil)
	}
}

// The same property under the fuzzer: seed draws the credential and the
// fragments, and shape is text the provider prints around the reflected
// value (before and after its first NUL byte), so coverage-guided mutation
// can shape the input. go test runs the seed corpus in testdata/fuzz, whose
// entries are named by their content.
func FuzzScrubberAnswerIsTheSameForAnyGuess(f *testing.F) {
	for _, seed := range []uint64{1, 2, 3, 97, 1 << 40} {
		f.Add(seed, []byte(nil))
	}
	f.Fuzz(func(t *testing.T, seed uint64, shape []byte) {
		if len(shape) > 4<<10 {
			return
		}
		checkInvariance(t, rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)), shape)
	})
}

// A provider that concatenates a client's masked guess with its own
// text ("te***-latest", "model-***Kd3") must not decide on the secret. Before
// the fix the masked head or tail was compared with the credential, so the
// right guess came back redacted and a wrong one did not.
func TestMaskedConcatenationDoesNotDependOnTheCredential(t *testing.T) {
	key := "tenant-Q7x9Zr2mLp4Wv8NsKd3"
	tail := key[len(key)-3:]
	for _, c := range []struct {
		right, wrong string
		shown        func(string) string
	}{
		{key[:2] + "***", "zq***", func(g string) string { return g + "-latest" }},
		{key[:5] + "***", "zqzqz***", func(g string) string { return g + "-latest" }},
		{"***" + tail, "***ZZ9", func(g string) string { return "model-" + g }},
		{"***" + tail, "***ZZ9", func(g string) string { return "model_" + g }},
		{"…" + tail, "…ZZ9", func(g string) string { return "model-" + g }},
		{key[:4] + "..", "zqzq..", func(g string) string { return g + "ok" }},
	} {
		answer := func(guess string) string {
			return strings.ReplaceAll(scrubKey(t, key, reflectedError(c.shown(guess))), c.shown(guess), "<GUESS>")
		}
		right, wrong := answer(c.right), answer(c.wrong)
		if right != wrong {
			t.Errorf("%q: the right guess and a wrong one are told apart:\n right: %s\n wrong: %s", c.shown(c.right), right, wrong)
		}
		if !strings.Contains(right, credentialRedaction) {
			t.Errorf("%q: a masked form was not redacted by shape: %s", c.shown(c.right), right)
		}
	}
}

// Where a long word is cut never depends on the credential. Before
// the fix the forced cut at maxHeldToken followed the call's alphabet, which
// grows with the separators the secret carries, so the same body came out
// differently under a credential with '/' and one without.
func TestForcedCutDoesNotDependOnTheCredentialAlphabet(t *testing.T) {
	withSlash := "a0FQ+SUt/K9xLmNoPqRsTuVwXyZ01234567890abc="
	without := "a0FQxSUtxK9xLmNoPqRsTuVwXyZ01234567890abcx"
	for _, at := range []int{98304 - 10, 65536 - 10, 131072 - 10} {
		var b strings.Builder
		b.WriteString(`{"m":"`)
		for b.Len() < at {
			b.WriteString("ab/")
		}
		s := b.String()[:at]
		s = s[:strings.LastIndexByte(s, '/')+1]
		body := s + "sk-" + strings.Repeat("q", 40) + `"}`
		x := scrubKey(t, withSlash, body)
		y := scrubKey(t, without, body)
		if x != y {
			t.Errorf("at %d: the output depends on the credential's alphabet:\n with: %q\n without: %q", at, x[max(0, len(x)-70):], y[max(0, len(y)-70):])
		}
	}
}

// No work the scrubber does may be proportional to the client's
// request and depend on the credential, as the lazily built request index
// was (17 ms against 4 us per MiB, depending on whether a reflected guess
// matched). The scrubber is now never given the request: what it knows of a
// call is derived from the credential headers alone, and nothing it holds can
// carry request text.
func TestScrubberIsNeverGivenTheRequest(t *testing.T) {
	forbidden := map[reflect.Type]bool{
		reflect.TypeFor[url.URL]():      true,
		reflect.TypeFor[http.Header]():  true,
		reflect.TypeFor[http.Request](): true,
	}
	seen := map[reflect.Type]bool{}
	var walk func(path string, typ reflect.Type)
	walk = func(path string, typ reflect.Type) {
		if seen[typ] {
			return
		}
		seen[typ] = true
		if forbidden[typ] {
			t.Errorf("%s holds a %v, which can carry request text", path, typ)
		}
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
			walk(path, typ.Elem())
		case reflect.Struct:
			for i := range typ.NumField() {
				field := typ.Field(i)
				if name := strings.ToLower(field.Name); strings.Contains(name, "request") || strings.Contains(name, "payload") || strings.Contains(name, "header") {
					t.Errorf("%s.%s: the scrubber keeps request material", path, field.Name)
				}
				walk(path+"."+field.Name, field.Type)
			}
		}
	}
	walk("credentialEcho", reflect.TypeFor[credentialEcho]())
	walk("credentialScrubber", reflect.TypeFor[credentialScrubber]())
	// The two entry points take the outgoing credential headers and the
	// provider's answer; neither has a parameter for the request.
	if got, want := reflect.TypeOf(sentCredentials), reflect.TypeFor[func(http.Header, *config.Provider) *credentialEcho](); got != want {
		t.Errorf("sentCredentials is %v, want %v", got, want)
	}
	if got, want := reflect.TypeOf(scrubProviderError), reflect.TypeFor[func(*http.Response, string, *credentialEcho, *nameMatcher) *http.Response](); got != want {
		t.Errorf("scrubProviderError is %v, want %v", got, want)
	}
}

// Genuine quotes of the credential are still redacted: whole, by a long enough
// block, and in every masked form providers print, whatever the client sent.
func TestGenuineCredentialQuotesAreRedacted(t *testing.T) {
	const tenant = "tenant-Q7x9Zr2mLp4Wv8NsKd3"
	bedrock := "a0FQ+SUt/K9xLmNoPqRsTuVwXyZ01234567890abc="
	// Keys long enough for two blocks: blockKey's are [0,24) and [36,60)
	// ("tenant-" is public, so N is 24), separatorKey's [0,24) and [34,58).
	const blockKey = "tenant-Q7x9Zr2mLp4Wv8NsKd3aB5cD7eF9gH1jK3mN5pQ7rS9tU1vW3xY5z"
	const separatorKey = "a0FQ+SUt/K9xLmNoPqRsTuVwXyZ01234567890abc=Zq/8+Rt7Yw2Lp9Ns"
	for name, tc := range map[string]struct{ key, in, want string }{
		"whole key":           {tenant, `{"error":"key ` + tenant + ` revoked"}`, `{"error":"key [redacted] revoked"}`},
		"whole prefixed key":  {echoTestKey, `{"error":"key ` + echoTestKey + ` revoked"}`, `{"error":"key [redacted] revoked"}`},
		"openai masked":       {echoTestKey, openAIInvalidKey(echoTestKey), strings.Replace(openAIInvalidKey(echoTestKey), echoTestKey[:8]+strings.Repeat("*", len(echoTestKey)-12)+echoTestKey[len(echoTestKey)-4:], credentialRedaction, 1)},
		"stars four":          {echoTestKey, `{"m":"sk-proj-****abcd"}`, `{"m":"[redacted]"}`},
		"masked head":         {tenant, `{"error":"key te***"}`, `{"error":"key [redacted]"}`},
		"masked tail":         {tenant, `{"error":"key ***Kd3"}`, `{"error":"key [redacted]"}`},
		"head and tail":       {tenant, `{"error":"key ten***Kd3 invalid"}`, `{"error":"key [redacted] invalid"}`},
		"ellipsis tail":       {tenant, `{"error":"key …Kd3 invalid"}`, `{"error":"key …[redacted] invalid"}`},
		"escaped ellipsis":    {tenant, `{"error":"key \u2026Kd3 invalid"}`, `{"error":"key \u2026[redacted] invalid"}`},
		"google masked":       {"AIzaSyD-SyntheticGoogleKey0123456789ab", `{"error":"API key AIza…89ab not valid"}`, `{"error":"API key [redacted]…[redacted] not valid"}`},
		"dotted head":         {tenant, `{"error":"key tenant-Q7x9Zr2m... is not valid"}`, `{"error":"key [redacted]... is not valid"}`},
		"bullets":             {tenant, `{"m":"key ••••NsKd3"}`, `{"m":"key ••••[redacted]"}`},
		"first block":         {blockKey, `{"m":"key ` + blockKey[:24] + ` was"}`, `{"m":"key [redacted] was"}`},
		"last block":          {blockKey, `{"m":"key ` + blockKey[36:] + ` was"}`, `{"m":"key [redacted] was"}`},
		"prefixed head":       {echoTestKey, `{"m":"key ` + echoTestKey[:20] + ` was"}`, `{"m":"key [redacted] was"}`},
		"block inside a word": {blockKey, `{"m":"id=abc` + blockKey[34:60] + `xyz9"}`, `{"m":"id=[redacted]"}`},
		"whole inside a word": {tenant, `{"m":"id=abc` + tenant + `xyz9"}`, `{"m":"id=[redacted]"}`},
		"separators":          {bedrock, `{"error":"the key ` + bedrock + ` is not valid"}`, `{"error":"the key [redacted] is not valid"}`},
		"separators escaped":  {bedrock, `{"error":"the key ` + strings.ReplaceAll(strings.ReplaceAll(bedrock, "/", `\/`), "+", `\u002b`) + ` is not valid"}`, `{"error":"the key [redacted] is not valid"}`},
		"separator block":     {separatorKey, `{"error":"near ` + separatorKey[:26] + ` here"}`, `{"error":"near [redacted] here"}`},
		"separator key whole": {separatorKey, `{"error":"the key ` + separatorKey + ` is not valid"}`, `{"error":"the key [redacted] is not valid"}`},
		"after an escape":     {tenant, `{"error":"bad key:\n` + tenant + `"}`, `{"error":"bad key:\n[redacted]"}`},
		"escaped quotes":      {tenant, `{"m":"\u0022` + tenant + `\u0022"}`, `{"m":"\u0022[redacted]\u0022"}`},
		"sse event":           {echoTestKey, "event: error\ndata: {\"m\":\"" + echoTestKey + "\"}\n\n", "event: error\ndata: {\"m\":\"[redacted]\"}\n\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := scrubKey(t, tc.key, tc.in); got != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

// A genuine echo split across reads at any offset is redacted the same way.
func TestGenuineQuoteSplitAtEveryOffset(t *testing.T) {
	for _, key := range []string{"tenant-Q7x9Zr2mLp4Wv8NsKd3", echoTestKey, "a0FQ+SUt/K9xLmNoPqRsTuVwXyZ01234567890abc="} {
		body := `{"error":"key ` + key + ` revoked, masked ` + key[:2] + `***` + key[len(key)-5:len(key)-2] + `"}`
		want := `{"error":"key [redacted] revoked, masked [redacted]"}`
		for cut := 0; cut <= len(body); cut++ {
			out, _ := io.ReadAll(&credentialScrubber{src: io.NopCloser(&unevenReader{data: []byte(body), sizes: []int{max(cut, 1), len(body)}}), echo: keyEcho(key)})
			if string(out) != want {
				t.Fatalf("key %q split at %d: %s", key[:6], cut, out)
			}
		}
	}
}

// A credential inside a word longer than maxHeldToken, across the point
// where the scrubber cuts the word, is still redacted.
func TestGenuineQuoteAcrossTheHeldTokenLimit(t *testing.T) {
	key := "tenant-Q7x9Zr2mLp4Wv8NsKd3"
	for _, at := range []int{0, maxHeldToken - len(key), maxHeldToken - len(key)/2, maxHeldToken - 1, maxHeldToken, maxHeldToken + 7, 100<<10 - len(key)} {
		word := []byte(strings.Repeat("a", 100<<10))
		copy(word[at:], key)
		out := scrubKey(t, key, `{"m":"`+string(word)+` end"}`)
		if leak := credentialFragment(out, "sk-proj-"+key); leak != "" {
			t.Fatalf("at %d: the client saw %q of the credential", at, leak)
		}
		if !strings.HasSuffix(out, ` end"}`) || !strings.Contains(out, credentialRedaction) {
			t.Fatalf("at %d: unexpected output tail %q", at, out[max(0, len(out)-40):])
		}
	}
}

// The documented memory bound of one scrubber (docs/security.md).
// maxHeldToken counts units, not bytes, and a closed piece of a long
// word stays held for secretHold more units while the next one is open, so
// the body buffer holds up to (maxHeldToken + secretHold) units of up to six
// bytes (a "\u0061" escape) plus a read chunk: about 464 KiB, and its
// capacity can grow to about 2.5 times that before the relayed half is
// dropped. Every visible unit between words is a segment of its own, held
// until secretHold more units are read: about 8,200 segments of 32 bytes, at
// most doubled by the slice's growth. The relayed output, the read chunk and
// the hash ring add to it.
const (
	maxScrubberBuffer   = 1280 << 10
	maxScrubberSegments = 512 << 10
	maxScrubberMemory   = 2 << 20
)

// Every shape of an 8 MiB error body is scrubbed in linear time and bounded
// memory, read whole or one byte at a time. Each takes about 0.1-0.3 s here
// (2-6 s under the race detector); a quadratic path on any of them would run
// for hours, and the bound leaves room for a loaded machine.
func TestCredentialScrubberIsLinearOn8MiB(t *testing.T) {
	const size = 8 << 20
	key := "tenant-Q7x9Zr2mLp4Wv8NsKd3"
	repeat := func(unit string) string { return strings.Repeat(unit, size/len(unit)+1)[:size] }
	nearJWT := syntheticJWT(rand.New(rand.NewPCG(9, 9)))
	bodies := map[string]string{
		"one long word":   repeat("a"),
		"no key bytes":    repeat("{ } "),
		"visible gaps":    repeat(`{"/":"="}`),
		"ellipsis masks":  repeat("ab…"),
		"star masks":      repeat("x**y "),
		"single dots":     repeat("a.b."),
		"genuine echoes":  repeat(key + " "),
		"escaped units":   repeat(`A\/`),
		"near misses":     repeat(key[:15] + "Z "),
		"listed prefixes": repeat("sk-" + strings.Repeat("q", 30) + " "),
		// A credential that repeats itself matches at every character: its
		// blocks and its whole value through the rolling hash, each hit of
		// the whole value comparing only the characters past the last match.
		"periodic credential": repeat("a"),
		// The near misses of a long whole-only token: all of it but its
		// last character, again and again, never the token.
		"whole-only near misses": repeat(nearJWT[:len(nearJWT)-1]),
		"jwt shapes":             repeat("eyJ" + strings.Repeat("Q", 20) + "."),
		// maxHeldToken counts units, and an escape is up to
		// six bytes, so one held word of escaped letters holds six times as
		// many bytes; and every visible unit between words is a segment of
		// its own, held until secretHold more units are read.
		"escaped long word":      repeat(`\u0061`),
		"dense segments":         repeat("a/"),
		"dense escaped segments": repeat(`a\/`),
		"escaped dense gaps":     repeat(`\u002f`),
	}
	echoes := map[string]*credentialEcho{
		"periodic credential":    keyEcho(strings.Repeat("a", 70)),
		"whole-only near misses": credentialSamples["entra token"].echo(nearJWT),
	}
	for name, body := range bodies {
		for _, oneByte := range []bool{false, true} {
			if oneByte && name != "one long word" && name != "visible gaps" && name != "periodic credential" && name != "escaped long word" && name != "dense segments" {
				continue
			}
			var src io.Reader = strings.NewReader(body)
			if oneByte {
				src = iotest.OneByteReader(src)
			}
			echo := echoes[name]
			if echo == nil {
				echo = keyEcho(key)
			}
			scrubber := &credentialScrubber{src: io.NopCloser(src), echo: echo}
			started := time.Now()
			held, segBytes, total, memory := 0, 0, 0, 0
			buf := make([]byte, 32<<10)
			for {
				n, err := scrubber.Read(buf)
				total += n
				segs := cap(scrubber.segs) * int(unsafe.Sizeof(segment{}))
				held, segBytes = max(held, cap(scrubber.in)), max(segBytes, segs)
				memory = max(memory, cap(scrubber.in)+cap(scrubber.out)+cap(scrubber.buf)+cap(scrubber.ring)+segs)
				if err != nil {
					break
				}
			}
			elapsed := time.Since(started)
			t.Logf("%s (one byte %v): %v, %d bytes out, body buffer at most %d bytes, segments at most %d bytes, all buffers at most %d bytes", name, oneByte, elapsed, total, held, segBytes, memory)
			if elapsed > time.Minute {
				t.Errorf("%s (one byte %v): 8 MiB took %v", name, oneByte, elapsed)
			}
			if held > maxScrubberBuffer {
				t.Errorf("%s (one byte %v): held %d bytes of body, over the documented %d", name, oneByte, held, maxScrubberBuffer)
			}
			if segBytes > maxScrubberSegments {
				t.Errorf("%s (one byte %v): held %d bytes of segments, over the documented %d", name, oneByte, segBytes, maxScrubberSegments)
			}
			if memory > maxScrubberMemory {
				t.Errorf("%s (one byte %v): %d bytes in all, over the documented %d", name, oneByte, memory, maxScrubberMemory)
			}
		}
	}
}
