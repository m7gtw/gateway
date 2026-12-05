package customroles

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

func testModule() *module {
	return &module{h: gatewaytest.BareHost(gateway.New).(eehooks.CustomRolesHost)}
}

func TestCustomRolesManagementStrictIntent(t *testing.T) {
	base := strings.Repeat("a", 64)
	role := `{"id":"readonly_custom","name":"Read only","base_role":"viewer","permissions":["models:read"],"disabled":false}`
	valid := `{"version":0,"expected_base_fingerprint":"` + base + `","role":` + role + `}`
	run := func(raw, kind string) bool {
		w := httptest.NewRecorder()
		_, ok := testModule().decodeCustomRoleWrite(w, httptest.NewRequest("PUT", "/", strings.NewReader(raw)), kind)
		return ok
	}
	if !run(valid, "role") {
		t.Fatal("valid complete role refused")
	}
	for _, raw := range []string{
		strings.Replace(valid, `"disabled":false`, `"disabled":null`, 1),
		strings.Replace(valid, `"permissions":["models:read"]`, `"permissions":null`, 1),
		strings.Replace(valid, `"base_role":"viewer"`, `"base_role":"admin"`, 1),
		strings.Replace(valid, `"models:read"`, `"providers:manage"`, 1),
		strings.Replace(valid, `"disabled":false`, `"Disabled":false`, 1),
		strings.Replace(valid, `"disabled":false`, `"disabled":false,"disabled":true`, 1),
		strings.Replace(valid, `"role":`, `"Role":`, 1),
		strings.Replace(valid, `"version":0`, `"version":0,"version":1`, 1),
		strings.Replace(valid, `"name":"Read only"`, `"name":"Bad\u0001name"`, 1),
		strings.Replace(valid, `"name":"Read only"`, `"name":"`+strings.Repeat("é", 65)+`"`, 1),
	} {
		if run(raw, "role") {
			t.Fatalf("accepted invalid intent: %s", raw)
		}
	}
	clear := `{"version":1,"user_version":3,"expected_base_fingerprint":"` + base + `","role_id":null}`
	if !run(clear, "binding") {
		t.Fatal("explicit clear rejected")
	}
	if run(strings.Replace(clear, `,"role_id":null`, "", 1), "binding") {
		t.Fatal("omission silently clears binding")
	}
	if run(clear, "revert_binding") {
		t.Fatal("clear accepted as revert")
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal([]byte(clear), &fields)
	delete(fields, "role_id")
	raw, _ := json.Marshal(fields)
	if !run(string(raw), "revert_binding") {
		t.Fatal("explicit revert guards rejected")
	}
}

func TestCustomRolesManagementFiniteErrors(t *testing.T) {
	m := testModule()
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{{store.ErrCustomRolesManagementDisabled, 404, "feature_disabled"}, {store.ErrCustomRoleInvalid, 422, "invalid_custom_role"}, {store.ErrCustomRoleUnavailable, 409, "base_changed"}, {store.ErrCustomRoleReferenced, 409, "role_referenced"}, {store.ErrCustomRoleDenied, 403, "forbidden"}, {store.ErrConflict, 409, "version_conflict"}, {store.ErrIdentityNotFound, 404, "not_found"}, {store.ErrEntitlementLicense, 403, "license_read_only"}} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/api/v1/admin/custom-roles/example", nil)
		m.finishCustomRoleWrite(w, r, context.Background(), tc.err)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) {
			t.Fatalf("%v =>%d %s", tc.err, w.Code, w.Body.String())
		}
	}
}
