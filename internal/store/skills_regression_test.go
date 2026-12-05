package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func independentSkill(id, owner, name string, grants ...string) config.SkillDefinition {
	return config.SkillDefinition{ID: id, Team: owner, Name: name, AllowedTeams: grants, Files: []config.SkillFile{{Path: "SKILL.md", Content: "# independent-private-file-" + id + "\n"}}}
}

func TestSkillsReviewPublishedGrantsBeforePageAndImmutableHistoryPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES('review_owner','Owner','console'),('review_reader','Reader','console'),('review_other','Other','console')`); e != nil {
		t.Fatal(e)
	}
	digest := sha256.Sum256([]byte("synthetic-independent-skills-reader"))
	scope := []string{"review_reader"}
	for i := 0; i < 19; i++ {
		id := fmt.Sprintf("review_scope_%02d", i)
		if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES($1,$1,'console')`, id); e != nil {
			t.Fatal(e)
		}
		scope = append(scope, id)
	}
	u, e := s.CreateConsoleUser(ctx, "Independent skills reader", "team_viewer", scope, digest[:], "test", "review-skill-user")
	if e != nil {
		t.Fatal(e)
	}
	reader := WithAuditActor(ctx, u.ID)
	bases := []config.SkillDefinition{}
	for i := 0; i < 12; i++ {
		v := independentSkill(fmt.Sprintf("a-hidden-%02d", i), "review_owner", "Hidden", "review_other")
		v.Published = true
		bases = append(bases, v)
	}
	for _, id := range []string{"z-visible-one", "z-visible-two"} {
		v := independentSkill(id, "review_owner", "Published metadata", "review_reader", "review_other")
		state, err := s.SaveSkill(ctx, bases, v, 0, "", "review-skill-save")
		if err != nil {
			t.Fatal(err)
		}
		state, err = s.PublishSkill(ctx, bases, id, state.Version, "", state.CurrentRevision, "review-skill-publish")
		if err != nil {
			t.Fatal(err)
		}
		v.Name = "PRIVATE_UNPUBLISHED_DRAFT"
		v.Files[0].Content = "PRIVATE_UNPUBLISHED_CONTENT"
		if _, err = s.SaveSkill(ctx, bases, v, state.Version, "", "review-skill-draft"); err != nil {
			t.Fatal(err)
		}
	}
	for offset, id := range []string{"z-visible-one", "z-visible-two"} {
		page, err := s.SkillInventory(reader, bases, scope, SkillFilter{Limit: 1, Offset: offset}, nil)
		if err != nil || page.Total != 2 || len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].Name != "Published metadata" || page.Items[0].Version != 0 || page.Items[0].RevisionCount != 1 || page.Truncated != (offset == 0) {
			t.Fatalf("scope/published/page projection: %+v %v", page, err)
		}
		encoded, _ := json.Marshal(page)
		if strings.Contains(string(encoded), "PRIVATE_") || strings.Contains(string(encoded), "independent-private-file") {
			t.Fatal("unpublished content/metadata leaked in page")
		}
		detail, err := s.SkillDetail(reader, bases, scope, id, -1, nil)
		if err != nil || detail.Entry.CurrentRevision != 1 || detail.Skill.Name != "Published metadata" || len(detail.Skill.AllowedTeams) != 1 || detail.Skill.AllowedTeams[0] != "review_reader" || !strings.Contains(detail.Skill.Files[0].Content, "independent-private-file") {
			t.Fatalf("published content/redacted grant: %+v %v", detail, err)
		}
		history, err := s.SkillVersions(reader, bases, []string{"review_reader"}, id, nil)
		if err != nil || len(history.Items) != 1 || history.Items[0].Revision != 1 {
			t.Fatal("unpublished history leaked", history, err)
		}
		if _, err = s.SkillVersion(reader, bases, []string{"review_reader"}, id, 2, nil); !errors.Is(err, ErrSkillNotFound) {
			t.Fatal("draft revision readable", err)
		}
	}
	ownerFiltered, e := s.SkillInventory(reader, bases, scope, SkillFilter{Limit: 1, Team: "review_owner"}, nil)
	if e != nil || ownerFiltered.Total != 2 || len(ownerFiltered.Items) != 1 {
		t.Fatalf("explicit grant allowed content but owner filter rejected its owner: %+v %v", ownerFiltered, e)
	}
	ungrantedOwner, e := s.SkillInventory(reader, bases, scope, SkillFilter{Limit: 1, Team: "review_other"}, nil)
	if e != nil || ungrantedOwner.Total != 0 || len(ungrantedOwner.Items) != 0 {
		t.Fatalf("narrowing owner filter widened authorization: %+v %v", ungrantedOwner, e)
	}
	// Being the owning team does not substitute for an explicit grant.
	u, e = s.UpdateConsoleUser(ctx, u.ID, u.Name, u.Role, []string{"review_owner"}, u.Version, "test", "review-skill-owner-no-grant")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SkillDetail(reader, bases, []string{"review_owner"}, "z-visible-one", -1, nil); !errors.Is(e, ErrSkillNotFound) {
		t.Fatal("owner auto-granted content", e)
	}
	// An old supplied scope cannot restore the removed membership inside storage.
	if _, e = s.SkillDetail(reader, bases, []string{"review_reader"}, "z-visible-one", -1, nil); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("stale supplied membership granted", e)
	}
	u, e = s.UpdateConsoleUser(ctx, u.ID, u.Name, "operator", nil, u.Version, "test", "review-skill-downgrade")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SkillDetail(reader, bases, nil, "z-visible-one", -1, nil); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("scoped downgrade widened to global", e)
	}
}

func TestSkillsReviewYAMLTombstoneAndCorruptRevisionFailClosedPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES('review_owner','Owner','console'),('review_reader','Reader','console')`); e != nil {
		t.Fatal(e)
	}
	digest := sha256.Sum256([]byte("synthetic-independent-skills-tombstone"))
	u, e := s.CreateConsoleUser(ctx, "Independent skill reader", "user", []string{"review_reader"}, digest[:], "test", "review-skill-reader")
	if e != nil {
		t.Fatal(e)
	}
	reader := WithAuditActor(ctx, u.ID)
	base := independentSkill("review-yaml", "review_owner", "Original YAML", "review_reader")
	base.Published = true
	bases := []config.SkillDefinition{base}
	fp, e := config.SkillFingerprint(base)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SkillDetail(reader, bases, []string{"review_reader"}, base.ID, -1, nil); e != nil {
		t.Fatal("YAML positive", e)
	}
	draft := config.CloneSkills(bases)[0]
	draft.Published = false
	draft.Name = "Private override"
	state, e := s.SaveSkill(ctx, bases, draft, 0, fp, "review-skill-override")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SkillDetail(reader, bases, []string{"review_reader"}, base.ID, -1, nil); !errors.Is(e, ErrSkillNotFound) {
		t.Fatal("unpublished override resurrected YAML", e)
	}
	state, e = s.RemoveSkill(ctx, bases, base.ID, state.Version, fp, "disable", "review-skill-disable")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SkillDetail(reader, bases, []string{"review_reader"}, base.ID, -1, nil); !errors.Is(e, ErrSkillNotFound) {
		t.Fatal("tombstone resurrected YAML", e)
	}
	state, e = s.RemoveSkill(ctx, bases, base.ID, state.Version, fp, "revert", "review-skill-revert")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SkillDetail(reader, bases, []string{"review_reader"}, base.ID, -1, nil); e != nil {
		t.Fatal("explicit YAML revert did not restore", e)
	}
	var original string
	if e = s.pool.QueryRow(ctx, `SELECT body FROM gateway_skill_revisions WHERE skill_id=$1 AND revision=$2`, base.ID, state.CurrentRevision).Scan(&original); e != nil {
		t.Fatal(e)
	}
	// These representations decode to the same Go values and therefore the
	// same hash under a plain Unmarshal. Shape validation must reject them too.
	for _, malformed := range []string{
		strings.Replace(original, `"disabled":false`, `"disabled":null`, 1),
		strings.Replace(original, `"disabled":false,`, "", 1),
		strings.Replace(original, `"disabled":false`, `"disabled":false,"disabled":false`, 1),
		strings.Replace(original, `"disabled":false`, `"disabled":false,"unknown":true`, 1),
	} {
		if malformed == original {
			t.Fatal("malformed-body inverse did not change source")
		}
		if _, e = s.pool.Exec(ctx, `UPDATE gateway_skill_revisions SET body=$3 WHERE skill_id=$1 AND revision=$2`, base.ID, state.CurrentRevision, malformed); e != nil {
			t.Fatal(e)
		}
		if got, err := s.SkillDetail(reader, bases, []string{"review_reader"}, base.ID, -1, nil); err == nil || len(got.Skill.Files) != 0 {
			t.Fatal("noncanonical stored JSON escaped content boundary", err)
		}
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_skill_revisions SET body=$3 WHERE skill_id=$1 AND revision=$2`, base.ID, state.CurrentRevision, original); e != nil {
		t.Fatal(e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_skill_revisions SET body=jsonb_set(body::jsonb,'{files,0,content}','"CORRUPT_UNVERIFIED_FILE"'::jsonb)::text WHERE skill_id=$1 AND revision=$2`, base.ID, state.CurrentRevision); e != nil {
		t.Fatal(e)
	}
	if got, err := s.SkillDetail(reader, bases, []string{"review_reader"}, base.ID, -1, nil); err == nil || strings.Contains(fmt.Sprint(got), "CORRUPT_UNVERIFIED_FILE") {
		t.Fatal("corrupt content escaped integrity boundary", err)
	}
	if _, e = s.SkillInventory(reader, bases, []string{}, SkillFilter{Limit: 1}, nil); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("empty scope became global", e)
	}
	if e = s.DisableConsoleUser(ctx, u.ID, "test", "review-skill-disable-reader"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.SkillDetail(reader, bases, []string{"review_reader"}, base.ID, -1, nil); !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("disabled reader retained content", e)
	}
	s.Close()
	if _, e = s.SkillInventory(context.Background(), bases, nil, SkillFilter{Limit: 1}, nil); e == nil {
		t.Fatal("closed database returned inventory")
	}
}
