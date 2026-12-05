package gateway

import (
	"bytes"
	"encoding/base64"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// RFC 6238 appendix B vectors (secret is the ASCII seed for each hash).
func TestTOTPMatchesRFC6238Vectors(t *testing.T) {
	seeds := map[string]string{"SHA1": "12345678901234567890", "SHA256": "12345678901234567890123456789012", "SHA512": "1234567890123456789012345678901234567890123456789012345678901234"}
	vectors := []struct {
		at   int64
		algo string
		code string
	}{
		{59, "SHA1", "94287082"}, {59, "SHA256", "46119246"}, {59, "SHA512", "90693936"},
		{1111111109, "SHA1", "07081804"}, {1111111109, "SHA256", "68084774"}, {1111111109, "SHA512", "25091201"},
		{1111111111, "SHA1", "14050471"}, {1234567890, "SHA256", "91819424"}, {2000000000, "SHA512", "38618901"},
		{20000000000, "SHA1", "65353130"}, {20000000000, "SHA256", "77737706"}, {20000000000, "SHA512", "47863826"},
	}
	for _, v := range vectors {
		if got := totpCode([]byte(seeds[v.algo]), v.algo, 8, v.at/30); got != v.code {
			t.Fatalf("%s at %d: %s want %s", v.algo, v.at, got, v.code)
		}
		step, ok := totpMatch([]byte(seeds[v.algo]), v.algo, 8, 30, 0, v.code, time.Unix(v.at, 0))
		if !ok || step != v.at/30 {
			t.Fatalf("%s at %d not matched", v.algo, v.at)
		}
	}
	// The six-digit code is the low six digits of the same value.
	if got := totpCode([]byte(seeds["SHA1"]), "SHA1", 6, 59/30); got != "287082" {
		t.Fatal("six digits", got)
	}
}

// The QR must be scaled modules, not a one-pixel code in a white canvas.
func TestTOTPQRCodeIsScaled(t *testing.T) {
	uri := totpProvisioningURI("m7gtw", "user", []byte("12345678901234567890"), "SHA1", 6, 30)
	data, err := totpQRDataURI(uri)
	if err != nil || !strings.HasPrefix(data, "data:image/png;base64,") {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(data, "data:image/png;base64,"))
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	black := func(x, y int) bool { r, _, _, _ := img.At(x, y).RGBA(); return r < 0x8000 }
	// Quiet zone of 4 modules, then the 7-module finder pattern's dark ring.
	if b.Dx() < 150 || !black(4*6+2, 4*6+2) || !black(10*6+2, 4*6+2) || black(2, 2) {
		t.Fatalf("QR not scaled: %v", b)
	}
}

func TestTOTPSkewAndMalformedCodes(t *testing.T) {
	secret := []byte("12345678901234567890")
	now := time.Unix(1111111109, 0)
	prev := totpCode(secret, "SHA1", 6, now.Unix()/30-1)
	next := totpCode(secret, "SHA1", 6, now.Unix()/30+1)
	far := totpCode(secret, "SHA1", 6, now.Unix()/30+2)
	if _, ok := totpMatch(secret, "SHA1", 6, 30, 0, prev, now); ok {
		t.Fatal("skew 0 accepted the previous step")
	}
	if step, ok := totpMatch(secret, "SHA1", 6, 30, 1, prev, now); !ok || step != now.Unix()/30-1 {
		t.Fatal("skew 1 previous step")
	}
	if step, ok := totpMatch(secret, "SHA1", 6, 30, 1, next, now); !ok || step != now.Unix()/30+1 {
		t.Fatal("skew 1 next step")
	}
	if _, ok := totpMatch(secret, "SHA1", 6, 30, 1, far, now); ok {
		t.Fatal("skew 1 accepted two steps ahead")
	}
	for _, bad := range []string{"", "12345", "1234567", "12345a", " 12345", "１２３４５６"} {
		if _, ok := totpMatch(secret, "SHA1", 6, 30, 2, bad, now); ok {
			t.Fatalf("malformed %q accepted", bad)
		}
	}
}

func TestNativeMarkerRoundTripAndRejection(t *testing.T) {
	w := wrapNativeMarker(7, nativeMethodTOTP, "oidcn:corp:3:abc:usr_1")
	m, ok := parseNativeMarker(w)
	if !ok || m.epoch != 7 || m.method != "totp" || m.inner != "oidcn:corp:3:abc:usr_1" || strings.Contains(w, ".") {
		t.Fatalf("round trip %q %+v", w, m)
	}
	for _, bad := range []string{"lmfa1:", "lmfa1:1:totp", "lmfa1:-1:totp:YQ", "lmfa1:01:totp:YQ", "lmfa1:1:sms:YQ", "lmfa1:1:totp:", "lmfa1:1:totp:!!", wrapNativeMarker(1, "totp", w), wrapNativeMarker(1, "totp", "a.b")} {
		if _, ok := parseNativeMarker(bad); ok {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestNativeSessionDecision(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	before, after := now.Add(-time.Hour), now.Add(time.Minute)
	frac := now.Add(400 * time.Millisecond)
	marker := &nativeMarker{epoch: 2, method: "totp", inner: "usr_a"}
	enrolled := store.NativeMFAState{Exists: true, Epoch: 2, Enrolled: true, TOTP: true}
	cases := []struct {
		name     string
		flag     bool
		required bool
		st       store.NativeMFAState
		marker   *nativeMarker
		issued   time.Time
		want     bool
	}{
		{"plain unenrolled", true, false, store.NativeMFAState{}, nil, now, true},
		{"plain unenrolled flag off", false, false, store.NativeMFAState{}, nil, now, true},
		{"plain but enrolled", true, false, enrolled, nil, now, false},
		{"plain but enrolled flag off never downgrades", false, false, enrolled, nil, now, false},
		{"plain but required", true, true, store.NativeMFAState{}, nil, now, false},
		{"plain but latched", true, false, store.NativeMFAState{Exists: true, Latched: true}, nil, now, false},
		{"plain issued before protection", true, false, store.NativeMFAState{Exists: true, UnprotectedNotBefore: &now}, nil, before, false},
		{"plain issued after protection removal", true, false, store.NativeMFAState{Exists: true, UnprotectedNotBefore: &now}, nil, after, true},
		{"plain issued in the same second just before protection", true, false, store.NativeMFAState{Exists: true, UnprotectedNotBefore: &frac}, nil, now, false},
		{"plain issued before requirement", true, false, store.NativeMFAState{RequirementNotBefore: &now}, nil, before, false},
		{"wrapped current", true, false, enrolled, marker, before, true},
		{"wrapped flag off", false, false, enrolled, marker, before, false},
		{"wrapped old epoch", true, false, store.NativeMFAState{Exists: true, Epoch: 3, Enrolled: true}, marker, now, false},
		{"wrapped after last factor removed", true, false, store.NativeMFAState{Exists: true, Epoch: 2}, marker, now, false},
		{"wrapped latched", true, false, store.NativeMFAState{Exists: true, Epoch: 2, Enrolled: true, Latched: true}, marker, now, false},
		{"wrapped no row", true, false, store.NativeMFAState{}, marker, now, false},
	}
	for _, c := range cases {
		if got := nativeSessionDecision(c.flag, c.required, c.st, c.marker, c.issued); got != c.want {
			t.Fatalf("%s: got %v", c.name, got)
		}
	}
}

func TestOneTimeSecretsAreCanonical(t *testing.T) {
	codes, hashes, err := newRecoveryCodes(10)
	if err != nil || len(codes) != 10 || len(hashes) != 10 {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for i, c := range codes {
		if !canonicalOneTime(recoveryCodePrefix, c) || seen[c] || string(oneTimeHash("recovery", c)) != string(hashes[i]) {
			t.Fatalf("code %d not canonical/unique", i)
		}
		seen[c] = true
	}
	good := codes[0]
	for _, bad := range []string{"", good[:len(good)-1], good + "A", "mfae_" + good[5:], strings.ToUpper(good[:5]) + good[5:], good[:10] + "=" + good[11:], good[:10] + "!" + good[11:], " " + good[1:]} {
		if canonicalOneTime(recoveryCodePrefix, bad) {
			t.Fatalf("noncanonical %q accepted", bad)
		}
	}
	if oneTimeHash("recovery", good) == nil || string(oneTimeHash("recovery", good)) == string(oneTimeHash("ticket", good)) {
		t.Fatal("hash domains must differ")
	}
}

func TestLocalMFAPolicyValidation(t *testing.T) {
	if err := (config.LocalMFAPolicy{}).Validate(); err != nil {
		t.Fatal("defaults invalid", err)
	}
	two := 3
	for name, p := range map[string]config.LocalMFAPolicy{
		"unknown role":   {RequiredRoles: []string{"root"}},
		"duplicate role": {RequiredRoles: []string{"admin", "admin"}},
		"short ttl":      {ChallengeTTL: "10s"},
		"long ticket":    {EnrollmentTicketTTL: "100h"},
		"fractional":     {AttemptWindow: "90.5s"},
		"attempts":       {MaxAttempts: 11},
		"pending total":  {MaxPendingTotal: 50},
		"passkeys":       {MaxPasskeys: 21},
		"codes":          {RecoveryCodeCount: 4},
		"digits":         {TOTP: config.LocalMFATOTPPolicy{Digits: 7}},
		"algorithm":      {TOTP: config.LocalMFATOTPPolicy{Algorithm: "MD5"}},
		"skew":           {TOTP: config.LocalMFATOTPPolicy{SkewSteps: &two}},
		"issuer colon":   {TOTP: config.LocalMFATOTPPolicy{Issuer: "A:B"}},
		"issuer control": {TOTP: config.LocalMFATOTPPolicy{Issuer: "A\nB"}},
	} {
		if p.Validate() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	zero := 0
	if p := (config.LocalMFAPolicy{TOTP: config.LocalMFATOTPPolicy{SkewSteps: &zero}}).Effective(); *p.TOTP.SkewSteps != 0 {
		t.Fatal("explicit zero skew lost")
	}
}

func TestLocalMFAWebAuthnTrustValidation(t *testing.T) {
	ok := []config.LocalMFAWebAuthn{
		{},
		{RPID: "gateway.example.com", Origins: []string{"https://gateway.example.com"}},
		{RPID: "example.com", Origins: []string{"https://console.example.com", "https://example.com:8443"}},
	}
	for _, w := range ok {
		if err := w.Validate(false); err != nil {
			t.Fatal(w, err)
		}
	}
	if err := (config.LocalMFAWebAuthn{RPID: "localhost", Origins: []string{"http://localhost:8080"}}).Validate(true); err != nil {
		t.Fatal("local insecure", err)
	}
	bad := []config.LocalMFAWebAuthn{
		{Origins: []string{"https://example.com"}},
		{RPID: "example.com"},
		{RPID: "Example.com", Origins: []string{"https://example.com"}},
		{RPID: "10.0.0.1", Origins: []string{"https://10.0.0.1"}},
		{RPID: "example.com", Origins: []string{"https://evil.com"}},
		{RPID: "example.com", Origins: []string{"https://notexample.com"}},
		{RPID: "example.com", Origins: []string{"http://example.com"}},
		{RPID: "example.com", Origins: []string{"https://example.com/"}},
		{RPID: "example.com", Origins: []string{"https://user@example.com"}},
		{RPID: "example.com", Origins: []string{"https://example.com", "https://example.com"}},
		{RPID: "localhost", Origins: []string{"http://localhost:8080"}},
	}
	for _, w := range bad {
		if w.Validate(false) == nil {
			t.Fatalf("accepted %+v", w)
		}
	}
}

func TestDecodeLocalMFAPolicyRequiresCompleteCanonicalObject(t *testing.T) {
	full := `{"required_roles":["admin"],"protect_bootstrap":false,"protect_shared_viewer":false,"challenge_ttl":"5m","fresh_proof_ttl":"5m","enrollment_ticket_ttl":"1h","max_attempts":5,"attempt_window":"5m","lockout_duration":"5m","max_pending_per_principal":3,"max_pending_total":10000,"max_passkeys":10,"recovery_code_count":10,"totp":{"issuer":"m7gtw","algorithm":"SHA1","digits":6,"period_seconds":30,"skew_steps":1}}`
	p, err := config.DecodeLocalMFAPolicyJSON([]byte(full))
	if err != nil || len(p.RequiredRoles) != 1 || p.Validate() != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(full, `"protect_bootstrap":false,`, ``, 1),
		strings.Replace(full, `"max_attempts":5`, `"max_attempts":null`, 1),
		strings.Replace(full, `"skew_steps":1}`, `"skew_steps":1,"extra":1}`, 1),
		strings.Replace(full, `"max_attempts":5`, `"max_attempts":5,"max_attempts":6`, 1),
		strings.Replace(full, `"max_attempts":5`, `"max_attempts":"5"`, 1),
		`[]`,
	} {
		if _, err := config.DecodeLocalMFAPolicyJSON([]byte(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}
