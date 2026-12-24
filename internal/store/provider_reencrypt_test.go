package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/m7gtw/gateway/internal/secretcrypto"
)

func reencryptFixture(t *testing.T) (*Store, context.Context, *secretcrypto.Ring) {
	t.Helper()
	s, ctx := inventoryTestStore(t)
	old, _ := secretcrypto.New(bytes.Repeat([]byte{1}, 32), nil, false)
	ring, _ := secretcrypto.New(bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{1}, 32), true)
	team, e := s.CreateTeam(ctx, "Synthetic rotation", "rotation-team")
	if e != nil {
		t.Fatal(e)
	}
	digest := sha256.Sum256([]byte("synthetic rotation user"))
	u, e := s.CreateConsoleUser(ctx, "Synthetic rotation", "viewer", nil, digest[:], "test", "rotation-user")
	if e != nil {
		t.Fatal(e)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := s.pool.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	seal := func(label string) []byte {
		t.Helper()
		v, e := old.Seal(label, []byte("synthetic-"+label))
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	exec(`INSERT INTO gateway_provider_overrides(id,body,secret)VALUES('p','{}',$1)`, seal("p"))
	exec(`INSERT INTO gateway_alert_channel_overrides(id,body,url_ciphertext,secret_ciphertext)VALUES('a','{}',$1,$2)`, seal("alert-channel:a:url"), seal("alert-channel:a:secret"))
	exec(`INSERT INTO gateway_event_webhook_endpoints(id,events,enabled,source,url_origin,url_ciphertext,secret_ciphertext)
VALUES('hook',ARRAY['key.created'],true,'console','https://receiver.example',$1,$2)`, seal("event-webhook:hook:url"), seal("event-webhook:hook:secret"))
	exec(`INSERT INTO gateway_cache_backend_override(id,body,url_ciphertext,key_ciphertext)VALUES(1,'{}',$1,$2)`, seal("cache-backend:url"), seal("cache-backend:key"))
	exec(`INSERT INTO gateway_license_override(id,ciphertext)VALUES(1,$1)`, seal("enterprise-license:v1"))
	exec(`INSERT INTO gateway_eval_team_captures(request_id,team_id,model,content,expires_at,content_context)VALUES('req',$1,'m',$2,'2000-01-01','request')`, team.ID, seal("eval_capture:req"))
	exec(`INSERT INTO gateway_eval_team_captures(request_id,team_id,model,content,expires_at)VALUES('req-v2',$1,'m',$2,'2000-01-01')`, team.ID, seal("eval_capture:v2:"+team.ID+":req-v2"))
	exec(`INSERT INTO gateway_mcp_team_credentials(server_id,team_id,ciphertext)VALUES('s',$1,$2)`, team.ID, seal("mcp-credential:s:"+team.ID))
	exec(`INSERT INTO gateway_mcp_oauth_clients(server_id,issuer,client_id,secret_ct)VALUES('s','https://issuer.example','client',$1),('no-secret','https://issuer.example','public',NULL)`, seal("mcp-oauth-client:s:https://issuer.example"))
	state := sha256.Sum256([]byte("synthetic oauth state"))
	exec(`INSERT INTO gateway_mcp_oauth_flows(state_hash,user_id,server_id,issuer,verifier_ct,expires_at,consumed_at)VALUES($1,$2,'s','https://issuer.example',$3,'2000-01-01','1999-01-01')`, state[:], u.ID, seal("mcp-oauth-flow:s:"+u.ID))
	exec(`INSERT INTO gateway_mcp_user_tokens(user_id,server_id,issuer,access_ct,refresh_ct,status,refresh_claim,refresh_claim_until)VALUES($1,'s','https://issuer.example',$2,$3,'needs_reauth','held','2099-01-01')`, u.ID, seal("mcp-user-token:s:"+u.ID+":access"), seal("mcp-user-token:s:"+u.ID+":refresh"))
	return s, ctx, ring
}
func reencryptOpt(apply bool) ReencryptOptions {
	return ReencryptOptions{PageSize: 1, MaxCiphertextBytes: 128 << 20, Apply: apply, RequestID: "synthetic-reencrypt-request"}
}
func reencryptSnapshot(t *testing.T, s *Store, ctx context.Context, metadata bool) map[string]string {
	t.Helper()
	out := map[string]string{}
	tables := map[string][]string{}
	for _, c := range providerEncryptedColumns() {
		tables[c.table] = append(tables[c.table], c.column)
	}
	for table, columns := range tables {
		projection := "to_jsonb(t)"
		if metadata {
			raw, _ := json.Marshal(columns)
			projection = "to_jsonb(t)-ARRAY(SELECT jsonb_array_elements_text('" + string(raw) + "'::jsonb))"
		}
		var value string
		if e := s.pool.QueryRow(ctx, "SELECT coalesce(jsonb_agg(v ORDER BY v::text),'[]')::text FROM (SELECT "+projection+" AS v FROM "+table+" t) x").Scan(&value); e != nil {
			t.Fatal(e)
		}
		out[table] = value
	}
	return out
}
func TestProviderReencryptAllColumnsAtomicAndIdempotentPostgres(t *testing.T) {
	s, ctx, ring := reencryptFixture(t)
	before := reencryptSnapshot(t, s, ctx, false)
	meta := reencryptSnapshot(t, s, ctx, true)
	var version, audits int64
	if e := s.pool.QueryRow(ctx, `SELECT version,(SELECT count(*) FROM gateway_control_audit) FROM gateway_control_state WHERE id=1`).Scan(&version, &audits); e != nil {
		t.Fatal(e)
	}
	checked, e := s.ReencryptProviderSecrets(ctx, reencryptOpt(false), ring.Reencrypt)
	if e != nil || checked.Scanned != 15 || checked.NeedsReencryption != 15 || checked.Rewritten != 0 || checked.Applied {
		t.Fatal("check", checked, e)
	}
	if fmt.Sprint(before) != fmt.Sprint(reencryptSnapshot(t, s, ctx, false)) {
		t.Fatal("check wrote database")
	}
	applied, e := s.ReencryptProviderSecrets(ctx, reencryptOpt(true), ring.Reencrypt)
	if e != nil || !applied.Applied || applied.Rewritten != 15 {
		t.Fatal("apply", applied, e)
	}
	if fmt.Sprint(meta) != fmt.Sprint(reencryptSnapshot(t, s, ctx, true)) {
		t.Fatal("metadata changed")
	}
	var afterVersion, afterAudits int64
	if e = s.pool.QueryRow(ctx, `SELECT version,(SELECT count(*) FROM gateway_control_audit) FROM gateway_control_state WHERE id=1`).Scan(&afterVersion, &afterAudits); e != nil || version != afterVersion || afterAudits != audits+1 {
		t.Fatal("semantic version or completion audit", e)
	}
	currentOnly, _ := secretcrypto.New(bytes.Repeat([]byte{2}, 32), nil, true)
	checked, e = s.ReencryptProviderSecrets(ctx, reencryptOpt(false), currentOnly.Reencrypt)
	if e != nil || checked.AlreadyCurrent != 15 || checked.NeedsReencryption != 0 {
		t.Fatal("previous removal", checked, e)
	}
	settled := reencryptSnapshot(t, s, ctx, false)
	applied, e = s.ReencryptProviderSecrets(ctx, reencryptOpt(true), currentOnly.Reencrypt)
	if e != nil || applied.Rewritten != 0 || fmt.Sprint(settled) != fmt.Sprint(reencryptSnapshot(t, s, ctx, false)) {
		t.Fatal("idempotent apply", e)
	}
}
func TestProviderReencryptCorruptOversizeCancellationAndLocksPostgres(t *testing.T) {
	s, ctx, ring := reencryptFixture(t)
	// The last column is corrupt, so earlier attempted rewrites must roll back.
	if _, e := s.pool.Exec(ctx, `UPDATE gateway_mcp_user_tokens SET refresh_ct='\x0001'`); e != nil {
		t.Fatal(e)
	}
	before := reencryptSnapshot(t, s, ctx, false)
	if got, e := s.ReencryptProviderSecrets(ctx, reencryptOpt(true), ring.Reencrypt); !errors.Is(e, ErrReencryptValue) || got.Rewritten != 0 {
		t.Fatal("corruption", got, e)
	}
	if fmt.Sprint(before) != fmt.Sprint(reencryptSnapshot(t, s, ctx, false)) {
		t.Fatal("partial corrupt commit")
	}
	// A length-only page rejects oversize before fetching or invoking crypto.
	if _, e := s.pool.Exec(ctx, `UPDATE gateway_provider_overrides SET secret=repeat('x',1048577)::bytea`); e != nil {
		t.Fatal(e)
	}
	opt := reencryptOpt(true)
	opt.MaxCiphertextBytes = 1 << 20
	calls := 0
	if _, e := s.ReencryptProviderSecrets(ctx, opt, func(a string, c []byte) ([]byte, bool, error) { calls++; return ring.Reencrypt(a, c) }); !errors.Is(e, ErrReencryptValue) || calls != 0 {
		t.Fatal("oversize preflight", calls, e)
	}
	// Cancellation after an attempted first update is atomic; cancellation does
	// not remove the caller's deadline from rollback/connection disposal.
	before = reencryptSnapshot(t, s, ctx, false)
	cancelCtx, cancel := context.WithCancel(ctx)
	calls = 0
	if got, e := s.ReencryptProviderSecrets(cancelCtx, reencryptOpt(true), func(a string, c []byte) ([]byte, bool, error) {
		calls++
		if calls == 2 {
			cancel()
			return nil, false, context.Canceled
		}
		return []byte("replacement"), false, nil
	}); e == nil || got.Rewritten != 0 {
		t.Fatal("cancelled apply", got, e)
	}
	if calls != 2 || !errors.Is(cancelCtx.Err(), context.Canceled) {
		t.Fatal("cancellation boundary was not exercised", calls, cancelCtx.Err())
	}
	if fmt.Sprint(before) != fmt.Sprint(reencryptSnapshot(t, s, ctx, false)) {
		t.Fatal("partial cancellation commit")
	}
	// An actual writer's table lock prevents entry into maintenance, regardless
	// of CLI advisory locks; no elapsed timing assertion or retry is needed.
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `LOCK TABLE gateway_provider_overrides IN ROW EXCLUSIVE MODE`); e != nil {
		t.Fatal(e)
	}
	if _, e = s.ReencryptProviderSecrets(ctx, reencryptOpt(true), ring.Reencrypt); !errors.Is(e, ErrReencryptBusy) {
		t.Fatal("active writer not fenced", e)
	}
	_ = tx.Rollback(ctx)
	// Concurrent maintenance is rejected before touching ciphertext.
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, e := s.ReencryptProviderSecrets(ctx, reencryptOpt(true), func(a string, c []byte) ([]byte, bool, error) {
			close(started)
			<-release
			return nil, false, ErrReencryptValue
		})
		done <- e
	}()
	<-started
	if _, e = s.ReencryptProviderSecrets(ctx, reencryptOpt(true), ring.Reencrypt); !errors.Is(e, ErrReencryptBusy) {
		t.Fatal("parallel command", e)
	}
	close(release)
	if e = <-done; !errors.Is(e, ErrReencryptValue) {
		t.Fatal(e)
	}
	var completionAudits int
	if e = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action='provider_key.reencrypt'`).Scan(&completionAudits); e != nil || completionAudits != 0 {
		t.Fatal("failed maintenance left completion audit", e)
	}
}
