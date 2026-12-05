package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestProviderPoolInputRejectsAmbiguityAndOversize(t *testing.T) {
	valid := `{"version":0,"provider":{"id":"p","protocol":"openai","base_url":"https://example.invalid","credentials":[{"id":"a","weight":1,"cooldown":"0s","disabled":false}],"primary_credential_id":"a","credential_cooldown_statuses":[]},"credential_secrets":{"a":"synthetic"}}`
	for _, body := range []string{strings.Replace(valid, `"weight":1`, `"weight":null`, 1), strings.Replace(valid, `"weight":1`, `"Weight":1`, 1), strings.Replace(valid, `"weight":1`, `"weight":1,"weight":2`, 1), strings.Replace(valid, `"credentials":[{`, `"credentials":null,"other":[{`, 1), strings.Replace(valid, `"credential_secrets":{"a":"synthetic"}`, `"credential_secrets":{"a":null}`, 1), strings.Replace(valid, `"id":"a","weight"`, `"id":"a","api_key_env":"LOCAL_REF","weight"`, 1), strings.Replace(valid, `"version":0`, `"version":null`, 1), strings.Repeat(" ", 64<<10) + valid} {
		w := httptest.NewRecorder()
		if _, ok := decodeProviderWriteInput(w, httptest.NewRequest("PUT", "/", strings.NewReader(body))); ok {
			t.Fatal("accepted ambiguous input")
		}
	}
	legacy := `{"version":0,"provider":{"id":"p","protocol":"openai","base_url":"https://example.invalid","auth":null},"secret":"synthetic"}`
	if _, ok := decodeProviderWriteInput(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", strings.NewReader(legacy))); !ok {
		t.Fatal("legacy auth:null refused")
	}
	w := httptest.NewRecorder()
	v, ok := decodeProviderWriteInput(w, httptest.NewRequest("PUT", "/", strings.NewReader(valid)))
	if !ok || v.Provider.Statuses == nil || len(*v.Provider.Statuses) != 0 || v.CredentialSecrets["a"] != "synthetic" {
		t.Fatal("valid", w.Code)
	}
}
func TestProviderPoolCloneAndSafeProjection(t *testing.T) {
	c := &config.Config{Providers: []config.Provider{{ID: "p", Protocol: "openai", Credentials: []config.ProviderCredential{{ID: "a", APIKey: "private-synthetic", Source: "console"}}, PrimaryCredentialID: "a", Source: "console"}}}
	clone, e := cloneConfig(c)
	if e != nil || clone.Providers[0].Credentials[0].APIKey != "private-synthetic" {
		t.Fatal("private clone", e)
	}
	clone.Providers[0].Credentials[0].APIKey = "changed"
	if c.Providers[0].Credentials[0].APIKey != "private-synthetic" {
		t.Fatal("alias")
	}
	view := map[string]any{}
	addProviderPoolView(view, c.Providers[0], "console")
	if view["credential_configured"] != true {
		t.Fatal("configured")
	}
	entries := view["credentials"].([]map[string]any)
	if entries[0]["weight_source"] != "default" || entries[0]["credential_source"] != "console" {
		t.Fatal("source")
	}
}
