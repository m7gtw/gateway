package secretcrypto

import (
	"bytes"
	"testing"
)

func TestRingLegacyEnvelopeOverlapAndAuthentication(t *testing.T) {
	old := bytes.Repeat([]byte{0x11}, 32)
	next := bytes.Repeat([]byte{0x22}, 32)
	legacy, _ := New(old, nil, false)
	rotating, _ := New(next, old, true)
	currentOnly, _ := New(next, nil, false)
	oldCT, e := legacy.Seal("provider", []byte("synthetic-secret"))
	if e != nil {
		t.Fatal(e)
	}
	if p, e := rotating.Open("provider", oldCT); e != nil || string(p) != "synthetic-secret" {
		t.Fatal("old overlap", e)
	}
	ct, current, e := rotating.Reencrypt("provider", oldCT)
	if e != nil || current || !bytes.HasPrefix(ct, magic) {
		t.Fatal("rewrap", e)
	}
	if p, e := currentOnly.Open("provider", ct); e != nil || string(p) != "synthetic-secret" {
		t.Fatal("flagoff current envelope read", e)
	}
	same, current, e := rotating.Reencrypt("provider", ct)
	if e != nil || !current || !bytes.Equal(same, ct) {
		t.Fatal("non-idempotent current", e)
	}
	if _, e := currentOnly.Open("provider", oldCT); e == nil {
		t.Fatal("previous accepted after removal")
	}
	if _, e := rotating.Open("other-provider", ct); e == nil {
		t.Fatal("AAD swap accepted")
	}
	for _, at := range []int{0, 8, 9, headerSize, len(ct) - 1} {
		bad := bytes.Clone(ct)
		bad[at] ^= 1
		if _, e := rotating.Open("provider", bad); e == nil {
			t.Fatal("tamper accepted", at)
		}
	}
	bad := bytes.Clone(ct)
	bad[len(bad)-1] ^= 1
	if _, _, e := rotating.Reencrypt("provider", bad); e == nil {
		t.Fatal("claimed current was not authenticated")
	}
	// A valid legacy nonce can have the full envelope prefix/version/ref bytes
	// distributed across nonce and ciphertext. Prefix classification alone may
	// never reject a value that authenticates under the original legacy AAD.
	nonce := append(bytes.Clone(magic), 1, 2, 3, 4)
	collision, e := legacy.seal("provider", []byte("synthetic long legacy prefix value"), false, bytes.NewReader(nonce))
	if e != nil {
		t.Fatal(e)
	}
	if p, e := rotating.Open("provider", collision); e != nil || string(p) != "synthetic long legacy prefix value" {
		t.Fatal("legacy prefix collision", e)
	}
	if _, e := rotating.Open("other", collision); e == nil {
		t.Fatal("legacy wrong AAD")
	}
	if _, _, e := rotating.Reencrypt("provider", collision); e != nil {
		t.Fatal("legacy collision migration", e)
	}
	clear(old) // caller mutation cannot change constructed AEAD members.
	if p, e := rotating.Open("provider", oldCT); e != nil || string(p) != "synthetic-secret" {
		t.Fatal("constructor aliases source key", e)
	}
}
