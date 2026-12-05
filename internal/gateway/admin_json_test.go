package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminJSONProfileLimitAndAmbiguityAreIndependentFromPrompts(t *testing.T) {
	type policy struct {
		Values map[string][]string `json:"values"`
	}
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"valid", `{"values":{"env":["prod"]}}`, 200},
		{"escaped duplicate", `{"values":{},"\u0076alues":{}}`, 400},
		{"nested duplicate", `{"values":{"env":[],"\u0065nv":[]}}`, 400},
		{"extra object", `{"values":{}} {"values":{}}`, 400},
		{"unknown field", `{"values":{},"private":"must-not-echo"}`, 400},
		{"not object", `[]`, 400},
		{"invalid utf8", "{\"values\":{\"env\":[\"" + string([]byte{0xff}) + "\"]}}", 400},
		{"profile limit", `{"values":{"env":["` + strings.Repeat("x", 33<<10) + `"]}}`, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest("PUT", "/synthetic", strings.NewReader(tc.body))
			response := httptest.NewRecorder()
			var input policy
			ok := decodeAdminJSON(response, request, &input, 32<<10)
			if ok != (tc.status == 200) || response.Code != tc.status {
				t.Fatalf("accepted=%v status=%d", ok, response.Code)
			}
			if strings.Contains(response.Body.String(), "must-not-echo") {
				t.Fatal("decoder echoed rejected content")
			}
		})
	}
}
