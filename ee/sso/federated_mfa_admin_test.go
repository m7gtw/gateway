package sso

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

func TestFederatedMFAAdminStrictInput(t *testing.T) {
	base := `{"version":0,"expected_base_fingerprint":"` + strings.Repeat("a", 64) + `"`
	policy := `{"provider_id":"work","oidc":{"context_claim":"acr","allowed_acr":[],"required_amr":["otp"],"max_auth_age_seconds":null}}`
	good := base + `,"federated_mfa":[` + policy + `]}`
	decode := func(raw string, replace bool) bool {
		_, ok := ssoOf(nil).decodeFederatedMFAInput(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", strings.NewReader(raw)), replace)
		return ok
	}
	for _, raw := range []string{good, base + `,"federated_mfa":[]}`, strings.Replace(good, `"max_auth_age_seconds":null`, `"max_auth_age_seconds":0`, 1)} {
		if !decode(raw, true) {
			t.Fatal("valid canonical MFA policy rejected")
		}
	}
	if !decode(base+`}`, false) {
		t.Fatal("canonical revert/adopt rejected")
	}
	for _, raw := range []string{good + ` {}`, strings.Replace(good, `"version":0`, `"Version":0`, 1), strings.Replace(good, `"version":0`, `"version":0,"version":1`, 1), strings.Replace(good, `"federated_mfa":[`+policy+`]`, `"federated_mfa":null`, 1), strings.Replace(good, `"context_claim":"acr"`, `"context_claim":null`, 1), strings.Replace(good, `"context_claim":"acr"`, `"context_claim":""`, 1), strings.Replace(good, `"context_claim":"acr",`, "", 1), strings.Replace(good, `"allowed_acr":[]`, `"allowed_acr":null`, 1), strings.Replace(good, `"required_amr":["otp"]`, `"required_amr":[]`, 1), strings.Replace(good, `"required_amr":["otp"]`, `"required_amr":["otp","otp"]`, 1), strings.Replace(good, `"required_amr":["otp"]`, `"required_amr":["otp hwk"]`, 1), strings.Replace(good, `"max_auth_age_seconds":null`, `"max_auth_age_seconds":false`, 1), strings.Replace(good, `"provider_id":"work"`, `"provider_id":"work","saml":null`, 1), strings.Replace(good, `"oidc":{`, `"OIDC":{`, 1), strings.Replace(good, `"max_auth_age_seconds":null`, `"max_auth_age_seconds":86401`, 1)} {
		if decode(raw, true) {
			t.Fatal("invalid/ambiguous MFA profile accepted")
		}
	}
	if decode(good, false) {
		t.Fatal("replacement accepted as revert")
	}
}

// An empty list clears the policies and stays an explicit array on the wire.
// (The routes' own refusals without storage or a CSRF proof are tested where
// the server is: internal/gateway, TestFederatedMFAAdminRoutesNoStorageOrCSRFBypass.)
func TestFederatedMFAAdminEmptyClearKeepsArrayShape(t *testing.T) {
	p, ok := ssoOf(nil).decodeFederatedMFAInput(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", strings.NewReader(`{"version":0,"expected_base_fingerprint":"`+strings.Repeat("a", 64)+`","federated_mfa":[]}`)), true)
	if !ok {
		t.Fatal("empty clear")
	}
	wire, _ := json.Marshal(p.Policies)
	if string(wire) != "[]" {
		t.Fatal("empty list lost its explicit array shape")
	}
}

// A failure of the policy store answers its finite status and never
// reflects the cause.
func TestFederatedMFAAdminFiniteFailures(t *testing.T) {
	m := ssoOn(t)
	for _, tc := range []struct {
		err    error
		status int
	}{{store.ErrConflict, 409}, {store.ErrFederatedMFAInvalid, 422}, {store.ErrFederatedMFABaseChanged, 409}, {store.ErrFederatedMFAOverrideNotFound, 404}, {store.ErrTeamForbidden, 403}, {store.ErrEntitlementLicense, 403}, {store.ErrFederatedMFAAuthority, 503}, {errors.New("private-secret"), 503}} {
		w := httptest.NewRecorder()
		m.federatedMFAFailure(w, httptest.NewRequest("GET", "/", nil), tc.err)
		if w.Code != tc.status {
			t.Fatalf("finite failure status=%d want%d", w.Code, tc.status)
		}
		if strings.Contains(w.Body.String(), "private-secret") {
			t.Fatal("private failure reflected")
		}
	}
}
