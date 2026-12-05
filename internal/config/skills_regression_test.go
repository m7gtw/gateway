package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func reviewSkillDefinition() SkillDefinition {
	return SkillDefinition{ID: "review-skill", Team: "review_owner", Name: "Release checklist", AllowedTeams: []string{"review_consumer", "review_other"}, Files: []SkillFile{{Path: "SKILL.md", Content: "# Synthetic skill\n"}, {Path: "references/context.yaml", Content: "instruction: synthetic\n"}}, Provenance: &SkillProvenance{SourceURL: "https://example.invalid/review", ImmutableRef: strings.Repeat("a", 40)}}
}

func TestSkillsReviewUnsafePathsAndOriginalByteBoundaries(t *testing.T) {
	if e := ValidateSkill(reviewSkillDefinition()); e != nil {
		t.Fatal("positive definition", e)
	}
	for _, unsafe := range []string{"/SKILL.md", "../SKILL.md", "references/../context.md", "references//context.md", "references/./context.md", `C:\context.md`, "https://example.invalid/context.md", "reference\x00.md", "reference\n.md", "reference.go", "reference.PNG"} {
		v := reviewSkillDefinition()
		v.Files[1].Path = unsafe
		if e := ValidateSkill(v); e == nil {
			t.Fatalf("unsafe or executable path accepted: %q", unsafe)
		}
	}
	v := reviewSkillDefinition()
	v.Files[1].Content = strings.Repeat("é", MaxSkillFileBytes/2)
	if e := ValidateSkill(v); e != nil {
		t.Fatal("exact byte limit rejected", e)
	}
	v.Files[1].Content += "x"
	if e := ValidateSkill(v); e == nil {
		t.Fatal("UTF-8 rune count substituted for byte limit")
	}
	for _, content := range []string{string([]byte{0xff}), "instruction\x00hidden", "instruction\x1b[31mred"} {
		v = reviewSkillDefinition()
		v.Files[1].Content = content
		if e := ValidateSkill(v); e == nil {
			t.Fatalf("invalid UTF-8/control accepted: %q", content)
		}
	}
	v = reviewSkillDefinition()
	v.Files = append(v.Files, v.Files[0])
	if e := ValidateSkill(v); e == nil {
		t.Fatal("duplicate SKILL.md accepted")
	}
	v = reviewSkillDefinition()
	v.Provenance.SourceURL = "https://user:private@example.invalid/review"
	if e := ValidateSkill(v); e == nil || strings.Contains(e.Error(), "private") {
		t.Fatal("credentialed provenance accepted or echoed")
	}
}

func TestSkillsReviewCanonicalFingerprintAndPrivateClone(t *testing.T) {
	v := reviewSkillDefinition()
	v.Provenance.FilesSHA256 = SkillFilesHash(v.Files)
	fingerprint, e := SkillFingerprint(v)
	if e != nil {
		t.Fatal(e)
	}
	clone := CloneSkills([]SkillDefinition{v})[0]
	clone.Files[0], clone.Files[1] = clone.Files[1], clone.Files[0]
	clone.AllowedTeams[0], clone.AllowedTeams[1] = clone.AllowedTeams[1], clone.AllowedTeams[0]
	if got, e := SkillFingerprint(clone); e != nil || got != fingerprint || SkillFilesHash(clone.Files) != v.Provenance.FilesSHA256 {
		t.Fatal("mere ordering changed content identity", got, e)
	}
	clone.Files[0].Content = "changed"
	clone.AllowedTeams[0] = "changed"
	clone.Provenance.ImmutableRef = strings.Repeat("b", 40)
	if v.Files[1].Content != "instruction: synthetic\n" || v.AllowedTeams[1] != "review_other" || v.Provenance.ImmutableRef != strings.Repeat("a", 40) {
		t.Fatal("private clone aliases its source")
	}
	if e := ValidateSkill(clone); e == nil {
		t.Fatal("stale provenance digest accepted after content edit")
	}
	encoded, e := json.Marshal(Config{Skills: []SkillDefinition{v}})
	if e != nil || strings.Contains(string(encoded), "# Synthetic skill") || strings.Contains(string(encoded), "review_consumer") {
		t.Fatal("configuration serialization exposed private skill bundle", e)
	}
	changed := reviewSkillDefinition()
	changed.Files[1].Content += "x"
	if next, e := SkillFingerprint(changed); e != nil || next == fingerprint {
		t.Fatal("content change retained identity", e)
	}
}
