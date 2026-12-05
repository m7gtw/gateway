package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Independent corruption inverses: JSONB's ? operator recognizes keys in an
// object and a scalar string as well as strings in an array. A persisted right
// must retain its typed, validated plan contract before it can authorize reads.
func TestPromptRightsMalformedPersistedRightsNeverGrantPromptReadsPostgres(t *testing.T) {
	f := promptEntitlementFixture(t)
	f.save(t, "review-owned", "platform")
	_, cookie := f.user(t, "team_viewer", "platform")
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	valid := `{"id":"reader","name":"Reader","rights":["prompt_scoped_read"],"disabled":false}`
	for _, body := range []string{
		valid,
		`{"id":"reader","name":"Reader","rights":{"prompt_scoped_read":false}}`,
		`{"id":"reader","name":"Reader","rights":"prompt_scoped_read"}`,
		`{"id":"reader","name":"Reader","rights":["prompt_scoped_read",7]}`,
		`{"id":"reader","name":"Reader","rights":["prompt_scoped_read","prompt_scoped_read"]}`,
		`{"id":"different","name":"Reader","rights":["prompt_scoped_read"]}`,
		`{"name":"Reader","rights":["prompt_scoped_read"]}`,
		`{"id":"reader","name":"Reader","rights":["prompt_scoped_read"],"disabled":"false"}`,
		`{"id":"reader","name":"Reader","rights":["prompt_scoped_read"],"disabled":null}`,
		`{"id":"reader","name":"Reader","rights":["prompt_scoped_read","future-admin"]}`,
	} {
		if _, err = conn.Exec(ctx, `INSERT INTO gateway_entitlement_plans(id,body,is_override,version) VALUES('reader',$1,true,1) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`, body); err != nil {
			t.Fatal(err)
		}
		t.Run(body, func(t *testing.T) {
			grant, e := f.db.TeamEntitled(ctx, f.s.config.Load().PlanEntitlements, "platform", "prompt_scoped_read")
			if body == valid {
				if !grant || e != nil {
					t.Fatalf("positive right denied: %v %v", grant, e)
				}
			} else if grant {
				t.Error("malformed persisted plan granted a data-plane entitlement")
			}
			for _, path := range []string{"", "/review-owned", "/review-owned/versions", "/review-owned/versions/1"} {
				got := adminGet(f.s, "/api/v1/admin/prompts"+path, cookie)
				if body == valid {
					reviewPromptStatus(t, got, 200)
					continue
				}
				if strings.Contains(got.Body.String(), "review-owned") || strings.Contains(got.Body.String(), "PRIVATE_REVIEW") {
					t.Errorf("malformed plan exposed prompt at %q: %d %s", path, got.Code, got.Body.String())
				}
				if path != "" && got.Code == 200 {
					t.Errorf("malformed plan authorized detail at %q", path)
				}
			}
		})
	}
}

func TestPromptRightsMalformedBindingNeverGrantsFromYAMLPlanPostgres(t *testing.T) {
	f := promptEntitlementFixture(t)
	f.save(t, "binding-owned", "platform")
	_, cookie := f.user(t, "user", "platform")
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	valid := `{"team_id":"platform","plan_id":"reader","disabled":false}`
	for _, body := range []string{valid, `{"team_id":"foreign","plan_id":"reader","disabled":false}`, `{"plan_id":"reader"}`, `{"team_id":"platform","plan_id":"reader","disabled":"off"}`, `{"team_id":"platform","plan_id":"reader","disabled":null}`} {
		if _, err = conn.Exec(ctx, `INSERT INTO gateway_team_entitlements(team_id,body,is_override,version) VALUES('platform',$1,true,1) ON CONFLICT(team_id) DO UPDATE SET body=EXCLUDED.body`, body); err != nil {
			t.Fatal(err)
		}
		grant, e := f.db.TeamEntitled(ctx, f.s.config.Load().PlanEntitlements, "platform", "prompt_scoped_read")
		got := adminGet(f.s, "/api/v1/admin/prompts/binding-owned/versions/1", cookie)
		if body == valid {
			if !grant || e != nil || got.Code != 200 {
				t.Fatalf("positive binding denied: %v %v %d", grant, e, got.Code)
			}
		} else if grant || got.Code == 200 || strings.Contains(got.Body.String(), "PRIVATE_REVIEW") {
			t.Errorf("invalid binding granted reads %s: %v %v %d", body, grant, e, got.Code)
		}
	}
}

func TestPromptRightsBooleanIDsCannotMasqueradeAsStringEntitlementIdentitiesPostgres(t *testing.T) {
	f := promptEntitlementFixture(t)
	f.save(t, "typed-owner", "platform")
	_, cookie := f.user(t, "team_admin", "platform")
	c := f.s.config.Load()
	c.PlanEntitlements.Plans = append(c.PlanEntitlements.Plans, config.EntitlementPlan{ID: "true", Name: "Literal true string ID", Rights: []string{"prompt_scoped_read"}})
	c.PlanEntitlements.TeamBindings[0].PlanID = "true"
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if got := adminGet(f.s, "/api/v1/admin/prompts/typed-owner", cookie); got.Code != 200 {
		t.Fatal("valid string identifier denied", got.Code)
	}
	for _, variant := range []string{"plan-id", "binding-plan-id"} {
		if _, err = conn.Exec(ctx, `DELETE FROM gateway_entitlement_plans; DELETE FROM gateway_team_entitlements`); err != nil {
			t.Fatal(err)
		}
		if variant == "plan-id" {
			_, err = conn.Exec(ctx, `INSERT INTO gateway_entitlement_plans(id,body,is_override,version) VALUES('true','{"id":true,"name":"Boolean is not string","rights":["prompt_scoped_read"],"disabled":false}',true,1)`)
		} else {
			_, err = conn.Exec(ctx, `INSERT INTO gateway_team_entitlements(team_id,body,is_override,version) VALUES('platform','{"team_id":"platform","plan_id":true,"disabled":false}',true,1)`)
		}
		if err != nil {
			t.Fatal(err)
		}
		grant, e := f.db.TeamEntitled(ctx, c.PlanEntitlements, "platform", "prompt_scoped_read")
		got := adminGet(f.s, "/api/v1/admin/prompts/typed-owner", cookie)
		if grant || got.Code == 200 || strings.Contains(got.Body.String(), "PRIVATE_REVIEW") {
			t.Errorf("%s scalar converted into authorized string identity: %v %v %d", variant, grant, e, got.Code)
		}
	}
}

func TestPromptRightsTypedRightsGuardAlsoProtectsExistingMCPCacheLookupsPostgres(t *testing.T) {
	f := promptEntitlementFixture(t)
	base := f.s.config.Load().PlanEntitlements
	// Grant the whole current right catalog (added the tenant feature
	// rights), so every positive lookup has a matching well-formed ceiling.
	base.Plans[0].Rights = config.EntitlementRights()
	ctx := context.Background()
	for _, right := range config.EntitlementRights() {
		if grant, err := f.db.TeamEntitled(ctx, base, "platform", right); err != nil || !grant {
			t.Fatalf("positive %s denied: %v %v", right, grant, err)
		}
	}
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, raw := range []string{
		`{"id":"reader","name":"Invalid map","rights":{"prompt_scoped_read":false,"exact_cache":false,"mcp_execution":false,"skill_registry":false},"disabled":false}`,
		`{"id":"reader","name":"Invalid mixed","rights":["prompt_scoped_read","exact_cache","mcp_execution","skill_registry",null],"disabled":false}`,
		`{"id":"reader","name":"Invalid switch","rights":["prompt_scoped_read","exact_cache","mcp_execution","skill_registry"],"disabled":"0"}`,
	} {
		if _, err = conn.Exec(ctx, `INSERT INTO gateway_entitlement_plans(id,body,is_override,version) VALUES('reader',$1,true,1) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`, raw); err != nil {
			t.Fatal(err)
		}
		for _, right := range config.EntitlementRights() {
			if grant, err := f.db.TeamEntitled(ctx, base, "platform", right); grant {
				t.Errorf("malformed existing %s ceiling granted: %v %v", right, grant, err)
			}
		}
	}
}

func TestPromptRightsTwentyMembershipsApplyIndependentPlanCeilingsPostgres(t *testing.T) {
	f := promptEntitlementFixture(t)
	c := f.s.config.Load()
	teams := []string{}
	c.PlanEntitlements.TeamBindings = nil
	for i := 0; i < 20; i++ {
		team := fmt.Sprintf("review_team_%02d", i)
		teams = append(teams, team)
		if err := f.db.EnsureDeclaredTeams(context.Background(), []config.Key{{Team: team}}); err != nil {
			t.Fatal(err)
		}
		f.save(t, "review-prompt-"+team, team)
		p := managedPrompt()
		p.ID = "review-yaml-" + team
		p.Team = team
		c.Prompts = append(c.Prompts, p)
		binding := config.TeamPlanBinding{TeamID: team, PlanID: "reader"}
		if i%4 == 1 {
			binding.PlanID = "other"
		}
		if i%4 == 2 {
			binding.Disabled = true
		}
		if i%4 != 3 {
			c.PlanEntitlements.TeamBindings = append(c.PlanEntitlements.TeamBindings, binding)
		}
	}
	for _, role := range []string{"user", "team_viewer", "team_admin"} {
		_, cookie := f.user(t, role, teams...)
		got := adminGet(f.s, "/api/v1/admin/prompts", cookie)
		reviewPromptStatus(t, got, 200)
		var result struct {
			Items []store.PromptState `json:"items"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Items) != 10 {
			t.Fatalf("%s combined memberships bypassed or lost ceilings: %s", role, got.Body.String())
		}
		for i, team := range teams {
			for _, id := range []string{"review-prompt-" + team, "review-yaml-" + team} {
				got := adminGet(f.s, "/api/v1/admin/prompts/"+id, cookie)
				want := 404
				if i%4 == 0 {
					want = 200
				}
				reviewPromptStatus(t, got, want)
			}
		}
	}
}

func TestPromptRightsPlanRevocationCannotMixPromptSnapshotPostgres(t *testing.T) {
	f := promptEntitlementFixture(t)
	f.save(t, "snapshot-owned", "platform")
	u, _ := f.user(t, "team_viewer", "platform")
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `SELECT id FROM gateway_prompt_states WHERE id='snapshot-owned' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		version store.PromptVersion
		err     error
	}
	done := make(chan result, 1)
	policy := f.s.config.Load().PlanEntitlements
	go func() {
		_, v, e := f.db.ScopedPromptDetail(store.WithAuditActor(ctx, u.ID), "snapshot-owned", "", 1, []string{"platform"}, nil, &policy)
		done <- result{v, e}
	}()
	// Observe the actual lock boundary rather than hoping a sleep scheduled the
	// reader. At this point it has read entitlement and is selecting prompt rows.
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var blocked bool
		if err = conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1::int=ANY(pg_blocking_pids(pid)))`, int32(conn.PgConn().PID())).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("reader did not reach observed state lock")
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_entitlement_plans(id,body,is_override,version) VALUES('reader','{"id":"reader","name":"Revoked","rights":[],"disabled":false}',true,1)`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err == nil && got.version.Prompt.Messages[0].Content != "PRIVATE_REVIEW_snapshot-owned {{name}}" {
			t.Fatal("read mixed revision with entitlement snapshot")
		}
	case <-ctx.Done():
		t.Fatal("read did not terminate after revocation")
	}
	if _, _, err = f.db.ScopedPromptDetail(store.WithAuditActor(ctx, u.ID), "snapshot-owned", "", 1, []string{"platform"}, nil, &policy); err == nil {
		t.Fatal("subsequent request retained revoked plan right")
	}
}

func TestPromptRightsTagDefaultMergeAdmissionBeforeReceiptCacheAndUpstreamPostgres(t *testing.T) {
	f := newRotationFixture(t)
	s := f.server
	c := s.config.Load()
	for _, flag := range []string{"usage_tags", "usage_tag_defaults", "durable_usage", "exact_cache"} {
		c.Features[flag] = true
	}
	c.Models[0].Capabilities = []string{"embeddings"}
	c.Models[0].Cache = &config.ExactCachePolicy{Enabled: true, TTL: "30s"}
	c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{}, DefaultsByTeam: map[string]map[string]string{"platform": {}, "foreign": {"k0": "foreign"}}}
	for i := 0; i < 9; i++ {
		name := fmt.Sprintf("k%d", i)
		c.UsageTags.AllowedValues[name] = []string{"default", "explicit", "foreign"}
		if i < 8 {
			c.UsageTags.DefaultsByTeam["platform"][name] = "default"
		}
	}
	calls := 0
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("X-Gateway-Tags") != "" {
			t.Error("tags propagated upstream")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"embedding":[0.2]}],"usage":{"prompt_tokens":1}}`))}, nil
	})
	send := func(header, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/embeddings?team=foreign", strings.NewReader(`{"model":"public","input":"same","metadata":{"team":"foreign"}}`))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Team-Id", "foreign")
		r.Header.Set("X-Gateway-Cache", "allow")
		if header != "" {
			r.Header.Set("X-Gateway-Tags", header)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for i, header := range []string{"", `{}`, `{"k0":"explicit"}`} {
		got := send(header, testToken)
		if got.Code != 200 {
			t.Fatalf("valid merge %d: %d %s", i, got.Code, got.Body.String())
		}
		var raw []byte
		if err = conn.QueryRow(ctx, `SELECT tags FROM gateway_durable_usage WHERE internal_event_id=$1`, got.Header().Get("X-Gateway-Usage-Receipt")).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var tags map[string]string
		if err = json.Unmarshal(raw, &tags); err != nil {
			t.Fatal(err)
		}
		want := "default"
		if i == 2 {
			want = "explicit"
		}
		if len(tags) != 8 || tags["k0"] != want {
			t.Fatalf("team spoof or bad merge: %+v", tags)
		}
	}
	if calls != 1 {
		t.Fatalf("default tags changed exact cache identity: calls=%d", calls)
	}
	for _, header := range []string{`{"k8":"explicit"}`, `{"k0":"not-allowed"}`} {
		got := send(header, testToken)
		if got.Code != 400 || got.Header().Get("X-Gateway-Usage-Receipt") != "" || got.Header().Get("X-Gateway-Cache") != "" {
			t.Fatalf("invalid merge reached acceptance/cache: %d %v", got.Code, got.Header())
		}
	}
	if got := send("", "wrong"); got.Code != 401 {
		t.Fatalf("defaults authorized invalid key: %d", got.Code)
	}
	var receipts int
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_durable_usage`).Scan(&receipts); err != nil || receipts != 3 || calls != 1 {
		t.Fatalf("invalid merge reached durable/upstream: receipts=%d calls=%d err=%v", receipts, calls, err)
	}
	c.Features["usage_tag_defaults"] = false
	got := send("", testToken)
	if got.Code != 200 {
		t.Fatalf("flag-off broke inference: %d", got.Code)
	}
	var tagCount int
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM jsonb_object_keys((SELECT tags FROM gateway_durable_usage WHERE internal_event_id=$1))`, got.Header().Get("X-Gateway-Usage-Receipt")).Scan(&tagCount); err != nil || tagCount != 0 {
		t.Fatalf("disabled defaults leaked: %d %v", tagCount, err)
	}
}

func TestPromptRightsPrivateDefaultsSurviveRefreshWithoutAliasingOrJSONLeakPostgres(t *testing.T) {
	f := newRotationFixture(t)
	policy := config.UsageTagPolicy{AllowedValues: map[string][]string{"review-private-tag": {"review-private-value"}}, DefaultsByTeam: map[string]map[string]string{"platform": {"review-private-tag": "review-private-value"}}}
	f.server.base.UsageTags = config.CloneUsageTagPolicy(policy)
	for range 2 {
		// Rebuild the immutable boot snapshot, rather than mutating a published
		// base while asking the unchanged-version fast path to reload it.
		f.server.config.Store(f.server.base)
		if err := f.server.RefreshControl(context.Background()); err != nil {
			t.Fatal(err)
		}
		live := f.server.config.Load()
		copy, err := cloneConfig(live)
		if err != nil {
			t.Fatal(err)
		}
		if copy.UsageTags.DefaultsByTeam["platform"]["review-private-tag"] != "review-private-value" {
			t.Fatal("private defaults lost on clone/refresh")
		}
		copy.UsageTags.DefaultsByTeam["platform"]["review-private-tag"] = "modified"
		copy.UsageTags.DefaultsByTeam["foreign"] = map[string]string{"review-private-tag": "modified"}
		if live.UsageTags.DefaultsByTeam["platform"]["review-private-tag"] != "review-private-value" || len(live.UsageTags.DefaultsByTeam) != 1 || f.server.base.UsageTags.DefaultsByTeam["platform"]["review-private-tag"] != "review-private-value" {
			t.Fatal("clone mutation changed private live/base defaults")
		}
		raw, err := json.Marshal(live)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "review-private") || strings.Contains(string(raw), "defaults_by_team") {
			t.Fatal("general config serialized private defaults")
		}
		client := map[string]string{"review-private-tag": "review-private-value"}
		resolved, err := live.UsageTags.Resolve("platform", client, true)
		if err != nil {
			t.Fatal(err)
		}
		client["review-private-tag"] = "changed-client"
		resolved["review-private-tag"] = "changed-result"
		if live.UsageTags.DefaultsByTeam["platform"]["review-private-tag"] != "review-private-value" {
			t.Fatal("request map aliases live defaults")
		}
	}
}

func TestPromptRightsPlanRightsReadsAndWritesCannotMutatePrivateBasePostgres(t *testing.T) {
	f := promptEntitlementFixture(t)
	base := f.s.config.Load().PlanEntitlements
	before := base.Fingerprint()
	ctx := context.Background()
	version, err := f.db.SetEntitlementPlan(ctx, base, config.EntitlementPlan{ID: "reader", Name: "Override shorter rights", Rights: []string{"exact_cache"}}, 0, false, "", "review-no-alias")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		catalog, err := f.db.Entitlements(ctx, base)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range catalog.Plans {
			if len(p.Rights) > 0 {
				p.Rights[0] = "caller-owned-mutation"
			}
		}
		if base.Fingerprint() != before || f.s.config.Load().PlanEntitlements.Fingerprint() != before {
			t.Fatal("catalog JSON reused YAML plan backing array")
		}
	}
	if _, err = f.db.SetEntitlementPlan(ctx, base, config.EntitlementPlan{ID: "reader"}, version, true, "", "review-no-alias-revert"); err != nil {
		t.Fatal(err)
	}
	grant, err := f.db.TeamEntitled(ctx, base, "platform", "prompt_scoped_read")
	if err != nil || !grant || base.Fingerprint() != before {
		t.Fatalf("revert read mutated or lost original private rights: %v %v", grant, err)
	}
}
