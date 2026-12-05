package keyrotation

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

func TestKeyPolicyManagementManualRotationPendingHTTPConflict(t *testing.T) {
	m := &module{h: gatewaytest.BareHost(gateway.New).(eehooks.KeyRotationHost)}
	r := httptest.NewRequest("POST", "/api/v1/admin/keys/vk_sample/rotate", nil)
	w := httptest.NewRecorder()
	if !m.rotationProblem(w, r, store.ErrKeySchedulePending) || w.Code != 409 {
		t.Fatalf("pending rotation mapped to %d", w.Code)
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Code != "schedule_pending" {
		t.Fatal("wrong pending HTTP error")
	}
}

func TestKeyPolicyManagementManualRotationInvalidOwnerHTTPDenial(t *testing.T) {
	m := &module{h: gatewaytest.BareHost(gateway.New).(eehooks.KeyRotationHost)}
	r := httptest.NewRequest("POST", "/api/v1/admin/keys/vk_sample/rotate", nil)
	w := httptest.NewRecorder()
	if !m.rotationProblem(w, r, store.ErrOwnerInvalid) || w.Code != 400 {
		t.Fatalf("invalid owner mapped to %d", w.Code)
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Code != "invalid_owner" {
		t.Fatal("wrong owner HTTP error")
	}
}
