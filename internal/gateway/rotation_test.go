package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

type rotationFixture struct {
	server            *Server
	db                *store.Store
	url, cookie, csrf string
}
type issuedRotationKey struct {
	Key    store.ManagedKey `json:"key"`
	Secret string           `json:"secret"`
}

func newRotationFixture(t *testing.T) rotationFixture {
	t.Helper()
	db, url := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	for _, flag := range []string{"key_rotation", "identity_management", "team_management", "team_deletion", "key_deletion", "console_users", "team_scoped_console", "team_admin_console", "granular_rbac"} {
		s.base.Features[flag] = true
	}
	t.Setenv("TEST_ROTATION_DATABASE_URL", url)
	s.base.Storage.DatabaseURLEnv = "TEST_ROTATION_DATABASE_URL"
	s.SetStore(db, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	return rotationFixture{s, db, url, cookie, strings.Split(cookie, ".")[1]}
}
func (f rotationFixture) issue(t *testing.T, kind, team string) issuedRotationKey {
	t.Helper()
	body := fmt.Sprintf(`{"alias":"Rotation test","kind":%q,"principal":"test app","team":%q,"allowed_models":["public"],"scopes":["route:models","route:chat"],"expires_at":%q}`, kind, team, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	got := adminProviderRequest(f.server, "POST", "/api/v1/admin/keys", f.cookie, f.csrf, body)
	if got.Code != 201 {
		t.Fatalf("key create status=%d", got.Code)
	}
	var out issuedRotationKey
	if err := json.Unmarshal(got.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func (f rotationFixture) rotate(keyID, cookie, csrf string, version int64, overlap int) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"version":%d,"overlap_seconds":%d,"expires_at":%q}`, version, overlap, time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339))
	return adminProviderRequest(f.server, "POST", "/api/v1/admin/keys/"+keyID+"/rotate", cookie, csrf, body)
}
func parseRotation(t *testing.T, response *httptest.ResponseRecorder) (store.KeyRotationResult, string) {
	t.Helper()
	if response.Code != 201 {
		t.Fatalf("rotation status=%d body=%s", response.Code, response.Body.String())
	}
	var out struct {
		Rotation store.KeyRotationResult `json:"rotation"`
		Secret   string                  `json:"secret"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Secret == "" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("rotation must expose a secret once with no-store")
	}
	return out.Rotation, out.Secret
}

func TestManagedKeyRotationOverlapAndRetirementWithPostgres(t *testing.T) {
	for _, kind := range []string{"virtual", "service_account"} {
		t.Run(kind, func(t *testing.T) {
			f := newRotationFixture(t)
			key := f.issue(t, kind, "platform")
			result, newSecret := parseRotation(t, f.rotate(key.Key.ID, f.cookie, f.csrf, 0, 900))
			if result.KeyID != key.Key.ID || result.Version != 1 || result.Credential.ReplacesID != result.PreviousCredentialID || result.Credential.RequestID == "" {
				t.Fatal("rotation changed identity or lost lineage")
			}
			for _, secret := range []string{key.Secret, newSecret} {
				if got := call(f.server, "GET", "/v1/models", secret, ""); got.Code != 200 {
					t.Fatalf("overlap request=%d", got.Code)
				}
			}
			history := adminGet(f.server, "/api/v1/admin/keys/"+key.Key.ID+"/credentials", f.cookie)
			if history.Code != 200 || strings.Contains(history.Body.String(), key.Secret) || strings.Contains(history.Body.String(), newSecret) || strings.Contains(history.Body.String(), "sha256") {
				t.Fatal("history leaked a secret or hash")
			}
			var snapshot store.KeyCredentialHistory
			_ = json.Unmarshal(history.Body.Bytes(), &snapshot)
			if len(snapshot.Items) != 2 || snapshot.Items[0].Status != "active" || snapshot.Items[1].Status != "retiring" {
				t.Fatalf("history states=%+v", snapshot.Items)
			}
			if got := f.rotate(key.Key.ID, f.cookie, f.csrf, 1, 900); got.Code != 409 || !strings.Contains(got.Body.String(), "rotation_pending") {
				t.Fatalf("unbounded overlap %d", got.Code)
			}
			if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/keys/"+key.Key.ID+"/credentials/"+result.Credential.ID+"/retire", f.cookie, f.csrf, `{"version":1}`); got.Code != 409 {
				t.Fatalf("current credential retired=%d", got.Code)
			}
			retirePath := "/api/v1/admin/keys/" + key.Key.ID + "/credentials/" + result.PreviousCredentialID + "/retire"
			for range 2 {
				if got := adminProviderRequest(f.server, "POST", retirePath, f.cookie, f.csrf, `{"version":1}`); got.Code != 204 {
					t.Fatalf("retire idempotency=%d", got.Code)
				}
			}
			if got := call(f.server, "GET", "/v1/models", key.Secret, ""); got.Code != 401 {
				t.Fatalf("legacy parent digest bypass=%d", got.Code)
			}
			if got := call(f.server, "GET", "/v1/models", newSecret, ""); got.Code != 200 {
				t.Fatalf("retirement disabled current credential=%d", got.Code)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, err := pgx.Connect(ctx, f.url)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			var parentRows, audits int
			if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_managed_keys WHERE id=$1`, key.Key.ID).Scan(&parentRows); err != nil || parentRows != 1 {
				t.Fatal("rotation cloned the key identity")
			}
			if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='key.credential.retire' AND target_id=$1`, result.PreviousCredentialID).Scan(&audits); err != nil || audits != 1 {
				t.Fatal("retirement audit duplicated or missing")
			}
			var requestID string
			if err := conn.QueryRow(ctx, `SELECT request_id FROM gateway_identity_audit WHERE action='key.rotate' AND target_id=$1`, key.Key.ID).Scan(&requestID); err != nil || requestID == "" {
				t.Fatal("rotation audit lacks request correlation")
			}
			// Generation 1 now becomes old. Zero overlap must withdraw it at commit.
			_, thirdSecret := parseRotation(t, f.rotate(key.Key.ID, f.cookie, f.csrf, 1, 0))
			if got := call(f.server, "GET", "/v1/models", newSecret, ""); got.Code != 401 {
				t.Fatalf("zero overlap=%d", got.Code)
			}
			if got := call(f.server, "GET", "/v1/models", thirdSecret, ""); got.Code != 200 {
				t.Fatalf("third credential=%d", got.Code)
			}
			editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["key_rotation"] = false })
			if got := call(f.server, "GET", "/v1/models", thirdSecret, ""); got.Code != 200 {
				t.Fatal("management flag disabled an issued credential")
			}
			if got := adminGet(f.server, "/api/v1/admin/keys/"+key.Key.ID+"/credentials", f.cookie); got.Code != 404 {
				t.Fatal("disabled management exposed credential history")
			}
			editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["key_rotation"] = true })
			page := adminGet(f.server, "/api/v1/admin/keys/"+key.Key.ID+"/credentials?limit=1", f.cookie)
			var firstPage store.KeyCredentialHistory
			_ = json.Unmarshal(page.Body.Bytes(), &firstPage)
			if page.Code != 200 || len(firstPage.Items) != 1 || !firstPage.HasMore || firstPage.NextBeforeVersion == nil {
				t.Fatal("history page lost cursor")
			}
			older := adminGet(f.server, fmt.Sprintf("/api/v1/admin/keys/%s/credentials?limit=100&before_version=%d", key.Key.ID, *firstPage.NextBeforeVersion), f.cookie)
			var oldPage store.KeyCredentialHistory
			_ = json.Unmarshal(older.Body.Bytes(), &oldPage)
			if older.Code != 200 || len(oldPage.Items) != 2 || oldPage.Items[0].Version != 1 {
				t.Fatal("history cursor duplicated/skipped generations")
			}
		})
	}
}

func TestManagedKeyRotationDenialsAndScopeWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	key := f.issue(t, "virtual", "platform")
	if got := f.rotate(key.Key.ID, f.cookie, "invalid", 0, 900); got.Code != 403 {
		t.Fatalf("CSRF=%d", got.Code)
	}
	for _, body := range []string{`{}`, `{"version":0,"overlap_seconds":-1,"expires_at":"2030-01-01T00:00:00Z"}`, `{"version":0,"overlap_seconds":86401,"expires_at":"2030-01-01T00:00:00Z"}`, `{"version":0,"overlap_seconds":0,"expires_at":"2000-01-01T00:00:00Z"}`, `{"version":0,"overlap_seconds":0,"expires_at":"2030-01-01T00:00:00Z","scopes":["route:*"]}`} {
		if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/keys/"+key.Key.ID+"/rotate", f.cookie, f.csrf, body); got.Code != 400 {
			t.Fatalf("invalid rotation accepted=%d", got.Code)
		}
	}
	for _, query := range []string{"?limit=0", "?limit=101", "?limit=1&limit=2", "?before_version=-1", "?before_version=invalid"} {
		if got := adminGet(f.server, "/api/v1/admin/keys/"+key.Key.ID+"/credentials"+query, f.cookie); got.Code != 400 {
			t.Fatalf("invalid page=%d", got.Code)
		}
	}
	for _, role := range []string{"viewer", "operator", "user", "team_viewer", "team_admin"} {
		body := fmt.Sprintf(`{"name":"Rotation %s","role":%q}`, role, role)
		if corekit.ScopedConsoleRole(role) {
			body = fmt.Sprintf(`{"name":"Rotation %s","role":%q,"team_ids":["platform"]}`, role, role)
		}
		create := adminProviderRequest(f.server, "POST", "/api/v1/admin/users", f.cookie, f.csrf, body)
		if create.Code != 201 {
			t.Fatalf("user %s=%d", role, create.Code)
		}
		var user struct {
			User   store.ConsoleUser `json:"user"`
			Secret string            `json:"secret"`
		}
		_ = json.Unmarshal(create.Body.Bytes(), &user)
		login := adminProviderRequest(f.server, "POST", "/api/v1/admin/login", "", "", `{"token":"`+user.Secret+`"}`)
		if login.Code != 200 {
			t.Fatal("named login failed")
		}
		cookie := login.Result().Cookies()[0].String()
		csrf := strings.Split(cookie, ".")[2]
		got := f.rotate(key.Key.ID, cookie, csrf, 0, 900)
		if role != "team_admin" {
			if got.Code != 403 {
				t.Fatalf("role %s mutation=%d", role, got.Code)
			}
			continue
		}
		rotation, _ := parseRotation(t, got)
		// Named user's downgrade must be enforced again inside a storage transaction.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := f.db.UpdateConsoleUser(ctx, user.User.ID, "Downgraded", "viewer", nil, 0, "test", "rotation-downgrade")
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256([]byte("never returned synthetic stale credential"))
		_, err = f.db.RotateManagedKey(ctx, store.RotateManagedKeyInput{KeyID: key.Key.ID, Version: 1, OverlapSeconds: 0, ExpiresAt: time.Now().Add(time.Hour), Digest: digest[:], UserID: user.User.ID})
		if !errors.Is(err, store.ErrIdentityNotFound) {
			t.Fatalf("stale role accepted: %v", err)
		}
		cancel()
		if rotation.Version != 1 {
			t.Fatal("unexpected generation")
		}
	}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["key_rotation"] = false })
	if got := f.rotate(key.Key.ID, f.cookie, f.csrf, 1, 0); got.Code != 404 {
		t.Fatalf("disabled feature=%d", got.Code)
	}
}

func TestManagedKeyRotationConcurrentConflictAndParentRevocationWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	key := f.issue(t, "service_account", "platform")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var errorsFound [2]error
	var results [2]store.KeyRotationResult
	var digests [2][32]byte
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 2 {
		digests[i] = sha256.Sum256([]byte(fmt.Sprintf("synthetic rotated credential %d", i)))
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errorsFound[i] = f.db.RotateManagedKey(ctx, store.RotateManagedKeyInput{KeyID: key.Key.ID, Version: 0, OverlapSeconds: 900, ExpiresAt: time.Now().Add(time.Hour), Digest: digests[i][:], RequestID: "rotation-concurrent"})
		}(i)
	}
	close(start)
	wg.Wait()
	success, conflict, winner := 0, 0, 0
	for i, err := range errorsFound {
		if err == nil {
			success++
			winner = i
		} else if errors.Is(err, store.ErrConflict) {
			conflict++
		} else {
			t.Fatalf("unexpected race error %v", err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("concurrent rotations successes=%d conflicts=%d", success, conflict)
	}
	if err := f.db.RevokeManagedKey(ctx, key.Key.ID, "parent-kill"); err != nil {
		t.Fatal(err)
	}
	original := sha256.Sum256([]byte(key.Secret))
	for _, digest := range [][]byte{original[:], digests[winner][:]} {
		got, err := f.db.LookupManagedKey(ctx, digest)
		if err != nil || got != nil {
			t.Fatal("parent revocation failed to withdraw all credentials")
		}
	}
	if results[winner].Credential.ID == "" {
		t.Fatal("successful rotation lost credential identity")
	}
	f.db.Close()
	if got := call(f.server, "GET", "/v1/models", key.Secret, ""); got.Code != 503 {
		t.Fatalf("database outage bypass=%d", got.Code)
	}
}
