package config

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func signingFixture() SkillDefinition {
	return SkillDefinition{ID: "signed-skill", Team: "platform", Name: "Signed", Description: "Line one\nline two", AllowedTeams: []string{"platform"}, Files: []SkillFile{{Path: "SKILL.md", Content: "# Signed\n"}, {Path: "notes.txt", Content: "n"}}}
}

func TestSkillSignatureStates(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	trust := SkillSigningConfig{TrustedKeys: []SkillTrustedKey{{ID: "pub-1", PublicKey: base64.StdEncoding.EncodeToString(pub)}}}
	if trust.Validate() != nil {
		t.Fatal("valid trust refused")
	}
	v := signingFixture()
	unsignedHash, _ := SkillFingerprint(v)
	if state, _ := trust.SkillSignatureState(v); state != SkillSignatureUnsigned {
		t.Fatal(state)
	}
	signed := SignSkill(v, "pub-1", key)
	if ValidateSkill(signed) != nil {
		t.Fatal("signed skill invalid")
	}
	if state, id := trust.SkillSignatureState(signed); state != SkillSignatureVerified || id != "pub-1" {
		t.Fatal(state, id)
	}
	// Grants, owner team and flags are not part of the signed payload.
	moved := signed
	moved.AllowedTeams, moved.Team, moved.Disabled = []string{"other"}, "another", true
	if state, _ := trust.SkillSignatureState(moved); state != SkillSignatureVerified {
		t.Fatal("distribution change broke signature", state)
	}
	for name, mutate := range map[string]func(*SkillDefinition){
		"file": func(v *SkillDefinition) {
			v.Files = []SkillFile{{Path: "SKILL.md", Content: "# Changed\n"}, v.Files[1]}
		},
		"name":        func(v *SkillDefinition) { v.Name = "Other" },
		"description": func(v *SkillDefinition) { v.Description = "Line one" },
		"id":          func(v *SkillDefinition) { v.ID = "signed-skill-2" },
	} {
		changed := CloneSkills([]SkillDefinition{signed})[0]
		mutate(&changed)
		if state, _ := trust.SkillSignatureState(changed); state != SkillSignatureInvalid {
			t.Fatal(name, state)
		}
	}
	other := SignSkill(v, "pub-2", key)
	if state, _ := trust.SkillSignatureState(other); state != SkillSignatureUntrusted {
		t.Fatal(state)
	}
	// File order does not change the payload: the files hash sorts paths.
	reordered := signed
	reordered.Files = []SkillFile{signed.Files[1], signed.Files[0]}
	if state, _ := trust.SkillSignatureState(reordered); state != SkillSignatureVerified {
		t.Fatal("file order", state)
	}
	if h, _ := SkillFingerprint(v); h != unsignedHash {
		t.Fatal("unsigned fingerprint changed")
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "signature") {
		t.Fatal("unsigned JSON gained a signature member")
	}
	if !strings.HasPrefix(string(SkillSigningPayload(v)), SkillSignatureContext) || len(SkillSigningPayload(v)) != len(SkillSignatureContext)+64 {
		t.Fatal("payload shape")
	}
}

func TestSkillSigningConfigAndJSONShape(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	good := base64.StdEncoding.EncodeToString(pub)
	for _, bad := range []SkillSigningConfig{
		{TrustedKeys: []SkillTrustedKey{{ID: "Upper", PublicKey: good}}},
		{TrustedKeys: []SkillTrustedKey{{ID: "k", PublicKey: good}, {ID: "k", PublicKey: good}}},
		{TrustedKeys: []SkillTrustedKey{{ID: "k", PublicKey: "c2hvcnQ="}}},
		{TrustedKeys: make([]SkillTrustedKey, 17)},
	} {
		if bad.Validate() == nil {
			t.Fatal("invalid trust accepted", bad)
		}
	}
	signed := SignSkill(signingFixture(), "k", key)
	raw, _ := json.Marshal(signed)
	if got, err := DecodeSkillJSON(raw); err != nil || got.Signature == nil || got.Signature.KeyID != "k" {
		t.Fatal("signed JSON", err)
	}
	for _, mutate := range []string{`"key_id":"k","extra":1`, `"key_id":7`} {
		bad := strings.Replace(string(raw), `"key_id":"k"`, mutate, 1)
		if _, err := DecodeSkillJSON([]byte(bad)); err == nil {
			t.Fatal("bad signature JSON accepted", bad)
		}
	}
	short := signed
	short.Signature = &SkillSignature{KeyID: "k", Value: "AAAA"}
	if ValidateSkill(short) == nil {
		t.Fatal("short signature accepted")
	}
	c := extensionConfig(t)
	c.Features["skill_registry"], c.Features["ui"], c.Features["skill_signing"] = true, true, true
	if err := c.Validate(); err != nil || c.FeatureOn("skill_signing") || c.FeatureRequirements()["skill_signing"].Detail == "" {
		t.Fatalf("skill signing without trusted keys must be inactive with a requirement: %v", err)
	}
	c.SkillSigning = SkillSigningConfig{TrustedKeys: []SkillTrustedKey{{ID: "k", PublicKey: good}}}
	published := signingFixture()
	published.Published = true
	c.Skills = []SkillDefinition{published}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "signed-skill") {
		t.Fatal("unsigned YAML publication accepted", err)
	}
	c.Skills = []SkillDefinition{SignSkill(published, "k", key)}
	if err := c.Validate(); err != nil {
		t.Fatal("signed YAML publication refused", err)
	}
}
