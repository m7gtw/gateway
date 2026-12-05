package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestKeyRotationForeignTeamPolicyAndExpiryWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	key := f.issue(t, "virtual", "platform")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	otherTeam, err := f.db.CreateTeam(ctx, "Rotation foreign team", "rotation-team")
	if err != nil {
		t.Fatal(err)
	}
	foreign := f.issue(t, "service_account", otherTeam.ID)
	create := adminProviderRequest(f.server, "POST", "/api/v1/admin/users", f.cookie, f.csrf, `{"name":"Rotation team admin","role":"team_admin","team_ids":["platform"]}`)
	if create.Code != 201 {
		t.Fatalf("team admin create=%d", create.Code)
	}
	var user struct {
		User   store.ConsoleUser `json:"user"`
		Secret string            `json:"secret"`
	}
	_ = json.Unmarshal(create.Body.Bytes(), &user)
	login := adminProviderRequest(f.server, "POST", "/api/v1/admin/login", "", "", `{"token":"`+user.Secret+`"}`)
	if login.Code != 200 {
		t.Fatal("login failed")
	}
	cookie := login.Result().Cookies()[0].String()
	csrf := strings.Split(cookie, ".")[2]
	if got := f.rotate(foreign.Key.ID, cookie, csrf, 0, 900); got.Code != 404 {
		t.Fatalf("foreign rotation leaked existence=%d", got.Code)
	}
	if got := adminGet(f.server, "/api/v1/admin/keys/"+foreign.Key.ID+"/credentials", cookie); got.Code != 404 {
		t.Fatalf("foreign history leaked=%d", got.Code)
	}
	var foreignHistory store.KeyCredentialHistory
	read := adminGet(f.server, "/api/v1/admin/keys/"+foreign.Key.ID+"/credentials", f.cookie)
	_ = json.Unmarshal(read.Body.Bytes(), &foreignHistory)
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/keys/"+foreign.Key.ID+"/credentials/"+foreignHistory.Items[0].ID+"/retire", cookie, csrf, `{"version":0}`); got.Code != 404 {
		t.Fatalf("foreign credential retirement=%d", got.Code)
	}
	// Rotation cannot mint a broader key than a team administrator can issue.
	digest := sha256.Sum256([]byte("synthetic replacement outside current team policy"))
	in := store.RotateManagedKeyInput{KeyID: key.Key.ID, Version: 0, OverlapSeconds: 900, ExpiresAt: time.Now().Add(time.Hour), Digest: digest[:], UserID: user.User.ID, PolicyEnabled: true, BasePolicies: []config.TeamPolicy{{Team: "platform", AllowedModels: []string{"public"}, Scopes: []string{"route:models"}}}}
	if _, err := f.db.RotateManagedKey(ctx, in); !errors.Is(err, store.ErrTeamForbidden) {
		t.Fatalf("policy ceiling ignored: %v", err)
	}
	in.BasePolicies[0].Scopes = append(in.BasePolicies[0].Scopes, "route:chat")
	rotated, err := f.db.RotateManagedKey(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	// Advance only an isolated credential's retirement deadline, not any clock or
	// production secret. Lookup must withdraw it without a worker or restart.
	if _, err := conn.Exec(ctx, `UPDATE gateway_key_credentials SET retire_at=clock_timestamp()-interval '1 second' WHERE id=$1`, rotated.PreviousCredentialID); err != nil {
		t.Fatal(err)
	}
	original := sha256.Sum256([]byte(key.Secret))
	found, err := f.db.LookupManagedKey(ctx, original[:])
	if err != nil || found != nil {
		t.Fatal("retirement deadline requires a worker")
	}
	// The compatibility hash follows the current generation; never the original.
	var legacyMatches bool
	if err := conn.QueryRow(ctx, `SELECT secret_sha256=$2 FROM gateway_managed_keys WHERE id=$1`, key.Key.ID, digest[:]).Scan(&legacyMatches); err != nil || !legacyMatches {
		t.Fatal("legacy compatibility digest can revive an old generation")
	}
	if err := f.db.DeleteTeam(ctx, otherTeam.ID, "rotation-delete-team"); err != nil {
		t.Fatal(err)
	}
	foreignDigest := sha256.Sum256([]byte(foreign.Secret))
	if found, err := f.db.LookupManagedKey(ctx, foreignDigest[:]); err != nil || found != nil {
		t.Fatal("team deletion retained credential access")
	}
	// An expired credential cannot be resurrected by rotation.
	if _, err := conn.Exec(ctx, `UPDATE gateway_managed_keys SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, key.Key.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.rotate(key.Key.ID, f.cookie, f.csrf, 1, 0); got.Code != 409 {
		t.Fatalf("expired identity rotated=%d", got.Code)
	}
	for _, scope := range []string{"route:*", "mcp:read"} {
		wild := f.issue(t, "virtual", "platform")
		if _, err := conn.Exec(ctx, `UPDATE gateway_managed_keys SET scopes=$2 WHERE id=$1`, wild.Key.ID, []string{scope}); err != nil {
			t.Fatal(err)
		}
		if got := f.rotate(wild.Key.ID, cookie, csrf, 0, 0); got.Code != 403 {
			t.Fatalf("team admin minted forbidden scope %s: %d", scope, got.Code)
		}
	}
}
