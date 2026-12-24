package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func ownershipUser(t *testing.T, s *Store, ctx context.Context, role string, teams ...string) string {
	t.Helper()
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := s.pool.QueryRow(ctx, `INSERT INTO gateway_console_users(name,role,token_sha256) VALUES($1,$2,$3) RETURNING id`, "user "+role, role, token[:]).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, team := range teams {
		if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_console_user_teams(user_id,team_id) VALUES($1,$2)`, id, team); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func ownershipKey(t *testing.T, s *Store, ctx context.Context, id, team string, owner *config.KeyOwner) ([]byte, error) {
	t.Helper()
	var version int64
	if err := s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("secret-" + id))
	expiry := time.Now().Add(time.Hour)
	err := s.CreateManagedKey(ctx, ManagedKey{ID: id, Alias: id, Kind: "service_account", Principal: "svc", Team: team, AllowedModels: []string{"*"}, Scopes: []string{"route:chat"}, ExpiresAt: &expiry, Owner: owner}, digest[:], "req-"+id, version)
	return digest[:], err
}

func ownershipStore(t *testing.T) (*Store, context.Context) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source) VALUES('team_a','A','console'),('team_b','B','console')`); err != nil {
		t.Fatal(err)
	}
	return s, ctx
}

func TestOwnershipPostgresBindingRules(t *testing.T) {
	s, ctx := ownershipStore(t)
	admin := ownershipUser(t, s, ctx, "admin")
	member := ownershipUser(t, s, ctx, "team_admin", "team_a")
	outsider := ownershipUser(t, s, ctx, "team_viewer", "team_b")
	w, err := s.CreateWorkload(ctx, "wl_"+strings.Repeat("a", 24), "team_a", WorkloadInput{Name: "Billing agent", Responsible: member}, "req-w")
	if err != nil || w.Source != "console" || w.Status != "active" || w.ResponsibleState != "active" || w.Version != 0 {
		t.Fatal(w, err)
	}
	other, err := s.CreateWorkload(ctx, "wl_"+strings.Repeat("b", 24), "team_b", WorkloadInput{Name: "Other"}, "req-w2")
	if err != nil {
		t.Fatal(err)
	}
	// Valid owners: workload of the key team, team-scoped member, global user.
	for i, owner := range []*config.KeyOwner{{Kind: "workload", ID: w.ID}, {Kind: "user", ID: member}, {Kind: "user", ID: admin}, nil} {
		if _, err = ownershipKey(t, s, ctx, "sa_ok"+string(rune('a'+i)), "team_a", owner); err != nil {
			t.Fatal(i, err)
		}
	}
	// Inverse cases: cross-team workload, scoped user outside the team, unknown
	// and disabled references never bind and never create the key.
	for i, owner := range []*config.KeyOwner{{Kind: "workload", ID: other.ID}, {Kind: "user", ID: outsider}, {Kind: "user", ID: "usr_" + strings.Repeat("0", 32)}, {Kind: "workload", ID: "wl_" + strings.Repeat("c", 24)}} {
		if _, err = ownershipKey(t, s, ctx, "sa_bad"+string(rune('a'+i)), "team_a", owner); !errors.Is(err, ErrOwnerInvalid) {
			t.Fatal(i, err)
		}
	}
	var leaked int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_managed_keys WHERE id LIKE 'sa_bad%'`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatal("rejected owner created a key", leaked, err)
	}
	if _, err = s.UpdateWorkload(ctx, w.ID, WorkloadInput{Name: "Billing agent", Responsible: member, Disabled: true}, 0, "req-disable"); err != nil {
		t.Fatal(err)
	}
	if _, err = ownershipKey(t, s, ctx, "sa_disabled", "team_a", &config.KeyOwner{Kind: "workload", ID: w.ID}); !errors.Is(err, ErrOwnerInvalid) {
		t.Fatal("disabled workload accepted new binding", err)
	}
	// A disabled workload is not a credential: its existing keys keep working.
	key, err := s.LookupManagedKey(ctx, ownershipDigest("sa_oka"))
	if err != nil || key == nil || key.Owner == nil || key.Owner.Kind != "workload" || key.Owner.ID != w.ID {
		t.Fatal("lookup must return the bound owner", key, err)
	}
	if _, err = s.UpdateWorkload(ctx, w.ID, WorkloadInput{Name: "Billing agent"}, 0, "req-stale"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale workload version accepted", err)
	}
	if _, err = s.UpdateWorkload(ctx, w.ID, WorkloadInput{Name: "x"}, 1, "req-short"); !errors.Is(err, ErrInventoryFilter) {
		t.Fatal("invalid name accepted", err)
	}
	var actions []string
	if err = s.pool.QueryRow(ctx, `SELECT array_agg(action ORDER BY id) FROM gateway_identity_audit WHERE target_id=$1`, w.ID).Scan(&actions); err != nil || strings.Join(actions, ",") != "workload.create,workload.disable" {
		t.Fatal(actions, err)
	}
}

func ownershipDigest(id string) []byte {
	digest := sha256.Sum256([]byte("secret-" + id))
	return digest[:]
}

func TestOwnershipPostgresRebindVersionAndKillSwitch(t *testing.T) {
	s, ctx := ownershipStore(t)
	member := ownershipUser(t, s, ctx, "user", "team_a")
	w, err := s.CreateWorkload(ctx, "wl_"+strings.Repeat("d", 24), "team_a", WorkloadInput{Name: "Agent"}, "req-w")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ownershipKey(t, s, ctx, "sa_one", "team_a", nil); err != nil {
		t.Fatal(err)
	}
	if _, err = ownershipKey(t, s, ctx, "sa_two", "team_a", &config.KeyOwner{Kind: "workload", ID: w.ID}); err != nil {
		t.Fatal(err)
	}
	// Two writers with the same observed version: exactly one wins.
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, owner := range []*config.KeyOwner{{Kind: "workload", ID: w.ID}, {Kind: "user", ID: member}} {
		wg.Add(1)
		go func(owner *config.KeyOwner) {
			defer wg.Done()
			_, e := s.SetManagedKeyOwner(ctx, "sa_one", owner, 0, nil, "req-race")
			results <- e
		}(owner)
	}
	wg.Wait()
	close(results)
	wins, conflicts := 0, 0
	for e := range results {
		switch {
		case e == nil:
			wins++
		case errors.Is(e, ErrConflict):
			conflicts++
		default:
			t.Fatal(e)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatal("rebind race", wins, conflicts)
	}
	k, err := s.SetManagedKeyOwner(ctx, "sa_one", nil, 1, nil, "req-clear")
	if err != nil || k.Owner != nil || k.OwnerVersion != 2 {
		t.Fatal("clear owner", k, err)
	}
	if _, err = s.SetManagedKeyOwner(ctx, "sa_one", &config.KeyOwner{Kind: "user", ID: member}, 2, nil, "req-user"); err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteWorkload(ctx, w.ID, "req-del"); !errors.Is(err, ErrWorkloadInUse) {
		t.Fatal("deleted workload with active keys", err)
	}
	// Kill switch revokes owned managed keys only, then deletion is allowed.
	revoked, err := s.RevokeWorkloadKeys(ctx, w.ID, "req-kill")
	if err != nil || len(revoked) != 1 || revoked[0] != "sa_two" {
		t.Fatal(revoked, err)
	}
	if key, err := s.LookupManagedKey(ctx, ownershipDigest("sa_two")); err != nil || key != nil {
		t.Fatal("revoked key still authenticates", key, err)
	}
	if key, err := s.LookupManagedKey(ctx, ownershipDigest("sa_one")); err != nil || key == nil || key.Owner.Kind != "user" {
		t.Fatal("unrelated key was revoked", key, err)
	}
	if err = s.DeleteWorkload(ctx, w.ID, "req-del2"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.Workload(ctx, w.ID, nil); !errors.Is(err, ErrIdentityNotFound) {
		t.Fatal("deleted workload readable", err)
	}
	// Deleting the team removes its remaining workloads in the same transaction.
	w2, err := s.CreateWorkload(ctx, "wl_"+strings.Repeat("e", 24), "team_a", WorkloadInput{Name: "Later"}, "req-w3")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_teams SET source='console' WHERE id='team_a'`); err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteTeam(ctx, "team_a", "req-team"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.Workload(ctx, w2.ID, nil); !errors.Is(err, ErrIdentityNotFound) {
		t.Fatal("workload of deleted team readable", err)
	}
}

func TestOwnershipPostgresListScopeAndCounts(t *testing.T) {
	s, ctx := ownershipStore(t)
	for i := 0; i < 3; i++ {
		id := "wl_" + strings.Repeat(string(rune('a'+i)), 24)
		if _, err := s.CreateWorkload(ctx, id, "team_a", WorkloadInput{Name: "50%_ agent " + string(rune('a'+i))}, "req"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CreateWorkload(ctx, "wl_"+strings.Repeat("f", 24), "team_b", WorkloadInput{Name: "foreign", Disabled: true}, "req"); err != nil {
		t.Fatal(err)
	}
	page, err := s.ListWorkloads(ctx, WorkloadFilter{Status: "all", Limit: 2})
	if err != nil || page.Total != 4 || len(page.Items) != 2 {
		t.Fatal(page, err)
	}
	page, err = s.ListWorkloads(ctx, WorkloadFilter{Status: "active", Limit: 10, TeamIDs: []string{"team_b"}})
	if err != nil || page.Total != 0 || len(page.Items) != 0 {
		t.Fatal("scope or status bypass", page, err)
	}
	page, err = s.ListWorkloads(ctx, WorkloadFilter{Status: "all", Limit: 10, Search: "%_ agent b"})
	if err != nil || page.Total != 1 || page.Items[0].ID != "wl_"+strings.Repeat("b", 24) {
		t.Fatal("literal search", page, err)
	}
	for _, f := range []WorkloadFilter{{Status: "all"}, {Status: "x", Limit: 1}, {Status: "all", Limit: 1, Offset: 10001}, {Status: "all", Limit: 1, Search: "\x00"}} {
		if _, err = s.ListWorkloads(ctx, f); !errors.Is(err, ErrInventoryFilter) {
			t.Fatal("invalid filter accepted", f, err)
		}
	}
}

func TestOwnershipPostgresDeclaredWorkloads(t *testing.T) {
	s, ctx := ownershipStore(t)
	user := ownershipUser(t, s, ctx, "viewer")
	c := &config.Config{Workloads: []config.Workload{{ID: "billing", Team: "team_yaml", Name: "Billing", Responsible: user}}, Keys: []config.Key{{ID: "yaml_key", Team: "team_yaml", Owner: &config.KeyOwner{Kind: "user", ID: user}}}}
	if err := s.EnsureDeclaredWorkloads(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureDeclaredWorkloads(ctx, c); err != nil {
		t.Fatal("reconcile must be idempotent", err)
	}
	w, _, err := s.Workload(ctx, "billing", nil)
	if err != nil || w.Source != "yaml" || w.Team != "team_yaml" || w.Version != 0 {
		t.Fatal("unchanged reconcile bumped version or lost source", w, err)
	}
	if _, err = s.UpdateWorkload(ctx, "billing", WorkloadInput{Name: "Edited"}, 0, "req"); !errors.Is(err, ErrIdentityDeclared) {
		t.Fatal("YAML workload edited in console", err)
	}
	moved := *c
	moved.Workloads = []config.Workload{{ID: "billing", Team: "team_a", Name: "Billing"}}
	if err = s.EnsureDeclaredWorkloads(ctx, &moved); err == nil {
		t.Fatal("declared workload changed team")
	}
	unknown := *c
	unknown.Keys = []config.Key{{ID: "k", Team: "team_yaml", Owner: &config.KeyOwner{Kind: "user", ID: "usr_" + strings.Repeat("9", 32)}}}
	if err = s.EnsureDeclaredWorkloads(ctx, &unknown); err == nil || !strings.Contains(err.Error(), "unknown console user") {
		t.Fatal("YAML must not reference or create unknown users", err)
	}
	if err = s.EnsureDeclaredWorkloads(ctx, &config.Config{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.Workload(ctx, "billing", nil); !errors.Is(err, ErrIdentityNotFound) {
		t.Fatal("removed YAML workload still active", err)
	}
	if err = s.EnsureDeclaredWorkloads(ctx, c); err != nil {
		t.Fatal(err)
	}
	if w, _, err = s.Workload(ctx, "billing", nil); err != nil || w.Version != 2 {
		t.Fatal("redeclared workload restored with new version", w, err)
	}
}

func TestOwnershipPostgresUsageCaptureAndReceipts(t *testing.T) {
	s, ctx := ownershipStore(t)
	// Legacy fingerprints: an ownerless event serializes exactly as before.
	raw, _ := json.Marshal(UsageEvent{KeyID: "k"})
	if strings.Contains(string(raw), "owner") {
		t.Fatal("ownerless event changed its fingerprint input", string(raw))
	}
	owned := UsageEvent{At: time.Now(), RequestID: "r-owned", KeyID: "sa_x", Team: "team_a", Operation: "chat", Model: "m", Status: 200, OwnerKind: "workload", OwnerID: "wl_" + strings.Repeat("a", 24)}
	if err := s.Record(ctx, owned); err != nil {
		t.Fatal(err)
	}
	legacy := owned
	legacy.RequestID, legacy.OwnerKind, legacy.OwnerID = "r-legacy", "", ""
	if err := s.Record(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	from, to := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	page, err := s.ListUsage(ctx, LogFilter{Filter: Filter{From: from, To: to}, Status: "all", Limit: 10, OwnerKind: "workload", OwnerID: owned.OwnerID})
	if err != nil || len(page.Items) != 1 || page.Items[0].RequestID != "r-owned" || page.Items[0].OwnerID != owned.OwnerID {
		t.Fatal("owner filter", page, err)
	}
	if _, err = s.ListUsage(ctx, LogFilter{Filter: Filter{From: from, To: to}, Status: "all", Limit: 10, OwnerKind: "workload"}); !errors.Is(err, ErrConflict) {
		t.Fatal("half owner filter accepted", err)
	}
	e, err := s.Request(ctx, "r-legacy")
	if err != nil || e.OwnerKind != "" || e.OwnerID != "" {
		t.Fatal("legacy event gained an owner", e, err)
	}
	// A durable receipt fixes the owner at acceptance; finalizing with another
	// owner (for example after a rebind) is a conflict, never a silent rewrite.
	id := hex.EncodeToString(ownershipDigest("receipt")[:16])
	begin := owned
	begin.RequestID, begin.Organization = "r-durable", "original-organization"
	if err = s.BeginDurableUsage(ctx, id, begin, nil); err != nil {
		t.Skip("durable usage requires fsync on the test database:", err)
	}
	rebound := begin
	rebound.OwnerKind, rebound.OwnerID = "user", "usr_"+strings.Repeat("1", 32)
	if err = s.FinalizeDurableUsage(ctx, id, rebound, nil, false); !errors.Is(err, ErrConflict) {
		t.Fatal("receipt owner rewritten", err)
	}
	foreign := begin
	foreign.Organization = "another-organization"
	if err = s.FinalizeDurableUsage(ctx, id, foreign, nil, false); !errors.Is(err, ErrConflict) {
		t.Fatal("receipt organization rewritten", err)
	}
	if err = s.FinalizeDurableUsage(ctx, id, begin, nil, false); err != nil {
		t.Fatal(err)
	}
	if e, err = s.Request(ctx, "r-durable"); err != nil || e.OwnerID != owned.OwnerID {
		t.Fatal("durable event lost owner", e, err)
	}
	// The client-declared end user is fixed at acceptance the same way.
	id2 := hex.EncodeToString(ownershipDigest("receipt-end-user")[:16])
	declared := begin
	declared.RequestID, declared.EndUser = "r-end-user", "alice"
	if err = s.BeginDurableUsage(ctx, id2, declared, nil); err != nil {
		t.Fatal(err)
	}
	other := declared
	other.EndUser = "mallory"
	if err = s.FinalizeDurableUsage(ctx, id2, other, nil, false); !errors.Is(err, ErrConflict) {
		t.Fatal("receipt end user rewritten", err)
	}
	ms := int64(42)
	declared.TTFBMS = &ms
	if err = s.FinalizeDurableUsage(ctx, id2, declared, nil, false); err != nil {
		t.Fatal(err)
	}
	if e, err = s.Request(ctx, "r-end-user"); err != nil || e.EndUser != "alice" || e.TTFBMS == nil || *e.TTFBMS != 42 {
		t.Fatal("durable event lost end user or timing", e, err)
	}
}

// The creation time chosen when a key is issued is the one stored, so the
// one-time answer and the inventory agree; without one, the database sets it.
// The quickstart validation found the answer showing the zero time.
func TestManagedKeyCreationTimeIsStoredAsChosenPostgres(t *testing.T) {
	s, ctx := ownershipStore(t)
	expiry := time.Now().Add(time.Hour)
	chosen := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	for _, k := range []ManagedKey{
		{ID: "sa_created_chosen", CreatedAt: chosen},
		{ID: "sa_created_default"},
	} {
		k.Alias, k.Kind, k.Principal, k.Team, k.AllowedModels, k.Scopes, k.ExpiresAt = k.ID, "service_account", "svc", "team_a", []string{"*"}, []string{"route:chat"}, &expiry
		var version int64
		if err := s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256([]byte("secret-" + k.ID))
		if err := s.CreateManagedKey(ctx, k, digest[:], "req-"+k.ID, version); err != nil {
			t.Fatal(err)
		}
	}
	keys, err := s.ListManagedKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]time.Time{}
	for _, k := range keys {
		found[k.ID] = k.CreatedAt
	}
	if !found["sa_created_chosen"].Equal(chosen) {
		t.Fatalf("chosen creation time %v stored as %v", chosen, found["sa_created_chosen"])
	}
	if got := found["sa_created_default"]; got.IsZero() || time.Since(got) > time.Minute {
		t.Fatalf("default creation time %v", got)
	}
}
