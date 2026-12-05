package sso

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestOIDCProvidersManagementStrictCompletePolicy(t *testing.T) {
	good := `{"version":0,"expected_base_fingerprint":"` + strings.Repeat("a", 64) + `","provider":{"label":"Work login","disabled":false,"session_epoch":"v1","subject_users":{"immutable-sub":"usr_` + strings.Repeat("b", 32) + `"},"group_policy":null}}`
	decode := func(raw string, replace bool) bool {
		_, ok := ssoOf(nil).decodeOIDCProviderInput(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", strings.NewReader(raw)), replace)
		return ok
	}
	if !decode(good, true) {
		t.Fatal("valid exact access policy rejected")
	}
	for _, raw := range []string{strings.Replace(good, `"disabled":false`, `"disabled":null`, 1), strings.Replace(good, `"label":"Work login"`, `"Label":"Work login"`, 1), strings.Replace(good, `"version":0`, `"version":0,"version":1`, 1), strings.Replace(good, `"group_policy":null`, `"group_policy":{"claim":"groups","match":"any","required_groups":null}`, 1), strings.Replace(good, `"group_policy":null`, `"group_policy":{"claim":null,"match":"any","required_groups":["engineering"]}`, 1), strings.Replace(good, `"group_policy":null`, `"group_policy":{"claim":"groups","match":"any","required_groups":["engineering"],"role":"admin"}`, 1), strings.Replace(good, `"group_policy":null`, `"group_policy":null,"issuer_url":"https://attacker.invalid"`, 1), strings.Replace(good, `"immutable-sub":`, `"immutable-sub":"usr_`+strings.Repeat("c", 32)+`","immutable-sub":`, 1), strings.Replace(good, `"provider":{`, `"Provider":{`, 1), strings.Replace(good, `"session_epoch":"v1"`, `"session_epoch":""`, 1)} {
		if decode(raw, true) {
			t.Fatalf("ambiguous or invalid profile accepted: %s", raw)
		}
	}
	policy := config.OIDCProviderPolicy{Label: "Staged login", Disabled: true, SessionEpoch: "v1", SubjectUsers: map[string]string{}, GroupPolicy: nil}
	p, _ := json.Marshal(policy)
	staged := `{"version":0,"expected_base_fingerprint":"` + strings.Repeat("a", 64) + `","provider":` + string(p) + `}`
	if !decode(staged, true) {
		t.Fatal("disabled empty-subject staging rejected")
	}
	if decode(good, false) {
		t.Fatal("replacement accepted as revert")
	}
}

func TestOIDCProvidersManagementFiniteErrors(t *testing.T) {
	m := ssoOn(t)
	for _, tc := range []struct {
		err    error
		status int
	}{
		{store.ErrOIDCProviderInvalid, 422}, {store.ErrOIDCProviderNotFound, 404}, {store.ErrOIDCProviderOverrideNotFound, 404}, {store.ErrOIDCProviderBaseChanged, 409}, {store.ErrOIDCProviderDisabled, 404}, {store.ErrConflict, 409}, {store.ErrTeamForbidden, 403}, {store.ErrEntitlementLicense, 403}, {store.ErrOIDCProviderAuthority, 503}, {errors.New("private failure"), 503},
	} {
		w := httptest.NewRecorder()
		m.oidcProviderFailure(w, httptest.NewRequest("GET", "/", nil), tc.err)
		if w.Code != tc.status {
			t.Fatalf("%v: %d", tc.err, w.Code)
		}
	}
}
