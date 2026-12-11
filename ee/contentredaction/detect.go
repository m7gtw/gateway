package contentredaction

import (
	"sort"

	"github.com/m7gtw/gateway/internal/detect"
	"github.com/m7gtw/gateway/internal/lazyregexp"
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

// A detector is a local rule, the entity type its findings carry and their
// rank. The rules of personal identifiers are the ones inline guardrails run
// (internal/detect), so both recognize the same values.
type detector struct {
	entity string
	rule   detect.Rule
	rank   int
}

// pattern is a rule of this package alone, with the literals a finding of
// it always holds at least one of.
func pattern(re string, check func(string) bool, hints ...string) detect.Rule {
	return detect.Rule{Re: lazyregexp.New(re), Check: check, Hints: hints}
}

// The essential level: local detectors only. Secrets come first, then the
// checksum ones, so a CPF is never read as a phone number. A secret is a
// private key block or any of the curated credential rules.
var detectors = func() []detector {
	out := []detector{{entity: "SECRET", rule: detect.PrivateKey, rank: rankChecksum}}
	for _, s := range detect.Secrets {
		out = append(out, detector{entity: "SECRET", rule: s.Rule, rank: rankChecksum})
	}
	return append(out,
		detector{entity: "EMAIL_ADDRESS", rule: pattern(`\b[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9-]{1,63}(?:\.[A-Za-z0-9-]{1,63})*\.[A-Za-z]{2,24}\b`, nil, "@"), rank: rankChecksum},
		detector{entity: "BR_CNPJ", rule: detect.CNPJ, rank: rankChecksum},
		detector{entity: "BR_CPF", rule: detect.CPF, rank: rankChecksum},
		detector{entity: "BR_CNS", rule: detect.CNS, rank: rankChecksum},
		detector{entity: "CREDIT_CARD", rule: detect.Card, rank: rankChecksum},
		detector{entity: "IBAN_CODE", rule: detect.IBAN, rank: rankChecksum},
		detector{entity: "ES_NIF", rule: detect.NIF, rank: rankChecksum},
		detector{entity: "US_SSN", rule: detect.SSN, rank: rankPattern},
		detector{entity: "IP_ADDRESS", rule: pattern(`\b(?:(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\.){3}(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\b`, nil), rank: rankPattern},
		detector{entity: "IP_ADDRESS", rule: detect.IPv6, rank: rankPattern},
		// Phones: an international number, or a national one written with the
		// separators people use. A bare run of digits is left alone: order and
		// ticket numbers look the same.
		detector{entity: "PHONE_NUMBER", rule: pattern(`(?:\+\d{1,3}[ .-]?)(?:\(\d{1,4}\)[ .-]?)?\d{1,5}(?:[ .-]?\d{2,5}){1,4}\b|\(\d{2,3}\)[ .-]?\d{4,5}[ .-]?\d{4}\b|\b\d{2,3}[ .-]\d{4,5}-\d{4}\b`, validPhone), rank: rankPattern},
	)
}()

// findEssential runs the local detectors over text. Overlaps are resolved
// later, with the service's findings.
func findEssential(text string, wanted func(string) bool) []finding {
	var out []finding
	for _, d := range detectors {
		if !wanted(d.entity) {
			continue
		}
		for _, f := range d.rule.Find(text) {
			out = append(out, finding{start: f[0], end: f[1], entity: d.entity, rank: d.rank})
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

// validPhone wants 8 to 15 digits, as E.164 allows, and not one digit
// repeated.
func validPhone(s string) bool {
	n, first, same := 0, rune(0), true
	for _, r := range s {
		if r < '0' || r > '9' {
			continue
		}
		if n == 0 {
			first = r
		}
		same = same && r == first
		n++
	}
	return n >= 8 && n <= 15 && !same
}
