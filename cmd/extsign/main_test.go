package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/m7gtw/gateway/internal/extensions"
)

func TestKeygenSignVerifyRoundTrip(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	var out bytes.Buffer
	if err := execute([]string{"keygen", "-private-key", key}, &out); err != nil {
		t.Fatal(err)
	}
	var pub struct {
		PublicKey string `json:"public_key"`
	}
	if json.Unmarshal(out.Bytes(), &pub) != nil {
		t.Fatal(out.String())
	}
	if execute([]string{"keygen", "-private-key", key}, &out) == nil {
		t.Fatal("keygen overwrote a key")
	}
	m := extensions.Manifest{ID: "demo", Version: "1.0.0", Name: "Demo", Kind: extensions.KindGuardrail, ABI: extensions.ABI, Limits: extensions.Limits{MemoryPages: 16, TimeoutMS: 50, MaxOutputBytes: 1024}}
	manifest, module := filepath.Join(dir, "m.json"), filepath.Join(dir, "p.wasm")
	os.WriteFile(manifest, m.Canonical(), 0o600)
	os.WriteFile(module, []byte("\x00asm\x01\x00\x00\x00"), 0o600)
	out.Reset()
	if err := execute([]string{"sign", "-private-key", key, "-key-id", "release", "-manifest", manifest, "-module", module}, &out); err != nil {
		t.Fatal(err)
	}
	var sig extensions.Signature
	if json.Unmarshal(out.Bytes(), &sig) != nil {
		t.Fatal(out.String())
	}
	keys := []extensions.TrustedKey{{ID: "release", PublicKey: pub.PublicKey}}
	if v := extensions.Verify(keys, m, extensions.ModuleDigest([]byte("\x00asm\x01\x00\x00\x00")), &sig); v != extensions.SignatureVerified {
		t.Fatal(v)
	}
}
