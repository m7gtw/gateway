package detect

import (
	"math"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// The bounds of a generic secret's value.
const (
	// GenericSecretMinLength is the fewest characters a value has.
	GenericSecretMinLength = 8
	// GenericSecretMinEntropy is the least Shannon entropy, in bits per
	// character, a value has: ordinary words stay under it.
	GenericSecretMinEntropy = 3.0
)

// GenericSecretExample is a synthetic value GenericSecret accepts, for the
// labeled cases that measure it; assembled from pieces like the examples of
// the curated rules.
const GenericSecretExample = "t7Kq" + "#mB2" + "vX9p" + "L4w"

// GenericSecret finds a value assigned to a name that says it is a secret
// (password = ..., "client_secret": "...", API_TOKEN: ...) when the value
// looks random. It has no issuer prefix to anchor on, so it is a heuristic
// with false positives and misses, kept apart from the curated rules: a
// guardrail runs it only when it lists it.
//
// A value is a finding when it is at least GenericSecretMinLength
// characters, mixes two kinds of character (lower case, upper case, digits,
// others), reaches GenericSecretMinEntropy and is neither a placeholder nor
// a reference to where the secret lives (an environment variable name, a
// variable or member, a call, a path), and its name does not go on to say
// it is something about the secret (token_expiry, private_key_path).
var GenericSecret = Rule{
	Re: genericSecretPattern,
	Check: func(candidate string) bool {
		start, end := genericSecretValue(candidate)
		return end > start
	},
	Value: genericSecretValue,
}

// A secret word, what the name goes on to say (group 1), an assignment, and
// the value: quoted, where it may hold what would end an unquoted one
// (groups 2 to 4), or unquoted, also after a quote that never closes
// (group 5).
var genericSecretPattern = lazyregexp.New("(?i)(?:passw(?:or)?d|passwd|pwd|passphrase|senha|secret|segredo|token|api[_-]?key|access[_-]?key|auth[_-]?key|private[_-]?key|credential)([a-z0-9_-]{0,20})[\"']?[ \\t]{0,3}(?::=|=>|=|:)[ \\t]{0,3}(?:\"([^\\s\"]{8,})\"|'([^\\s']{8,})'|`([^\\s`]{8,})`|[\"'`]?([^\\s\"'`,;&]{8,}))")

// What a name says after its secret word when it holds something about the
// secret and not the secret: tokenizer, token_expiry, private_key_path,
// secretName, secret_key_file. The word starts the rest of the name and
// ends there or at a separator, or ends the name after one: a product's
// name that only starts like one (TYPESENSE) is no such word.
var metadataName = lazyregexp.New(`^(?:i[sz](?:e|er|ed|ation)s?$|s?[_-]?(?:` + metadataWords + `)(?:[_-]|$))|[_-](?:` + metadataWords + `)$`)

const metadataWords = `path|file|dir|name|expir[a-z]*|ttl|type|ur[il]|count|limit|len(?:gth)?|size|budget|usage|header|prefix|suffix|field|param[a-z]*|endpoint|env|lifetime|timeout|duration|policy|rotation|version|format|required|enabled|min|max|hint|label|source|kind|scope|status|state|alg[a-z]*`

// genericSecretValue is where the secret sits in a candidate, or an empty
// span when the candidate is not a finding. An unquoted value loses the
// punctuation that closes a sentence or a bracket after it.
func genericSecretValue(candidate string) (start, end int) {
	loc := genericSecretPattern.Regexp().FindStringSubmatchIndex(candidate)
	if len(loc) < 12 || metadataName.MatchString(strings.ToLower(candidate[loc[2]:loc[3]])) {
		return 0, 0
	}
	for group := 2; group <= 5; group++ {
		if loc[2*group] < 0 {
			continue
		}
		start, end = loc[2*group], loc[2*group+1]
		for group == 5 && end > start && strings.IndexByte(".)]}>", candidate[end-1]) >= 0 {
			end--
		}
		if secretLike(candidate[start:end]) {
			return start, end
		}
	}
	return 0, 0
}

func secretLike(v string) bool {
	if len(v) < GenericSecretMinLength || Placeholder(v) || reference(v) {
		return false
	}
	var lower, upper, digit, other int
	counts := map[byte]int{}
	for i := 0; i < len(v); i++ {
		c := v[i]
		counts[c]++
		switch {
		case c >= 'a' && c <= 'z':
			lower = 1
		case c >= 'A' && c <= 'Z':
			upper = 1
		case c >= '0' && c <= '9':
			digit = 1
		default:
			other = 1
		}
	}
	if lower+upper+digit+other < 2 {
		return false
	}
	entropy := 0.0
	for _, n := range counts {
		p := float64(n) / float64(len(v))
		entropy -= p * math.Log2(p)
	}
	return entropy >= GenericSecretMinEntropy
}

var (
	// An environment variable's name in upper snake case: DB_PASSWORD,
	// OPENAI_API_KEY. One word without an underscore is left to the next
	// pattern when it is all letters, and is a candidate otherwise (a
	// base32 secret looks like that).
	environmentName = lazyregexp.New(`^[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+$`)
	// A variable or a member of one, written with letters only: password,
	// self.password, process.env.TOKEN. A name with digits in it is kept
	// as a candidate, because random values look like that.
	identifierPath = lazyregexp.New(`^[A-Za-z_]+(?:\.[A-Za-z_]+)*$`)
	// A date or a timestamp: 2026-12-31, 2026-12-31T23:59:59Z.
	timestamp = lazyregexp.New(`^\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2})?(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?)?$`)
	// A file path: absolute, relative to here or home, a Windows drive, or
	// directories and a file name with an extension.
	filePath = lazyregexp.New(`^(?:\.{0,2}/|~/|[A-Za-z]:\\|[\w.-]+(?:/[\w.-]+)+\.[A-Za-z]{1,5}$)`)
	// How a template or a variable reference starts: ${NAME}, $NAME,
	// $(command), {{name}}, %{name}, %(name)s, <name>. What follows it (a
	// full stop, a closing bracket, a suffix) does not make it a secret.
	templateStart = lazyregexp.New(`^(?:\$[{(A-Za-z_]|\{\{|%[{(]|<[A-Za-z/_-])`)
)

// reference reports whether a value names where a secret lives, or when it
// ends, instead of being one: an environment variable name, a variable or a
// member of one, a template, a call or an index (os.getenv("X"),
// os.environ["X"]), a file path, a URL, a date.
func reference(v string) bool {
	return environmentName.MatchString(v) || identifierPath.MatchString(v) || templateStart.MatchString(v) || timestamp.MatchString(v) || filePath.MatchString(v) ||
		strings.ContainsAny(v, "([") || strings.Contains(v, "://")
}
