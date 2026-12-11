package detect

import (
	"strconv"
	"testing"
)

// cnsFor completes 14 digits into a valid CNS.
func cnsFor(t *testing.T, prefix string) string {
	t.Helper()
	for k := 0; k < 10; k++ {
		p := prefix[:13] + strconv.Itoa(k)
		sum := 0
		for i, c := range p {
			sum += int(c-'0') * (15 - i)
		}
		if d := (11 - sum%11) % 11; d < 10 {
			return p + strconv.Itoa(d)
		}
	}
	t.Fatal("no CNS")
	return ""
}

// Each rule keeps the values its check digit proves and refuses the same
// shape with a wrong digit. The expected values are published examples: the
// IBANs of the standard's registry, the DNI of the Spanish administration's
// own documentation.
func TestRulesFindWhatTheirCheckProves(t *testing.T) {
	cns := cnsFor(t, "70000000000000")
	wrongCNS := cns[:14] + strconv.Itoa((int(cns[14]-'0')+1)%10)
	for name, c := range map[string]struct {
		rule Rule
		good []string
		bad  []string
	}{
		"cpf":  {CPF, []string{"529.982.247-25", "52998224725"}, []string{"529.982.247-24", "111.111.111-11", "123.456.789-00"}},
		"cnpj": {CNPJ, []string{"11.222.333/0001-81", "11222333000181"}, []string{"11.222.333/0001-82", "00.000.000/0000-00"}},
		"cns":  {CNS, []string{cns, cns[:3] + " " + cns[3:7] + " " + cns[7:11] + " " + cns[11:]}, []string{wrongCNS, "123456789012"}},
		"card": {Card, []string{"4111 1111 1111 1111", "5500-0000-0000-0004"}, []string{"4111 1111 1111 1112", "1234567890123", "0000 0000 0000 0000"}},
		"iban": {IBAN, []string{"GB82 WEST 1234 5698 7654 32", "DE89370400440532013000", "BE68 5390 0754 7034 PAID 2024"}, []string{"GB82 WEST 1234 5698 7654 33", "gb82 west 1234 5698 7654 32"}},
		"nif":  {NIF, []string{"12345678Z", "12345678-Z", "X1234567L"}, []string{"12345678A", "X1234567A"}},
		"ssn":  {SSN, []string{"123-45-6789"}, []string{"000-12-3456", "666-12-3456", "923-12-3456", "123-00-4567", "123-45-0000", "123456789"}},
		"ipv6": {IPv6, []string{"2001:db8:85a3::8a2e:370:7334", "fe80::1", "2001:0db8:0000:0000:0000:ff00:0042:8329"}, []string{"14:30:05", "00:1A:2B:3C:4D:5E", "10.1.2.3", "dead::beef", "std::cafe", "f32::MAX", "a1::b2::c3"}},
	} {
		found := func(text string) bool { return len(c.rule.Find(text)) > 0 }
		for _, g := range c.good {
			if !found("value " + g + " here") {
				t.Errorf("%s: %q should be found", name, g)
			}
		}
		for _, b := range c.bad {
			if found("value " + b + " here") {
				t.Errorf("%s: %q should not be found", name, b)
			}
		}
	}
	if !(Rule{}).Accepts("anything") {
		t.Error("a rule without a check keeps every candidate")
	}
}

// Every curated secret rule finds its own example, the example carries one
// of the rule's hints (a text without a hint is never scanned, so a missing
// hint would hide a finding), and names are unique.
func TestSecretRulesFindTheirExamples(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range Secrets {
		if seen[s.Name] || len(s.Hints)+len(s.Needs) == 0 {
			t.Fatalf("%s: repeated name or no literal to look for first", s.Name)
		}
		seen[s.Name] = true
		text := "value " + s.Example + " here"
		if found := s.Find(text); len(found) != 1 || text[found[0][0]:found[0][1]] != s.Example {
			t.Errorf("%s: found %v in its example", s.Name, found)
		}
		if s.MayMatch("plain words, no credential") {
			t.Errorf("%s: hints %v match ordinary text", s.Name, s.Hints)
		}
	}
	if (Rule{Hints: []string{"x-"}}).MayMatch("abc") || !(Rule{}).MayMatch("abc") {
		t.Error("MayMatch: a rule with hints needs one, a rule without always runs")
	}
	both := Rule{Needs: []string{"://", "@"}}
	if both.MayMatch("see https://example.com/docs") || both.MayMatch("mail ana@example.com") || !both.MayMatch("db://u:p@h") {
		t.Error("MayMatch: every needed literal must be there")
	}
}

func TestPlaceholder(t *testing.T) {
	for _, v := range []string{"password", "PASSWORD", "${DB_PASSWORD}", "$TOKEN", "<your-token>", "{{secret}}", "%s", "xxxxxxxx", "********", "changeme", "your-api-key", "example-token", "ab", "REDACTED", "sk-...", "[REDACTED:credential_url]", "%(password)s", "%DB_PASSWORD%"} {
		if !Placeholder(v) {
			t.Errorf("%q is a placeholder", v)
		}
	}
	// A password that only starts with a template's symbol is a password.
	for _, v := range []string{"Qz7kQz7kQz7k", "Pr0d#2026!x", "hunter2hunter", "%Kq7mB2vX9pL", "<Kq7mB2vX9pL", "{Kq7mB2vX9pL"} {
		if Placeholder(v) {
			t.Errorf("%q is not a placeholder", v)
		}
	}
}
