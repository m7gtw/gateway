package gateway

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The window policy. Overlapping
// windows made a credential as weak as its most predictable window: once one
// window is known, the next one has a single unknown character. The secret
// layer now matches only aligned, non-overlapping blocks of a static key, and
// only the whole value of a structured or short-lived token.

// credentialSample is one kind of credential the gateway sends: how the call
// carries it and a generator of credentials with the same public structure.
type credentialSample struct {
	provider   *config.Provider
	header     string
	scheme     string // "Bearer ", "Basic " or "" (sent as is)
	structured bool   // matched whole only
	draw       func(rng *rand.Rand) string
}

const (
	alnum      = lowerLetters + upperLetters + digits
	hexDigits  = "0123456789abcdef"
	base64URL  = alnum + "-_"
	upperAlnum = upperLetters + digits
)

func drawFrom(rng *rand.Rand, alphabet string, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[rng.IntN(len(alphabet))]
	}
	return string(b)
}

// syntheticJWT is an Entra-style access token: a header and claims a caller
// can predict, and a random signature. Never a real token.
func syntheticJWT(rng *rand.Rand) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"synthetic-kid","typ":"JWT"}`))
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"aud":"https://cognitiveservices.azure.com","iss":"https://sts.windows.net/00000000-0000-0000-0000-000000000000/","exp":1762700000}`))
	return header + "." + claims + "." + drawFrom(rng, base64URL, 342)
}

// syntheticBedrockShortTermKey has the shape of an Amazon Bedrock short-term
// API key: a public prefix and the base64 of a presigned URL whose text is
// public except for the access key ID and the signature. Never a real key.
func syntheticBedrockShortTermKey(rng *rand.Rand) string {
	url := "bedrock.amazonaws.com/?Action=CallWithBearerToken&X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=ASIA" + drawFrom(rng, upperAlnum, 16) +
		"%2F20261109%2Fus-east-1%2Fbedrock%2Faws4_request&X-Amz-Date=20261109T120000Z&X-Amz-Expires=43200&X-Amz-SignedHeaders=host&X-Amz-Signature=" + drawFrom(rng, hexDigits, 64) + "&Version=1"
	return "bedrock-api-key-" + base64.StdEncoding.EncodeToString([]byte(url))
}

var credentialSamples = map[string]credentialSample{
	"static sk-proj key": {provider: &config.Provider{ID: "p", Protocol: "openai"}, header: "Authorization", scheme: "Bearer ",
		draw: func(rng *rand.Rand) string { return "sk-proj-" + drawFrom(rng, alnum, 60) }},
	"anthropic key": {provider: &config.Provider{ID: "p", Protocol: "anthropic"}, header: "X-Api-Key",
		draw: func(rng *rand.Rand) string { return "sk-ant-api03-" + drawFrom(rng, base64URL, 93) }},
	"legacy sk key with marker": {provider: &config.Provider{ID: "p", Protocol: "openai"}, header: "Authorization", scheme: "Bearer ",
		draw: func(rng *rand.Rand) string {
			return "sk-" + drawFrom(rng, alnum, 20) + "T3BlbkFJ" + drawFrom(rng, alnum, 20)
		}},
	"prefixed hex key": {provider: &config.Provider{ID: "p", Protocol: "openai"}, header: "Authorization", scheme: "Bearer ",
		draw: func(rng *rand.Rand) string { return "sk-or-v1-" + drawFrom(rng, hexDigits, 64) }},
	"bare hex key": {provider: &config.Provider{ID: "p", Protocol: "openai", Auth: &config.ProviderAuth{Type: "header", Header: "Api-Key"}}, header: "Api-Key",
		draw: func(rng *rand.Rand) string { return drawFrom(rng, hexDigits, 64) }},
	"unlisted prefix key": {provider: &config.Provider{ID: "p", Protocol: "openai", Auth: &config.ProviderAuth{Type: "header", Header: "X-Key"}}, header: "X-Key",
		draw: func(rng *rand.Rand) string { return "acme_live_" + drawFrom(rng, alnum, 48) }},
	"bedrock short-term key": {provider: &config.Provider{ID: "p", Protocol: "openai"}, header: "Authorization", scheme: "Bearer ", structured: true,
		draw: syntheticBedrockShortTermKey},
	"entra token": {provider: &config.Provider{ID: "p", Protocol: "openai", Auth: &config.ProviderAuth{Type: "azure_entra"}}, header: "Authorization", scheme: "Bearer ", structured: true,
		draw: syntheticJWT},
	"jwt as a static key": {provider: &config.Provider{ID: "p", Protocol: "openai"}, header: "Authorization", scheme: "Bearer ", structured: true,
		draw: syntheticJWT},
	"google adc token": {provider: &config.Provider{ID: "p", Protocol: "openai", Auth: &config.ProviderAuth{Type: "gcp_adc"}}, header: "Authorization", scheme: "Bearer ", structured: true,
		draw: func(rng *rand.Rand) string { return "ya29." + drawFrom(rng, base64URL, 150) }},
	"basic with a known user": {provider: &config.Provider{ID: "p", Protocol: "openai", Auth: &config.ProviderAuth{Type: "header", Header: "Authorization"}}, header: "Authorization", scheme: "Basic ", structured: true,
		draw: func(rng *rand.Rand) string {
			return base64.StdEncoding.EncodeToString([]byte("alice:" + drawFrom(rng, alnum, 24)))
		}},
	// A key whose first block is mostly the public
	// marker, so that block is left out. The whole value then holds the
	// other block plus five unknown characters: once the matched block is
	// learned, five would be left, so the whole value is not matched either.
	"key with a block left out": {provider: &config.Provider{ID: "p", Protocol: "openai", Auth: &config.ProviderAuth{Type: "header", Header: "X-Key"}}, header: "X-Key",
		draw: func(rng *rand.Rand) string {
			return "sk-" + "T3BlbkFJT3BlbkFJ" + drawFrom(rng, alnum, 5) + drawFrom(rng, alnum, 24)
		}},
	// A key sent as the Basic user with an empty password
	// (curl -u "KEY:"): the user is the secret.
	"basic with the key as the user": {provider: &config.Provider{ID: "p", Protocol: "openai", Auth: &config.ProviderAuth{Type: "header", Header: "Authorization"}}, header: "Authorization", scheme: "Basic ", structured: true,
		draw: func(rng *rand.Rand) string {
			return base64.StdEncoding.EncodeToString([]byte(drawFrom(rng, alnum, 32) + ":"))
		}},
}

func (c credentialSample) echo(value string) *credentialEcho {
	return sentCredentials(http.Header{c.header: []string{c.scheme + value}}, c.provider)
}

// publicPositions marks the characters every draw of the kind shares: the
// part of a credential a caller can derive from its public structure.
func publicPositions(t *testing.T, c credentialSample, rng *rand.Rand) (sample string, public []bool) {
	t.Helper()
	sample = c.draw(rng)
	public = make([]bool, len(sample))
	for i := range public {
		public[i] = true
	}
	for range 8 {
		other := c.draw(rng)
		if len(other) != len(sample) {
			t.Fatalf("draws of different lengths")
		}
		for i := range public {
			public[i] = public[i] && other[i] == sample[i]
		}
	}
	return sample, public
}

// echoUnits lists what the secret layer matches for one call: aligned blocks
// and whole values.
func echoUnits(e *credentialEcho) (blocks, wholes []string) {
	for _, g := range e.groups {
		for b := range g.blocks {
			blocks = append(blocks, b)
		}
	}
	for _, w := range e.wholes {
		wholes = append(wholes, string(w.pattern))
	}
	return blocks, wholes
}

type span struct{ from, to int }

func occurrences(s, unit string) []span {
	var out []span
	for at := 0; ; {
		i := strings.Index(s[at:], unit)
		if i < 0 {
			return out
		}
		out = append(out, span{at + i, at + i + len(unit)})
		at += i + 1
	}
}

func unknownIn(sp span, known []bool) int {
	n := 0
	for i := sp.from; i < sp.to; i++ {
		if !known[i] {
			n++
		}
	}
	return n
}

// For every kind of credential the gateway sends, no unit the secret layer
// matches is derivable from public structure (a prefix, a marker, a JWT
// header, a known user), blocks never overlap, so matching one never reduces
// another's unknown characters, and structured or short-lived tokens are
// matched only whole.
func TestScrubberSecretUnitsHoldNoPredictableBlock(t *testing.T) {
	for name, c := range credentialSamples {
		t.Run(name, func(t *testing.T) {
			rng := rand.New(rand.NewPCG(97, uint64(len(name))))
			sample, public := publicPositions(t, c, rng)
			blocks, wholes := echoUnits(c.echo(sample))
			if c.structured && len(blocks) != 0 {
				t.Fatalf("a structured token is matched by %d blocks; only the whole value may be", len(blocks))
			}
			if len(blocks)+len(wholes) == 0 {
				t.Fatal("nothing of the credential is matched")
			}
			var spans []span
			for _, b := range blocks {
				if len(b) < minSecretBlock {
					t.Fatalf("block %q of %d characters, under %d", b, len(b), minSecretBlock)
				}
				found := occurrences(sample, b)
				if len(found) == 0 {
					t.Fatalf("block %q is not a piece of the credential", b)
				}
				for _, sp := range found {
					if unknown := unknownIn(sp, public); unknown < secretBlockMargin {
						t.Errorf("block at %d..%d has %d characters a caller cannot derive, under %d", sp.from, sp.to, unknown, secretBlockMargin)
					}
					spans = append(spans, sp)
				}
			}
			for _, w := range wholes {
				for _, sp := range occurrences(sample, w) {
					if unknown := unknownIn(sp, public); unknown < minWholeUnknown {
						t.Errorf("whole unit at %d..%d has %d unknown characters", sp.from, sp.to, unknown)
					}
				}
				if w != sample && !(len(sample) > maxWholeSecret && strings.HasSuffix(sample, w)) {
					t.Errorf("a whole unit %q is not the whole credential", w)
				}
			}
			// Matching (learning) any one block leaves every other block with
			// exactly the unknown characters it had, and the whole value,
			// which contains every block, with at least secretBlockMargin: the
			// layer is as strong as its weakest unit, a block or the whole
			// value of a key too short for blocks.
			var wholeSpans []span
			for _, w := range wholes {
				wholeSpans = append(wholeSpans, occurrences(sample, w)...)
			}
			for i, learned := range spans {
				known := append([]bool(nil), public...)
				for k := learned.from; k < learned.to; k++ {
					known[k] = true
				}
				for j, other := range spans {
					if i != j && unknownIn(other, known) != unknownIn(other, public) {
						t.Fatalf("knowing block %d..%d reduces block %d..%d from %d to %d unknown characters", learned.from, learned.to, other.from, other.to, unknownIn(other, public), unknownIn(other, known))
					}
				}
				for _, whole := range wholeSpans {
					if unknownIn(whole, known) < secretBlockMargin {
						t.Fatalf("knowing block %d..%d leaves the whole value %d unknown characters, under %d", learned.from, learned.to, unknownIn(whole, known), secretBlockMargin)
					}
				}
			}
			for _, whole := range wholeSpans {
				if unknownIn(whole, public) < secretBlockMargin {
					t.Errorf("the whole value has %d unknown characters, under %d", unknownIn(whole, public), secretBlockMargin)
				}
			}
		})
	}
}

// The chain the overlapping windows allowed: a caller who knows (or can
// predict) the credential up to some point reflects the known characters plus
// one guessed character and reads whether the answer is redacted; a right
// guess extends what it knows by one, and the next window has one unknown
// character again. With aligned blocks the chain stops: a caller handed all
// but one character of the first block learns that character and nothing
// past it, since the next block shares no character with the first.
func TestMisalignedBlockIsNotAnOracle(t *testing.T) {
	key := "sk-proj-" + drawFrom(rand.New(rand.NewPCG(1, 2)), alnum, 60)
	told := func(m, length int) bool {
		known := key[m-length+1 : m]
		wrong := byte('Z')
		if key[m] == wrong {
			wrong = 'Q'
		}
		right := strings.ReplaceAll(scrubKey(t, key, reflectedError(known+key[m:m+1])), known+key[m:m+1], "<GUESS>")
		other := strings.ReplaceAll(scrubKey(t, key, reflectedError(known+string(wrong))), known+string(wrong), "<GUESS>")
		return right != other
	}
	known := 23 // handed to the caller: the public prefix and 15 more
	for known < len(key) {
		learned := false
		for length := 2; length <= min(known+1, 40) && !learned; length++ {
			learned = told(known, length)
		}
		if !learned {
			break
		}
		known++
	}
	if known > 24 {
		t.Fatalf("starting from 23 known characters, guessing one character at a time recovered %d of %d", known, len(key))
	}
}

// A structured token is matched only whole: a reflected run of its
// predictable header and claims, or of its base64 text, is no oracle, and the
// whole token is still redacted.
func TestScrubberMatchesStructuredTokensWholeOnly(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for name, c := range credentialSamples {
		if !c.structured {
			continue
		}
		t.Run(name, func(t *testing.T) {
			token := c.draw(rng)
			echo := c.echo(token)
			scrub := func(in string) string { return scrubEcho(t, echo, in) }
			for _, cut := range [][2]int{{0, min(60, len(token)-1)}, {5, len(token) / 2}, {len(token) / 3, len(token) - 1}, {1, len(token)}} {
				frag := token[cut[0]:cut[1]]
				sameForBothGuesses(t, "fragment", frag, otherLastAlnum(frag), func(probe string) string { return scrub(reflectedError(probe)) })
			}
			if got := scrub(`{"error":"token ` + token + ` expired"}`); got != `{"error":"token [redacted] expired"}` {
				t.Fatalf("the whole token was not redacted whole: %s", got)
			}
		})
	}
}

// otherLastAlnum changes the last letter or digit of s to another one, so the
// result has the same word boundaries and is not s.
func otherLastAlnum(s string) string {
	b := []byte(s)
	for i := len(b) - 1; i >= 0; i-- {
		if strings.IndexByte(alnum, b[i]) >= 0 {
			if b[i] == 'Q' {
				b[i] = 'R'
			} else {
				b[i] = 'Q'
			}
			return string(b)
		}
	}
	return s + "Q"
}

// The mask glyphs providers and consoles print besides '*', '…'
// and '•' are masks too, raw or JSON-escaped: a black circle, a middle dot,
// a bullet operator, and runs of '#'. A single 'x' run is not (too common in
// prose and hex). Decided by shape, whatever the credential.
func TestScrubberRedactsMoreMaskGlyphsByShape(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"black circles":         {`{"m":"key ●●●●abcd"}`, `{"m":"key ●●●●[redacted]"}`},
		"escaped black circles": {`{"m":"key \u25cf\u25CFabcd"}`, `{"m":"key \u25cf\u25CF[redacted]"}`},
		"middle dots":           {`{"m":"key ··abcd"}`, `{"m":"key ··[redacted]"}`},
		"one middle dot":        {`{"m":"key ab·cd"}`, `{"m":"key [redacted]·[redacted]"}`},
		"escaped middle dot":    {`{"m":"key \u00b7abcd"}`, `{"m":"key \u00b7[redacted]"}`},
		"bullet operators":      {`{"m":"key ∙∙∙abcd"}`, `{"m":"key ∙∙∙[redacted]"}`},
		"hashes":                {`{"m":"key ####abcd"}`, `{"m":"key [redacted]"}`},
		"prefix and hashes":     {`{"m":"sk-proj-####abcd."}`, `{"m":"[redacted]."}`},
		"escaped hashes":        {`{"m":"key \u0023\u0023abcd"}`, `{"m":"key [redacted]"}`},
		"heading":               {`{"m":"## Heading"}`, ""},
		"single hash":           {`{"m":"issue #12 and a#b"}`, ""},
		"x run":                 {`{"m":"key xxxxabcd and 0x1f"}`, ""},
		"other two-byte text":   {`{"m":"café ñ"}`, ""},
		"other three-byte text": {`{"m":"a→b ≥ c"}`, ""},
		"middle dot in prose":   {`{"m":"a · b"}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			want := tc.want
			if want == "" {
				want = tc.in
			}
			for _, key := range []string{oracleKey, echoTestKey} {
				if got := scrubKey(t, key, tc.in); got != want {
					t.Fatalf("got  %s\nwant %s", got, want)
				}
			}
		})
	}
}

// A JWT-looking token is redacted by shape whatever the credential: a word
// of 20 or more characters that starts with "eyJ" (a JSON header in base64),
// and every word joined to it by single dots, so the signature goes with the
// header and claims. A Bedrock API key prefix is listed too.
func TestScrubberRedactsJWTAndBedrockShapes(t *testing.T) {
	jwt := syntheticJWT(rand.New(rand.NewPCG(5, 6)))
	parts := strings.Split(jwt, ".")
	bedrock := syntheticBedrockShortTermKey(rand.New(rand.NewPCG(7, 8)))
	for name, tc := range map[string]struct{ in, want string }{
		"jwt":           {`{"m":"token ` + jwt + ` expired"}`, `{"m":"token [redacted].[redacted].[redacted] expired"}`},
		"jwt signature": {`{"m":"bad ` + parts[1] + `.` + parts[2] + `"}`, `{"m":"bad [redacted].[redacted]"}`},
		"short eyJ":     {`{"m":"eyJhbGci.x and eyJ"}`, ""},
		// The rule is transitive: every word of a single-dot chain that
		// starts with a JWT-looking word goes, however many follow.
		"dot chain":      {`{"m":"see ` + parts[0] + `.a.b.c, then"}`, `{"m":"see [redacted].[redacted].[redacted].[redacted], then"}`},
		"sentence dot":   {`{"m":"see ` + parts[0] + `. Then"}`, `{"m":"see [redacted]. Then"}`},
		"bedrock prefix": {`{"m":"key ` + bedrock[:40] + `"}`, `{"m":"key [redacted]"}`},
		"long-term key":  {`{"m":"key ABSKQmVkcm9ja0FQSUtleS1zeW50aGV0aWM"}`, `{"m":"key [redacted]"}`},
	} {
		t.Run(name, func(t *testing.T) {
			want := tc.want
			if want == "" {
				want = tc.in
			}
			if got := scrubKey(t, oracleKey, tc.in); got != want {
				t.Fatalf("got  %s\nwant %s", got, want)
			}
		})
	}
}

// A match inside a word longer than maxHeldToken redacts the rest
// of the word too, not only the pieces the match touched.
func TestScrubberMatchInALongWordRedactsTheRestOfTheWord(t *testing.T) {
	key := "tenant-Q7x9Zr2mLp4Wv8NsKd3"
	for _, at := range []int{10 << 10, maxHeldToken - len(key) - 1, maxHeldToken - 5} {
		word := []byte(strings.Repeat("a", 150<<10))
		copy(word[at:], key)
		out := scrubKey(t, key, `{"m":"`+string(word)+` end"}`)
		if out != `{"m":"[redacted] end"}` {
			t.Fatalf("at %d: the word was not redacted from its first piece on: %q...%q", at, out[:min(len(out), 40)], out[max(0, len(out)-40):])
		}
	}
	// A match that starts in a later piece leaves the earlier pieces, which
	// may already be relayed, and redacts from its own piece on.
	word := []byte(strings.Repeat("a", 150<<10))
	copy(word[maxHeldToken+100:], key)
	out := scrubKey(t, key, `{"m":"`+string(word)+` end"}`)
	if out != `{"m":"`+strings.Repeat("a", maxHeldToken)+`[redacted] end"}` {
		t.Fatalf("later piece: %q...%q", out[:40], out[max(0, len(out)-40):])
	}
}

// basicValue is the Basic credential of user and password, without the scheme.
func basicValue(user, password string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
}

// basicEcho is the credential echo of a call that sent Basic credentials.
func basicEcho(user, password string) *credentialEcho {
	return credentialSamples["basic with a known user"].echo(basicValue(user, password))
}

// sameUnderBothCredentials scrubs one body under two credentials and fails
// when the answers differ: a difference would tell a caller which credential
// the call sent.
func sameUnderBothCredentials(t testing.TB, form string, body string, sent, other *credentialEcho) {
	t.Helper()
	a, b := scrubEcho(t, sent, body), scrubEcho(t, other, body)
	if a != b {
		at := 0
		for at < min(len(a), len(b)) && a[at] == b[at] {
			at++
		}
		t.Fatalf("%s: the answer depends on the credential the call sent, an oracle: they differ from byte %d:\n sent:  %q\n other: %q", form, at, a[at:min(len(a), at+60)], b[at:min(len(b), at+60)])
	}
}

// A provider that reflects a large body lets one request
// carry many guesses at once, about len(body)/len(guess) of them, and the
// position of a redaction would tell which one matched. A whole value is
// therefore matched only when it holds secretBlockMargin characters a caller
// cannot derive, and for Basic credentials only the password counts as
// unknown: the user is often known, so "alice:k9" was recovered in one
// request when the whole base64 value counted. One body with many candidates
// must come out the same whether or not one of them is the credential.
func TestBatchedGuessesInOneBodyAreNotAnOracle(t *testing.T) {
	rng := rand.New(rand.NewPCG(61, 62))
	candidates := func(n int, draw func() string) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = draw()
		}
		return out
	}
	t.Run("basic with a two-character password", func(t *testing.T) {
		// Every two-character password of letters and digits, in one body.
		var all []string
		for _, a := range alnum {
			for _, b := range alnum {
				all = append(all, basicValue("alice", string(a)+string(b)))
			}
		}
		body := reflectedError(strings.Join(all, " "))
		sameUnderBothCredentials(t, "batched basic", body, basicEcho("alice", "k9"), basicEcho("alice", "k9z"))
	})
	for _, length := range []int{8, 12, 15} {
		t.Run(fmt.Sprintf("basic password of %d", length), func(t *testing.T) {
			password := drawFrom(rng, alnum, length)
			batch := candidates(2000, func() string { return basicValue("alice", drawFrom(rng, alnum, length)) })
			batch[1234] = basicValue("alice", password)
			body := reflectedError(strings.Join(batch, " "))
			sameUnderBothCredentials(t, "batched basic", body, basicEcho("alice", password), basicEcho("alice", drawFrom(rng, alnum, length)))
			if _, wholes := echoUnits(basicEcho("alice", password)); len(wholes) != 0 {
				t.Fatalf("a password of %d characters is matched: %d whole units", length, len(wholes))
			}
		})
	}
	t.Run("basic password behind a listed prefix", func(t *testing.T) {
		// "sk-proj-" is public: twelve characters past it are not enough.
		if _, wholes := echoUnits(basicEcho("alice", "sk-proj-"+drawFrom(rng, alnum, 12))); len(wholes) != 0 {
			t.Fatal("a password with twelve characters past its public prefix is matched")
		}
	})
	for _, unknown := range []int{8, 12, 15} {
		t.Run(fmt.Sprintf("static key with %d unknown characters", unknown), func(t *testing.T) {
			key := "tenant-" + drawFrom(rng, alnum, unknown)
			batch := candidates(3000, func() string { return "tenant-" + drawFrom(rng, alnum, unknown) })
			batch[2024] = key
			body := reflectedError(strings.Join(batch, " "))
			sameUnderBothCredentials(t, "batched static key", body, keyEcho(key), keyEcho("tenant-"+drawFrom(rng, alnum, unknown)))
		})
	}
	// From secretBlockMargin unknown characters on, the whole value is still
	// matched: a genuine quote is redacted.
	noColon := base64.StdEncoding.EncodeToString([]byte("Q7x9Zr2mLp4Wv8NsKd3aB5"))
	for name, tc := range map[string]struct {
		echo  *credentialEcho
		value string
	}{
		"static key":          {keyEcho("tenant-Q7x9Zr2mLp4Wv8Ns"), "tenant-Q7x9Zr2mLp4Wv8Ns"},
		"basic password":      {basicEcho("alice", "Q7x9Zr2mLp4Wv8Ns"), basicValue("alice", "Q7x9Zr2mLp4Wv8Ns")},
		"basic with a prefix": {basicEcho("alice", "sk-proj-Q7x9Zr2mLp4Wv8Ns"), basicValue("alice", "sk-proj-Q7x9Zr2mLp4Wv8Ns")},
		"basic with no colon": {credentialSamples["basic with a known user"].echo(noColon), noColon},
	} {
		t.Run("genuine "+name, func(t *testing.T) {
			if got := scrubEcho(t, tc.echo, `{"error":"credentials `+tc.value+` rejected"}`); got != `{"error":"credentials [redacted] rejected"}` {
				t.Fatalf("a genuine quote was not redacted: %s", got)
			}
		})
	}
}

// The work the secret layer does per unit is the same for any
// body of the same length, whatever it shares with the credential. A
// Knuth-Morris-Pratt matcher did more work after reflected text that matched
// more leading characters of a whole value, a per-character timing channel
// that bypassed the block guarantee; every unit is now one rolling-hash step
// per matcher, and only a hash hit (a match, or a collision) does more.
func TestScrubberWorkPerUnitDoesNotDependOnTheData(t *testing.T) {
	rng := rand.New(rand.NewPCG(71, 72))
	const blockKey = "tenant-Q7x9Zr2mLp4Wv8NsKd3aB5cD7eF9gH1jK3mN5pQ7rS9tU1vW3xY5z"
	for name, echo := range map[string]*credentialEcho{
		"entra token":       credentialSamples["entra token"].echo(syntheticJWT(rng)),
		"bedrock key":       credentialSamples["bedrock short-term key"].echo(syntheticBedrockShortTermKey(rng)),
		"short static key":  keyEcho(oracleKey),
		"blocks and whole":  keyEcho(blockKey),
		"periodic key":      keyEcho(strings.Repeat("ab", 20)),
		"basic credentials": basicEcho("alice", drawFrom(rng, alnum, 24)),
	} {
		blocks, wholes := echoUnits(echo)
		matchers := len(echo.groups) + len(echo.wholes)
		if matchers == 0 {
			t.Fatalf("%s: nothing to match", name)
		}
		for _, unit := range append(blocks, wholes...) {
			for _, near := range []string{unit[:len(unit)-1], unit[:len(unit)/2], unit[:3]} {
				work := func(piece string) int {
					body := strings.Repeat(piece+"!", (64<<10)/(len(piece)+1)+1)
					s := &credentialScrubber{src: io.NopCloser(strings.NewReader(body)), echo: echo}
					if _, err := io.ReadAll(s); err != nil {
						t.Fatal(err)
					}
					if want := len(body) * matchers; s.work != want {
						t.Errorf("%s, %d of %d characters of a unit repeated: %d matcher steps for %d units and %d matchers, want %d", name, len(piece), len(unit), s.work, len(body), matchers, want)
					}
					return s.work
				}
				if right, wrong := work(near), work(sameShape(rng, near, 0, 0)); right != wrong {
					t.Errorf("%s: %d steps after the credential's own characters, %d after others", name, right, wrong)
				}
			}
		}
	}
}

// The rolling hash of a whole value confirms a hit that follows a match by
// fewer characters than the value only when that distance is a period of the
// value, comparing just the characters past the earlier match. Checked
// against a plain search: for periodic whole-only values and texts made of
// their pieces, matches overlapping at every distance, every word an
// occurrence touches is redacted, and only those. Words are separated by
// '/', which does not break a match, and are too short for the shape layer.
// The search runs with the process's hash base and again with base 1, under
// which every window with the same characters in any order collides, so
// every confirmation path (a full comparison, a period, a distance that is
// not a period) meets hits that are not matches.
func TestWholeValueMatchesOverlapLikeAPlainSearch(t *testing.T) {
	saved := windowHashBase
	t.Cleanup(func() { windowHashBase = saved })
	for _, base := range []uint64{saved, 1} {
		windowHashBase = base
		checkWholeValueOverlaps(t, rand.New(rand.NewPCG(81, base)))
	}
}

func checkWholeValueOverlaps(t *testing.T, rng *rand.Rand) {
	t.Helper()
	expected := func(text, value string) string {
		covered := make([]bool, len(text))
		for _, sp := range occurrences(text, value) {
			for i := sp.from; i < sp.to; i++ {
				covered[i] = true
			}
		}
		// Segments: runs of word characters, and each '/' on its own; a
		// segment an occurrence covers in part is redacted whole, and
		// redacted segments that touch become one [redacted].
		var out strings.Builder
		redacting := false
		for at := 0; at < len(text); {
			end := at + 1
			if text[at] != '/' {
				for end < len(text) && text[end] != '/' {
					end++
				}
			}
			hit := false
			for i := at; i < end; i++ {
				hit = hit || covered[i]
			}
			if hit && !redacting {
				out.WriteString(credentialRedaction)
			} else if !hit {
				out.WriteString(text[at:end])
			}
			redacting, at = hit, end
		}
		return out.String()
	}
	for _, period := range []string{"Q7x9/", "Qq/", "Q7/x", "QQQQQQQQ7/", "Q7x9Zr2m/Lp"} {
		value := strings.Repeat(period, 40)[:16+rng.IntN(30)]
		echo := keyEcho(value)
		if blocks, wholes := echoUnits(echo); len(blocks) != 0 || len(wholes) != 1 {
			t.Fatalf("%q: %d blocks and %d whole values, want the whole value only", value, len(blocks), len(wholes))
		}
		for range 40 {
			var text strings.Builder
			for text.Len() < 400 {
				switch rng.IntN(4) {
				case 0:
					text.WriteString(value)
				case 1:
					text.WriteString(period[:rng.IntN(len(period))+1])
				case 2:
					text.WriteString(value[:rng.IntN(len(value))])
				default:
					text.WriteByte("Q7xZ/"[rng.IntN(5)])
				}
			}
			body := text.String()
			if got, want := scrubEcho(t, echo, body), expected(body, value); got != want {
				t.Fatalf("value %q in %q:\n got  %q\n want %q", value, body, got, want)
			}
		}
	}
}

// What of a Basic credential counts as unknown. The
// password, counted in characters (runes), not bytes; the user when the
// password is empty (a key sent as the user, curl -u "KEY:"); and nothing
// of its decoding when the value is not user:password text (RFC 7617: valid
// UTF-8 without control characters), as an opaque token sent as Basic often
// decodes to random bytes with a ':' by chance: it is matched whole, like a
// token.
func TestBasicCredentialEdgeCases(t *testing.T) {
	rng := rand.New(rand.NewPCG(91, 92))
	basic := credentialSamples["basic with a known user"]
	wholeOf := func(value string) []string {
		_, wholes := echoUnits(basic.echo(value))
		return wholes
	}
	matched := func(t *testing.T, value string) {
		t.Helper()
		if w := wholeOf(value); len(w) != 1 || w[0] != value {
			t.Fatalf("%q: whole units %q, want the value whole", value, w)
		}
		if got := scrubEcho(t, basic.echo(value), `{"error":"credentials `+value+` rejected"}`); got != `{"error":"credentials [redacted] rejected"}` {
			t.Fatalf("a genuine quote was not redacted: %s", got)
		}
	}
	unmatched := func(t *testing.T, value string) {
		t.Helper()
		if w := wholeOf(value); len(w) != 0 {
			t.Fatalf("%q: whole units %q, want none", value, w)
		}
	}
	t.Run("key as the user with an empty password", func(t *testing.T) {
		matched(t, basicValue(drawFrom(rng, alnum, 32), ""))
		matched(t, basicValue("sk-proj-"+drawFrom(rng, alnum, 24), ""))
	})
	t.Run("short user with an empty password", func(t *testing.T) {
		unmatched(t, basicValue(drawFrom(rng, alnum, 15), ""))
		unmatched(t, basicValue("sk-proj-"+drawFrom(rng, alnum, 12), ""))
	})
	t.Run("colon inside the password", func(t *testing.T) {
		// The user ends at the first ':'; the rest, colons included, is the
		// password.
		matched(t, basicValue("alice", drawFrom(rng, alnum, 8)+":"+drawFrom(rng, alnum, 8)))
		unmatched(t, basicValue("alice", drawFrom(rng, alnum, 7)+":"+drawFrom(rng, alnum, 7)))
	})
	t.Run("non-ASCII password counted in characters", func(t *testing.T) {
		unmatched(t, basicValue("alice", strings.Repeat("ç", 8)))  // 8 characters, 16 bytes
		unmatched(t, basicValue("alice", strings.Repeat("日", 15))) // 15 characters, 45 bytes
		matched(t, basicValue("alice", strings.Repeat("ç", 16)))
	})
	t.Run("base64url", func(t *testing.T) {
		for {
			password := drawFrom(rng, alnum+"~?>", 10)
			value := base64.URLEncoding.EncodeToString([]byte("alice:" + password))
			if strings.ContainsAny(value, "-_") {
				// Decoded like standard base64: ten password characters are
				// not enough.
				unmatched(t, value)
				break
			}
		}
		for {
			value := base64.RawURLEncoding.EncodeToString([]byte("alice:" + drawFrom(rng, alnum+"~?>", 20)))
			if strings.ContainsAny(value, "-_") {
				matched(t, value)
				break
			}
		}
	})
	t.Run("not base64", func(t *testing.T) {
		matched(t, drawFrom(rng, alnum, 30)+"!")
	})
	t.Run("opaque token with a colon by chance", func(t *testing.T) {
		// A random token of 32 letters and digits decodes as base64 to 24
		// random bytes, and about 6% of them hold a ':'. One with the ':'
		// late leaves a "password" of fewer than 16 bytes; it is not text,
		// so the token is matched whole.
		for found := 0; found < 3; {
			token := drawFrom(rng, alnum, 32)
			decoded, err := base64.StdEncoding.DecodeString(token)
			if at := bytes.IndexByte(decoded, ':'); err != nil || at < 9 {
				continue
			}
			found++
			matched(t, token)
		}
	})
}
