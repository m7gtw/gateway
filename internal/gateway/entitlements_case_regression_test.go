package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// encoding/json accepts case-insensitive struct fields. The original wire
// validation must not check only lowercase disabled and then decode a different
// spelling into that same boolean with Go's null-to-zero semantics.
func TestEntitlementWireReviewRejectsCaseAliasesBeforeBooleanCoercion(t *testing.T) {
	for _, body := range []string{
		`{"version":0,"base_fingerprint":"x","plan":{"id":"test","name":"Test","rights":["skill_registry"],"Disabled":null}}`,
		`{"version":0,"base_fingerprint":"x","plan":{"id":"test","name":"Test","rights":["skill_registry"],"disabled":true,"DISABLED":false}}`,
		`{"version":0,"base_fingerprint":"x","plan":{"id":"test","name":"Test","rights":[],"Rights":["skill_registry"]}}`,
		`{"version":0,"base_fingerprint":"x","plan":{"ID":"test","name":"Test"}}`,
	} {
		r := httptest.NewRequest("PUT", "/", strings.NewReader(body))
		w := httptest.NewRecorder()
		var out entitlementMutation
		if decodeEntitlementMutation(w, r, &out, true, false) || w.Code != 400 {
			t.Errorf("noncanonical/ambiguous plan fields accepted: HTTP %d", w.Code)
		}
	}
	r := httptest.NewRequest("PUT", "/", strings.NewReader(`{"version":0,"base_fingerprint":"x","binding":{"team_id":"test","plan_id":"test","Disabled":null}}`))
	w := httptest.NewRecorder()
	var out entitlementMutation
	if decodeEntitlementMutation(w, r, &out, false, false) || w.Code != 400 {
		t.Errorf("noncanonical binding disabled accepted: HTTP %d", w.Code)
	}
	for _, rights := range []string{"[]", "null"} {
		r = httptest.NewRequest("PUT", "/", strings.NewReader(`{"version":0,"base_fingerprint":"x","plan":{"id":"test","name":"Test","rights":`+rights+`,"disabled":false}}`))
		w = httptest.NewRecorder()
		if !decodeEntitlementMutation(w, r, &out, true, false) {
			t.Fatalf("canonical empty-deny inverse rejected: HTTP %d", w.Code)
		}
	}
}
