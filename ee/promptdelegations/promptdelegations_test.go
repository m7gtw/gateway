package promptdelegations

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// failHost answers a storage failure with its problem body: the stateless
// host has no server to log the cause to.
type failHost struct{ eehooks.PromptDelegationHost }

func (h failHost) Fail(w http.ResponseWriter, _ *http.Request, status int, code, message string, _ error) {
	h.Problem(w, status, code, message)
}

func testModule() *module {
	return &module{h: failHost{gatewaytest.BareHost(gateway.New).(eehooks.PromptDelegationHost)}}
}

func TestPromptDelegationManagementStrictEnvelope(t *testing.T) {
	raw := `{"version":0,"expected_base_fingerprint":"` + strings.Repeat("a", 64) + `","prompt_delegations":[{"team":"platform","actions":["prompts:write","prompts:publish"]}]}`
	decode := func(v string, replace bool) bool {
		w := httptest.NewRecorder()
		_, ok := testModule().decodePromptDelegationInput(w, httptest.NewRequest("PUT", "/", strings.NewReader(v)), replace)
		return ok
	}
	if !decode(raw, true) {
		t.Fatal("valid complete typed policy rejected")
	}
	for _, v := range []string{strings.Replace(raw, `"version":0`, `"version":null`, 1), strings.Replace(raw, `"version":0`, `"version":0,"version":1`, 1), strings.Replace(raw, `"team":"platform"`, `"Team":"platform"`, 1), strings.Replace(raw, `"actions":["prompts:write","prompts:publish"]`, `"actions":null`, 1), strings.Replace(raw, `"prompts:write"`, `"prompts:manage"`, 1), strings.Replace(raw, `"prompts:write","prompts:publish"`, `"prompts:write","prompts:write"`, 1), strings.Replace(raw, `"platform"`, `"Platform"`, 1), strings.Replace(raw, `"prompt_delegations"`, `"Prompt_delegations"`, 1)} {
		if decode(v, true) {
			t.Fatalf("invalid input accepted: %s", v)
		}
	}
	clear := `{"version":0,"expected_base_fingerprint":"` + strings.Repeat("a", 64) + `","prompt_delegations":[]}`
	if !decode(clear, true) {
		t.Fatal("explicit no-rights policy rejected")
	}
	if decode(clear, false) {
		t.Fatal("replacement accepted as revert")
	}
}
func TestPromptDelegationManagementFiniteErrors(t *testing.T) {
	m := testModule()
	for _, tc := range []struct {
		e      error
		status int
		code   string
	}{{store.ErrPromptDelegationInvalid, 422, "invalid_prompt_delegation"}, {store.ErrPromptDelegationBaseChanged, 409, "base_changed"}, {store.ErrPromptDelegationDenied, 403, "role_forbidden"}, {store.ErrPromptDelegationManagementDisabled, 404, "feature_disabled"}, {store.ErrConflict, 409, "version_conflict"}, {store.ErrEntitlementLicense, 403, "license_read_only"}} {
		w := httptest.NewRecorder()
		m.promptDelegationFailure(w, httptest.NewRequest("PUT", "/", nil), tc.e)
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) {
			t.Fatalf("%v=>%d %v", tc.e, w.Code, body)
		}
	}
}

func TestPromptDelegationFailureKeepsInputAbsenceAndStorageDistinct(t *testing.T) {
	m := testModule()
	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{"invalid owner input", store.ErrPromptDelegationInvalid, 422},
		{"missing override", store.ErrIdentityNotFound, 404},
		{"stale policy", store.ErrConflict, 409},
		{"storage failure", errors.New("controlled repository failure"), 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			m.promptDelegationFailure(w, httptest.NewRequest("DELETE", "/api/v1/admin/prompt-delegations", nil), tc.err)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d", w.Code, tc.status)
			}
		})
	}
}
