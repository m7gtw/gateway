package store

import (
	"strings"
	"testing"
)

func TestSkillCaseStoredReviewRejectsAliasEvenWhenDecodedFingerprintMatchesPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES('review_owner','Owner','console')`); e != nil {
		t.Fatal(e)
	}
	p := independentSkill("review-stored-case", "review_owner", "Canonical stored")
	state, e := s.SaveSkill(ctx, nil, p, 0, "", "review-stored-case")
	if e != nil {
		t.Fatal(e)
	}
	var original string
	if e = s.pool.QueryRow(ctx, `SELECT body FROM gateway_skill_revisions WHERE skill_id=$1 AND revision=$2`, p.ID, state.CurrentRevision).Scan(&original); e != nil {
		t.Fatal(e)
	}
	alias := strings.Replace(original, `"disabled":false`, `"disabled":false,"DISABLED":false`, 1)
	if alias == original {
		t.Fatal("inverse did not alter raw body")
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_skill_revisions SET body=$1 WHERE skill_id=$2 AND revision=$3`, alias, p.ID, state.CurrentRevision); e != nil {
		t.Fatal(e)
	}
	if got, e := s.SkillDetail(ctx, nil, nil, p.ID, -1, nil); e == nil || len(got.Skill.Files) != 0 {
		t.Fatal("stored case alias bypassed canonical shape with unchanged hash", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_skill_revisions SET body=$1 WHERE skill_id=$2 AND revision=$3`, original, p.ID, state.CurrentRevision); e != nil {
		t.Fatal(e)
	}
	if got, e := s.SkillDetail(ctx, nil, nil, p.ID, -1, nil); e != nil || got.Skill.Name != p.Name {
		t.Fatal("canonical stored positive rejected", e)
	}
}
