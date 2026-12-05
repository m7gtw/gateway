package sso

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func TestOIDCGroupsReviewChangedPolicyRejectsInflightFlowBeforeTokenExchange(t *testing.T) {
	s, f := gatewayGroupOIDC(t)
	start := httptest.NewRecorder()
	// Explicit epoch-zero assurance authority stands in for the live SQL gate.
	moduleOf(s).oidcStartAuthorized(start, httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/start", nil), gatewaytest.Running(s), store.FederatedMFAAuthority{ProviderID: "oidc"})
	if start.Code != 302 {
		t.Fatal(start.Code)
	}
	location, err := url.Parse(start.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	var binding *http.Cookie
	for _, cookie := range start.Result().Cookies() {
		if cookie.Name == oidcStateCookie {
			binding = cookie
		}
	}
	if binding == nil {
		t.Fatal("flow cookie missing")
	}
	editConfig(s, func(cfg *config.Config) { cfg.Admin.OIDC.GroupPolicy.RequiredGroups = []string{"changed-requirement"} })
	r := httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/callback?"+url.Values{"state": {location.Query().Get("state")}, "code": {"unused-code"}}.Encode(), nil)
	r.AddCookie(binding)
	result := httptest.NewRecorder()
	s.Handler().ServeHTTP(gatewaytest.LogoutRecorder{ResponseRecorder: result}, r)
	f.Mu.Lock()
	exchanges := f.Exchanges
	f.Mu.Unlock()
	if result.Code != 401 || exchanges != 0 {
		t.Fatalf("obsolete flow was exchanged: status%d exchanges%d", result.Code, exchanges)
	}
}

func TestOIDCGroupsReviewPolicyFencesPersistedSessionsButCannotPromoteLocalUserWithPostgres(t *testing.T) {
	s, f, db, _, _ := oidcLogoutFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := gatewaytest.Running(s)
	c.Features["admin_viewer"] = true
	digest := sha256.Sum256([]byte("groups-review-local-viewer-secret"))
	user, err := db.CreateConsoleUser(ctx, "Group review viewer", "viewer", nil, digest[:], "test", "group-review-user")
	if err != nil {
		t.Fatal(err)
	}
	c.Admin.OIDC.SubjectUsers = map[string]string{"subject-one": user.ID}
	started, err := db.OIDCSessionClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	old := storedOIDCCookie(t, s, f, "subject-one", "before-group-policy", user.ID, started)
	expiry := time.Now().Add(time.Hour).Unix()
	local := &http.Cookie{Name: eehooks.AdminCookie, Value: gatewaytest.SignSession(s, fmt.Sprintf("%d.%s.%s", expiry, user.ID, corekit.RandomHex(24)), c)}
	if gatewaytest.OIDCSessionRequest(s, old).Code != 200 {
		t.Fatal("original federated session unavailable")
	}
	c.Features["oidc_group_policy"] = true
	c.Admin.OIDC.GroupPolicy = &config.OIDCGroupPolicy{Claim: "groups", Match: "any", RequiredGroups: []string{"admin"}}
	if gatewaytest.OIDCSessionRequest(s, old).Code != 401 {
		t.Fatal("pre-policy persisted session remained active")
	}
	// Even an internally signed marker rewritten to the new policy fingerprint
	// cannot change the trust fingerprint persisted on the old database row.
	parts := strings.Split(old.Value, ".")
	marker := strings.Split(parts[1], ":")
	marker[1] = oidcConfigFingerprint(c)
	parts[1] = strings.Join(marker, ":")
	rewritten := &http.Cookie{Name: eehooks.AdminCookie, Value: gatewaytest.SignSession(s, strings.Join(parts[:3], "."), c)}
	if gatewaytest.OIDCSessionRequest(s, rewritten).Code != 401 {
		t.Fatal("new marker revived an old persisted session")
	}
	runtime, err := moduleOf(s).getOIDC(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	claims := f.Claims("group-admin-nonce")
	claims["groups"] = []string{"admin"}
	claims["roles"] = []string{"admin"}
	raw := f.Sign(t, claims)
	bound, err := verifyOIDCSubject(ctx, runtime, c.Admin.OIDC, raw, "group-admin-nonce", nil, nil)
	if err != nil || bound != user.ID {
		t.Fatalf("explicit user binding lost %s %v", bound, err)
	}
	started, err = db.OIDCSessionClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	current, err := moduleOf(s).recordVerifiedOIDCSession(ctx, c, raw, bound, started, time.Unix(expiry, 0))
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: eehooks.AdminCookie, Value: gatewaytest.SignSession(s, fmt.Sprintf("%d.%s.%s", expiry, current, corekit.RandomHex(24)), c)}
	session := gatewaytest.OIDCSessionRequest(s, cookie)
	var dto struct {
		Role        string   `json:"role"`
		Permissions []string `json:"permissions"`
	}
	if json.Unmarshal(session.Body.Bytes(), &dto) != nil || session.Code != 200 || dto.Role != "viewer" {
		t.Fatalf("group claim changed local role: %d %s", session.Code, session.Body.String())
	}
	for _, permission := range dto.Permissions {
		if permission == "users:manage" {
			t.Fatal("admin group promoted a local viewer")
		}
	}
	c.Admin.OIDC.GroupPolicy.RequiredGroups = []string{"replacement"}
	if gatewaytest.OIDCSessionRequest(s, cookie).Code != 401 || gatewaytest.OIDCSessionRequest(s, local).Code != 200 {
		t.Fatal("policy edit failed to fence federation or changed local authentication")
	}
}
