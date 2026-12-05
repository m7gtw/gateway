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

func TestTrialSignaturePrefixAndDurableInspection(t *testing.T) {
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{19}, 32))
	pub := key.Public().(ed25519.PublicKey)
	raw, _ := json.Marshal(map[string]any{"version": 1, "keys": map[string]string{"trial-test": base64.RawURLEncoding.EncodeToString(pub)}})
	before := trustJSON
	trustJSON = raw
	defer func() { trustJSON = before }()
	claims := Claims{Version: 1, KeyID: "trial-test", LicenseID: "trial-one", Kind: "trial", NotBefore: 100}
	token, err := Sign(claims, key)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, "temp-") {
		t.Fatal("trial prefix missing")
	}
	if _, err = Verify(token); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.TrimPrefix(token, "temp-"), "temp-" + token, token + "x"} {
		if _, err = Verify(bad); err == nil {
			t.Fatal("altered prefix/signature accepted")
		}
	}
	claims.ExpiresAt = 500
	if _, err = Sign(claims, key); err == nil {
		t.Fatal("trial accepted configurable duration")
	}
	now := time.Unix(200, 0)
	unactivated := InspectTrial(token, "yaml", true, now, TrialState{})
	if unactivated.Status != "activation_required" || unactivated.EnterpriseAvailable || unactivated.ExpiresAt != nil {
		t.Fatal("signature alone grants trial", unactivated)
	}
	state := TrialState{LicenseID: "trial-one", Fingerprint: Fingerprint(token), ActivatedAt: 200, ExpiresAt: 200 + 1209600, LastSeenAt: 200, Status: "valid"}
	for _, tc := range []struct {
		now       int64
		terminal  string
		status    string
		available bool
	}{{200, "valid", "valid", true}, {200 + 1209600, "valid", "expired", false}, {201, "expired", "expired", false}, {201, "clock_rollback", "clock_rollback", false}} {
		state.Status = tc.terminal
		v := InspectTrial(token, "console", true, time.Unix(tc.now, 0), state)
		if v.Status != tc.status || v.EnterpriseAvailable != tc.available || v.ConfigurationReadOnly == tc.available {
			t.Fatal(v)
		}
	}
	state.Fingerprint = Fingerprint("different")
	if InspectTrial(token, "yaml", true, now, state).EnterpriseAvailable {
		t.Fatal("foreign ledger granted trial")
	}
	if InspectTrial(token, "yaml", false, now, state).EnterpriseAvailable {
		t.Fatal("flag bypass")
	}
}
