package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/m7gtw/gateway/internal/config"
)

func TestSkillEntitlementsReviewSameGrantedTeamAndTwentyMembershipsBeforePagePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES('review_owner','Owner','console')`); e != nil {
		t.Fatal(e)
	}
	policy := config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "review_paid", Name: "Paid", Rights: []string{"skill_registry"}}, {ID: "review_other", Name: "Other", Rights: []string{"exact_cache"}}}}
	var scope []string
	var bases []config.SkillDefinition
	for i := 0; i < 20; i++ {
		team := fmt.Sprintf("review_member_%02d", i)
		scope = append(scope, team)
		if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES($1,$1,'console')`, team); e != nil {
			t.Fatal(e)
		}
		binding := config.TeamPlanBinding{TeamID: team, PlanID: "review_paid"}
		if i%4 == 1 {
			binding.PlanID = "review_other"
		}
		if i%4 == 2 {
			binding.Disabled = true
		}
		if i%4 != 3 {
			policy.TeamBindings = append(policy.TeamBindings, binding)
		}
		base := independentSkill(fmt.Sprintf("z-yaml-%02d", i), "review_owner", "Published YAML", team)
		base.Published = true
		bases = append(bases, base)
		managed := independentSkill(fmt.Sprintf("a-managed-%02d", i), "review_owner", "Published managed", team)
		state, e := s.SaveSkill(ctx, nil, managed, 0, "", "review-entitlement-draft")
		if e != nil {
			t.Fatal(e)
		}
		if _, e = s.PublishSkill(ctx, nil, managed.ID, state.Version, "", state.CurrentRevision, "review-entitlement-publish"); e != nil {
			t.Fatal(e)
		}
	}
	// Entitled membership zero cannot supply the ceiling for membership one's
	// grant. Likewise an entitled owner receives no implicit grant.
	confused := independentSkill("a-confused-grant", scope[0], "Unentitled grant", scope[1])
	confused.Published = true
	bases = append(bases, confused)
	ownerOnly := independentSkill("a-owner-only", scope[0], "Owner is not grant")
	ownerOnly.Published = true
	bases = append(bases, ownerOnly)
	mixed := independentSkill("a-mixed-grants", "review_owner", "Mixed grants", scope[0], scope[1])
	mixed.Published = true
	bases = append(bases, mixed)
	digest := sha256.Sum256([]byte("independent entitlement reader"))
	u, e := s.CreateConsoleUser(ctx, "Independent reader", "team_viewer", scope, digest[:], "test", "review-entitlement-user")
	if e != nil {
		t.Fatal(e)
	}
	reader := WithAuditActor(ctx, u.ID)
	var ids []string
	for offset := 0; offset < 11; offset += 3 {
		page, e := s.SkillInventory(reader, bases, scope, SkillFilter{Limit: 3, Offset: offset}, &policy)
		if e != nil || page.Total != 11 || len(page.Items) != min(3, 11-offset) || page.Truncated != (offset+3 < 11) {
			t.Fatalf("eligible count/page: %+v %v", page, e)
		}
		for _, v := range page.Items {
			ids = append(ids, v.ID)
			if strings.Contains(v.ID, "confused") || v.ID == ownerOnly.ID {
				t.Fatal("separate membership/owner bypass", v.ID)
			}
		}
	}
	if len(ids) != 11 {
		t.Fatal("pagination dropped authorized records")
	}
	for i, team := range scope {
		for _, id := range []string{fmt.Sprintf("a-managed-%02d", i), fmt.Sprintf("z-yaml-%02d", i)} {
			d, e := s.SkillDetail(reader, bases, scope, id, -1, &policy)
			if i%4 == 0 {
				if e != nil || len(d.Skill.AllowedTeams) != 1 || d.Skill.AllowedTeams[0] != team {
					t.Fatal("eligible published detail", id, e)
				}
			} else if !errors.Is(e, ErrSkillNotFound) {
				t.Fatal("unentitled detail granted", id, e)
			}
		}
	}
	d, e := s.SkillDetail(reader, bases, scope, mixed.ID, -1, &policy)
	if e != nil || len(d.Skill.AllowedTeams) != 1 || d.Skill.AllowedTeams[0] != scope[0] {
		t.Fatal("unentitled membership grant not redacted", e)
	}
	legacy, e := s.SkillInventory(reader, bases, scope, SkillFilter{Limit: 100}, nil)
	if e != nil || legacy.Total != 42 {
		t.Fatal("feature-off legacy grant inverse", legacy.Total, e)
	}
	global, e := s.SkillInventory(ctx, bases, nil, SkillFilter{Limit: 100}, &policy)
	if e != nil || global.Total != 43 {
		t.Fatal("global reader incorrectly plan-restricted", global.Total, e)
	}
}

func TestSkillEntitlementsReviewCorruptRightsAndOverrideRevertPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES('review_owner','Owner','console'),('review_reader','Reader','console')`); e != nil {
		t.Fatal(e)
	}
	base := independentSkill("review-entitled", "review_owner", "Published", "review_reader")
	base.Published = true
	bases := []config.SkillDefinition{base}
	policy := config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "review_paid", Name: "Paid", Rights: []string{"skill_registry"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "review_reader", PlanID: "review_paid"}}}
	digest := sha256.Sum256([]byte("independent corruption reader"))
	u, e := s.CreateConsoleUser(ctx, "Reader", "user", []string{"review_reader"}, digest[:], "test", "review-entitlement-reader")
	if e != nil {
		t.Fatal(e)
	}
	reader := WithAuditActor(ctx, u.ID)
	scope := []string{"review_reader"}
	assertAllowed := func() {
		t.Helper()
		if _, e := s.SkillDetail(reader, bases, scope, base.ID, -1, &policy); e != nil {
			t.Fatal("positive entitlement", e)
		}
	}
	assertDenied := func() {
		t.Helper()
		p, e := s.SkillInventory(reader, bases, scope, SkillFilter{Limit: 1}, &policy)
		if len(p.Items) != 0 || e == nil && p.Total != 0 {
			t.Fatal("corrupt/revoked rights granted page", p, e)
		}
		if d, e := s.SkillDetail(reader, bases, scope, base.ID, -1, &policy); e == nil || len(d.Skill.Files) != 0 {
			t.Fatal("corrupt/revoked rights granted files", e)
		}
	}
	assertAllowed()
	version, e := s.SetEntitlementPlan(ctx, policy, config.EntitlementPlan{ID: "review_paid", Name: "Denied", Rights: []string{}}, 0, false, "", "review-plan-deny")
	if e != nil {
		t.Fatal(e)
	}
	assertDenied()
	version, e = s.SetEntitlementPlan(ctx, policy, config.EntitlementPlan{ID: "review_paid"}, version, true, "", "review-plan-revert")
	if e != nil {
		t.Fatal(e)
	}
	assertAllowed()
	for _, rights := range []any{map[string]any{"skill_registry": true}, "skill_registry", nil, []any{"skill_registry", "skill_registry"}, []any{"skill_registry", true}, []any{"skill_registry", "unknown_right"}} {
		body, _ := json.Marshal(map[string]any{"id": "review_paid", "name": "Corrupt", "rights": rights, "disabled": false})
		if _, e = s.pool.Exec(ctx, `UPDATE gateway_entitlement_plans SET body=$1,is_override=true WHERE id='review_paid'`, body); e != nil {
			t.Fatal(e)
		}
		assertDenied()
	}
	valid, _ := json.Marshal(policy.Plans[0])
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_entitlement_plans SET body=$1,is_override=true WHERE id='review_paid'`, valid); e != nil {
		t.Fatal(e)
	}
	assertAllowed()
	for _, body := range []string{`{"team_id":null,"plan_id":"review_paid","disabled":false}`, `{"team_id":"other","plan_id":"review_paid","disabled":false}`, `{"team_id":"review_reader","plan_id":true,"disabled":false}`, `{"team_id":"review_reader","plan_id":"review_paid","disabled":"false"}`} {
		if _, e = s.pool.Exec(ctx, `INSERT INTO gateway_team_entitlements(team_id,body,is_override,version) VALUES('review_reader',$1,true,1) ON CONFLICT(team_id) DO UPDATE SET body=EXCLUDED.body,is_override=true`, []byte(body)); e != nil {
			t.Fatal(e)
		}
		assertDenied()
	}
	validBinding, _ := json.Marshal(policy.TeamBindings[0])
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_team_entitlements SET body=$1 WHERE team_id='review_reader'`, validBinding); e != nil {
		t.Fatal(e)
	}
	if _, e = s.SetTeamEntitlement(ctx, policy, config.TeamPlanBinding{TeamID: "review_reader"}, 1, true, "", "review-binding-revert"); e != nil {
		t.Fatal(e)
	}
	assertAllowed()
}

type skillEntitlementReviewBarrier struct {
	entered, resume chan struct{}
	once            atomic.Bool
}
type skillEntitlementReviewQuery struct{}

func (b *skillEntitlementReviewBarrier) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, skillEntitlementReviewQuery{}, strings.HasPrefix(d.SQL, "WITH members AS (") && len(d.Args) > 3 && fmt.Sprint(d.Args[3]) == "[skill_registry]")
}
func (b *skillEntitlementReviewBarrier) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	matched, _ := ctx.Value(skillEntitlementReviewQuery{}).(bool)
	if matched && b.once.CompareAndSwap(false, true) {
		close(b.entered)
		select {
		case <-b.resume:
		case <-ctx.Done():
		}
	}
}

func TestSkillEntitlementsReviewPlanAndPublishedContentShareSnapshotPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES('review_owner','Owner','console'),('review_reader','Reader','console')`); e != nil {
		t.Fatal(e)
	}
	p := independentSkill("review-snapshot", "review_owner", "Old published", "review_reader")
	state, e := s.SaveSkill(ctx, nil, p, 0, "", "review-draft-old")
	if e != nil {
		t.Fatal(e)
	}
	state, e = s.PublishSkill(ctx, nil, p.ID, state.Version, "", 1, "review-publish-old")
	if e != nil {
		t.Fatal(e)
	}
	p.Name = "NEW_UNAPPROVED_SNAPSHOT"
	p.Files[0].Content = "NEW_UNAPPROVED_CONTENT"
	state, e = s.SaveSkill(ctx, nil, p, state.Version, "", "review-draft-new")
	if e != nil {
		t.Fatal(e)
	}
	policy := config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "review_paid", Name: "Paid", Rights: []string{"skill_registry"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "review_reader", PlanID: "review_paid"}}}
	digest := sha256.Sum256([]byte("independent snapshot reader"))
	u, e := s.CreateConsoleUser(ctx, "Reader", "team_viewer", []string{"review_reader"}, digest[:], "test", "review-snapshot-reader")
	if e != nil {
		t.Fatal(e)
	}
	barrier := &skillEntitlementReviewBarrier{entered: make(chan struct{}), resume: make(chan struct{})}
	pc := s.pool.Config()
	pc.ConnConfig.Tracer = barrier
	pool, e := pgxpool.NewWithConfig(ctx, pc)
	if e != nil {
		t.Fatal(e)
	}
	old := s.pool
	s.pool = pool
	old.Close()
	type result struct {
		d SkillDetail
		e error
	}
	done := make(chan result, 1)
	go func() {
		d, e := s.SkillDetail(WithAuditActor(ctx, u.ID), nil, []string{"review_reader"}, p.ID, -1, &policy)
		done <- result{d, e}
	}()
	select {
	case <-barrier.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("reader did not reach actual entitlement query barrier")
	}
	_, e = s.pool.Exec(ctx, `INSERT INTO gateway_entitlement_plans(id,body,is_override,version) VALUES('review_paid','{"id":"review_paid","name":"Revoked","rights":[],"disabled":false}',true,1); UPDATE gateway_skill_states SET published_revision=2,version=version+1 WHERE id='review-snapshot'`)
	close(barrier.resume)
	if e != nil {
		t.Fatal(e)
	}
	select {
	case got := <-done:
		if got.e != nil || got.d.Skill.Name != "Old published" || got.d.Entry.CurrentRevision != 1 {
			t.Fatal("mixed entitlement/publication snapshots", got.d.Entry, got.e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reader did not finish")
	}
	if _, e = s.SkillDetail(WithAuditActor(ctx, u.ID), nil, []string{"review_reader"}, p.ID, -1, &policy); !errors.Is(e, ErrSkillNotFound) {
		t.Fatal("next read retained revoked entitlement", e)
	}
}
