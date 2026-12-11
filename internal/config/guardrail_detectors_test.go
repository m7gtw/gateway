package config

import (
	"strings"
	"testing"
)

// The detectors inline guardrails share with the redaction of stored
// content: each finds a value its check proves, leaves the same shape with
// a wrong check alone, and is a name a guardrail may list.
func TestGuardrailSharedDetectors(t *testing.T) {
	for name, c := range map[string]struct{ good, bad string }{
		"iban":    {"GB82 WEST 1234 5698 7654 32", "GB82 WEST 1234 5698 7654 33"},
		"ipv6":    {"2001:db8:85a3::8a2e:370:7334", "00:1A:2B:3C:4D:5E"},
		"us_ssn":  {"123-45-6789", "666-45-6789"},
		"cns":     {"700 0000 0000 0005", "700 0000 0000 0006"},
		"dni_nie": {"X1234567L", "X1234567A"},
	} {
		g := Guardrail{ID: "probe", Name: "Probe", Mode: "mask", Detectors: []string{name}}
		if err := g.Validate(nil); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out, hits := g.Scan("first " + c.good + " then " + c.bad + " end")
		if hits[name] != 1 || strings.Contains(out, c.good) || !strings.Contains(out, c.bad) || !strings.Contains(out, "[REDACTED:"+name+"]") {
			t.Errorf("%s: hits %v, text %q", name, hits, out)
		}
	}
	// A time and a version are not addresses, and an order number is not a
	// health card: benign text passes every one of them unchanged.
	g := Guardrail{ID: "probe", Name: "Probe", Mode: "mask", Detectors: []string{"iban", "ipv6", "us_ssn", "cns", "dni_nie"}}
	benign := "Order 2026-10-27 shipped at 14:30:05, version 10.2.3.4, invoice 000123456, reference AB12 and part 12345678."
	if out, hits := g.Scan(benign); len(hits) != 0 || out != benign {
		t.Errorf("benign text changed: %v %q", hits, out)
	}
	// A card of one repeated digit passes Luhn and is no card.
	card := Guardrail{ID: "probe", Name: "Probe", Mode: "mask", Detectors: []string{"credit_card"}}
	if _, hits := card.Scan("0000 0000 0000 0000 and 4111 1111 1111 1111"); hits["credit_card"] != 1 {
		t.Errorf("credit_card: %v", hits)
	}
}

// Key-shaped values are built here, at run time, from each vendor's
// documented format, so no scanner reads a credential in this file.
func secretSamples() map[string]struct{ good, bad string } {
	rep := strings.Repeat
	return map[string]struct{ good, bad string }{
		"aws_access_key":     {"AK" + "IA" + rep("Q7", 8), "AK" + "IA" + rep("q7", 8)},
		"google_api_key":     {"AI" + "za" + rep("Sy9", 11) + "ab", "AI" + "za" + rep("Sy9", 5)},
		"google_oauth_token": {"ya" + "29." + rep("a0B", 14), "ya" + "29." + rep("a", 8)},
		"azure_storage_key":  {"Account" + "Key=" + rep("Ab1+", 21) + "Zz==", "Account" + "Key=" + rep("Ab1+", 4) + "=="},
		"github_token":       {"gh" + "p_" + rep("a1B2", 9), "gh" + "p_" + rep("a1B2", 4)},
		"gitlab_token":       {"gl" + "pat-" + rep("x9Y8", 5), "gl" + "pat-" + "short"},
		"slack_token":        {"xo" + "xb-" + rep("1234", 3) + "-" + rep("abcd", 3), "xo" + "xz-" + rep("1234", 4)},
		"stripe_key":         {"sk" + "_live_" + rep("4eC3", 6), "sk" + "_live_" + rep("4eC3", 2)},
		"ai_provider_key":    {"sk" + "-proj-" + rep("Ab12", 10), "sk" + "-" + rep("Ab12", 2)},
		"huggingface_token":  {"hf" + "_" + rep("Ab12cd", 6), "hf" + "_" + rep("Ab12", 3)},
		"jwt":                {"ey" + "J" + rep("hbGci", 4) + "." + "ey" + "J" + rep("zdWIi", 4) + "." + rep("SflKx", 8), "ey" + "J" + rep("hbGci", 4) + ".payload.signature"},
		"credential_url":     {"postgres://app:" + rep("Xk9", 4) + "@db.internal:5432/orders", "postgres://app:password@db.internal:5432/orders"},
	}
}

// Every curated secret rule is a detector of its own and a part of
// secret_key: its sample is found under both names, a shorter value with the
// same prefix under neither.
func TestGuardrailSecretRules(t *testing.T) {
	for name, c := range secretSamples() {
		text := "use " + c.good + " and not " + c.bad + " here"
		for _, detector := range []string{name, "secret_key"} {
			g := Guardrail{ID: "probe", Name: "Probe", Mode: "mask", Detectors: []string{detector}}
			if err := g.Validate(nil); err != nil {
				t.Fatalf("%s: %v", detector, err)
			}
			out, hits := g.Scan(text)
			if hits[detector] != 1 || len(hits) != 1 || strings.Contains(out, c.good) || !strings.Contains(out, c.bad) || !strings.Contains(out, "[REDACTED:"+detector+"]") {
				t.Errorf("%s as %s: hits %v, text %q", name, detector, hits, out)
			}
		}
	}
	// What the earlier single pattern found, secret_key still finds.
	g := Guardrail{ID: "probe", Name: "Probe", Mode: "block", Detectors: []string{"secret_key"}}
	for _, old := range []string{"sk-" + strings.Repeat("a", 24), "AK" + "IA" + strings.Repeat("Z", 16), "gh" + "p_" + strings.Repeat("a", 36), "xo" + "xp-" + strings.Repeat("1", 12)} {
		if _, hits := g.Scan("key " + old + " end"); hits["secret_key"] != 1 {
			t.Errorf("secret_key no longer finds %q", old[:6])
		}
	}
	// Text about keys, with their prefixes and no key, passes.
	benign := "The prefix sk- marks a key, AKIA an access key ID and ghp_ a token; a JWT is header.payload.signature (it starts with eyJ). See https://example.com:8443/docs and postgres://user:password@localhost/app."
	if out, hits := g.Scan(benign); len(hits) != 0 || out != benign {
		t.Errorf("benign text: %v %q", hits, out)
	}
}

// A masked private key takes its body with it: the header alone would
// leave the key material in the text.
func TestGuardrailPrivateKeyMasksTheWholeBlock(t *testing.T) {
	body := strings.Repeat("MIIEvQIBADANBgkq", 4)
	block := "-----BEGIN PRIVATE" + " KEY-----\n" + body + "\n-----END PRIVATE" + " KEY-----"
	g := Guardrail{ID: "probe", Name: "Probe", Mode: "mask", Detectors: []string{"private_key"}}
	out, hits := g.Scan("deploy with\n" + block + "\nthanks")
	if hits["private_key"] != 1 || strings.Contains(out, body) || out != "deploy with\n[REDACTED:private_key]\nthanks" {
		t.Errorf("block: %v %q", hits, out)
	}
	// A header whose end has not arrived (a stream window) is still found.
	if _, hits := g.Scan("-----BEGIN RSA PRIVATE" + " KEY-----\n" + body); hits["private_key"] != 1 {
		t.Errorf("header alone: %v", hits)
	}
}

// What a request without credentials pays for secret_key: 2.4 KB of prose,
// once plain and once with a link (the one hint ordinary text carries).
func BenchmarkGuardrailScanSecretKey(b *testing.B) {
	prose := strings.Repeat("The quarterly report covers revenue, churn and the support backlog for every region. ", 28)
	for name, text := range map[string]string{"prose": prose, "prose_with_link": prose + "Details at https://example.com/reports/q3."} {
		g := Guardrail{ID: "probe", Name: "Probe", Mode: "block", Detectors: []string{"secret_key"}}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(text)))
			for b.Loop() {
				if _, hits := g.Scan(text); len(hits) != 0 {
					b.Fatal(hits)
				}
			}
		})
	}
}

// generic_secret finds a random-looking value assigned to a name that says
// it is a secret, masks the value and keeps the name, and leaves alone what
// documentation and code write in a secret's place.
func TestGuardrailGenericSecret(t *testing.T) {
	// Built at run time: mixed case, digits and symbols, no repetition.
	value := "t7Kq" + "#mB2" + "vX9p" + "L4w"
	plain := "9f8Kd0" + "2Lq7Zx" + "1Vb6Mn"
	g := Guardrail{ID: "probe", Name: "Probe", Mode: "mask", Detectors: []string{GenericSecretDetector}}
	if err := g.Validate(nil); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ text, want string }{
		"environment assignment": {"DB_PASSWORD=" + value + " on the staging box", "DB_PASSWORD=[REDACTED:generic_secret] on the staging box"},
		"json member":            {`{"client_secret": "` + value + `", "x": 1}`, `{"client_secret": "[REDACTED:generic_secret]", "x": 1}`},
		"portuguese":             {"senha: " + value + ". É a do painel.", "senha: [REDACTED:generic_secret]. É a do painel."},
		"arrow and quotes":       {"api-key => '" + value + "'", "api-key => '[REDACTED:generic_secret]'"},
		"query parameter":        {"GET /export?access_token=" + plain + "&page=2", "GET /export?access_token=[REDACTED:generic_secret]&page=2"},
	} {
		out, hits := g.Scan(c.text)
		if hits[GenericSecretDetector] != 1 || out != c.want {
			t.Errorf("%s: hits %v, text %q", name, hits, out)
		}
	}
	for name, text := range map[string]string{
		"environment lookup":   `password = os.environ["DB_PASSWORD"]`,
		"variable reference":   "api_key: ${OPENAI_API_KEY}",
		"environment name":     "API_KEY=OPENAI_API_KEY",
		"member":               "token = self.session.token",
		"node environment":     "token: process.env.GITHUB_TOKEN",
		"call":                 "password = getpass.getpass()",
		"placeholder word":     "password: changeme",
		"placeholder brackets": "secret: <your-secret-here>",
		"template with digits": "token: <token-value-123>",
		"date":                 "token_expires: 2026-12-31",
		"stars":                "password: ********",
		"one word":             "password: unquestionably",
		"type name":            `"password": "string"`,
		"file path":            "password_file: /run/secrets/db_password",
		"prose":                "What is the difference between a password hash and encryption?",
		"short":                "token: abc123",
		"weak":                 "password: P@ssw0rd",
	} {
		if out, hits := g.Scan(text); len(hits) != 0 || out != text {
			t.Errorf("%s: hits %v, text %q", name, hits, out)
		}
	}
	// It is no part of secret_key: a guardrail gets it only by naming it.
	curated := Guardrail{ID: "probe", Name: "Probe", Mode: "mask", Detectors: []string{"secret_key"}}
	if _, hits := curated.Scan("DB_PASSWORD=" + value); len(hits) != 0 {
		t.Errorf("secret_key ran the generic rule: %v", hits)
	}
	// And it needs its flag, which needs guardrails.
	c := &Config{Features: map[string]bool{"guardrails": true}, Guardrails: []Guardrail{g}}
	if err := c.validateGuardrails(nil); err == nil || !strings.Contains(err.Error(), GenericSecretFlag) {
		t.Fatalf("listed with the flag off: %v", err)
	}
	c.Features[GenericSecretFlag] = true
	if err := c.validateGuardrails(nil); err != nil {
		t.Fatal(err)
	}
	c.Features["guardrails"] = false
	if err := c.validateGuardrails(nil); err == nil {
		t.Fatal("the flag without guardrails admitted")
	}
}

// Counterexamples a review of the detectors found; each failed before its
// fix.
func TestGuardrailDetectorCounterexamples(t *testing.T) {
	scan := func(detector, text string) (string, int) {
		g := Guardrail{ID: "probe", Name: "Probe", Mode: "mask", Detectors: []string{detector}}
		out, hits := g.Scan(text)
		return out, hits[detector]
	}
	value := "t7Kq" + "#mB2" + "vX9p" + "L4w"
	for name, c := range map[string]struct {
		detector, text, want string
	}{
		// A URL with a port and an e-mail address later in the same JSON is
		// not one URL with a password.
		"url then e-mail in json": {"credential_url", `{"proxy":"http://proxy:8080","contact":"ana@corp.io"}`, ""},
		"url with a query":        {"credential_url", "see https://example.com:443?email=ana@b.com", ""},
		// A password that starts with a symbol is still a password.
		"password starting with a symbol": {"credential_url", "postgres://app:%Kq7mB2vX9pL@db.internal/x", "postgres://app:%Kq7mB2vX9pL@db.internal"},
		// An address followed by a port or more text.
		"ipv6 then a port": {"ipv6", "listen on 2001:db8::1:50000 tonight", "2001:db8::1"},
		"ipv6 then a word": {"ipv6", "peer fe80::1:foo is down", "fe80::1"},
		// A number followed by more groups of the same alphabet.
		"iban then a word": {"iban", "ref BE68 5390 0754 7034 PAID 2024", "BE68 5390 0754 7034"},
		// A capitalized word is not a temporary access key ID.
		"temporary aws word": {"aws_access_key", "the ASIAPACIFICHEADQUARTERS2026 summit", ""},
		// The whole value is masked, not its first part.
		"long value":             {"generic_secret", "token=" + strings.Repeat(value, 12) + " end", strings.Repeat(value, 12)},
		"quoted with a comma":    {"generic_secret", "DB_PASSWORD='t7Kq#mB2;vX9,pL4w' end", "t7Kq#mB2;vX9,pL4w"},
		"quoted closing bracket": {"generic_secret", `"secret": "t7Kq#mB2vX9pL4)"`, "t7Kq#mB2vX9pL4)"},
		"long name":              {"generic_secret", strings.Repeat("deployment_", 5) + "password=" + value, value},
		// Names that hold a secret word and are not secrets.
		"tokenizer":        {"generic_secret", "tokenizer: cl100k_base", ""},
		"expiry":           {"generic_secret", "token_expiry: 2026-12-31T23:59:59Z", ""},
		"key path":         {"generic_secret", "private_key_path: config/keys/server.pem", ""},
		"windows key file": {"generic_secret", `private_key_file: C:\keys\id_rsa`, ""},
	} {
		out, n := scan(c.detector, c.text)
		if c.want == "" {
			if n != 0 || out != c.text {
				t.Errorf("%s: %d findings, %q", name, n, out)
			}
			continue
		}
		if want := strings.Replace(c.text, c.want, "[REDACTED:"+c.detector+"]", 1); n != 1 || out != want {
			t.Errorf("%s: %d findings, %q, want %q", name, n, out, want)
		}
	}
	// A header whose key was cut off, prose, then a whole key: two findings,
	// and the prose between them stays.
	body := strings.Repeat("MIIEvQIBADANBgkq", 4)
	text := "-----BEGIN PRIVATE" + " KEY----- (truncated)\nplease compare it with this one\n-----BEGIN RSA PRIVATE" + " KEY-----\n" + body + "\n-----END RSA PRIVATE" + " KEY-----\nthanks"
	if out, n := scan("private_key", text); n != 2 || !strings.Contains(out, "please compare it with this one") || strings.Contains(out, body) {
		t.Errorf("two keys: %d findings, %q", n, out)
	}
	// Every prefix a rule names is found: a branch without its literal in the
	// rule's hints would never be scanned.
	rep := strings.Repeat
	for name, sample := range map[string]string{
		"aws_access_key temporary": "AS" + "IA" + rep("Q7", 8),
		"github fine-grained":      "github" + "_pat_" + rep("a1", 11) + "_" + rep("b2C", 19) + "dd",
		"github oauth":             "gh" + "o_" + rep("a1B2", 9),
		"github user":              "gh" + "u_" + rep("a1B2", 9),
		"github server":            "gh" + "s_" + rep("a1B2", 9),
		"github refresh":           "gh" + "r_" + rep("a1B2", 9),
		"slack app":                "xo" + "xa-" + rep("1234", 3),
		"slack user":               "xo" + "xp-" + rep("1234", 3),
		"slack refresh":            "xo" + "xr-" + rep("1234", 3),
		"slack legacy":             "xo" + "xs-" + rep("1234", 3),
		"stripe restricted":        "rk" + "_live_" + rep("4eC3", 6),
		"stripe test":              "sk" + "_test_" + rep("4eC3", 6),
		"groq":                     "gs" + "k_" + rep("Ab12", 10),
		"xai":                      "xa" + "i-" + rep("Ab12", 10),
		"replicate":                "r" + "8_" + rep("Ab12", 9),
		"nvidia":                   "nv" + "api-" + rep("Ab12", 10),
	} {
		if out, n := scan("secret_key", "use "+sample+" here"); n != 1 || strings.Contains(out, sample) {
			t.Errorf("%s: %d findings, %q", name, n, out)
		}
	}
}

// Counterexamples a second review found in the fixes above; each failed
// before its own fix.
func TestGuardrailDetectorCounterexamplesSecondRound(t *testing.T) {
	scan := func(detector, text string) (string, int) {
		g := Guardrail{ID: "probe", Name: "Probe", Mode: "mask", Detectors: []string{detector}}
		out, hits := g.Scan(text)
		return out, hits[detector]
	}
	value := "t7Kq" + "#mB2" + "vX9p" + "L4w"
	for name, text := range map[string]string{
		// A template stays one when a sentence or a bracket closes after it.
		"template then a full stop": "Set password=${DB_PASSWORD}.",
		"template in brackets":      "(password=${DB_PASSWORD})",
		"angle template then stop":  "token: <token-value-123>.",
		"workflow expression":       "token: ${{secrets.GITHUB_TOKEN}}",
		"brace template":            "password=%{DB_PASSWORD}",
		"template with a tail":      "token=${PREFIX}_abc12345",
		// Scoped names of code are not addresses.
		"rust float constant": "let x = f32::MAX;",
		"rust path":           "use f64::consts::PI;",
		"two compressions":    "see a1::b2::c3 there",
		"time then a scope":   "at 10:30::x",
		// A port, then an address with an @ further on.
		"port then a semicolon": "http://proxy:8080;ana@corp.io",
	} {
		for _, detector := range []string{"generic_secret", "ipv6", "credential_url"} {
			if out, n := scan(detector, text); n != 0 || out != text {
				t.Errorf("%s (%s): %d findings, %q", name, detector, n, out)
			}
		}
	}
	for name, c := range map[string]struct{ detector, text, want string }{
		// What follows a finding inside its candidate is read again.
		"two ibans in a row": {"iban", "pay BE68 5390 0754 7034 DE89 3704 0044 0532 0130 00 today", "pay [REDACTED:iban] [REDACTED:iban] today"},
		// A password with a # is a password.
		"password with a hash": {"credential_url", "postgres://billing:" + value + "@db.internal/x", "[REDACTED:credential_url]/x"},
		// A product's name that starts like a word about the secret.
		"name starting like metadata": {"generic_secret", "SECRET_TYPESENSE_API_KEY=" + value, "SECRET_TYPESENSE_API_KEY=[REDACTED:generic_secret]"},
		// A quote that never closes, as at the end of a stream window.
		"unterminated quote": {"generic_secret", `password="` + value, `password="[REDACTED:generic_secret]`},
	} {
		if out, _ := scan(c.detector, c.text); out != c.want {
			t.Errorf("%s: %q, want %q", name, out, c.want)
		}
	}
	// A name that ends by saying it holds a file is not the secret.
	if out, n := scan("generic_secret", "SECRET_KEY_FILE=abc123XYZ987"); n != 0 {
		t.Errorf("name ending in file: %q", out)
	}
}
