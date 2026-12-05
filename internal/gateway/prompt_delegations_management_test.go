package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
	"net/http/httptest"
	"testing"
)

func TestPromptDelegationManagementDefaultReadDoesNotAddAuthorityQuery(t *testing.T) {
	s, _ := adminFixture(t)
	r := httptest.NewRequest("GET", "/", nil)
	access, e := s.promptAccess(context.Background(), r)
	if e != nil || len(access.Teams) != 0 || len(access.Prompts) != 0 {
		t.Fatal("parent-off default attempted new authority query", e)
	}
}
func TestPromptDelegationManagementScopedFingerprintIsPrivateUntilOwnerProof(t *testing.T) {
	s, _ := adminFixture(t)
	p := config.PromptDefinition{ID: "foreign", Team: "other", Name: "Synthetic", SchemaProfile: "flat_strings_v1", Messages: []config.PromptMessage{{Role: "user", Content: "Synthetic"}}, Variables: map[string]config.PromptVariable{}}
	c := *s.config.Load()
	c.Prompts = []config.PromptDefinition{p}
	s.config.Store(&c)
	version := int64(0)
	reviewed := "unreviewed-foreign-fingerprint"
	request := httptest.NewRequest("PUT", "/api/v1/admin/prompts/foreign", nil)
	w := httptest.NewRecorder()
	base, ok := s.promptMutationBase(w, request, "foreign", "", promptMutationInput{Version: &version, ExpectedBaseFingerprint: &reviewed})
	actual, e := config.PromptFingerprint(p)
	if e != nil {
		t.Fatal(e)
	}
	if !ok || base.ExpectedFingerprint == nil || *base.ExpectedFingerprint != reviewed || base.Fingerprint != actual {
		t.Fatal("scope leaked early base diagnostics or replaced trusted hash", w.Code, w.Body.String())
	}
}
