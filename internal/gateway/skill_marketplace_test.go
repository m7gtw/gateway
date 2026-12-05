package gateway

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

type testMarketplace struct {
	Name    string            `json:"name"`
	Owner   map[string]string `json:"owner"`
	Plugins []struct {
		Name        string `json:"name"`
		Version     string `json:"version"`
		Description string `json:"description"`
		Source      struct {
			Source string `json:"source"`
			URL    string `json:"url"`
			SHA256 string `json:"sha256"`
		} `json:"source"`
	} `json:"plugins"`
}

// The feed lists only the published skills granted to the calling
// key's team, with archives whose SHA-256 the client verifies; it is never
// anonymous and a stale archive URL is refused.
func TestSkillMarketplaceFeedPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.SetStore(db, 0)
	ctx := context.Background()
	c := s.config.Load()
	tokenFor := func(token string) string { sum := sha256.Sum256([]byte(token)); return hex.EncodeToString(sum[:]) }
	c.Keys[0].Scopes = append(c.Keys[0].Scopes, "skills:install")
	c.Keys = append(c.Keys,
		config.Key{ID: "other-team", Principal: "other", Kind: "service_account", Team: "other", SHA256: tokenFor("other-team-token-0001"), AllowedModels: []string{"public"}, Scopes: []string{"skills:install"}},
		config.Key{ID: "no-scope", Principal: "plain", Kind: "service_account", Team: "platform", SHA256: tokenFor("plain-scope-token-0001"), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}},
		config.Key{ID: "no-team", Principal: "loose", Kind: "service_account", SHA256: tokenFor("no-team-token-000001"), AllowedModels: []string{"public"}, Scopes: []string{"skills:install"}},
	)
	if e := db.EnsureDeclaredTeams(ctx, c.Keys); e != nil {
		t.Fatal(e)
	}
	c.Features["skill_registry"], c.Features["skill_management"] = true, true
	c.SkillMarketplace = config.SkillMarketplaceConfig{PublicBaseURL: "https://gateway.example.test/"}
	csrf := strings.Split(cookie, ".")[1]
	p := gatewaySkillFixture()
	p.ID = "review-skill"
	p.Files = append(p.Files, config.SkillFile{Path: "references/a.md", Content: "A"})
	draft := p
	draft.ID = "draft-only"
	odd := p
	odd.ID = "Odd_Name"
	for _, skill := range []config.SkillDefinition{p, draft, odd} {
		payload, _ := json.Marshal(map[string]any{"version": 0, "base_fingerprint": "", "skill": skill})
		if got := adminProviderRequest(s, "PUT", "/api/v1/admin/skills/"+skill.ID, cookie, csrf, string(payload)); got.Code != 200 {
			t.Fatal("save", skill.ID, got.Code, got.Body.String())
		}
	}
	for _, id := range []string{p.ID, odd.ID} {
		if got := adminProviderRequest(s, "POST", "/api/v1/admin/skills/"+id+"/publish", cookie, csrf, `{"version":1,"base_fingerprint":"","revision":1}`); got.Code != 200 {
			t.Fatal("publish", id, got.Code, got.Body.String())
		}
	}
	get := func(path, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	const feed = "/v1/skill-marketplace/marketplace.json"
	if got := get(feed, testToken); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	c.Features["skill_marketplace"] = true
	if got := get(feed, ""); got.Code != 401 {
		t.Fatal("anonymous feed", got.Code, got.Body.String())
	}
	if got := get(feed, "plain-scope-token-0001"); got.Code != 403 {
		t.Fatal("missing scope", got.Code)
	}
	if got := get(feed, "no-team-token-000001"); got.Code != 403 || !strings.Contains(got.Body.String(), "team_required") {
		t.Fatal("teamless key", got.Code, got.Body.String())
	}
	if got := get(feed+"?key=x", testToken); got.Code != 400 {
		t.Fatal("query accepted", got.Code)
	}
	got := get(feed, testToken)
	var m testMarketplace
	if got.Code != 200 || got.Header().Get("Cache-Control") != "private, no-store" || json.Unmarshal(got.Body.Bytes(), &m) != nil {
		t.Fatal("feed", got.Code, got.Body.String())
	}
	if m.Name != "m7gtw" || m.Owner["name"] == "" || len(m.Plugins) != 1 || m.Plugins[0].Name != p.ID || m.Plugins[0].Source.Source != "archive" || !strings.HasPrefix(m.Plugins[0].Version, "1.0.0+") || m.Plugins[0].Description != p.Description {
		t.Fatalf("feed content %+v", m)
	}
	entry := m.Plugins[0]
	if entry.Source.URL != "https://gateway.example.test/v1/skill-marketplace/plugins/review-skill/"+entry.Source.SHA256+".zip" {
		t.Fatal("archive URL", entry.Source.URL)
	}
	if strings.Contains(got.Body.String(), "PRIVATE SKILL BODY") || strings.Contains(got.Body.String(), "platform") {
		t.Fatal("feed leaks content or grants", got.Body.String())
	}
	archivePath := strings.TrimPrefix(entry.Source.URL, "https://gateway.example.test")
	zipped := get(archivePath, testToken)
	sum := sha256.Sum256(zipped.Body.Bytes())
	if zipped.Code != 200 || zipped.Header().Get("Content-Type") != "application/zip" || hex.EncodeToString(sum[:]) != entry.Source.SHA256 {
		t.Fatal("archive", zipped.Code, zipped.Header())
	}
	again := get(archivePath, testToken)
	if !bytes.Equal(again.Body.Bytes(), zipped.Body.Bytes()) {
		t.Fatal("archive bytes are not deterministic")
	}
	reader, err := zip.NewReader(bytes.NewReader(zipped.Body.Bytes()), int64(zipped.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, f := range reader.File {
		names = append(names, f.Name)
		if f.Name == "skills/review-skill/SKILL.md" {
			rc, _ := f.Open()
			body, _ := io.ReadAll(rc)
			rc.Close()
			if string(body) != p.Files[0].Content {
				t.Fatal("file not byte-identical")
			}
		}
	}
	if strings.Join(names, ",") != ".claude-plugin/plugin.json,skills/review-skill/SKILL.md,skills/review-skill/references/a.md" {
		t.Fatal("archive layout", names)
	}
	// Another team is not granted: empty catalog and no archive.
	if got := get(feed, "other-team-token-0001"); got.Code != 200 || !strings.Contains(got.Body.String(), `"plugins":[]`) {
		t.Fatal("ungranted team", got.Code, got.Body.String())
	}
	if got := get(archivePath, "other-team-token-0001"); got.Code != 404 {
		t.Fatal("ungranted archive", got.Code)
	}
	for _, bad := range []string{"/v1/skill-marketplace/plugins/review-skill/" + strings.Repeat("0", 64) + ".zip", "/v1/skill-marketplace/plugins/review-skill/" + entry.Source.SHA256, "/v1/skill-marketplace/plugins/Odd_Name/" + entry.Source.SHA256 + ".zip"} {
		if got := get(bad, testToken); got.Code != 404 {
			t.Fatal("bad archive path", bad, got.Code)
		}
	}
	// A new publication makes the old archive URL stale.
	changed := p
	changed.Files = []config.SkillFile{{Path: "SKILL.md", Content: "new body"}}
	payload, _ := json.Marshal(map[string]any{"version": 2, "base_fingerprint": "", "skill": changed})
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/skills/"+p.ID, cookie, csrf, string(payload)); got.Code != 200 {
		t.Fatal("resave", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/skills/"+p.ID+"/publish", cookie, csrf, `{"version":3,"base_fingerprint":"","revision":2}`); got.Code != 200 {
		t.Fatal("republish", got.Code, got.Body.String())
	}
	if got := get(archivePath, testToken); got.Code != 404 {
		t.Fatal("stale archive served", got.Code)
	}
	if got := get(feed, testToken); !strings.Contains(got.Body.String(), `"version":"2.0.0+`) {
		t.Fatal("feed not updated", got.Body.String())
	}
	// Under skill_signing only verified revisions are listed.
	pub, key, _ := ed25519.GenerateKey(nil)
	c.SkillSigning = config.SkillSigningConfig{TrustedKeys: []config.SkillTrustedKey{{ID: "pub", PublicKey: base64.StdEncoding.EncodeToString(pub)}}}
	c.Features["skill_signing"] = true
	if got := get(feed, testToken); !strings.Contains(got.Body.String(), `"plugins":[]`) {
		t.Fatal("unsigned listed under signing", got.Body.String())
	}
	signed := config.SignSkill(changed, "pub", key)
	payload, _ = json.Marshal(map[string]any{"version": 4, "base_fingerprint": "", "skill": signed})
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/skills/"+p.ID, cookie, csrf, string(payload)); got.Code != 200 {
		t.Fatal("signed save", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/skills/"+p.ID+"/publish", cookie, csrf, `{"version":5,"base_fingerprint":"","revision":3}`); got.Code != 200 {
		t.Fatal("signed publish", got.Code, got.Body.String())
	}
	if got := get(feed, testToken); !strings.Contains(got.Body.String(), `"version":"3.0.0+`) {
		t.Fatal("signed skill missing", got.Body.String())
	}
	settings := adminGet(s, "/api/v1/admin/skill-marketplace", cookie)
	if settings.Code != 200 || !strings.Contains(settings.Body.String(), `"marketplace_url":"https://gateway.example.test/v1/skill-marketplace/marketplace.json"`) || strings.Contains(settings.Body.String(), "review-skill") {
		t.Fatal("settings", settings.Code, settings.Body.String())
	}
}
