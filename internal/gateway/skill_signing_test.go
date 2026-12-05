package gateway

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// With skill_signing on, publication and bundle delivery need a
// signature verified by a boot trusted key; removing the key revokes what it
// signed; a tampered stored revision is never served; the bundle carries an
// ETag for synchronization.
func TestSkillSigningPublicationDeliveryAndTamperPostgres(t *testing.T) {
	db, dsn := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.SetStore(db, 0)
	ctx := context.Background()
	if e := db.EnsureDeclaredTeams(ctx, s.base.Keys); e != nil {
		t.Fatal(e)
	}
	pub, key, _ := ed25519.GenerateKey(nil)
	_, otherKey, _ := ed25519.GenerateKey(nil)
	c := s.config.Load()
	c.Features["skill_registry"], c.Features["skill_management"], c.Features["skill_signing"] = true, true, true
	c.SkillSigning = config.SkillSigningConfig{TrustedKeys: []config.SkillTrustedKey{{ID: "publisher-1", PublicKey: base64.StdEncoding.EncodeToString(pub)}}}
	csrf := strings.Split(cookie, ".")[1]
	p := gatewaySkillFixture()
	save := func(skill config.SkillDefinition, version int64) *httptest.ResponseRecorder {
		payload, _ := json.Marshal(map[string]any{"version": version, "base_fingerprint": "", "skill": skill})
		return adminProviderRequest(s, "PUT", "/api/v1/admin/skills/"+skill.ID, cookie, csrf, string(payload))
	}
	publish := func(version int64, revision int) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"version": version, "base_fingerprint": "", "revision": revision})
		return adminProviderRequest(s, "POST", "/api/v1/admin/skills/"+p.ID+"/publish", cookie, csrf, string(body))
	}
	if got := save(p, 0); got.Code != 200 {
		t.Fatal("unsigned draft", got.Code, got.Body.String())
	}
	if got := publish(1, 1); got.Code != 409 || !strings.Contains(got.Body.String(), "signature_required") {
		t.Fatal("unsigned publish", got.Code, got.Body.String())
	}
	if got := save(config.SignSkill(p, "publisher-1", otherKey), 1); got.Code != 422 || !strings.Contains(got.Body.String(), "invalid_skill_signature") {
		t.Fatal("wrong key", got.Code, got.Body.String())
	}
	if got := save(config.SignSkill(p, "unknown", key), 1); got.Code != 422 {
		t.Fatal("untrusted key id", got.Code, got.Body.String())
	}
	signed := config.SignSkill(p, "publisher-1", key)
	if got := save(signed, 1); got.Code != 200 {
		t.Fatal("signed draft", got.Code, got.Body.String())
	}
	if got := publish(2, 2); got.Code != 200 {
		t.Fatal("signed publish", got.Code, got.Body.String())
	}
	detail := adminGet(s, "/api/v1/admin/skills/"+p.ID, cookie)
	if detail.Code != 200 || !strings.Contains(detail.Body.String(), `"signature_status":"verified"`) || !strings.Contains(detail.Body.String(), `"signature_key_id":"publisher-1"`) || !strings.Contains(detail.Body.String(), `"signing_required":true`) {
		t.Fatal("detail signature", detail.Code, detail.Body.String())
	}
	bundle := adminGet(s, "/api/v1/admin/skills/"+p.ID+"/bundle", cookie)
	etag := bundle.Header().Get("ETag")
	if bundle.Code != 200 || len(etag) != 66 {
		t.Fatal("bundle", bundle.Code, etag)
	}
	r := httptest.NewRequest("GET", "/api/v1/admin/skills/"+p.ID+"/bundle", nil)
	r.Header.Set("Cookie", cookie)
	r.Header.Set("If-None-Match", etag)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 304 || w.Body.Len() != 0 {
		t.Fatal("conditional bundle", w.Code, w.Body.String())
	}
	// Revocation: the key leaves the trusted list.
	c.SkillSigning = config.SkillSigningConfig{TrustedKeys: []config.SkillTrustedKey{{ID: "publisher-2", PublicKey: base64.StdEncoding.EncodeToString(otherKey.Public().(ed25519.PublicKey))}}}
	if got := adminGet(s, "/api/v1/admin/skills/"+p.ID+"/bundle", cookie); got.Code != 409 || !strings.Contains(got.Body.String(), "signature_required") {
		t.Fatal("revoked key still delivered", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/v1/admin/skills/"+p.ID, cookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"signature_status":"untrusted_key"`) {
		t.Fatal("revoked detail", got.Code, got.Body.String())
	}
	c.Features["skill_signing"] = false
	if got := adminGet(s, "/api/v1/admin/skills/"+p.ID+"/bundle", cookie); got.Code != 200 {
		t.Fatal("flag off delivery", got.Code)
	}
	// Tamper: change a stored file without its hashes.
	conn, e := pgx.Connect(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close(ctx)
	if _, e := conn.Exec(ctx, `UPDATE gateway_skill_revisions SET body=jsonb_set(body::jsonb,'{files,0,content}','"TAMPERED"'::jsonb)::text WHERE skill_id=$1 AND revision=2`, p.ID); e != nil {
		t.Fatal(e)
	}
	if got := adminGet(s, "/api/v1/admin/skills/"+p.ID+"/bundle", cookie); got.Code != 409 || !strings.Contains(got.Body.String(), "skill_integrity_failed") || strings.Contains(got.Body.String(), "TAMPERED") {
		t.Fatal("tampered bundle", got.Code, got.Body.String())
	}
}
