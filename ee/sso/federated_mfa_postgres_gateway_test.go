package sso

import (
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestFederatedMFASAMLStaleFlowReleasesCapacityPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	flowCookie, relay, request := f.Start(t)
	flow, e := openSAMLFlow(gatewaytest.Running(f.Server), flowCookie.Value)
	if e != nil {
		t.Fatal(e)
	}
	stale := int64(999)
	flow.MFAEpoch = &stale
	value, e := sealSAMLFlow(gatewaytest.Running(f.Server), flow)
	if e != nil {
		t.Fatal(e)
	}
	copy := *flowCookie
	copy.Value = value
	response := f.SignedFor(t, request, "persistent-subject")
	limit := gatewaytest.Running(f.Server).Admin.SAML.Effective().MaxConcurrentCallbacks
	for i := 0; i < limit+2; i++ {
		w := f.Callback(t, &copy, relay, response)
		if w.Code != 401 {
			t.Fatalf("stale MFA flow got %d", w.Code)
		}
		moduleOf(f.Server).st().samlAdmissionMu.Lock()
		held := moduleOf(f.Server).st().samlCallbacksInFlight
		moduleOf(f.Server).st().samlAdmissionMu.Unlock()
		if held != 0 {
			t.Fatal("MFA refusal retained signature slot")
		}
	}
	fresh, relay, request := f.Start(t)
	w := f.Callback(t, fresh, relay, f.SignedFor(t, request, "persistent-subject"))
	if w.Code != 303 {
		t.Fatalf("valid callback lost capacity: %d %s", w.Code, w.Body.String())
	}
	cookie := gatewaytest.SAMLSessionCookie(t, w)
	if !strings.Contains(cookie.Value, ".mfav1:saml:0:") {
		t.Fatal("new federation session did not use epoch-zero wrapper")
	}
}
