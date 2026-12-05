package config

import (
	"strings"
	"testing"
)

func TestSkillJSONAuthorRejectsCaseAliasesAtEveryObjectBoundary(t *testing.T) {
	base := `{"id":"case-author","team":"team_owner","name":"Example","disabled":false,"published":false,"allowed_teams":[],"files":[{"path":"SKILL.md","content":"Original"}]}`
	provenance := `{"source_url":"https://example.invalid/repo","immutable_ref":"` + strings.Repeat("a", 40) + `"}`
	bodies := map[string]string{
		"disabled":       strings.Replace(base, `"disabled":false`, `"disabled":true,"DISABLED":false`, 1),
		"file path":      strings.Replace(base, `"path":"SKILL.md"`, `"path":"SKILL.md","Path":"SKILL.md"`, 1),
		"file content":   strings.Replace(base, `"content":"Original"`, `"content":"Original","Content":"Changed"`, 1),
		"provenance top": strings.TrimSuffix(base, "}") + `,"Provenance":` + provenance + `}`,
		"source URL":     strings.TrimSuffix(base, "}") + `,"provenance":` + strings.TrimSuffix(provenance, "}") + `,"Source_URL":"https://other.invalid/repo"}}`,
		"immutable ref":  strings.TrimSuffix(base, "}") + `,"provenance":` + strings.TrimSuffix(provenance, "}") + `,"Immutable_Ref":"` + strings.Repeat("b", 40) + `"}}`,
		"hash alias":     strings.TrimSuffix(base, "}") + `,"provenance":` + strings.TrimSuffix(provenance, "}") + `,"Files_SHA256":""}}`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			if _, e := DecodeSkillJSON([]byte(body)); e == nil {
				t.Fatal("noncanonical field alias accepted")
			}
		})
	}
	for _, body := range []string{base, strings.TrimSuffix(base, "}") + `,"provenance":` + provenance + `}`, strings.Replace(base, `"name"`, `"\u006eame"`, 1)} {
		if _, e := DecodeSkillJSON([]byte(body)); e != nil {
			t.Fatal("canonical positive rejected", e)
		}
	}
}
