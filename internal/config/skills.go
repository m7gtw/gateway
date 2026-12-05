package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

const (
	MaxSkillEntries      = 1000
	MaxSkillRevisions    = 100
	MaxSkillFiles        = 32
	MaxSkillFileBytes    = 16 << 10
	MaxSkillContentBytes = 128 << 10
	MaxSkillJSONBytes    = 512 << 10
)

type SkillFile struct {
	Path    string `yaml:"path" json:"path"`
	Content string `yaml:"content" json:"content"`
}
type SkillProvenance struct {
	SourceURL    string `yaml:"source_url" json:"source_url"`
	ImmutableRef string `yaml:"immutable_ref" json:"immutable_ref"`
	FilesSHA256  string `yaml:"files_sha256,omitempty" json:"files_sha256,omitempty"`
}
type SkillDefinition struct {
	ID           string           `yaml:"id" json:"id"`
	Team         string           `yaml:"team" json:"team"`
	Name         string           `yaml:"name" json:"name"`
	Description  string           `yaml:"description,omitempty" json:"description,omitempty"`
	Disabled     bool             `yaml:"disabled" json:"disabled"`
	Published    bool             `yaml:"published" json:"published"`
	AllowedTeams []string         `yaml:"allowed_teams" json:"allowed_teams"`
	Files        []SkillFile      `yaml:"files" json:"files"`
	Provenance   *SkillProvenance `yaml:"provenance,omitempty" json:"provenance,omitempty"`
	// Signature is an optional detached publisher signature; it is
	// omitted when absent so unsigned revisions keep their content hashes.
	Signature *SkillSignature `yaml:"signature,omitempty" json:"signature,omitempty"`
}

var skillPath = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
var skillTeam = lazyregexp.New(`^[a-z][a-z0-9_-]{1,63}$`)
var skillCommit = lazyregexp.New(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`)

func skillText(v string, multiline bool) bool {
	if !utf8.ValidString(v) {
		return false
	}
	for _, r := range v {
		if unicode.IsControl(r) && (!multiline || r != '\n' && r != '\r' && r != '\t') {
			return false
		}
	}
	return true
}
func ValidateSkill(v SkillDefinition) error {
	if !ValidPromptID(v.ID) || !skillTeam.MatchString(v.Team) || v.Name == "" || len(v.Name) > 128 || !skillText(v.Name, false) || len(v.Description) > 2048 || !skillText(v.Description, true) {
		return errors.New("invalid skill identity or metadata")
	}
	if len(v.AllowedTeams) > 20 || len(v.Files) < 1 || len(v.Files) > MaxSkillFiles {
		return errors.New("skill requires 1–32 files and at most 20 team grants")
	}
	seen := map[string]bool{}
	for _, id := range v.AllowedTeams {
		if !skillTeam.MatchString(id) || seen[id] {
			return errors.New("invalid or duplicate skill team grant")
		}
		seen[id] = true
	}
	seen = map[string]bool{}
	size := 0
	entry := false
	for _, f := range v.Files {
		ext := strings.ToLower(path.Ext(f.Path))
		if !skillPath.MatchString(f.Path) || path.Clean(f.Path) != f.Path || strings.Contains(f.Path, "//") || seen[f.Path] || (ext != ".md" && ext != ".txt" && ext != ".json" && ext != ".yaml" && ext != ".yml") || !skillText(f.Content, true) || len(f.Content) > MaxSkillFileBytes {
			return errors.New("skill files must have unique safe relative paths and bounded UTF-8 text")
		}
		for _, part := range strings.Split(f.Path, "/") {
			if part == "." || part == ".." || part == "" {
				return errors.New("unsafe skill file path")
			}
		}
		seen[f.Path] = true
		entry = entry || f.Path == "SKILL.md"
		size += len(f.Content)
	}
	if !entry || size > MaxSkillContentBytes {
		return errors.New("SKILL.md and at most 128 KiB total file content are required")
	}
	if p := v.Provenance; p != nil {
		u, e := url.Parse(p.SourceURL)
		if e != nil || len(p.SourceURL) > 2048 || !skillText(p.SourceURL, false) || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(p.SourceURL, "#") || !skillCommit.MatchString(p.ImmutableRef) {
			return errors.New("skill provenance requires HTTPS source and immutable SHA reference")
		}
		if p.FilesSHA256 != "" && p.FilesSHA256 != SkillFilesHash(v.Files) {
			return errors.New("skill provenance file hash does not match the submitted files")
		}
	}
	if v.Signature != nil && !validSkillSignatureShape(*v.Signature) {
		return errors.New("skill signature requires a key_id and a base64 Ed25519 signature")
	}
	b, e := json.Marshal(v)
	if e != nil || len(b) > MaxSkillJSONBytes {
		return errors.New("skill JSON exceeds 512 KiB")
	}
	return nil
}
func SkillFilesHash(files []SkillFile) string {
	copy := append([]SkillFile{}, files...)
	sort.Slice(copy, func(i, j int) bool { return copy[i].Path < copy[j].Path })
	b, _ := json.Marshal(copy)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func SkillFingerprint(v SkillDefinition) (string, error) {
	if e := ValidateSkill(v); e != nil {
		return "", e
	}
	v = CloneSkills([]SkillDefinition{v})[0]
	sort.Strings(v.AllowedTeams)
	sort.Slice(v.Files, func(i, j int) bool { return v.Files[i].Path < v.Files[j].Path })
	b, e := json.Marshal(v)
	if e != nil {
		return "", e
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), nil
}
func CloneSkills(entries []SkillDefinition) []SkillDefinition {
	if entries == nil {
		return nil
	}
	out := make([]SkillDefinition, len(entries))
	for i, v := range entries {
		out[i] = v
		out[i].AllowedTeams = append([]string{}, v.AllowedTeams...)
		out[i].Files = append([]SkillFile{}, v.Files...)
		if v.Provenance != nil {
			p := *v.Provenance
			out[i].Provenance = &p
		}
		if v.Signature != nil {
			s := *v.Signature
			out[i].Signature = &s
		}
	}
	return out
}
func ValidateSkills(entries []SkillDefinition) error {
	if len(entries) > MaxSkillEntries {
		return errors.New("skill registry exceeds 1000 entries")
	}
	seen := map[string]bool{}
	size := 0
	for _, v := range entries {
		if seen[v.ID] {
			return errors.New("duplicate skill ID")
		}
		seen[v.ID] = true
		if e := ValidateSkill(v); e != nil {
			return e
		}
		b, _ := json.Marshal(v)
		size += len(b)
	}
	if size > 4<<20 {
		return errors.New("declared skill JSON exceeds 4 MiB")
	}
	return nil
}
