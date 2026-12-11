// Package detect holds the local detectors of personal data that inline
// guardrails and the redaction of stored content share: one pattern and one
// check per kind of value, so a number one of them recognizes the other
// recognizes too.
//
// Every pattern is RE2 (linear time), compiled on first use, and a check
// reads only the candidate the pattern matched.
package detect

import (
	"math/big"
	"net"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// A Rule finds candidates with its pattern and keeps those its check
// accepts; a nil check keeps every candidate.
type Rule struct {
	Re    *lazyregexp.Regexp
	Check func(string) bool
	// Hints are literals every finding contains at least one of, and Needs
	// literals every finding contains all of. A text that lacks them is not
	// scanned: looking for a literal costs far less than running the
	// pattern. With neither, the pattern always runs.
	Hints []string
	Needs []string
	// Value narrows a candidate to the part that is the finding, bytes
	// [start, end) of it: the value of an assignment without the name it is
	// assigned to, a number without the groups that follow it. Nil means
	// the whole candidate.
	Value func(candidate string) (start, end int)
}

// Span is the part of a candidate that is the finding.
func (r Rule) Span(candidate string) (start, end int) {
	if r.Value == nil {
		return 0, len(candidate)
	}
	return r.Value(candidate)
}

// Accepts reports whether a candidate the pattern matched is a finding.
func (r Rule) Accepts(candidate string) bool {
	return r.Check == nil || r.Check(candidate)
}

// MayMatch reports whether text can hold a finding: false when a needed
// literal is missing, or when the rule has hints and text has none of them.
func (r Rule) MayMatch(text string) bool {
	for _, n := range r.Needs {
		if !strings.Contains(text, n) {
			return false
		}
	}
	for _, h := range r.Hints {
		if strings.Contains(text, h) {
			return true
		}
	}
	return len(r.Hints) == 0
}

// Find returns the rule's findings in text, in order, each as bytes
// [start, end). It is the one way a rule is run, for a guardrail and for
// the redaction of stored content. When a finding is only the first part of
// its candidate (Value), what follows it is read again, so a second value
// right after the first is found too.
func (r Rule) Find(text string) [][2]int {
	if !r.MayMatch(text) {
		return nil
	}
	re := r.Re.Regexp()
	var found [][2]int
	for pos := 0; pos < len(text); {
		loc := re.FindStringIndex(text[pos:])
		if loc == nil {
			break
		}
		from, to := pos+loc[0], pos+loc[1]
		pos = max(to, from+1)
		if candidate := text[from:to]; r.Accepts(candidate) {
			if start, end := r.Span(candidate); end > start {
				found = append(found, [2]int{from + start, from + end})
				pos = from + end
			}
		}
	}
	return found
}

// The shared rules. Each one that can be proven by a check digit is.
var (
	// CPF and CNPJ are the Brazilian taxpayer numbers of a person and of a
	// company, with or without their punctuation.
	CPF  = Rule{Re: lazyregexp.New(`\b\d{3}\.?\d{3}\.?\d{3}-?\d{2}\b`), Check: validCPF}
	CNPJ = Rule{Re: lazyregexp.New(`\b\d{2}\.?\d{3}\.?\d{3}/?\d{4}-?\d{2}\b`), Check: validCNPJ}
	// CNS is the Brazilian national health card: 15 digits, optionally in
	// groups of 3, 4, 4 and 4.
	CNS = Rule{Re: lazyregexp.New(`\b[1-2789]\d{2}[ .]?\d{4}[ .]?\d{4}[ .]?\d{4}\b`), Check: validCNS}
	// Card is a payment card number of 13 to 19 digits that passes Luhn.
	Card = Rule{Re: lazyregexp.New(`\b\d(?:[ -]?\d){12,18}\b`), Check: validCard}
	// IBAN is an international bank account number, written together or in
	// groups of four, whose mod 97 check holds.
	IBAN = prefixRule(`\b[A-Z]{2}\d{2}(?:[ ]?[A-Z0-9]{4}){2,7}(?:[ ]?[A-Z0-9]{1,4})?\b`, " ", 8, validIBAN)
	// NIF is a Spanish DNI (8 digits and a letter) or NIE (X, Y or Z, 7
	// digits and a letter) whose control letter holds.
	NIF = Rule{Re: lazyregexp.New(`\b(?:\d{8}|[XYZ]\d{7})-?[A-Z]\b`), Check: validNIF}
	// SSN is a US Social Security number written with its hyphens, outside
	// the ranges that are never issued. It has no check digit.
	SSN = Rule{Re: lazyregexp.New(`\b\d{3}-\d{2}-\d{4}\b`), Check: validSSN}
	// IPv6 is an address the standard parser accepts, written with at least
	// one digit and not ending in a colon: a time (14:30:05) or a MAC
	// address has the same shape and is refused by the check, and so is a
	// scoped name of a code sample (dead::beef, f32::MAX). One cut is
	// allowed, for an address followed by its port.
	IPv6 = func() Rule {
		r := prefixRule(`(?i)\b[0-9a-f]{1,4}(?::[0-9a-f]{0,4}){2,7}\b`, ":", 1, validIPv6)
		r.Needs = []string{":"}
		return r
	}()
)

// prefixRule is a rule whose finding is the longest part of a candidate, cut
// at one of the separators at most cuts times, that the check accepts. A
// pattern with optional groups also takes the groups of whatever follows a
// value (an IBAN and then "PAID 2024", an address and then a port), and the
// whole no longer checks.
func prefixRule(pattern, separators string, cuts int, valid func(string) bool) Rule {
	end := func(candidate string) int {
		for end, left := len(candidate), cuts; end > 0; end, left = strings.LastIndexAny(candidate[:end], separators), left-1 {
			if valid(candidate[:end]) {
				return end
			}
			if left == 0 {
				break
			}
		}
		return 0
	}
	return Rule{
		Re:    lazyregexp.New(pattern),
		Check: func(candidate string) bool { return end(candidate) > 0 },
		Value: func(candidate string) (int, int) { return 0, end(candidate) },
	}
}

func digitsOf(s string) []int {
	var d []int
	for _, r := range s {
		if r >= '0' && r <= '9' {
			d = append(d, int(r-'0'))
		}
	}
	return d
}

func allSame(d []int) bool {
	for _, v := range d[1:] {
		if v != d[0] {
			return false
		}
	}
	return true
}

func validCPF(s string) bool {
	d := digitsOf(s)
	if len(d) != 11 || allSame(d) {
		return false
	}
	for n := 9; n <= 10; n++ {
		sum := 0
		for i := 0; i < n; i++ {
			sum += d[i] * (n + 1 - i)
		}
		v := sum * 10 % 11 % 10
		if v != d[n] {
			return false
		}
	}
	return true
}

func validCNPJ(s string) bool {
	d := digitsOf(s)
	if len(d) != 14 || allSame(d) {
		return false
	}
	w1 := []int{5, 4, 3, 2, 9, 8, 7, 6, 5, 4, 3, 2}
	w2 := append([]int{6}, w1...)
	for k, w := range [][]int{w1, w2} {
		sum := 0
		for i, x := range w {
			sum += d[i] * x
		}
		v := sum % 11
		if v < 2 {
			v = 0
		} else {
			v = 11 - v
		}
		if v != d[12+k] {
			return false
		}
	}
	return true
}

// validCNS checks a Cartão Nacional de Saúde: 15 digits whose weighted sum
// (15 down to 1) is a multiple of 11.
func validCNS(s string) bool {
	d := digitsOf(s)
	if len(d) != 15 || allSame(d) {
		return false
	}
	sum := 0
	for i, v := range d {
		sum += v * (15 - i)
	}
	return sum%11 == 0
}

func validCard(s string) bool {
	d := digitsOf(s)
	if len(d) < 13 || len(d) > 19 || allSame(d) {
		return false
	}
	sum := 0
	for i := len(d) - 1; i >= 0; i-- {
		v := d[i]
		if (len(d)-1-i)%2 == 1 {
			v *= 2
			if v > 9 {
				v -= 9
			}
		}
		sum += v
	}
	return sum%10 == 0
}

func validIBAN(s string) bool {
	s = strings.ReplaceAll(s, " ", "")
	if len(s) < 15 || len(s) > 34 {
		return false
	}
	r := s[4:] + s[:4]
	var b strings.Builder
	for _, c := range r {
		switch {
		case c >= '0' && c <= '9':
			b.WriteRune(c)
		case c >= 'A' && c <= 'Z':
			b.WriteString(big.NewInt(int64(c - 'A' + 10)).String())
		default:
			return false
		}
	}
	n, ok := new(big.Int).SetString(b.String(), 10)
	return ok && new(big.Int).Mod(n, big.NewInt(97)).Int64() == 1
}

const nifLetters = "TRWAGMYFPDXBNJZSQVHLCKE"

func validNIF(s string) bool {
	s = strings.ReplaceAll(s, "-", "")
	if len(s) != 9 {
		return false
	}
	num := s[:8]
	switch num[0] {
	case 'X':
		num = "0" + num[1:]
	case 'Y':
		num = "1" + num[1:]
	case 'Z':
		num = "2" + num[1:]
	}
	n := 0
	for _, c := range num {
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + int(c-'0')
	}
	return nifLetters[n%23] == s[8]
}

func validSSN(s string) bool {
	parts := strings.Split(s, "-")
	if len(parts) != 3 {
		return false
	}
	area, group, serial := parts[0], parts[1], parts[2]
	return area != "000" && area != "666" && area[0] != '9' && group != "00" && serial != "0000"
}

func validIPv6(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() == nil && strings.ContainsAny(s, "0123456789") && !strings.HasSuffix(s, ":")
}
