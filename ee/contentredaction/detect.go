package contentredaction

import (
	"math/big"
	"net"
	"regexp"
	"sort"
	"strings"
)

// A finding is one value to replace: bytes [start, end) of a text.
type finding struct {
	start, end int
	entity     string
	// rank orders overlapping findings: a value proven by a checksum wins
	// over a pattern, and a pattern over the detection service.
	rank int
}

const (
	rankChecksum = 3
	rankPattern  = 2
	rankService  = 1
)

// A detector finds candidates with a pattern and keeps those its check
// accepts.
type detector struct {
	entity string
	re     *regexp.Regexp
	check  func(string) bool
	rank   int
}

// The essential level: local detectors only. The checksum ones come first
// so a CPF is never read as a phone number.
var detectors = []detector{
	{entity: "SECRET", re: regexp.MustCompile(`-----BEGIN (?:RSA |EC |DSA |OPENSSH |ENCRYPTED |PGP )?PRIVATE KEY(?: BLOCK)?-----[\s\S]*?-----END (?:RSA |EC |DSA |OPENSSH |ENCRYPTED |PGP )?PRIVATE KEY(?: BLOCK)?-----`), rank: rankChecksum},
	{entity: "SECRET", re: regexp.MustCompile(`\b(?:sk-(?:ant-|proj-)?[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{36,}|xox[abprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{35}|eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})`), rank: rankChecksum},
	{entity: "EMAIL_ADDRESS", re: regexp.MustCompile(`\b[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9-]{1,63}(?:\.[A-Za-z0-9-]{1,63})*\.[A-Za-z]{2,24}\b`), rank: rankChecksum},
	{entity: "BR_CNPJ", re: regexp.MustCompile(`\b\d{2}\.?\d{3}\.?\d{3}/?\d{4}-?\d{2}\b`), check: validCNPJ, rank: rankChecksum},
	{entity: "BR_CPF", re: regexp.MustCompile(`\b\d{3}\.?\d{3}\.?\d{3}-?\d{2}\b`), check: validCPF, rank: rankChecksum},
	{entity: "BR_CNS", re: regexp.MustCompile(`\b[1-2789]\d{2}[ .]?\d{4}[ .]?\d{4}[ .]?\d{4}\b`), check: validCNS, rank: rankChecksum},
	{entity: "CREDIT_CARD", re: regexp.MustCompile(`\b\d(?:[ -]?\d){12,18}\b`), check: validCard, rank: rankChecksum},
	{entity: "IBAN_CODE", re: regexp.MustCompile(`\b[A-Z]{2}\d{2}(?:[ ]?[A-Z0-9]{4}){2,7}(?:[ ]?[A-Z0-9]{1,4})?\b`), check: validIBAN, rank: rankChecksum},
	{entity: "ES_NIF", re: regexp.MustCompile(`\b(?:\d{8}|[XYZ]\d{7})-?[A-Z]\b`), check: validNIF, rank: rankChecksum},
	{entity: "US_SSN", re: regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`), check: validSSN, rank: rankPattern},
	{entity: "IP_ADDRESS", re: regexp.MustCompile(`\b(?:(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\.){3}(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\b`), rank: rankPattern},
	{entity: "IP_ADDRESS", re: regexp.MustCompile(`(?i)\b(?:[0-9a-f]{1,4}:){2,7}[0-9a-f]{1,4}\b|\b(?:[0-9a-f]{1,4}:){1,6}:[0-9a-f]{0,4}\b`), check: validIPv6, rank: rankPattern},
	// Phones: an international number, or a national one written with the
	// separators people use. A bare run of digits is left alone: order and
	// ticket numbers look the same.
	{entity: "PHONE_NUMBER", re: regexp.MustCompile(`(?:\+\d{1,3}[ .-]?)(?:\(\d{1,4}\)[ .-]?)?\d{1,5}(?:[ .-]?\d{2,5}){1,4}\b|\(\d{2,3}\)[ .-]?\d{4,5}[ .-]?\d{4}\b|\b\d{2,3}[ .-]\d{4,5}-\d{4}\b`), check: validPhone, rank: rankPattern},
}

// findEssential runs the local detectors over text. Overlaps are resolved
// later, with the service's findings.
func findEssential(text string, wanted func(string) bool) []finding {
	var out []finding
	for _, d := range detectors {
		if !wanted(d.entity) {
			continue
		}
		for _, loc := range d.re.FindAllStringIndex(text, -1) {
			if d.check != nil && !d.check(text[loc[0]:loc[1]]) {
				continue
			}
			out = append(out, finding{start: loc[0], end: loc[1], entity: d.entity, rank: d.rank})
		}
	}
	return out
}

// resolve keeps, among overlapping findings, the one with the higher rank,
// then the longer one; the result is sorted by position.
func resolve(fs []finding) []finding {
	sort.SliceStable(fs, func(i, j int) bool {
		if fs[i].rank != fs[j].rank {
			return fs[i].rank > fs[j].rank
		}
		return fs[i].end-fs[i].start > fs[j].end-fs[j].start
	})
	var kept []finding
	for _, f := range fs {
		clash := false
		for _, k := range kept {
			if f.start < k.end && k.start < f.end {
				clash = true
				break
			}
		}
		if !clash {
			kept = append(kept, f)
		}
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].start < kept[j].start })
	return kept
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
	return ip != nil && ip.To4() == nil
}

// validPhone wants 8 to 15 digits, as E.164 allows, and not a date.
func validPhone(s string) bool {
	d := digitsOf(s)
	return len(d) >= 8 && len(d) <= 15 && !allSame(d)
}
