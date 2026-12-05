package config

import (
	"strings"
	"testing"
)

func TestSkillJSONCaseReviewCanonicalNamesAtEveryObjectBoundary(t *testing.T) {
	base := `{"id":"review-case","team":"review_owner","name":"Review","disabled":false,"published":false,"allowed_teams":[],"files":[{"path":"SKILL.md","content":"Synthetic"}]}`
	if _, e := DecodeSkillJSON([]byte(base)); e != nil {
		t.Fatal("canonical positive", e)
	}
	for _, body := range []string{
		strings.Replace(base, `"disabled":false`, `"disabled":true,"DISABLED":false`, 1),
		strings.Replace(base, `"allowed_teams":[]`, `"allowed_teams":[],"Allowed_Teams":["review_other"]`, 1),
		strings.Replace(base, `"content":"Synthetic"`, `"content":"Synthetic","CONTENT":"Substituted"`, 1),
		strings.Replace(base, `"name":"Review"`, `"name":"Review","\u004eame":"Substituted"`, 1),
	} {
		if _, e := DecodeSkillJSON([]byte(body)); e == nil {
			t.Error("noncanonical case alias accepted")
		}
	}
}
