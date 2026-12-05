package gateway

// Two more layers of the provider-error scrubber, both decided from
// the body alone, never from the credential, so they keep the property that
// no redaction tells a caller whether its guess was right:
//
//   - Credential-named fields: a string value whose key contains a name from
//     security.provider_errors.credential_field_names (compared in lowercase
//     letters and digits) is relayed as [redacted], and so is every string of
//     an array under such a key. Numbers, booleans, null and objects pass.
//   - Signed URLs and connection strings: the value of a parameter after '?',
//     '&' or ';' whose name is a signature parameter (sig=, X-Amz-Signature=,
//     …) or contains a credential name (access_token=, AccountKey=, …) is
//     redacted up to the next '&', ';', quote, space or bracket.
//
// The field layer never counts quotes to decide whether it is inside a
// string: one reflected quote would turn it off for the rest of the body. It
// cuts the text at each quote into runs, and redacts a run when the run two
// quotes earlier contains a name and the run between holds only whitespace
// and one ':' (optionally a '['). That works whichever way the quotes pair
// up. It runs twice: on raw quotes, and on escaped quotes (\") for JSON a
// provider quotes inside a string; an escaped quote preceded by an odd run of
// escaped backslashes is text, not a quote. A raw line break ends a redacted
// run, since a JSON string cannot contain one.
//
// Names are matched while the text streams, by one automaton over every name
// (Aho-Corasick), so the work per unit is constant and no key length is cut.

// nameAlphabet maps a lowercase letter or a digit to 0-35; anything else is
// skipped, which is how "connection_string" matches "connectionstring".
func nameSymbol(c byte) int {
	switch {
	case c >= 'a' && c <= 'z':
		return int(c - 'a')
	case c >= 'A' && c <= 'Z':
		return int(c - 'A')
	case c >= '0' && c <= '9':
		return 26 + int(c-'0')
	}
	return -1
}

// nameMatcher is a deterministic automaton over the normalized names: state 0
// is the start, and hit[s] says a name ends at state s.
type nameMatcher struct {
	next [][36]int32
	hit  []bool
}

func newNameMatcher(names []string) *nameMatcher {
	if len(names) == 0 {
		return nil
	}
	m := &nameMatcher{next: make([][36]int32, 1), hit: []bool{false}}
	for _, name := range names {
		s := int32(0)
		for i := 0; i < len(name); i++ {
			sym := nameSymbol(name[i])
			if sym < 0 {
				continue
			}
			if m.next[s][sym] == 0 {
				m.next = append(m.next, [36]int32{})
				m.hit = append(m.hit, false)
				m.next[s][sym] = int32(len(m.next) - 1) // #nosec G115 -- one state per character of the configured field names, far below 2^31
			}
			s = m.next[s][sym]
		}
		if s != 0 {
			m.hit[s] = true
		}
	}
	// Breadth-first: failure links, then every missing edge follows them.
	fail := make([]int32, len(m.next))
	queue := []int32{}
	for sym := 0; sym < 36; sym++ {
		if t := m.next[0][sym]; t != 0 {
			queue = append(queue, t)
		}
	}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		m.hit[s] = m.hit[s] || m.hit[fail[s]]
		for sym := 0; sym < 36; sym++ {
			t := m.next[s][sym]
			if t == 0 {
				m.next[s][sym] = m.next[fail[s]][sym]
				continue
			}
			fail[t] = m.next[fail[s]][sym]
			queue = append(queue, t)
		}
	}
	return m
}

// step advances state s by character c and reports whether a name ends.
func (m *nameMatcher) step(s int32, c byte) (int32, bool) {
	sym := nameSymbol(c)
	if sym < 0 {
		return s, false
	}
	s = m.next[s][sym]
	return s, m.hit[s]
}

// Phases of a runLevel.
const (
	runIdle      uint8 = iota
	runSeparator       // a run with a name ended; is the next one ":" ?
	runValue           // inside a value to redact, up to the next quote
	runNext            // after an array element; is the next run "," ?
)

// runLevel follows the runs between one kind of quote.
type runLevel struct {
	phase   uint8
	array   bool // the value being redacted is inside an array
	state   int32
	named   bool // the current run contains a name
	colon   bool // the separator run holds a ':'
	bracket bool // and then a '['
	comma   bool // the run between array elements holds a ','
	bad     bool // the separator run holds anything else
}

// step takes one unit. quote: this level's quote; lf: a raw line break. It
// reports whether the unit belongs to a value to redact.
func (l *runLevel) step(m *nameMatcher, value byte, quote, lf bool) bool {
	if l.phase == runValue {
		switch {
		case quote:
			l.phase = runIdle
			if l.array {
				l.phase = runNext
			} else if l.named {
				// Reflected text may have shifted the runs: a value that
				// itself holds a name can still be the key of what follows.
				l.phase = runSeparator
			}
			l.resetRun()
			return false
		case lf:
			l.phase, l.array = runIdle, false
			l.resetRun()
			return false
		}
		l.match(m, value)
		return true
	}
	if quote {
		switch l.phase {
		case runSeparator:
			if l.colon && !l.bad {
				l.phase, l.array = runValue, l.bracket
			} else {
				l.phase = runIdle
			}
		case runNext:
			if l.comma && !l.bad {
				l.phase = runValue
			} else {
				l.phase, l.array = runIdle, false
			}
		}
		if l.phase == runIdle && l.named {
			l.phase = runSeparator
		}
		l.resetRun()
		return false
	}
	if l.phase == runSeparator || l.phase == runNext {
		switch {
		case value == 0: // whitespace (line breaks included) between tokens
		case value == ':' && l.phase == runSeparator && !l.colon:
			l.colon = true
		case value == '[' && l.phase == runSeparator && l.colon && !l.bracket:
			l.bracket = true
		case l.phase == runSeparator && l.bracket && (value == ',' || scalarByte(value)):
			// scalars before the first string element of a named array
		case value == ',' && l.phase == runNext:
			l.comma = true
		case l.phase == runNext && scalarByte(value):
			// a number, true, false or null between string elements
		default:
			l.bad = true
		}
	}
	l.match(m, value)
	return false
}

func (l *runLevel) match(m *nameMatcher, value byte) {
	if m != nil {
		var hit bool
		l.state, hit = m.step(l.state, value)
		l.named = l.named || hit
	}
}

func scalarByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c == '-' || c == '+' || c == '.'
}

func (l *runLevel) resetRun() {
	l.state, l.named, l.colon, l.bracket, l.comma, l.bad = 0, false, false, false, false, false
}

// signatureParams are query parameter names whose value is a signature or a
// temporary credential, lowercase; a parameter whose name contains a
// credential field name counts too.
var signatureParams = []string{"sig", "signature", "x-amz-signature", "x-amz-security-token", "x-amz-credential", "x-goog-signature", "x-goog-credential"}

const paramNameMax = 64

// fieldScrub is the state of both layers for one body.
type fieldScrub struct {
	names *nameMatcher
	raw   runLevel // runs between raw quotes
	esc   runLevel // runs between escaped quotes, one level down
	// single: runs between single quotes, for Python-style mappings a
	// provider quotes in its message ({'api_key': '…'}); reset by every raw
	// double quote, like esc, so it never outlives the string it is in.
	single runLevel
	slash  int // escaped backslashes right before this unit

	prev      byte // the last visible unit's value, whitespace skipped (0: none yet)
	inWord    bool
	wordPrev  byte // the unit right before the current word
	word      [paramNameMax]byte
	wordLen   int
	wordOver  bool
	wordState int32
	wordNamed bool
	signature bool // inside a parameter value to redact
}

// step takes one unit and reports whether it must be redacted.
func (f *fieldScrub) step(u textUnit) bool {
	value := u.value
	lf := u.lf
	escaped := u.size > 1
	redact := false
	rawQuote := value == '"' && !escaped
	if f.raw.step(f.names, value, rawQuote, lf) {
		redact = true
	}
	if rawQuote {
		// JSON quoted inside a string cannot outlive that string: a raw
		// quote ends whatever was open one level down, so a value there
		// never swallows the closing quotes and braces of the body.
		f.esc, f.single = runLevel{}, runLevel{}
	} else {
		if f.esc.step(f.names, value, value == '"' && escaped && f.slash%2 == 0, lf) {
			redact = true
		}
		if f.single.step(f.names, value, value == '\'', lf) {
			redact = true
		}
	}
	if value == '\\' && escaped {
		f.slash++
	} else {
		f.slash = 0
	}
	if f.paramStep(u) {
		redact = true
	}
	if value != 0 {
		f.prev = value
	}
	return redact
}

func (f *fieldScrub) paramStep(u textUnit) bool {
	value := u.value
	word := u.class == unitKey || u.class == unitStar
	if f.signature {
		switch value {
		case 0, '&', ';', '"', '\'', '#', '<', '>', '(', ')', '[', ']', '{', '}', ',', '\\':
			f.signature = false
		default:
			return true
		}
	}
	if word {
		if !f.inWord {
			f.inWord, f.wordPrev, f.wordLen, f.wordOver, f.wordState, f.wordNamed = true, f.prev, 0, false, 0, false
		}
		c := value
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if f.wordLen == len(f.word) {
			f.wordOver = true
		} else {
			f.word[f.wordLen] = c
			f.wordLen++
		}
		if f.names != nil {
			var hit bool
			f.wordState, hit = f.names.step(f.wordState, c)
			f.wordNamed = f.wordNamed || hit
		}
		return false
	}
	ended := f.inWord
	f.inWord = false
	if value == '=' && ended {
		after := f.wordPrev == '?' || f.wordPrev == '&' || f.wordPrev == ';'
		// At the start of the body or right after a quote only a name that
		// contains a credential name counts, so sig= in prose is left alone.
		opening := f.wordPrev == 0 || f.wordPrev == '"' || f.wordPrev == '\''
		if f.wordNamed && (after || opening) {
			f.signature = true
		} else if after && !f.wordOver {
			name := string(f.word[:f.wordLen])
			for _, p := range signatureParams {
				if name == p {
					f.signature = true
					break
				}
			}
		}
	}
	return false
}
