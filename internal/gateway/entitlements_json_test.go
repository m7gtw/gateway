package gateway

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestEntitlementWireShapeStrictButSafeDefaultsRemain(t *testing.T) {
	cases := []struct {
		name             string
		plan, revert     bool
		member, resource string
	}{
		{"plan", true, false, "plan", `{"id":"test","name":"Test","rights":["skill_registry"]}`},
		{"binding", false, false, "binding", `{"team_id":"platform","plan_id":"test"}`},
		{"plan-revert", true, true, "id", `"test"`},
		{"binding-revert", false, true, "team_id", `"platform"`},
	}
	for _, c := range cases {
		body := `{"version":0,"base_fingerprint":"base","` + c.member + `":` + c.resource + `}`
		t.Run(c.name, func(t *testing.T) {
			var out entitlementMutation
			w := httptest.NewRecorder()
			if !decodeEntitlementMutation(w, httptest.NewRequest("PUT", "/", strings.NewReader(body)), &out, c.plan, c.revert) {
				t.Fatal("valid shape refused", w.Code, w.Body.String())
			}
			bad := []string{
				strings.Replace(body, `"version":0`, `"version":0,"version":1`, 1),
				strings.Replace(body, `"version":0`, `"version":null`, 1),
				strings.Replace(body, `"base_fingerprint":"base"`, `"base_fingerprint":null`, 1),
				strings.TrimSuffix(body, "}") + `,"unknown":null}`,
				body + ` {"extra":true}`,
			}
			for _, member := range []string{"plan", "binding", "id", "team_id"} {
				if member != c.member {
					bad = append(bad, strings.TrimSuffix(body, "}")+`,"`+member+`":null}`)
				}
			}
			if !c.revert {
				for _, invalid := range []string{"null", `"false"`, "0", "[]", "{}"} {
					bad = append(bad, strings.Replace(body, c.resource, strings.TrimSuffix(c.resource, "}")+`,"disabled":`+invalid+`}`, 1))
				}
				bad = append(bad, strings.Replace(body, c.resource, strings.TrimSuffix(c.resource, "}")+`,"disabled":false,"dis\u0061bled":true}`, 1))
			}
			for i, invalid := range bad {
				var out entitlementMutation
				w := httptest.NewRecorder()
				if decodeEntitlementMutation(w, httptest.NewRequest("PUT", "/", strings.NewReader(invalid)), &out, c.plan, c.revert) || w.Code != 400 {
					t.Fatalf("bad shape %d accepted: %d %s", i, w.Code, w.Body.String())
				}
			}
		})
	}
	for _, rights := range []string{"", `,"rights":null`, `,"rights":[]`} {
		raw := `{"version":0,"base_fingerprint":"base","plan":{"id":"test","name":"Test"` + rights + `}}`
		var out entitlementMutation
		w := httptest.NewRecorder()
		if !decodeEntitlementMutation(w, httptest.NewRequest("PUT", "/", strings.NewReader(raw)), &out, true, false) || out.Plan.Disabled || len(out.Plan.Rights) != 0 {
			t.Fatal("safe empty-right default lost", w.Code, w.Body.String())
		}
	}
	for _, raw := range []string{`{"version":0,"base_fingerprint":"base","plan":{"id":"test","name":"` + string([]byte{0xff}) + `"}}`, `{"version":0,"base_fingerprint":"base","plan":{"id":"test","name":` + strings.Repeat("[", 40) + `0` + strings.Repeat("]", 40) + `}}`} {
		var out entitlementMutation
		w := httptest.NewRecorder()
		if decodeEntitlementMutation(w, httptest.NewRequest("PUT", "/", strings.NewReader(raw)), &out, true, false) || w.Code != 400 {
			t.Fatal("UTF-8/depth accepted", w.Code)
		}
	}
	var out entitlementMutation
	w := httptest.NewRecorder()
	if decodeEntitlementMutation(w, httptest.NewRequest("PUT", "/", strings.NewReader(strings.Repeat(" ", (16<<10)+1))), &out, true, false) || w.Code != 413 {
		t.Fatal("body limit", w.Code)
	}
}
func TestEntitlementWireSafeNoRightsPersistAsArraysAndRevertsPostgres(t *testing.T) {
	f := entitlementFixture(t)
	ctx := context.Background()
	conn, e := pgx.Connect(ctx, f.url)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close(ctx)
	for i, rights := range []string{"", `,"rights":null`, `,"rights":[]`, `,"rights":["skill_registry"]`} {
		id := fmt.Sprintf("wire-%d", i)
		body := fmt.Sprintf(`{"version":0,"base_fingerprint":%q,"plan":{"id":%q,"name":"Wire"%s}}`, f.server.config.Load().PlanEntitlements.Fingerprint(), id, rights)
		got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/entitlements/plans", f.cookie, f.csrf, body)
		if got.Code != 204 {
			t.Fatal("compatible write", got.Code, got.Body.String())
		}
		var arrayKind string
		var length int
		var disabled bool
		if e = conn.QueryRow(ctx, `SELECT jsonb_typeof(body->'rights'),jsonb_array_length(body->'rights'),(body->>'disabled')::boolean FROM gateway_entitlement_plans WHERE id=$1`, id).Scan(&arrayKind, &length, &disabled); e != nil || arrayKind != "array" || disabled || (i < 3 && length != 0) || (i == 3 && length != 1) {
			t.Fatal("noncanonical safe plan", id, arrayKind, length, disabled, e)
		}
	}
	base := f.server.config.Load().PlanEntitlements.Fingerprint()
	binding := fmt.Sprintf(`{"version":0,"base_fingerprint":%q,"binding":{"team_id":"platform","plan_id":"wire-3"}}`, base)
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/entitlements/teams", f.cookie, f.csrf, binding); got.Code != 204 {
		t.Fatal("binding default", got.Code, got.Body.String())
	}
	for _, operation := range []struct{ path, body string }{
		{"teams", fmt.Sprintf(`{"version":1,"base_fingerprint":%q,"team_id":"platform"}`, base)},
		{"plans", fmt.Sprintf(`{"version":1,"base_fingerprint":%q,"id":"wire-3"}`, base)},
	} {
		if got := adminProviderRequest(f.server, "DELETE", "/api/v1/admin/entitlements/"+operation.path, f.cookie, f.csrf, operation.body); got.Code != 204 {
			t.Fatal("explicit revert shape", operation.path, got.Code, got.Body.String())
		}
	}
	// Rejected null booleans never change the existing generation or audit trail.
	invalid := fmt.Sprintf(`{"version":1,"base_fingerprint":%q,"plan":{"id":"wire-0","name":"Wire","rights":["skill_registry"],"disabled":null}}`, base)
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/entitlements/plans", f.cookie, f.csrf, invalid); got.Code != 400 {
		t.Fatal("null enabled plan", got.Code)
	}
	var version int64
	if e = conn.QueryRow(ctx, `SELECT version FROM gateway_entitlement_plans WHERE id='wire-0'`).Scan(&version); e != nil || version != 1 {
		t.Fatal("invalid mutation changed generation", version, e)
	}
}
