package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"net/http/httptest"
	"testing"
)

func TestPromptDelegationCapabilitiesRetainedLicenseCeiling(t *testing.T) {
	s, _ := adminFixture(t)
	c := *s.config.Load()
	c.Features = map[string]bool{"prompt_delegation_management": true}
	s.config.Store(&c)
	for _, tc := range []struct {
		name                  string
		features              map[string][]string
		write, publish, adopt bool
	}{
		{"free", map[string][]string{}, true, true, true},
		{"retained broad legacy classification", map[string][]string{"prompt_management": {"prompts:manage"}}, false, false, false},
		{"retained classification alongside new free flags", map[string][]string{"prompt_management": {"prompts:manage"}, "prompt_scoped_publish": {"prompts:manage"}}, false, false, false},
		{"child-only classification preserves free author edit", map[string][]string{"prompt_scoped_publish": {"prompts:manage"}}, true, false, true},
		{"parent classification", map[string][]string{"prompt_scoped_write": {"prompts:manage"}}, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := config.EnterpriseCatalog{Version: 1, Features: tc.features}
			if err := validateEnterpriseCatalog(catalog); err != nil {
				t.Fatal("invalid synthetic classification", err)
			}
			got := promptDelegationCapabilitiesFor(&c, catalog, false, false)
			if got["write"] != tc.write || got["publish"] != tc.publish || got["adopt"] != tc.adopt {
				t.Fatalf("capabilities %+v", got)
			}
			r := httptest.NewRequest("PUT", "/api/admin/prompt-delegations", nil)
			r.Pattern = "PUT /api/admin/prompt-delegations"
			recorder := httptest.NewRecorder()
			coarseAllowed := s.requireLicenseCatalogWrite(recorder, r, catalog)
			wantCoarse := !promptFieldScopedCatalog(catalog, r.Pattern).Protects(controlRoutePermissions[r.Pattern])
			if coarseAllowed != wantCoarse || (!coarseAllowed && recorder.Code != 403) {
				t.Fatalf("actual endpoint gate differs: %v %d", coarseAllowed, recorder.Code)
			}
			licensed := promptDelegationCapabilitiesFor(&c, catalog, true, true)
			if !licensed["write"] || !licensed["publish"] || !licensed["adopt"] {
				t.Fatalf("licensed capabilities %+v", licensed)
			}
		})
	}
	child := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{"prompt_scoped_publish": {"prompts:manage"}}}
	got := promptDelegationCapabilitiesFor(&c, child, false, true)
	if !got["write"] || got["publish"] || got["adopt"] {
		t.Fatalf("publication-changing adoption %+v", got)
	}
	c.Features["prompt_delegation_management"] = false
	if promptDelegationCapabilitiesFor(&c, child, true, false)["write"] {
		t.Fatal("management flag granted while disabled")
	}
}
