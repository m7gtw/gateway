package gateway

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testwait"
)

// Revocation is an authority decision for the next operation. It must not erase
// the captured identities or independently committed financial/receipt history
// of an operation that already reached its provider.
func TestPersistenceContractAcceptedOperationSurvivesTeamRevocationPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	const answer = `{"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"controlled"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2}}`
	parsed, err := quotaJSONObject([]byte(answer))
	if err != nil {
		t.Fatal(err)
	}
	if tokens, valid := quotaJSONResponse("chat", "upstream-model", parsed, nil, false); !valid || tokens.Input != 4 || tokens.Output != 2 {
		t.Fatal("positive terminal measurement prerequisite")
	}
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var sends atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sends.Add(1) != 1 {
			t.Error("a revoked credential reached the provider")
			w.WriteHeader(500)
			return
		}
		close(started)
		holdLimit := testwait.NewDeadline(t, r, "release")
		defer holdLimit.Stop()
		select {
		case <-release:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(answer))
		case <-r.Context().Done():
		case <-holdLimit.C:
		}
	}))
	defer provider.Close()
	defer unblock()
	s := fixture(t, provider.URL)
	c := s.config.Load()
	c.Keys = nil
	for _, flag := range []string{"identity_management", "team_management", "console_users", "identity_ownership", "usage_analytics", "durable_usage", "budget_limits"} {
		c.Features[flag] = true
	}
	c.Storage.DatabaseURLEnv = "PERSISTENCE_CONTRACT_DATABASE"
	t.Setenv("PERSISTENCE_CONTRACT_DATABASE", url)
	team, err := db.CreateTeam(ctx, "Persistence contract", "persistence-team-create")
	if err != nil {
		t.Fatal(err)
	}
	const ownerID = "wl_0123456789abcdef01234567"
	if _, err := db.CreateWorkload(ctx, ownerID, team.ID, store.WorkloadInput{Name: "Contract owner"}, "persistence-owner-create"); err != nil {
		t.Fatal(err)
	}
	const secret = "persistence-contract-managed-secret"
	digest := sha256.Sum256([]byte(secret))
	key := store.ManagedKey{ID: "persistence-key", Alias: "Contract", Kind: "service_account", Principal: "contract", Team: team.ID, AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}, Owner: &config.KeyOwner{Kind: "workload", ID: ownerID}}
	if err := db.CreateManagedKey(ctx, key, digest[:], "persistence-key-create", 0); err != nil {
		t.Fatal(err)
	}
	if active, err := db.LookupManagedKey(ctx, digest[:]); err != nil || active == nil {
		t.Fatalf("positive managed authority prerequisite: %v", err)
	}
	c.Providers[0].ID = "contract-provider"
	c.Models[0].Targets[0].Provider = c.Providers[0].ID
	p := c.Providers[0]
	c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "contract-budget", Subject: "team", SubjectID: team.ID, BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: p.ID, Model: "upstream-model", Connection: config.QuotaConnection(p), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "contract-approved"}}}
	if err := config.ValidateQuotaConfig(c.Quotas); err != nil {
		t.Fatalf("positive quota policy prerequisite: %v", err)
	}
	s.SetStore(db, 0)
	const body = `{"model":"public","messages":[{"role":"user","content":"controlled"}],"max_tokens":8}`
	request := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
	request.Header.Set("Authorization", "Bearer "+secret)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Request-Id", "persistence-accepted")
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); s.Handler().ServeHTTP(response, request) }()
	defer func() { unblock(); cancel(); <-done }()
	select {
	case <-started:
	case <-done:
		t.Fatalf("request refused before provider: %d %s", response.Code, response.Body.String())
	case <-ctx.Done():
		t.Fatal("request never reached the controlled provider")
	}
	conn := reviewQuotaConnection(t, url)
	var pending, reserved int
	if err := conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_durable_usage WHERE request_id='persistence-accepted' AND state='pending'),(SELECT count(*) FROM gateway_quota_reservations WHERE request_id='persistence-accepted' AND state='reserved')`).Scan(&pending, &reserved); err != nil || pending != 1 || reserved != 1 {
		t.Fatalf("provider reached without accepted receipt/reservation: %d %d %v", pending, reserved, err)
	}
	if err := db.DeleteTeam(store.WithAuditActor(ctx, "contract-admin"), team.ID, "persistence-team-delete"); err != nil {
		t.Fatal(err)
	}
	if active, err := db.LookupManagedKey(ctx, digest[:]); err != nil || active != nil {
		t.Fatalf("deleted team's key remained authoritative: %v %v", active, err)
	}
	if next := call(s, "POST", "/v1/chat/completions", secret, body); next.Code != 401 {
		t.Fatalf("next operation after revocation = %d", next.Code)
	}
	unblock()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("accepted operation failed to complete")
	}
	if response.Code != 200 || sends.Load() != 1 {
		t.Fatalf("accepted operation response=%d provider sends=%d", response.Code, sends.Load())
	}
	var quotaState, receiptState, eventTeam, ownerKind, eventOwner string
	var actual *int64
	var tombstone, revoked, ownerDeleted bool
	if err := conn.QueryRow(ctx, `SELECT q.state,q.actual_units,d.state,e.team,coalesce(e.owner_kind,''),coalesce(e.owner_id,''),t.deleted_at IS NOT NULL,k.revoked_at IS NOT NULL,o.deleted_at IS NOT NULL
FROM gateway_quota_reservations q
JOIN gateway_durable_usage d ON d.request_id=q.request_id
JOIN gateway_usage_events e ON e.internal_event_id=d.internal_event_id
JOIN gateway_teams t ON t.id=e.team
JOIN gateway_managed_keys k ON k.id=e.key_id
JOIN gateway_workloads o ON o.id=e.owner_id
WHERE q.request_id='persistence-accepted'`).Scan(&quotaState, &actual, &receiptState, &eventTeam, &ownerKind, &eventOwner, &tombstone, &revoked, &ownerDeleted); err != nil {
		t.Fatal(err)
	}
	if quotaState != "settled" || actual == nil || *actual != 6_000_000 || receiptState != "completed" || eventTeam != team.ID || ownerKind != "workload" || eventOwner != ownerID || !tombstone || !revoked || !ownerDeleted {
		t.Fatalf("cross-domain completion/history lost: quota=%s/%v receipt=%s team=%s owner=%s/%s tombstones=%t/%t/%t", quotaState, actual, receiptState, eventTeam, ownerKind, eventOwner, tombstone, revoked, ownerDeleted)
	}
	var dayUsed int64
	if err := conn.QueryRow(ctx, `SELECT sum(used)::bigint FROM gateway_quota_counters WHERE subject='team' AND subject_id=$1 AND dimension='day'`, team.ID).Scan(&dayUsed); err != nil || dayUsed != *actual {
		t.Fatalf("settled charge was erased by authority deletion: %d %v", dayUsed, err)
	}
	var auditCount int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='team.delete' AND target_id=$1 AND actor='contract-admin' AND request_id='persistence-team-delete'`, team.ID).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("authority deletion lost correlated audit: %d %v", auditCount, err)
	}
}
