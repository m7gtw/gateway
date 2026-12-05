package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func configSkillFixture() SkillDefinition {
	return SkillDefinition{ID: "example", Team: "team_one", Name: "Example", AllowedTeams: []string{"team_two"}, Files: []SkillFile{{Path: "SKILL.md", Content: "# Example\nUntrusted distribution text."}}}
}
func TestSkillValidationSafeTextPathsAndProvenance(t *testing.T) {
	good := configSkillFixture()
	if e := ValidateSkill(good); e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{"../SKILL.md", "/SKILL.md", "a/../SKILL.md", "a//SKILL.md", "a\\SKILL.md", "script.sh", "a/./file.md", "bad\x00.md"} {
		p := CloneSkills([]SkillDefinition{good})[0]
		p.Files = append(p.Files, SkillFile{Path: path, Content: "text"})
		if ValidateSkill(p) == nil {
			t.Fatal("unsafe path", path)
		}
	}
	for _, content := range []string{string([]byte{0xff}), "control\x00", strings.Repeat("x", MaxSkillFileBytes+1)} {
		p := CloneSkills([]SkillDefinition{good})[0]
		p.Files[0].Content = content
		if ValidateSkill(p) == nil {
			t.Fatal("unsafe content")
		}
	}
	p := CloneSkills([]SkillDefinition{good})[0]
	p.Files = append(p.Files, p.Files[0])
	if ValidateSkill(p) == nil {
		t.Fatal("duplicate file")
	}
	p = CloneSkills([]SkillDefinition{good})[0]
	p.AllowedTeams = append(p.AllowedTeams, p.AllowedTeams[0])
	if ValidateSkill(p) == nil {
		t.Fatal("duplicate grant")
	}
	p = CloneSkills([]SkillDefinition{good})[0]
	p.Provenance = &SkillProvenance{SourceURL: "https://example.invalid/source", ImmutableRef: strings.Repeat("a", 40), FilesSHA256: SkillFilesHash(p.Files)}
	if e := ValidateSkill(p); e != nil {
		t.Fatal(e)
	}
	for _, source := range []string{"http://example.invalid/repo", "https://user:secret@example.invalid/repo", "https://example.invalid/repo?token=secret", "https://example.invalid/repo#main", "https://example.invalid/repo?", "https://example.invalid/repo#", "https://:443/repo", "https://example.invalid/" + string([]byte{0xff})} {
		q := CloneSkills([]SkillDefinition{p})[0]
		q.Provenance.SourceURL = source
		if ValidateSkill(q) == nil {
			t.Fatal("unsafe provenance", source)
		}
	}
	p.Provenance.ImmutableRef = "main"
	if ValidateSkill(p) == nil {
		t.Fatal("mutable reference")
	}
	p.Provenance.ImmutableRef = strings.Repeat("a", 40)
	p.Provenance.FilesSHA256 = strings.Repeat("0", 64)
	if ValidateSkill(p) == nil {
		t.Fatal("wrong hash accepted")
	}
}
func TestSkillsCanonicalHashCloneAndPrivateSnapshot(t *testing.T) {
	p := configSkillFixture()
	p.Files = append(p.Files, SkillFile{Path: "notes.txt", Content: "more"})
	p.AllowedTeams = append(p.AllowedTeams, "team_three")
	p.Provenance = &SkillProvenance{SourceURL: "https://example.invalid/repo", ImmutableRef: strings.Repeat("a", 40)}
	original, e := SkillFingerprint(p)
	if e != nil {
		t.Fatal(e)
	}
	q := CloneSkills([]SkillDefinition{p})[0]
	q.Files[0], q.Files[1] = q.Files[1], q.Files[0]
	q.AllowedTeams[0], q.AllowedTeams[1] = q.AllowedTeams[1], q.AllowedTeams[0]
	other, e := SkillFingerprint(q)
	if e != nil || original != other || SkillFilesHash(p.Files) != SkillFilesHash(q.Files) {
		t.Fatal("canonical ordering", e)
	}
	q.Files[0].Content = "changed"
	q.AllowedTeams[0] = "other"
	q.Provenance.ImmutableRef = strings.Repeat("b", 40)
	if p.Files[1].Content != "more" || p.Provenance.ImmutableRef != strings.Repeat("a", 40) || p.AllowedTeams[1] != "team_three" {
		t.Fatal("clone alias")
	}
	raw, _ := json.Marshal(Config{Skills: []SkillDefinition{p}})
	if strings.Contains(string(raw), "Untrusted distribution") || strings.Contains(string(raw), "source_url") {
		t.Fatal("skill content leaked")
	}
	c := extensionConfig(t)
	c.Skills = []SkillDefinition{p}
	c.Features["skill_registry"] = true
	c.Features["skill_management"] = true
	if e := c.Validate(); e != nil {
		t.Fatal(e)
	}
	c.Features["skill_registry"] = false
	if c.Validate() == nil {
		t.Fatal("management dependency")
	}
	c.Features["skill_registry"] = true
	c.Features["ui"] = false
	if c.Validate() == nil {
		t.Fatal("UI dependency")
	}
}
