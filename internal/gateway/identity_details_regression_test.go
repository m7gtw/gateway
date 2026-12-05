package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/store"
)

func detailReviewPath(kind, id string, from, to time.Time) string {
	return fmt.Sprintf("/api/v1/admin/%s/%s/detail?%s", kind, id, url.Values{"from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}}.Encode())
}
func detailReviewResponse(t *testing.T, f rotationFixture, path, cookie string, want int) IdentityDetail {
	t.Helper()
	got := adminGet(f.server, path, cookie)
	if got.Code != want || got.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("detail status %d want%d: %s", got.Code, want, got.Body.String())
	}
	for _, secret := range []string{"secret_sha256", "token_sha256", "ciphertext", "credential_id", "provider_encryption_key"} {
		if strings.Contains(got.Body.String(), secret) {
			t.Fatalf("detail exposed %s", secret)
		}
	}
	var out IdentityDetail
	if want == 200 {
		if e := json.Unmarshal(got.Body.Bytes(), &out); e != nil {
			t.Fatal(e)
		}
	}
	return out
}

func TestIdentityDetailsReviewScopeWindowAndLiveMembershipPostgres(t *testing.T) {
	f := newRotationFixture(t)
	c := f.server.config.Load()
	for _, flag := range []string{"identity_details", "identity_inventory", "usage_analytics", "request_logs", "audit_explorer"} {
		c.Features[flag] = true
	}
	c.Features["usage_tags"] = false
	ctx := context.Background()
	foreign, e := f.db.CreateTeam(ctx, "Independent detail foreign team", "review-detail-team")
	if e != nil {
		t.Fatal(e)
	}
	own := f.issue(t, "virtual", "platform")
	other := f.issue(t, "service_account", foreign.ID)
	from := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	tokens := int64(7)
	for i, event := range []store.UsageEvent{
		{At: from.Add(-time.Nanosecond), KeyID: own.Key.ID, Team: "platform", Status: 200},
		{At: from, KeyID: own.Key.ID, Team: "platform", Status: 200, InputTokens: &tokens},
		{At: from.Add(time.Minute), KeyID: own.Key.ID, Team: "platform", Status: 503},
		{At: to, KeyID: own.Key.ID, Team: "platform", Status: 200},
		{At: from, KeyID: own.Key.ID, Team: foreign.ID, Status: 200},
		{At: from, KeyID: other.Key.ID, Team: foreign.ID, Status: 200},
	} {
		event.RequestID = "shared-client-request"
		event.Principal = "same-client-principal"
		event.TraceID = fmt.Sprintf("synthetic-trace-%d", i)
		event.Tags = map[string]string{"private-tag": "private-enum"}
		if e = f.db.Record(ctx, event); e != nil {
			t.Fatal(e)
		}
	}
	keyPath := detailReviewPath("keys", own.Key.ID, from, to)
	for _, role := range []string{"user", "team_viewer", "team_admin"} {
		u, cookie := inventoryReviewReader(t, f, role, "platform")
		got := detailReviewResponse(t, f, keyPath, cookie, 200)
		if got.Usage.Summary == nil || got.Usage.Summary.Requests != 2 || got.Usage.Summary.InputTokens != 7 || len(got.Usage.Recent) != 2 || got.Audit.State != "restricted" || len(got.Audit.Items) != 0 || got.Limits.State != "restricted" {
			t.Fatalf("scoped enrichment incorrect: %+v", got)
		}
		for _, event := range got.Usage.Recent {
			if event.Team != "platform" || event.KeyID != own.Key.ID || event.At.Before(from) || !event.At.Before(to) || event.Tags != nil {
				t.Fatalf("scope/window/tags leaked: %+v", event)
			}
		}
		if got := adminGet(f.server, keyPath, cookie); strings.Contains(got.Body.String(), own.Secret) || strings.Contains(got.Body.String(), other.Secret) || strings.Contains(got.Body.String(), "private-enum") {
			t.Fatal("private material leaked in detail")
		}
		detailReviewResponse(t, f, detailReviewPath("keys", other.Key.ID, from, to), cookie, 404)
		detailReviewResponse(t, f, detailReviewPath("teams", foreign.ID, from, to), cookie, 404)
		detailReviewResponse(t, f, detailReviewPath("users", u.ID, from, to), cookie, 403)
		u, e = f.db.UpdateConsoleUser(ctx, u.ID, u.Name, role, []string{foreign.ID}, u.Version, "test", "review-detail-move")
		if e != nil {
			t.Fatal(e)
		}
		detailReviewResponse(t, f, keyPath, cookie, 404)
		detailReviewResponse(t, f, detailReviewPath("keys", other.Key.ID, from, to), cookie, 200)
		u, e = f.db.UpdateConsoleUser(ctx, u.ID, u.Name, "operator", nil, u.Version, "test", "review-detail-downgrade")
		if e != nil {
			t.Fatal(e)
		}
		detailReviewResponse(t, f, detailReviewPath("keys", other.Key.ID, from, to), cookie, 403)
		if e = f.db.DisableConsoleUser(ctx, u.ID, "test", "review-detail-disable"); e != nil {
			t.Fatal(e)
		}
		detailReviewResponse(t, f, keyPath, cookie, 401)
	}
}

func TestIdentityDetailsReviewUserHasNoSpendOwnershipAndTombstonesStayScopedPostgres(t *testing.T) {
	f := newRotationFixture(t)
	c := f.server.config.Load()
	for _, flag := range []string{"identity_details", "identity_inventory", "usage_analytics", "request_logs", "audit_explorer"} {
		c.Features[flag] = true
	}
	ctx := context.Background()
	owned := f.issue(t, "virtual", "platform")
	user, cookie := inventoryReviewReader(t, f, "user", "platform")
	from := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	if e := f.db.Record(ctx, store.UsageEvent{At: from, Principal: user.ID, KeyID: owned.Key.ID, Team: "platform", RequestID: "principal-equals-console-id", Status: 200}); e != nil {
		t.Fatal(e)
	}
	userPath := detailReviewPath("users", user.ID, from, to)
	got := detailReviewResponse(t, f, userPath, f.cookie, 200)
	if got.Usage.State != "unavailable" || got.Usage.Summary != nil || len(got.Usage.Recent) != 0 || got.Limits.State != "unavailable" || got.Policy.State != "console_role" {
		t.Fatalf("principal/membership invented user ownership: %+v", got)
	}
	keyPath := detailReviewPath("keys", owned.Key.ID, from, to)
	detailReviewResponse(t, f, keyPath, cookie, 200)
	conn, e := pgx.Connect(ctx, f.url)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close(ctx)
	if _, e = conn.Exec(ctx, `UPDATE gateway_managed_keys SET deleted_at=now(),revoked_at=now() WHERE id=$1`, owned.Key.ID); e != nil {
		t.Fatal(e)
	}
	detailReviewResponse(t, f, keyPath, cookie, 404)
	global := detailReviewResponse(t, f, keyPath, f.cookie, 200)
	if global.Key.Status != "deleted" || global.Key.DeletedAt == nil || global.Usage.Summary.Requests != 1 {
		t.Fatal("global tombstone lost historical identity/usage")
	}
	for _, tc := range []struct{ flag, path string }{{"identity_details", keyPath}, {"identity_inventory", keyPath}, {"identity_management", keyPath}, {"console_users", userPath}, {"team_management", detailReviewPath("teams", "platform", from, to)}} {
		c.Features[tc.flag] = false
		detailReviewResponse(t, f, tc.path, f.cookie, 404)
		c.Features[tc.flag] = true
	}
	for _, query := range []string{"?from=2026-10-24T12:00:00Z", "?to=2026-10-24T13:00:00Z", "?from=2026-10-24T12:00:00Z&to=2026-10-24T12:00:00Z", "?from=2026-01-01T00:00:00Z&to=2026-10-24T00:00:00Z", "?from=2026-10-24T12:00:00Z&from=2026-10-24T12:00:00Z&to=2026-10-24T13:00:00Z", "?team=platform", "?audit_limit=500"} {
		detailReviewResponse(t, f, "/api/v1/admin/keys/"+owned.Key.ID+"/detail"+query, f.cookie, 400)
	}
	f.db.Close()
	detailReviewResponse(t, f, keyPath, f.cookie, 503)
}
