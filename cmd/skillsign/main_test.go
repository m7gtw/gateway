package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestKeygenSignVerify(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "publisher.key")
	var out bytes.Buffer
	if err := execute([]string{"keygen", "-private-key", keyFile}, &out); err != nil {
		t.Fatal(err)
	}
	var pub struct {
		PublicKey string `json:"public_key"`
	}
	if json.Unmarshal(out.Bytes(), &pub) != nil || pub.PublicKey == "" {
		t.Fatal("keygen output", out.String())
	}
	if info, err := os.Stat(keyFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("private key mode", err)
	}
	if err := execute([]string{"keygen", "-private-key", keyFile}, &out); err == nil {
		t.Fatal("keygen overwrote an existing key")
	}
	skill := config.SkillDefinition{ID: "tool-skill", Team: "platform", Name: "Tool", AllowedTeams: []string{"platform"}, Files: []config.SkillFile{{Path: "SKILL.md", Content: "x"}}}
	raw, _ := json.Marshal(skill)
	skillFile := filepath.Join(dir, "skill.json")
	if err := os.WriteFile(skillFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := execute([]string{"sign", "-private-key", keyFile, "-key-id", "pub-1", skillFile}, &out); err != nil {
		t.Fatal(err)
	}
	signed, err := config.DecodeSkillJSON(bytes.TrimSpace(out.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	trust := config.SkillSigningConfig{TrustedKeys: []config.SkillTrustedKey{{ID: "pub-1", PublicKey: pub.PublicKey}}}
	if state, _ := trust.SkillSignatureState(signed); state != config.SkillSignatureVerified {
		t.Fatal(state)
	}
	out.Reset()
	if err := execute([]string{"payload", skillFile}, &out); err != nil || !bytes.Equal(out.Bytes(), config.SkillSigningPayload(skill)) {
		t.Fatal("payload", err)
	}
	if _, err := base64.StdEncoding.DecodeString(pub.PublicKey); err != nil {
		t.Fatal(err)
	}
}
