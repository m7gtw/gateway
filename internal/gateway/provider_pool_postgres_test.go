package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/secretcrypto"
	"github.com/m7gtw/gateway/internal/store"
)

func TestProviderPoolPostgresCASRetentionRotationAndReencrypt(t *testing.T) {
	db, dsn := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, cookie := adminFixture(t)
	csrf := strings.Split(cookie, ".")[1]
	t.Setenv("CREDENTIALS_DATABASE_URL", dsn)
	t.Setenv("CREDENTIALS_OLD_KEY", strings.Repeat("11", 32))
	t.Setenv("CREDENTIALS_NEW_KEY", strings.Repeat("22", 32))
	t.Setenv("CREDENTIALS_DECLARED_KEY", "synthetic-declared")
	s.base.Storage.DatabaseURLEnv = "CREDENTIALS_DATABASE_URL"
	s.base.Storage.ProviderEncryptionKeyEnv = "CREDENTIALS_OLD_KEY"
	s.base.Features["provider_management"] = true
	s.base.Providers = append(s.base.Providers, config.Provider{ID: "declared-pool", Protocol: "openai", BaseURL: "https://api.openai.com/v1", Credentials: []config.ProviderCredential{{ID: "declared", APIKeyEnv: "CREDENTIALS_DECLARED_KEY"}}, PrimaryCredentialID: "declared"})
	s.SetStore(db, 0)
	if e := s.RefreshControl(ctx); e != nil {
		t.Fatal(e)
	}
	conn, e := pgx.Connect(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close(ctx)
	p := map[string]any{"id": "pool", "protocol": "openai", "base_url": "https://api.openai.com/v1", "credentials": []map[string]any{{"id": "first", "weight": 2, "cooldown": "0s"}, {"id": "second", "weight": 1, "cooldown": "30s"}}, "primary_credential_id": "first", "credential_cooldown_statuses": []int{401, 429}, "credential_selection_max_body_bytes": 65536}
	write := func(provider map[string]any, secrets map[string]string, version int64) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]any{"version": version, "provider": provider, "credential_secrets": secrets})
		return adminProviderRequest(s, "PUT", "/api/v1/admin/providers/"+provider["id"].(string), cookie, csrf, string(raw))
	}
	if w := write(p, map[string]string{"first": "synthetic-first", "second": "synthetic-second"}, s.version.Load()); w.Code != 201 {
		t.Fatalf("create%d %s", w.Code, w.Body.String())
	}
	snapshot := func() (map[string][]byte, string) {
		t.Helper()
		rows, e := conn.Query(ctx, `SELECT credential_id,secret FROM gateway_provider_credentials WHERE provider_id='pool' ORDER BY credential_id`)
		if e != nil {
			t.Fatal(e)
		}
		out := map[string][]byte{}
		for rows.Next() {
			var id string
			var cipher []byte
			if e = rows.Scan(&id, &cipher); e != nil {
				t.Fatal(e)
			}
			out[id] = cipher
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			t.Fatal(e)
		}
		var body string
		if e = conn.QueryRow(ctx, `SELECT body::text FROM gateway_provider_overrides WHERE id='pool'`).Scan(&body); e != nil {
			t.Fatal(e)
		}
		return out, body
	}
	before, body := snapshot()
	if len(before) != 2 || strings.Contains(body, "synthetic-") {
		t.Fatal("ciphertext metadata")
	}
	for id, cipher := range before {
		if bytes.Contains(cipher, []byte("synthetic")) {
			t.Fatal("plaintext row")
		}
		plain, e := decryptProviderPoolSecret(s.base, "pool", id, cipher)
		if e != nil || !strings.HasPrefix(plain, "synthetic-") {
			t.Fatal("decrypt", e)
		}
		if _, e = decryptProviderPoolSecret(s.base, "foreign", id, cipher); e == nil {
			t.Fatal("cross-provider AAD")
		}
		if _, e = decryptProviderPoolSecret(s.base, "pool", "foreign", cipher); e == nil {
			t.Fatal("cross-ID AAD")
		}
	}
	metadata := map[string]any{"id": "pool", "protocol": "openai", "base_url": "https://api.openai.com/v1", "auth": nil, "headers": map[string]string{"OpenAI-Project": "project-test"}}
	if w := write(metadata, map[string]string{}, s.version.Load()); w.Code != 200 {
		t.Fatalf("metadata%d %s", w.Code, w.Body.String())
	}
	retained, _ := snapshot()
	if !bytes.Equal(before["first"], retained["first"]) || !bytes.Equal(before["second"], retained["second"]) {
		t.Fatal("omission lost pool")
	}
	// Blank values retain only their exact current identity, including full-list edits.
	if w := write(p, map[string]string{"first": "", "second": ""}, s.version.Load()); w.Code != 200 {
		t.Fatalf("blank%d %s", w.Code, w.Body.String())
	}
	version := s.version.Load()
	results := make(chan int, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { results <- write(p, map[string]string{}, version).Code })
	}
	wg.Wait()
	close(results)
	counts := map[int]int{}
	for status := range results {
		counts[status]++
	}
	if counts[200] != 1 || counts[409] != 1 {
		t.Fatal("CAS", counts)
	}
	changed := map[string]any{}
	for k, v := range p {
		changed[k] = v
	}
	changed["credentials"] = []map[string]any{{"id": "first"}, {"id": "replacement"}}
	if w := write(changed, map[string]string{}, s.version.Load()); w.Code != 422 {
		t.Fatal("newID reused old secret", w.Code)
	}
	// In-place credential replacement leaves the other identity's ciphertext intact.
	if w := write(p, map[string]string{"first": "synthetic-rotated"}, s.version.Load()); w.Code != 200 {
		t.Fatal("rotate", w.Code)
	}
	rotated, _ := snapshot()
	if bytes.Equal(rotated["first"], before["first"]) || !bytes.Equal(rotated["second"], before["second"]) {
		t.Fatal("rotation identity")
	}
	read := adminGet(s, "/api/v1/admin/config", cookie)
	if read.Code != 200 || strings.Contains(read.Body.String(), "synthetic-") || strings.Contains(read.Body.String(), "CREDENTIALS_DECLARED_KEY") || !strings.Contains(read.Body.String(), `"credential_pool_source":"console"`) {
		t.Fatal("safe projection", read.Code)
	}
	// Current IDs can inherit only their exact operator-declared reference.
	declared := map[string]any{"id": "declared-pool", "protocol": "openai", "base_url": "https://api.openai.com/v1", "credentials": []map[string]string{{"id": "declared"}}, "primary_credential_id": "declared"}
	if w := write(declared, map[string]string{}, s.version.Load()); w.Code != 200 {
		t.Fatalf("declared%d %s", w.Code, w.Body.String())
	}
	// Corrupt child association is refused before publishing a partial snapshot.
	if _, e = conn.Exec(ctx, `UPDATE gateway_provider_credentials SET secret=$1 WHERE provider_id='pool' AND credential_id='second'`, rotated["first"]); e != nil {
		t.Fatal(e)
	}
	state, e := db.ControlSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.buildControlCandidate(state); e == nil {
		t.Fatal("swapped child cipher accepted")
	}
	if _, e = conn.Exec(ctx, `UPDATE gateway_provider_credentials SET secret=$1 WHERE provider_id='pool' AND credential_id='second'`, rotated["second"]); e != nil {
		t.Fatal(e)
	}
	ring, e := secretcrypto.New(bytes.Repeat([]byte{0x22}, 32), bytes.Repeat([]byte{0x11}, 32), true)
	if e != nil {
		t.Fatal(e)
	}
	opt := store.ReencryptOptions{PageSize: 1, MaxCiphertextBytes: 128 << 20, RequestID: "credentials-maintenance"}
	checked, e := db.ReencryptProviderSecrets(ctx, opt, ring.Reencrypt)
	if e != nil || checked.NeedsReencryption != 2 || checked.Rewritten != 0 {
		t.Fatal("check", checked, e)
	}
	opt.Apply = true
	applied, e := db.ReencryptProviderSecrets(ctx, opt, ring.Reencrypt)
	if e != nil || applied.Rewritten != 2 {
		t.Fatal("apply", applied, e)
	}
	next, _ := snapshot()
	for id, cipher := range next {
		plain, e := ring.Open("provider-credential:v1:pool:"+id, cipher)
		if e != nil || !bytes.HasPrefix(plain, []byte("synthetic-")) {
			t.Fatal("maintenance row", e)
		}
	}
	// Rebuild under the new immutable keyring before further managed writes.
	s.base.Storage.ProviderEncryptionKeyEnv = "CREDENTIALS_NEW_KEY"
	s.base.Storage.ProviderEncryptionPreviousKeyEnv = "CREDENTIALS_OLD_KEY"
	s.base.Features["provider_key_rotation"] = true
	s.base.ProviderKeyring = nil
	if e = s.base.CaptureProviderKeyring(); e != nil {
		t.Fatal(e)
	}
	if e = s.RefreshControl(ctx); e != nil {
		t.Fatal(e)
	}
	// Explicit exit requires a fresh scalar and clears every child ciphertext.
	exit := map[string]any{"id": "pool", "protocol": "openai", "base_url": "https://api.openai.com/v1", "credentials": []any{}}
	if w := write(exit, map[string]string{}, s.version.Load()); w.Code != 422 {
		t.Fatal("pool exit resurrected scalar", w.Code)
	}
	raw, _ := json.Marshal(map[string]any{"version": s.version.Load(), "provider": exit, "secret": "synthetic-scalar"})
	if w := adminProviderRequest(s, "PUT", "/api/v1/admin/providers/pool", cookie, csrf, string(raw)); w.Code != 200 {
		t.Fatalf("scalar exit%d %s", w.Code, w.Body.String())
	}
	final, _ := snapshot()
	if len(final) != 0 {
		t.Fatal("orphan children")
	}
	// Nonstatic auth clears scalar; returning without fresh input stays refused.
	exit["auth"] = map[string]string{"type": "none"}
	if w := write(exit, map[string]string{}, s.version.Load()); w.Code != 200 {
		t.Fatal("none", w.Code)
	}
	delete(exit, "auth")
	if w := write(exit, map[string]string{}, s.version.Load()); w.Code != 422 {
		t.Fatal("revived inactive scalar", w.Code)
	}
	// Reversion of the declared pool removes override and keeps its startup source.
	raw, _ = json.Marshal(map[string]any{"version": s.version.Load()})
	w := adminProviderRequest(s, "DELETE", "/api/v1/admin/providers/declared-pool", cookie, csrf, string(raw))
	if w.Code != 204 {
		t.Fatal("revert", w.Code)
	}
	current := s.config.Load()
	for _, v := range current.Providers {
		if v.ID == "declared-pool" && (v.Source != "" || v.Credentials[0].APIKeyEnv != "CREDENTIALS_DECLARED_KEY") {
			t.Fatal("YAML revert")
		}
	}
}

func TestProviderPoolStaleReplicaOmittedMetadataPostgres(t *testing.T) {
	db, dsn := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	first, cookie := adminFixture(t)
	second, secondCookie := adminFixture(t)
	t.Setenv("CREDENTIALS_STALE_DATABASE", dsn)
	t.Setenv("CREDENTIALS_STALE_ENCRYPTION", strings.Repeat("33", 32))
	for _, s := range []*Server{first, second} {
		s.base.Storage.DatabaseURLEnv = "CREDENTIALS_STALE_DATABASE"
		s.base.Storage.ProviderEncryptionKeyEnv = "CREDENTIALS_STALE_ENCRYPTION"
		s.base.Features["provider_management"] = true
		s.SetStore(db, 0)
	}
	put := func(s *Server, cookie string, p map[string]any, secrets map[string]string, v int64) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]any{"version": v, "provider": p, "credential_secrets": secrets})
		return adminProviderRequest(s, "PUT", "/api/v1/admin/providers/stale-pool", cookie, strings.Split(cookie, ".")[1], string(raw))
	}
	p := map[string]any{"id": "stale-pool", "protocol": "openai", "base_url": "https://api.openai.com/v1", "credentials": []map[string]any{{"id": "a", "weight": 1}}, "primary_credential_id": "a"}
	if e := first.RefreshControl(ctx); e != nil {
		t.Fatal(e)
	}
	if w := put(first, cookie, p, map[string]string{"a": "synthetic-stale"}, first.version.Load()); w.Code != 201 {
		t.Fatal("seed", w.Code, w.Body.String())
	}
	if e := second.RefreshControl(ctx); e != nil {
		t.Fatal(e)
	}
	oldVersion := second.version.Load()
	p["credentials"] = []map[string]any{{"id": "a", "weight": 9}}
	if w := put(first, cookie, p, map[string]string{}, first.version.Load()); w.Code != 200 {
		t.Fatal("other replica", w.Code, w.Body.String())
	}
	if second.version.Load() != oldVersion {
		t.Fatal("fixture not stale")
	}
	metadata := map[string]any{"id": "stale-pool", "protocol": "openai", "base_url": "https://api.openai.com/v1", "headers": map[string]string{"OpenAI-Project": "project-safe"}}
	if w := put(second, secondCookie, metadata, map[string]string{}, first.version.Load()); w.Code != 200 {
		t.Fatal("omitted metadata", w.Code, w.Body.String())
	}
	snapshot, e := db.ControlSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if got := snapshot.Providers["stale-pool"].Provider.Credentials[0].EffectiveWeight(); got != 9 {
		t.Fatal("stale replica overwrote weight", got)
	}
}
