package gateway

import (
	"strings"
	"testing"
)

func TestModelRetrieveFollowsListingVisibility(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	if got := call(s, "GET", "/v1/models/public", testToken, ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"id":"public"`) || !strings.Contains(got.Body.String(), `"owned_by":"m7gtw"`) {
		t.Fatalf("allowed alias: %d %s", got.Code, got.Body.String())
	}
	// Listing and retrieve agree on the object shape typed SDKs expect.
	if got := call(s, "GET", "/v1/models", testToken, ""); !strings.Contains(got.Body.String(), `"created":0`) {
		t.Fatalf("listing shape: %s", got.Body.String())
	}
	for path, want := range map[string]int{
		"/v1/models/unknown": 404,
		"/v1/models/a/b/c":   404,
		"/v1/models/public":  401, // no token
	} {
		token := testToken
		if want == 401 {
			token = ""
		}
		if got := call(s, "GET", path, token, ""); got.Code != want {
			t.Fatalf("%s: %d, want %d", path, got.Code, want)
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Disabled = true })
	if got := call(s, "GET", "/v1/models/public", testToken, ""); got.Code != 404 {
		t.Fatalf("disabled alias: %d", got.Code)
	}
}
