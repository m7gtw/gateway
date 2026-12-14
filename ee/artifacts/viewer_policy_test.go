package artifacts

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// A message page admits its own style by hash and no other inline style.
func TestViewerMessagePolicyAdmitsOnlyItsOwnStyle(t *testing.T) {
	w := httptest.NewRecorder()
	message(w, 404, "Page not found", "<p>x</p>")
	policy := w.Header().Get("Content-Security-Policy")
	if strings.Contains(policy, "unsafe-inline") {
		t.Fatalf("message policy admits any inline style: %s", policy)
	}
	if !strings.Contains(policy, "'"+styleHash(viewerStyle)+"'") || !strings.Contains(w.Body.String(), "<style>"+viewerStyle+"</style>") {
		t.Fatalf("message page style and its hash differ: %s", policy)
	}
}
