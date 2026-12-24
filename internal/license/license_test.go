package license

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T) (ed25519.PrivateKey, string) {
	t.Helper()
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	c := Claims{1, "vendor", "test-license", "enterprise", 100, 200}
	token, e := Sign(c, key)
	if e != nil {
		t.Fatal(e)
	}
	return key, token
}
func TestStrictSignatureAndClaims(t *testing.T) {
	key, token := fixture(t)
	keys := map[string]ed25519.PublicKey{"vendor": key.Public().(ed25519.PublicKey)}
	if _, e := verify(token, keys); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{token + "x", token[:3] + "\n" + token[3:], strings.Replace(token, ".", ".\r\n", 1), "temp-" + token, token + ".extra", "", strings.Replace(token, ".", "=.", 1)} {
		if _, e := verify(bad, keys); e == nil {
			t.Fatal("invalid accepted")
		}
	}
	if _, e := verify(token, map[string]ed25519.PublicKey{}); e == nil {
		t.Fatal("unknown kid accepted")
	}
	other := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{8}, 32))
	forged, e := Sign(Claims{1, "vendor", "test-license", "enterprise", 100, 200}, other)
	if e != nil {
		t.Fatal(e)
	}
	if _, e := verify(forged, keys); e == nil {
		t.Fatal("a licence signed by another key accepted")
	}
	raw, _ := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[0])
	for _, alter := range [][]byte{bytes.Replace(raw, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1), bytes.Replace(raw, []byte(`"kind"`), []byte(`"Kind"`), 1), append(raw, ' ')} {
		sig := ed25519.Sign(key, append([]byte(domain), alter...))
		bad := base64.RawURLEncoding.EncodeToString(alter) + "." + base64.RawURLEncoding.EncodeToString(sig)
		if _, e := verify(bad, keys); e == nil {
			t.Fatal("noncanonical signed claims accepted")
		}
	}
	// The validity window: a signed licence unlocks Enterprise only inside it.
	pub := base64.RawURLEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	trust, _ := json.Marshal(map[string]any{"version": 1, "keys": map[string]string{"vendor": pub, "next": pub}})
	old := trustJSON
	defer func() { trustJSON = old }()
	trustJSON = trust
	for _, tc := range []struct {
		n         int64
		state     string
		available bool
	}{{99, "not_yet_valid", false}, {100, "valid", true}, {199, "valid", true}, {200, "expired", false}} {
		v := Inspect(token, "yaml", true, time.Unix(tc.n, 0))
		if v.Status != tc.state || v.EnterpriseAvailable != tc.available {
			t.Fatal(v)
		}
	}
	if Inspect(token, "yaml", false, time.Unix(150, 0)).EnterpriseAvailable {
		t.Fatal("off supplied availability")
	}
	if _, e := Current(token, time.Unix(200, 0)); e == nil {
		t.Fatal("expired activation accepted")
	}
	for _, bad := range []string{`{}`, `{"version":1,"keys":{"vendor":"bad"}}`, `{"version":1,"keys":{},"keys":{}}`} {
		if _, e := ParseTrust([]byte(bad)); e == nil {
			t.Fatal("bad trust accepted")
		}
	}
}
