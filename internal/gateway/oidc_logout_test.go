package gateway

import (
	"context"
	"github.com/jackc/pgx/v5"
	"testing"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestOIDCLogoutBoundedStoragePrunesExpiredBeforeAdmission(t *testing.T) {
	s, f, _, databaseURL, _ := oidcLogoutFixture(t)
	conn, e := pgx.Connect(context.Background(), databaseURL)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close(context.Background())
	if _, e = conn.Exec(context.Background(), `INSERT INTO gateway_oidc_logout_replays(issuer_key,jti_hash,expires_at) SELECT repeat('a',64),repeat(md5(i::text),2),clock_timestamp()+INTERVAL '2 minutes' FROM generate_series(1,100000) i`); e != nil {
		t.Fatal(e)
	}
	token := f.Sign(t, gatewaytest.LogoutClaims(f))
	if w := gatewaytest.SendOIDCLogout(s, token); w.Code != 503 {
		t.Fatal("replay capacity not enforced", w.Code, w.Body.String())
	}
	if _, e = conn.Exec(context.Background(), `UPDATE gateway_oidc_logout_replays SET expires_at=clock_timestamp()-INTERVAL '1 second' WHERE jti_hash IN (SELECT jti_hash FROM gateway_oidc_logout_replays LIMIT 1000)`); e != nil {
		t.Fatal(e)
	}
	if w := gatewaytest.SendOIDCLogout(s, token); w.Code != 200 {
		t.Fatal("prune failed to free bounded capacity", w.Code, w.Body.String())
	}
	var count int
	if e = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_oidc_logout_replays`).Scan(&count); e != nil || count != 99001 {
		t.Fatal("bounded prune/admission count", count, e)
	}
}
