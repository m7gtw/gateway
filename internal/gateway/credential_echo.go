package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
)

// Provider error bodies are relayed to the client as the provider wrote
// them, and some providers quote the credential they rejected: OpenAI's 401
// says "Incorrect API key provided: sk-proj-****abcd", a prefix and the last
// four characters of the connection's key. The client must not
// see that echo, so every provider answer with an error status is scrubbed on
// its way out of forwardMethod (and the realtime handshake), before any route
// reads, translates or relays it.
//
// Whether the gateway redacted a word is visible to the client, and a
// provider may reflect text the client chose (an invalid field value) into
// its error. Any redaction that compares a piece of reflected text with the
// credential answers a guess at that piece, so a piece must be
// one no caller can guess, given everything a caller can know or predict
// about the credential. The scrubber is built so that:
//
//   - The shape layer decides from the body alone, never from the credential:
//     a word that starts with a listed public key prefix and is long enough,
//     a word with two or more '*' or '#' in a row, a word right next to a
//     mask run (an ellipsis, a bullet, a black circle, a middle dot, a bullet
//     operator, two or more dots), and a word joined by a single dot to a
//     JWT-looking word, are redacted whatever the key is. A right guess and a
//     wrong guess of the same shape come out the same.
//   - The secret layer compares the body with the credential only through
//     units a caller cannot guess (see secretUnits): for a static key, the
//     whole key and its aligned, non-overlapping blocks; for a structured or
//     short-lived token (a JWT, an Entra or Google ADC token, a Bedrock API
//     key), only the whole value; for Basic credentials, the whole value
//     when the password alone (the user, when the password is empty) is
//     long enough. Every unit, block or whole,
//     holds at least secretBlockMargin characters that are neither a public
//     prefix, a known marker nor a Basic user a caller may know. Blocks
//     do not overlap, so
//     learning one block (by guessing all of it) tells nothing about
//     another; the whole value contains the blocks, so learning a block
//     leaves it the unknown characters of the others. The strength of the
//     layer is that of its weakest unit: min(weakest block, whole value of a
//     key too short for blocks), at least secretBlockMargin unknown
//     characters, and one request can test up to one guess of a unit per
//     character of a reflected body (see minWholeUnknown).
//   - The work per character is the same whatever the body shares with the
//     credential: one rolling-hash step per block length and per whole
//     value, and a comparison only on a hash hit (a match, which the output
//     shows anyway, or a collision).
//
// Where words end, how long a word is held and where a long word is cut use
// one fixed alphabet and fixed limits, so no boundary depends on the
// credential either. The body is read as JSON-escaped text (a "\/" or
// "\u002b" is the character it stands for), the JSON or SSE framing passes
// byte for byte, and the body is still streamed: only a word that may
// continue, a dot that may start a mask, and the last secretHold visible
// characters a unit may still cover are held back.

const credentialRedaction = "[redacted]"

// maxHeldToken bounds a word the scrubber holds while waiting for it to end.
// A longer word is judged in pieces of this many characters, cut at fixed
// offsets from its start. It counts characters, not bytes: an escape such as
// "\u0061" is six bytes, and a closed piece stays held for secretHold more
// characters while the next one is open, so the body bytes held are at most
// about six times maxHeldToken+secretHold (464 KiB), and every buffer of a
// scrubber together stays near 1 MiB (measured at most 0.9 MiB).
const maxHeldToken = 64 << 10

const (
	// minSecretBlock is the shortest block of a static key that is matched
	// on its own.
	minSecretBlock = 24
	// secretBlockMargin is how many characters of every matched block must be
	// neither a public prefix nor a known marker: the block length is at least
	// the public prefix plus this, and a block a marker leaves with fewer is
	// not matched. Sixteen such characters are at least 64 bits for hex keys
	// and about 95 bits for letters and digits; that is the strength of the
	// weakest block, and of the layer.
	secretBlockMargin = 16
	// minWholeUnknown is how many characters past the public prefix and the
	// markers (and, for Basic, how many characters of the password, or of
	// the user when the password is empty) a credential
	// needs to be matched whole: the same as a block, because a provider that
	// reflects a large body lets one request carry many guesses at once, and
	// the position of the redaction tells which one matched. Guesses
	// separated by spaces are about len(body)/len(guess) per request, but in
	// a body with no break every offset starts another window (a de Bruijn
	// sequence packs one guess per character) for a unit with no public
	// start, such as a key without a prefix matched whole: about 2^20
	// guesses per MiB. 16 unknown letters and digits (about 95 bits) still
	// leave about 2^75 requests, 16 hex characters (64 bits) about 2^44.
	// Fewer unknown characters are not matched at all.
	minWholeUnknown = secretBlockMargin
	// minPrefixedKey is the length from which a word that starts with a
	// listed public prefix is redacted by shape.
	minPrefixedKey = 20
	// maxWholeSecret is the longest whole value matched; a longer structured
	// token is matched by its last maxWholeSecret characters, which hold a
	// JWT's signature.
	maxWholeSecret = 8192
	// apparentPrefixScan bounds the start of a key searched for an unlisted
	// constant prefix ending in '-' or '_' ("tenant-", "acme_live_").
	apparentPrefixScan = 16
)

// publicKeyPrefixes are the documented starts of provider keys and tokens.
// They name a credential's kind, not the credential: a word that starts with
// one and has at least minPrefixedKey characters is redacted by shape, and a
// static key that starts with one gets blocks long enough to hold
// secretBlockMargin characters past it.
var publicKeyPrefixes = []string{
	"sk-proj-", "sk-svcacct-", "sk-admin-", // OpenAI project, service account and admin keys
	"sk-ant-api03-", "sk-ant-admin01-", "sk-ant-", // Anthropic
	"sk-or-v1-",        // OpenRouter
	"sk-",              // OpenAI user keys, DeepSeek and other OpenAI-style keys
	"AIza",             // Google API keys (Gemini)
	"gsk_",             // Groq
	"xai-",             // xAI
	"fw_",              // Fireworks AI
	"hf_",              // Hugging Face
	"r8_",              // Replicate
	"pplx-",            // Perplexity
	"nvapi-",           // NVIDIA API catalog
	"csk-",             // Cerebras
	"ABSK",             // Amazon Bedrock long-term API keys
	"bedrock-api-key-", // Amazon Bedrock short-term API keys
	"eyJ",              // a JWT: the base64 of a JSON header
}

// publicKeyMarkers are fixed runs some keys carry inside them: legacy and
// project OpenAI keys hold "T3BlbkFJ", the base64 of "OpenAI". They count as
// public wherever they occur in a credential.
var publicKeyMarkers = []string{"T3BlbkFJ"}

// maxSecretBlock is the longest block any credential gets: the public prefix
// is at most apparentPrefixScan characters (no listed prefix is longer).
const maxSecretBlock = apparentPrefixScan + secretBlockMargin

// secretHold is how many visible characters after a byte can still complete
// a unit that covers it: the longest whole value, the same for every call, so
// how long output is held does not depend on the credential.
const secretHold = maxWholeSecret - 1

// windowRing holds the last units for the rolling hashes of the blocks and
// the whole values; a power of two larger than maxWholeSecret (checked by a
// test), so the unit leaving the longest whole value is still in it.
const windowRing = 2 * maxWholeSecret

// windowHashBase is the rolling hash's multiplier, random per process. A
// hash match is always confirmed against the block itself, so a collision
// costs one comparison and never a redaction.
var windowHashBase = rand.Uint64() | 1 // #nosec G404 -- rolling-hash spread; every match is confirmed byte for byte

// publicPrefix is how many leading characters of secret are public: its
// longest listed prefix, or, when longer, the run up to its last '-' or '_'
// within the first apparentPrefixScan characters, an unlisted constant start
// such as "tenant-". Counting a random '-' as a prefix only lengthens the
// blocks.
func publicPrefix(secret string) int {
	longest := 0
	for _, prefix := range publicKeyPrefixes {
		if strings.HasPrefix(secret, prefix) {
			longest = max(longest, len(prefix))
		}
	}
	if i := strings.LastIndexAny(secret[:min(len(secret), apparentPrefixScan)], "-_"); i >= 0 {
		longest = max(longest, i+1)
	}
	return min(longest, apparentPrefixScan)
}

// secretBlock is the block length for one static key: minSecretBlock, or its
// public prefix plus secretBlockMargin when longer.
func secretBlock(secret string) int {
	return max(minSecretBlock, publicPrefix(secret)+secretBlockMargin)
}

// publicChars marks the characters of secret a caller can derive from its
// public structure: the public prefix and every known marker.
func publicChars(secret string) []bool {
	public := make([]bool, len(secret))
	for i := range publicPrefix(secret) {
		public[i] = true
	}
	for _, marker := range publicKeyMarkers {
		for at := 0; ; {
			i := strings.Index(secret[at:], marker)
			if i < 0 {
				break
			}
			for k := at + i; k < at+i+len(marker); k++ {
				public[k] = true
			}
			at += i + 1
		}
	}
	return public
}

// secretUnits is the policy of the secret layer for one credential part (a
// run of visible ASCII): what of it is matched. Every unit is chosen so that a
// caller who knows the public structure (prefix, markers) still has to guess
// at least secretBlockMargin characters of a block, or minWholeUnknown
// characters of a whole value, and so that matching one block gives away
// nothing of another (the whole value contains the blocks; learning one
// block leaves it the unknown characters of the others). Basic credentials
// are recorded by addBasic instead.
//
//   - whole: the part itself (its last maxWholeSecret characters when
//     longer), when it holds minWholeUnknown characters past its public
//     structure.
//   - blocks, for a static key of at least two blocks (structured tokens get
//     none): the part is cut into k = len/N blocks of N = secretBlock
//     characters, the first half aligned from the start (offsets 0, N, 2N...)
//     and the second half aligned from the end, so the len%N characters left
//     over sit between the two halves and a block holds the key's first and
//     last N characters. Blocks never overlap. A block with fewer than
//     secretBlockMargin characters past the prefix and markers is left out,
//     and then the whole value is matched only if it holds minWholeUnknown
//     unknown characters outside the blocks that are matched.
//
// A fragment of a static key is therefore matched only when it contains a
// whole block: one of N characters at either end, and up to about 2N (3N
// across the middle gap) elsewhere, is not.
func secretUnits(part string, structured bool) (blocks []string, whole string) {
	public := publicChars(part)
	unknown := func(from, to int) int {
		n := 0
		for i := from; i < to; i++ {
			if !public[i] {
				n++
			}
		}
		return n
	}
	if from := max(0, len(part)-maxWholeSecret); unknown(from, len(part)) >= minWholeUnknown {
		whole = part[from:]
	}
	if structured {
		return nil, whole
	}
	n := secretBlock(part)
	k := len(part) / n
	if k < 2 {
		// Two blocks would overlap: the whole key is the only unit.
		return nil, whole
	}
	gap := len(part) % n
	left := false
	for i := range k {
		at := i * n
		if i >= (k+1)/2 {
			at += gap
		}
		if unknown(at, at+n) >= secretBlockMargin {
			blocks = append(blocks, part[at:at+n])
			for j := at; j < at+n; j++ {
				// A caller who learned this block knows its characters.
				public[j] = true
			}
		} else {
			left = true
		}
	}
	if left && whole != "" && unknown(len(part)-len(whole), len(part)) < minWholeUnknown {
		// A block was left out, so the whole value is the only unit that
		// covers its characters; once the matched blocks are learned, it must
		// still hold minWholeUnknown unknown characters, or it would complete
		// the left-out block cheaply.
		whole = ""
	}
	return blocks, whole
}

// structuredToken reports whether a credential value has a structure a
// caller can largely predict, so only the whole value is matched: a JWT (a
// JSON header in base64, two or more dots) or an Amazon Bedrock API key
// (base64 of text with a fixed layout).
func structuredToken(value string) bool {
	return strings.HasPrefix(value, "eyJ") && strings.Count(value, ".") >= 2 ||
		strings.HasPrefix(value, "bedrock-api-key-") || strings.HasPrefix(value, "ABSK")
}

// listedPrefix reports whether word starts with a listed public prefix.
func listedPrefix(word []byte) bool {
	for _, prefix := range publicKeyPrefixes {
		if bytes.HasPrefix(word, []byte(prefix)) {
			return true
		}
	}
	return false
}

// credentialEcho is what the scrubber knows of the credentials one provider
// call sent: their blocks, grouped by length, and their whole values. It is
// derived from the outgoing credential headers alone.
type credentialEcho struct {
	groups []blockGroup
	wholes []wholeMatcher
}

// blockGroup is the set of credential blocks of one length, found with a
// rolling hash.
type blockGroup struct {
	n      int
	pow    uint64 // windowHashBase^n, to drop the unit leaving the block
	hashes map[uint64]struct{}
	blocks map[string]struct{}
}

// wholeMatcher finds one whole value with a rolling hash over its length:
// one step per character whatever the body shares with the value (a
// Knuth-Morris-Pratt matcher did more work after text that matched more of
// the value's start, a timing channel per character). A hash hit is
// confirmed against the value itself; when it follows a confirmed match by
// fewer than len(pattern) characters, the two can both be matches only if
// that distance is a period of the value, and then only the characters
// past the earlier match are compared, so a value that repeats itself in
// the body costs constant amortized work too.
type wholeMatcher struct {
	pattern []byte
	pow     uint64 // windowHashBase^len(pattern), to drop the unit leaving the window
	hash    uint64 // the hash of pattern
	// period[d] reports whether pattern[k] == pattern[k+d] for every k, for
	// 0 < d < len(pattern).
	period []bool
}

// addSecret records one credential. A unit never spans a space or a byte
// outside visible ASCII, which the scrubber treats as a break, so a
// credential with one is recorded part by part.
func (e *credentialEcho) addSecret(secret string, structured bool) {
	for _, part := range strings.FieldsFunc(secret, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		blocks, whole := secretUnits(part, structured)
		for _, b := range blocks {
			e.addBlock(b)
		}
		if whole != "" {
			e.addWhole(whole)
		}
	}
}

func (e *credentialEcho) addBlock(b string) {
	var g *blockGroup
	for i := range e.groups {
		if e.groups[i].n == len(b) {
			g = &e.groups[i]
		}
	}
	if g == nil {
		pow := uint64(1)
		for range len(b) {
			pow *= windowHashBase
		}
		e.groups = append(e.groups, blockGroup{n: len(b), pow: pow, hashes: map[uint64]struct{}{}, blocks: map[string]struct{}{}})
		g = &e.groups[len(e.groups)-1]
	}
	h := uint64(0)
	for i := 0; i < len(b); i++ {
		h = h*windowHashBase + uint64(b[i])
	}
	g.hashes[h] = struct{}{}
	g.blocks[b] = struct{}{}
}

func (e *credentialEcho) addWhole(w string) {
	for _, m := range e.wholes {
		if string(m.pattern) == w {
			return
		}
	}
	// The periods of w are len(w) minus each of its borders (a proper prefix
	// that is also a suffix), found with the Knuth-Morris-Pratt failure
	// function. This reads only the credential, once per call.
	fail := make([]int32, len(w))
	for i, k := 1, int32(0); i < len(w); i++ {
		for k > 0 && w[i] != w[k] {
			k = fail[k-1]
		}
		if w[i] == w[k] {
			k++
		}
		fail[i] = k
	}
	period := make([]bool, len(w))
	for b := fail[len(w)-1]; b > 0; b = fail[b-1] {
		period[len(w)-int(b)] = true
	}
	pow, h := uint64(1), uint64(0)
	for i := 0; i < len(w); i++ {
		pow *= windowHashBase
		h = h*windowHashBase + uint64(w[i])
	}
	e.wholes = append(e.wholes, wholeMatcher{pattern: []byte(w), pow: pow, hash: h, period: period})
}

// addBasic records Basic credentials, the base64 of "user:password". A
// caller may know the user (an account name, an email, a fixed "apikey"), so
// only the password counts as unknown, unless it is empty: a key sent as the
// user (curl -u "KEY:") is the secret itself, and then the user counts. The
// whole value is matched when the part that counts holds at least
// minWholeUnknown characters (runes, not bytes) that are neither a public
// prefix nor a known marker, and nothing is matched otherwise (the shape
// layer still applies). A value that is not the base64 (standard or URL
// alphabet, padded or not) of "user:password" text, valid UTF-8 without
// control characters as RFC 7617 requires, is matched like a token, whole
// only: an opaque token sent as Basic decodes to random bytes, and about one
// in sixteen 32-character tokens holds a ':' among them by chance.
func (e *credentialEcho) addBasic(value string) {
	var decoded []byte
	valid := false
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if d, err := encoding.DecodeString(value); err == nil {
			decoded, valid = d, true
			break
		}
	}
	user, password, found := bytes.Cut(decoded, []byte(":"))
	if !valid || !found || !basicText(decoded) {
		e.addSecret(value, true)
		return
	}
	secret := password
	if len(password) == 0 {
		secret = user
	}
	unknown := 0
	public := publicChars(string(secret))
	for i := range string(secret) {
		if !public[i] {
			unknown++
		}
	}
	if unknown >= minWholeUnknown {
		// Base64 is visible ASCII, so the value is one part; the last
		// maxWholeSecret characters of a longer one still hold the end of the
		// secret (the password, or the user just before an empty password).
		e.addWhole(value[max(0, len(value)-maxWholeSecret):])
	}
}

// basicText reports whether decoded Basic credentials are text, as RFC 7617
// requires of the user and the password: valid UTF-8 without control
// characters.
func basicText(decoded []byte) bool {
	if !utf8.Valid(decoded) {
		return false
	}
	for _, r := range string(decoded) {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r <= 0x9f {
			return false
		}
	}
	return true
}

// sentCredentials collects the credentials authorizeUpstream placed on the
// request: the values of the credential headers, without their scheme. The
// signed schemes (AWS SigV4, OCI) send a signature, not a reusable secret, and
// rely on the shape layer (AWS also on scrubAWSCredentialEcho). Entra and
// Google ADC access tokens and structured tokens are matched whole only, and
// Basic credentials whole only when the password (or, when it is empty, the
// user) is long enough (addBasic).
func sentCredentials(h http.Header, p *config.Provider) *credentialEcho {
	echo := &credentialEcho{}
	if p == nil {
		return echo
	}
	cloudToken := false
	switch p.AuthType() {
	case "aws_sigv4", "oci_api_key", "none":
		return echo
	case "azure_entra", "gcp_adc":
		cloudToken = true
	}
	names := []string{"Authorization", "X-Api-Key", "Api-Key", "X-Goog-Api-Key", "X-Key"}
	if p.Auth != nil && p.Auth.Header != "" {
		names = append(names, p.Auth.Header)
	}
	seen := map[string]bool{}
	for _, name := range names {
		for _, value := range h.Values(name) {
			value = strings.TrimSpace(value)
			basic := false
			if scheme, rest, found := strings.Cut(value, " "); found {
				switch strings.ToLower(scheme) {
				case "bearer", "token", "key":
					value = strings.TrimSpace(rest)
				case "basic":
					value, basic = strings.TrimSpace(rest), true
				}
			}
			if value == "" || seen[value] {
				continue
			}
			seen[value] = true
			if basic {
				echo.addBasic(value)
				continue
			}
			echo.addSecret(value, cloudToken || structuredToken(value))
		}
	}
	return echo
}

// scrubProviderError wraps an error answer's body with the scrubber. The
// length can change, so the answer is relayed without a declared length. A
// compressed body cannot be scanned: it is withheld, with the status kept.
// Net/http decodes an answer itself unless the request named Accept-Encoding,
// so a still-compressed body means either a connection set Accept-Encoding as
// a fixed header or the provider labelled an answer it did not compress; the
// gateway cannot tell them apart and withholds either way. protocol is the
// provider's, so the withheld body carries the provider's own error dialect
// (the one the rest of its errors are relayed or translated from). names is
// the credential-named field layer (built from security.provider_errors at
// boot; nil turns that layer off). The signed-URL layer always runs.
func scrubProviderError(resp *http.Response, protocol string, echo *credentialEcho, names *nameMatcher) *http.Response {
	if resp == nil || resp.Body == nil || resp.Body == http.NoBody {
		return resp
	}
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	if encoding := strings.TrimSpace(resp.Header.Get("Content-Encoding")); encoding != "" && !strings.EqualFold(encoding, "identity") {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		resp.Header.Del("Content-Encoding")
		resp.Header.Set("Content-Type", "application/json")
		resp.Body = io.NopCloser(bytes.NewReader(withheldCompressedBody(protocol, resp.StatusCode)))
		return resp
	}
	resp.Body = &credentialScrubber{src: resp.Body, echo: echo, fields: fieldScrub{names: names}}
	return resp
}

// withheldCompressedBody is the error body that replaces a compressed one, in
// the provider's own error dialect so a native route stays consistent. The
// marker code provider_error_encoded is always present (in the code field,
// and in the message so a translated route keeps it too).
func withheldCompressedBody(protocol string, status int) []byte {
	const message = "The provider's error answer was compressed and is withheld; the gateway log has the request ID (provider_error_encoded)"
	return withheldProviderErrorBody(protocol, status, message, "provider_error_encoded")
}

// Two independent untrusted encoding/proxy boundaries share native error framing.
func withheldProviderErrorBody(protocol string, status int, message, code string) []byte {
	var body []byte
	switch protocol {
	case "anthropic":
		body, _ = json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": messagesErrorType(status), "message": message}})
	case "gemini":
		body, _ = json.Marshal(map[string]any{"error": map[string]any{"code": status, "message": message, "status": geminiStatus(status)}})
	default:
		body, _ = json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": "upstream_error", "param": nil, "code": code}})
	}
	return body
}

// Unit classes. A unit is one character of the body as JSON text: a byte,
// a raw mask glyph, or a JSON escape ("\n", "\/", "…").
const (
	unitOther uint8 = iota // ends a word and a mask run
	unitKey                // A-Z a-z 0-9 - _: the fixed word alphabet
	unitStar               // '*' or '#': part of a word, a mask when doubled
	unitMask               // '.' and the mask glyphs: between words, a mask when strong
)

type textUnit struct {
	size  int   // bytes in the body
	class uint8 // unit class
	// value is the character for visible ASCII (0x21-0x7e), the only
	// characters a credential unit is made of; 0 for anything else, which
	// breaks a unit.
	value byte
	// strong: a mask glyph (an ellipsis, a bullet, a black circle, a middle
	// dot, a bullet operator), a mask on its own.
	strong bool
	// lf: a raw line break (one byte), which no JSON string contains.
	lf bool
}

// strongMaskRune reports whether r is a mask glyph on its own: an ellipsis
// U+2026, a bullet U+2022, a black circle U+25CF, a middle dot U+00B7 or a
// bullet operator U+2219.
func strongMaskRune(r int) bool {
	switch r {
	case 0x2026, 0x2022, 0x25CF, 0x00B7, 0x2219:
		return true
	}
	return false
}

func asciiUnit(c byte, size int) textUnit {
	u := textUnit{size: size, class: unitOther}
	if c > ' ' && c < 0x7f {
		u.value = c
	}
	switch {
	case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_':
		u.class = unitKey
	case c == '*' || c == '#':
		// '#' masks like '*' ("####abcd"); a single one ("#12", "a#b") is
		// part of a word and decides nothing. 'x' is not a mask: "xxxx" and
		// "0x1f" are too common in prose and hex.
		u.class = unitStar
	case c == '.':
		u.class = unitMask
	}
	return u
}

// readUnit reads the unit at the start of b. ok is false when b ends inside
// what may be one unit (an escape or a mask glyph cut by the read) and more
// bytes may follow; at the end of the body the bytes are taken as they are.
// A byte of any other multi-byte character is a unit of its own outside
// visible ASCII, so how a read cuts it changes nothing.
func readUnit(b []byte, end bool) (u textUnit, ok bool) {
	switch c := b[0]; {
	case c == '\\':
		return readEscape(b, end)
	case c == 0xC2: // U+0080-U+00BF: the middle dot is C2 B7
		if len(b) < 2 && !end {
			return u, false
		}
		if len(b) >= 2 && b[1] == 0xB7 {
			return textUnit{size: 2, class: unitMask, strong: true}, true
		}
		return textUnit{size: 1, class: unitOther}, true
	case c == 0xE2: // U+2000-U+2FFF: the other glyphs are E2 80 A6, E2 80 A2, E2 97 8F and E2 88 99
		if len(b) < 3 && !end && (len(b) == 1 || b[1] == 0x80 || b[1] == 0x88 || b[1] == 0x97) {
			return u, false
		}
		if len(b) >= 3 && b[1]&0xC0 == 0x80 && b[2]&0xC0 == 0x80 && strongMaskRune(0x2000|int(b[1]&0x3F)<<6|int(b[2]&0x3F)) {
			return textUnit{size: 3, class: unitMask, strong: true}, true
		}
		return textUnit{size: 1, class: unitOther}, true
	default:
		u := asciiUnit(c, 1)
		u.lf = c == '\n'
		return u, true
	}
}

// readEscape reads a JSON escape as the character it stands for; a backslash
// that starts no escape is a character of its own.
func readEscape(b []byte, end bool) (textUnit, bool) {
	backslash := asciiUnit('\\', 1)
	if len(b) < 2 {
		return backslash, end
	}
	switch d := b[1]; d {
	case '"', '\\', '/':
		return asciiUnit(d, 2), true
	case 'b', 'f', 'n', 'r', 't':
		return textUnit{size: 2, class: unitOther}, true
	case 'u':
		cp := 0
		for i := 2; i < 6; i++ {
			if i == len(b) {
				return backslash, end
			}
			digit := hexDigit(b[i])
			if digit < 0 {
				return backslash, true
			}
			cp = cp<<4 | digit
		}
		switch {
		case strongMaskRune(cp):
			return textUnit{size: 6, class: unitMask, strong: true}, true
		case cp < 0x80:
			return asciiUnit(byte(cp), 6), true
		}
		return textUnit{size: 6, class: unitOther}, true
	}
	return backslash, true
}

func hexDigit(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// segment is a run of the body read but not yet relayed: a word piece, or
// the units between words.
type segment struct {
	start, end int // body offsets
	last       int // index of its last unit
	word       bool
	open       bool // a word piece that may still grow
	settled    bool // its shape decision is final
	redact     bool // the shape decision
	hit        bool // a credential unit covers part of it
	plain      bool // units no credential unit can cover (spaces, newlines, non-ASCII)
	hasKey     bool // a word piece with a character other than '*' or '#'
	named      bool // a credential-named field's value or a URL signature
}

// wordState is the open word piece's shape so far.
type wordState struct {
	open       bool
	first      bool // the piece starts its word (it was not cut from a longer one)
	continues  bool // the last piece was cut, so the next key unit continues it
	preceded   bool // a strong mask run is right before the word
	jwt        bool // the word follows a JWT-looking word and a single dot
	hit        bool // a credential unit ended in the word: its later pieces go too
	units      int
	hasKey     bool
	stars      int // the current run of '*' or '#'
	doubleStar bool
	head       [16]byte // the first characters, for the listed prefixes
	headLen    int
}

// credentialScrubber is the streaming reader. in holds the body bytes not
// yet relayed (in[0] is at body offset inAt), segs the decisions pending on
// them, and out the scrubbed bytes not yet returned. Every field's zero value
// is the start of a body.
type credentialScrubber struct {
	src  io.ReadCloser
	echo *credentialEcho
	// fields is the credential-named field and signed-URL layer.
	fields fieldScrub
	err    error
	buf    []byte

	in      []byte
	inAt    int
	read    int // body offset of the next unit to read
	relayed int // body offset up to which out has been decided
	out     []byte
	outRead int

	segs   []segment
	popped int // segments relayed so far: segs[0] is segment number popped
	units  int // units read so far
	// breakAfter is one past the index of the last unit no credential unit
	// can span.
	breakAfter int
	ended      bool // the body ended, so every decision is final
	// redactedEnd is one past the body offset where the last relayed
	// [redacted] ended (0: none), so adjacent redactions become one.
	redactedEnd int

	word       wordState
	maskRun    int
	maskStrong bool
	// awaiting is one past the number of the word piece whose shape waits
	// for the mask run after it (0: none).
	awaiting int
	// jwtDot: the last word was JWT-looking and the units since are mask
	// units, so a word right after a single dot is part of the same token.
	jwtDot bool

	run int // visible units since the last break
	// ring holds the last windowRing visible units (allocated with the first
	// unit a matcher needs).
	ring []byte
	// hash is the rolling hash per matcher: block groups, then whole values.
	hash []uint64
	// marked is, per matcher, one past the index of the last unit its
	// previous match marked, so overlapping matches mark each segment once.
	marked []int
	// work counts matcher steps (one per matcher per visible unit, plus the
	// characters a hash hit compares); tests read it to show that the work
	// per unit does not depend on the data.
	work int
}

func (s *credentialScrubber) Read(p []byte) (int, error) {
	for s.outRead == len(s.out) {
		s.out, s.outRead = s.out[:0], 0
		if s.ended {
			return 0, s.err
		}
		if s.err != nil {
			s.scan(true)
			continue
		}
		if s.buf == nil {
			s.buf = make([]byte, 32<<10)
		}
		n, err := s.src.Read(s.buf)
		s.in = append(s.in, s.buf[:n]...)
		if err != nil {
			s.err = err
			continue
		}
		s.scan(false)
	}
	n := copy(p, s.out[s.outRead:])
	s.outRead += n
	return n, nil
}

func (s *credentialScrubber) Close() error { return s.src.Close() }

// scan reads every complete unit in, relays what is decided, and drops the
// relayed bytes once they are at least half the buffer (so each byte is
// copied a bounded number of times).
func (s *credentialScrubber) scan(end bool) {
	for s.read < s.inAt+len(s.in) {
		u, ok := readUnit(s.in[s.read-s.inAt:], end)
		if !ok {
			break
		}
		s.unit(u, s.read)
		s.read += u.size
	}
	if end {
		s.finish()
	}
	if dead := s.relayed - s.inAt; dead > 0 && dead >= len(s.in)-dead {
		s.in = s.in[:copy(s.in, s.in[dead:])]
		s.inAt = s.relayed
	}
}

func (s *credentialScrubber) pieceAt(number int) *segment { return &s.segs[number-s.popped] }

// unit takes one unit at body offset start.
func (s *credentialScrubber) unit(u textUnit, start int) {
	index := s.units
	s.units++
	end := start + u.size
	word := u.class == unitKey || u.class == unitStar
	if !word {
		if s.word.open {
			s.closeWord(u.class == unitMask)
		}
		s.word.continues = false
	}
	preceded, jwt := false, false
	if u.class == unitMask {
		s.maskRun++
		s.maskStrong = s.maskStrong || u.strong
		if s.awaiting > 0 && (s.maskStrong || s.maskRun >= 2) {
			piece := s.pieceAt(s.awaiting - 1)
			piece.redact = piece.redact || piece.hasKey
			piece.settled = true
			s.awaiting = 0
		}
	} else {
		if s.awaiting > 0 {
			s.pieceAt(s.awaiting - 1).settled = true
			s.awaiting = 0
		}
		preceded = s.maskStrong || s.maskRun >= 2
		jwt = s.jwtDot && s.maskRun == 1 && !s.maskStrong
		s.maskRun, s.maskStrong, s.jwtDot = 0, false, false
	}
	named := s.fields.step(u)
	if word {
		s.addToWord(u, start, end, index, preceded || jwt, jwt)
		if named {
			s.segs[len(s.segs)-1].named = true
		}
	} else {
		s.addGap(u, start, end, index, named)
	}
	s.match(u.value, index)
	if word && s.word.units == maxHeldToken {
		// A word this long is judged in pieces cut at fixed offsets from its
		// start; the next key unit continues the word in a new piece.
		s.closeWord(false)
		s.word.continues = true
	}
	s.relay()
}

func (s *credentialScrubber) addToWord(u textUnit, start, end, index int, preceded, jwt bool) {
	w := &s.word
	if !w.open {
		first := !w.continues
		carry := !first && w.hit
		*w = wordState{open: true, first: first, preceded: first && preceded, jwt: first && jwt, hit: carry}
		s.segs = append(s.segs, segment{start: start, word: true, open: true, hit: carry})
	}
	piece := &s.segs[len(s.segs)-1]
	piece.end, piece.last = end, index
	if w.headLen < len(w.head) {
		w.head[w.headLen] = u.value
		w.headLen++
	}
	w.units++
	if u.class == unitStar {
		w.stars++
		w.doubleStar = w.doubleStar || w.stars >= 2
	} else {
		w.stars = 0
		w.hasKey = true
	}
}

// closeWord ends the open word piece and makes its shape decision, except
// for the mask that may follow it when beforeMask: that waits for the next
// unit (awaiting).
func (s *credentialScrubber) closeWord(beforeMask bool) {
	w := &s.word
	piece := &s.segs[len(s.segs)-1]
	piece.open = false
	piece.hasKey = w.hasKey
	prefixed := w.first && w.units >= minPrefixedKey && listedPrefix(w.head[:w.headLen])
	piece.redact = w.hasKey && (w.doubleStar || w.preceded) || prefixed
	if beforeMask {
		s.awaiting = s.popped + len(s.segs)
		// A JWT's parts are joined by single dots: the word after the dot
		// goes with this one. The rule is transitive (w.jwt), so every word
		// of a single-dot chain after a JWT-looking word goes: eyJ….a.b.c.
		s.jwtDot = w.hasKey && (w.jwt || prefixed && bytes.HasPrefix(w.head[:w.headLen], []byte("eyJ")))
	} else {
		piece.settled = true
	}
	w.open = false
}

func (s *credentialScrubber) addGap(u textUnit, start, end, index int, named bool) {
	if u.value == 0 {
		if n := len(s.segs); n > 0 && s.segs[n-1].plain && s.segs[n-1].named == named {
			s.segs[n-1].end, s.segs[n-1].last = end, index
			return
		}
		s.segs = append(s.segs, segment{start: start, end: end, last: index, settled: true, plain: true, named: named})
		return
	}
	s.segs = append(s.segs, segment{start: start, end: end, last: index, settled: true, named: named})
}

// match advances every matcher by one unit, one rolling-hash step each (the
// hash of the last n units, for each block length n and each whole value),
// and marks the segments a confirmed match covers. A unit outside visible
// ASCII breaks every match.
func (s *credentialScrubber) match(value byte, index int) {
	if value == 0 {
		s.run = 0
		clear(s.hash)
		s.breakAfter = index + 1
		return
	}
	s.run++
	e := s.echo
	if e == nil || len(e.groups)+len(e.wholes) == 0 {
		return
	}
	if s.ring == nil {
		s.ring = make([]byte, windowRing)
		s.hash = make([]uint64, len(e.groups)+len(e.wholes))
		s.marked = make([]int, len(e.groups)+len(e.wholes))
	}
	s.ring[index%windowRing] = value
	for i := range e.groups {
		s.work++
		g := &e.groups[i]
		h := s.hash[i]*windowHashBase + uint64(value)
		if s.run > g.n {
			h -= uint64(s.ring[(index-g.n)%windowRing]) * g.pow
		}
		s.hash[i] = h
		if s.run < g.n {
			continue
		}
		if _, found := g.hashes[h]; found && s.isBlock(g, index) {
			s.mark(index-g.n+1, index, i)
		}
	}
	for i := range e.wholes {
		s.work++
		w := &e.wholes[i]
		k, n := len(e.groups)+i, len(w.pattern)
		h := s.hash[k]*windowHashBase + uint64(value)
		if s.run > n {
			h -= uint64(s.ring[(index-n)%windowRing]) * w.pow
		}
		s.hash[k] = h
		if s.run >= n && h == w.hash && s.isWhole(w, index, k) {
			s.mark(index-n+1, index, k)
		}
	}
}

// isWhole checks a hash match of whole value w (matcher k) ending at index
// against the value itself, without stopping at the first difference. When
// a confirmed match of w ended d < len(pattern) units earlier, both can be
// matches only if d is a period of w, and the units the earlier match
// covered are known to agree, so only the last d are compared.
func (s *credentialScrubber) isWhole(w *wholeMatcher, index, k int) bool {
	n := len(w.pattern)
	from := 0
	if last := s.marked[k] - 1; last >= 0 && index-last < n {
		d := index - last
		if !w.period[d] {
			return false
		}
		from = n - d
	}
	first := index - n + 1
	diff := byte(0)
	for j := from; j < n; j++ {
		diff |= s.ring[(first+j)%windowRing] ^ w.pattern[j]
	}
	s.work += n - from
	return diff == 0
}

// isBlock checks a hash match against the block itself.
func (s *credentialScrubber) isBlock(g *blockGroup, index int) bool {
	var w [maxSecretBlock]byte
	first := index - g.n + 1
	for k := 0; k < g.n; k++ {
		w[k] = s.ring[(first+k)%windowRing]
	}
	_, found := g.blocks[string(w[:g.n])]
	return found
}

// mark marks every held segment the units first..last cover: a word piece is
// then redacted whole, so the match is widened to the word characters around
// it, and when the match ends inside a word, the pieces that word still gets
// after a forced cut are redacted too. A matcher's matches have one length,
// so a match overlapping the matcher's previous one only marks past it, and
// marking costs constant amortized work per unit.
func (s *credentialScrubber) mark(first, last, matcher int) {
	from := max(first, s.marked[matcher])
	for i := len(s.segs) - 1; i >= 0 && s.segs[i].last >= from; i-- {
		s.segs[i].hit = true
	}
	s.marked[matcher] = last + 1
	if s.word.open {
		s.word.hit = true
	}
}

// relay moves every segment whose decision is final to out. A segment is
// final when its shape is settled and no credential unit can still cover it:
// a break followed it, or secretHold more units were read. Neither depends on
// the credential.
func (s *credentialScrubber) relay() {
	for len(s.segs) > 0 {
		seg := &s.segs[0]
		if !s.ended {
			if seg.open || !seg.settled {
				return
			}
			if !seg.plain && s.breakAfter <= seg.last+1 && s.units <= seg.last+secretHold {
				return
			}
		}
		if seg.redact || seg.hit || seg.named {
			if s.redactedEnd != seg.start+1 {
				s.out = append(s.out, credentialRedaction...)
			}
			s.redactedEnd = seg.end + 1
		} else {
			s.out = append(s.out, s.in[seg.start-s.inAt:seg.end-s.inAt]...)
		}
		s.relayed = seg.end
		s.segs = s.segs[1:]
		s.popped++
	}
}

// finish ends the body: the open word and a pending mask are decided as they
// stand, and everything held is relayed.
func (s *credentialScrubber) finish() {
	if s.word.open {
		s.closeWord(false)
	}
	if s.awaiting > 0 {
		s.pieceAt(s.awaiting - 1).settled = true
		s.awaiting = 0
	}
	s.ended = true
	s.relay()
}
