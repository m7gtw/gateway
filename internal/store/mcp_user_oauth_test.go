package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func mcpRefreshExpiring(t MCPUserToken) bool {
	return t.Status == "active" && t.ExpiresAt != nil && time.Until(*t.ExpiresAt) < time.Minute
}

// mcpRefreshFixture stores one expiring grant per user and returns the IDs.
func mcpRefreshFixture(t *testing.T, s *Store, ctx context.Context, users int) []string {
	t.Helper()
	ids := make([]string, users)
	for i := range ids {
		digest := sha256.Sum256([]byte(fmt.Sprintf("mcp-refresh-%d-%d", i, time.Now().UnixNano())))
		u, err := s.CreateConsoleUser(ctx, fmt.Sprintf("MCP refresh %d", i), "viewer", nil, digest[:], "test", "mcp-refresh-user")
		if err != nil {
			t.Fatal(err)
		}
		soon := time.Now().Add(10 * time.Second)
		if err = s.SaveMCPUserToken(ctx, MCPUserToken{UserID: u.ID, ServerID: "docs", Issuer: "https://as.example", AccessCT: []byte("access-old"), RefreshCT: []byte("refresh-old"), ExpiresAt: &soon}, "mcp-refresh-save"); err != nil {
			t.Fatal(err)
		}
		ids[i] = u.ID
	}
	return ids
}

func refreshedToken(access string) MCPUserToken {
	later := time.Now().Add(time.Hour)
	return MCPUserToken{AccessCT: []byte(access), RefreshCT: []byte("refresh-new"), ExpiresAt: &later}
}

// The refresh used to keep a transaction with FOR UPDATE open while the
// callback called the authorization server, pinning one pool connection per
// refreshing grant. With as many slow refreshes as pool connections, every
// other query waited for the authorization server.
func TestMCPUserTokenRefreshHoldsNoConnectionDuringNetwork(t *testing.T) {
	s, ctx := inventoryTestStore(t) // pool of four connections
	users := mcpRefreshFixture(t, s, ctx, 4)
	entered, release := make(chan struct{}, len(users)), make(chan struct{})
	var wg sync.WaitGroup
	for _, user := range users {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.RefreshMCPUserToken(ctx, user, "docs", mcpRefreshExpiring, func(context.Context, MCPUserToken) (MCPUserToken, error) {
				entered <- struct{}{}
				<-release
				return refreshedToken("access-new"), nil
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	for range users {
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			close(release)
			t.Fatal("refreshes did not start")
		}
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	_, err := s.MCPUserToken(probe, users[0], "docs")
	cancel()
	close(release)
	wg.Wait()
	if err != nil {
		t.Fatal("the pool was exhausted by refreshes waiting on the network:", err)
	}
	for _, user := range users {
		got, err := s.MCPUserToken(ctx, user, "docs")
		if err != nil || string(got.AccessCT) != "access-new" || got.Status != "active" {
			t.Fatal(got, err)
		}
	}
}

// A timeout, 5xx or network failure is not a revoked grant. The old
// code marked the connection needs_reauth on any error, forcing every user
// to reconnect after a brief authorization server outage.
func TestMCPUserTokenRefreshTransientFailureKeepsGrant(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	user := mcpRefreshFixture(t, s, ctx, 1)[0]
	transient := errors.New("token endpoint timed out")
	got, err := s.RefreshMCPUserToken(ctx, user, "docs", mcpRefreshExpiring, func(context.Context, MCPUserToken) (MCPUserToken, error) {
		return MCPUserToken{}, transient
	})
	if !errors.Is(err, transient) || got.Status != "active" {
		t.Fatal(got.Status, err)
	}
	stored, err := s.MCPUserToken(ctx, user, "docs")
	if err != nil || stored.Status != "active" || string(stored.RefreshCT) != "refresh-old" {
		t.Fatal("transient failure changed the grant", stored, err)
	}
	// The claim was released: the next caller refreshes at once.
	calls := 0
	got, err = s.RefreshMCPUserToken(ctx, user, "docs", mcpRefreshExpiring, func(context.Context, MCPUserToken) (MCPUserToken, error) {
		calls++
		return refreshedToken("access-retry"), nil
	})
	if err != nil || calls != 1 || string(got.AccessCT) != "access-retry" || got.Status != "active" {
		t.Fatal(calls, got, err)
	}
}

func TestMCPUserTokenRefreshRevokedGrantNeedsReauth(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	user := mcpRefreshFixture(t, s, ctx, 1)[0]
	got, err := s.RefreshMCPUserToken(ctx, user, "docs", mcpRefreshExpiring, func(context.Context, MCPUserToken) (MCPUserToken, error) {
		return MCPUserToken{}, fmt.Errorf("%w: invalid_grant", ErrMCPGrantRevoked)
	})
	if !errors.Is(err, ErrMCPGrantRevoked) || got.Status != "needs_reauth" {
		t.Fatal(got.Status, err)
	}
	if stored, err := s.MCPUserToken(ctx, user, "docs"); err != nil || stored.Status != "needs_reauth" {
		t.Fatal(stored.Status, err)
	}
	// A grant that needs reauthorization is not refreshed again.
	if _, err = s.RefreshMCPUserToken(ctx, user, "docs", mcpRefreshExpiring, func(context.Context, MCPUserToken) (MCPUserToken, error) {
		t.Fatal("refreshed a grant that needs reauthorization")
		return MCPUserToken{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	// Reconnecting makes it active again.
	if err = s.SaveMCPUserToken(ctx, MCPUserToken{UserID: user, ServerID: "docs", Issuer: "https://as.example", AccessCT: []byte("access-reconnected")}, "mcp-refresh-reconnect"); err != nil {
		t.Fatal(err)
	}
	if stored, err := s.MCPUserToken(ctx, user, "docs"); err != nil || stored.Status != "active" {
		t.Fatal(stored.Status, err)
	}
}

// Concurrent callers on one grant call the authorization server once: the
// others see the claim and get ErrMCPRefreshBusy, or the new token when they
// arrive after it was stored.
func TestMCPUserTokenRefreshConcurrentCallersRefreshOnce(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	user := mcpRefreshFixture(t, s, ctx, 1)[0]
	var calls atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got, err := s.RefreshMCPUserToken(ctx, user, "docs", mcpRefreshExpiring, func(context.Context, MCPUserToken) (MCPUserToken, error) {
				calls.Add(1)
				time.Sleep(200 * time.Millisecond)
				return refreshedToken("access-once"), nil
			})
			switch {
			case errors.Is(err, ErrMCPRefreshBusy):
				if got.Status != "active" {
					t.Error("busy returned a non-active grant", got.Status)
				}
			case err != nil:
				t.Error(err)
			case string(got.AccessCT) != "access-once":
				t.Error("unexpected token", string(got.AccessCT))
			}
		}()
	}
	close(start)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("refresh calls", calls.Load())
	}
}

// A reconnect while a refresh is in flight wins: the refresher's late result
// never overwrites the new grant.
func TestMCPUserTokenRefreshDoesNotOverwriteReconnect(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	user := mcpRefreshFixture(t, s, ctx, 1)[0]
	_, err := s.RefreshMCPUserToken(ctx, user, "docs", mcpRefreshExpiring, func(context.Context, MCPUserToken) (MCPUserToken, error) {
		if err := s.SaveMCPUserToken(ctx, MCPUserToken{UserID: user, ServerID: "docs", Issuer: "https://as.example", AccessCT: []byte("access-reconnected")}, "mcp-refresh-reconnect"); err != nil {
			t.Error(err)
		}
		return refreshedToken("access-stale"), nil
	})
	if err != nil {
		t.Fatal(err) // the reconnected grant does not expire, so it is returned as current
	}
	stored, err := s.MCPUserToken(ctx, user, "docs")
	if err != nil || string(stored.AccessCT) != "access-reconnected" {
		t.Fatal("late refresh overwrote the reconnect", string(stored.AccessCT), err)
	}
	// A disconnect during the refresh is final too.
	user = mcpRefreshFixture(t, s, ctx, 1)[0]
	_, err = s.RefreshMCPUserToken(ctx, user, "docs", mcpRefreshExpiring, func(context.Context, MCPUserToken) (MCPUserToken, error) {
		if err := s.DeleteMCPUserToken(ctx, user, "docs", "mcp-refresh-delete"); err != nil {
			t.Error(err)
		}
		return refreshedToken("access-stale"), nil
	})
	if !errors.Is(err, ErrIdentityNotFound) {
		t.Fatal(err)
	}
	if _, err = s.MCPUserToken(ctx, user, "docs"); !errors.Is(err, ErrIdentityNotFound) {
		t.Fatal("late refresh resurrected a deleted grant", err)
	}
}

// A refresher that crashed leaves a claim behind; once the lease runs out
// another caller takes over. A caller whose context is cancelled mid-refresh
// still releases its claim.
func TestMCPUserTokenRefreshClaimLeaseAndCancellation(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	user := mcpRefreshFixture(t, s, ctx, 1)[0]
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_mcp_user_tokens SET refresh_claim='crashed',refresh_claim_until=clock_timestamp()+interval '1 minute' WHERE user_id=$1`, user); err != nil {
		t.Fatal(err)
	}
	got, err := s.RefreshMCPUserToken(ctx, user, "docs", mcpRefreshExpiring, func(context.Context, MCPUserToken) (MCPUserToken, error) {
		t.Fatal("refreshed while another caller held a live claim")
		return MCPUserToken{}, nil
	})
	if !errors.Is(err, ErrMCPRefreshBusy) || string(got.AccessCT) != "access-old" {
		t.Fatal(got, err)
	}
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_mcp_user_tokens SET refresh_claim_until=clock_timestamp()-interval '1 second' WHERE user_id=$1`, user); err != nil {
		t.Fatal(err)
	}
	if got, err = s.RefreshMCPUserToken(ctx, user, "docs", mcpRefreshExpiring, func(context.Context, MCPUserToken) (MCPUserToken, error) {
		return refreshedToken("access-after-lease"), nil
	}); err != nil || string(got.AccessCT) != "access-after-lease" {
		t.Fatal(got, err)
	}

	user = mcpRefreshFixture(t, s, ctx, 1)[0]
	cctx, cancel := context.WithCancel(ctx)
	_, err = s.RefreshMCPUserToken(cctx, user, "docs", mcpRefreshExpiring, func(rctx context.Context, _ MCPUserToken) (MCPUserToken, error) {
		cancel()
		<-rctx.Done()
		return MCPUserToken{}, rctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var claim *string
	if err = s.pool.QueryRow(ctx, `SELECT refresh_claim FROM gateway_mcp_user_tokens WHERE user_id=$1`, user).Scan(&claim); err != nil || claim != nil {
		t.Fatal("cancelled refresh kept its claim", claim, err)
	}
	if stored, err := s.MCPUserToken(ctx, user, "docs"); err != nil || stored.Status != "active" {
		t.Fatal("cancellation marked the grant", stored.Status, err)
	}
}

func TestMCPUserTokenRefreshEdgeCases(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.RefreshMCPUserToken(ctx, "missing", "docs", mcpRefreshExpiring, func(context.Context, MCPUserToken) (MCPUserToken, error) {
		t.Fatal("refreshed a missing grant")
		return MCPUserToken{}, nil
	}); !errors.Is(err, ErrIdentityNotFound) {
		t.Fatal(err)
	}
	// A grant that is not expiring is returned without a claim or a call.
	user := mcpRefreshFixture(t, s, ctx, 1)[0]
	later := time.Now().Add(time.Hour)
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_mcp_user_tokens SET expires_at=$2 WHERE user_id=$1`, user, later); err != nil {
		t.Fatal(err)
	}
	got, err := s.RefreshMCPUserToken(ctx, user, "docs", mcpRefreshExpiring, func(context.Context, MCPUserToken) (MCPUserToken, error) {
		t.Fatal("refreshed a fresh grant")
		return MCPUserToken{}, nil
	})
	if err != nil || string(got.AccessCT) != "access-old" {
		t.Fatal(got, err)
	}
	// The migration is idempotent.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err = migrateMCPUserTokenRefreshClaim(ctx, tx); err != nil {
		t.Fatal(err)
	}
}

// TestRecordMCPOAuthClientFirstWins: concurrent records of different
// clients for one server and issuer all return the first recorded, with
// how it was obtained; a repeat changes nothing; only the exact stale
// client named is replaced.
func TestRecordMCPOAuthClientFirstWins(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	const issuer = "https://as.example"
	var wg sync.WaitGroup
	got := make([]MCPOAuthClientRecord, 8)
	start := make(chan struct{})
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			c, err := s.RecordMCPOAuthClient(ctx, "race", issuer, "", MCPOAuthClientRecord{ID: fmt.Sprintf("client-%d", i), SecretCT: []byte(fmt.Sprintf("sealed-%d", i)), Obtained: MCPClientRegistered})
			if err != nil || string(c.SecretCT) != "sealed-"+c.ID[len("client-"):] || c.Obtained != MCPClientRegistered {
				t.Error(err, c)
			}
			got[i] = c
		}()
	}
	close(start)
	wg.Wait()
	for _, c := range got {
		if c.ID != got[0].ID {
			t.Fatalf("clients diverged: %v", got)
		}
	}
	// Idempotent: recording again returns the same row unchanged.
	if c, err := s.RecordMCPOAuthClient(ctx, "race", issuer, "", MCPOAuthClientRecord{ID: "client-late", Obtained: MCPClientMetadataDocument}); err != nil || c.ID != got[0].ID || c.Obtained != MCPClientRegistered {
		t.Fatal("late record replaced the client", c, err)
	}
	// A replace naming another client does not overwrite.
	if c, err := s.RecordMCPOAuthClient(ctx, "race", issuer, "client-not-recorded", MCPOAuthClientRecord{ID: "client-new", Obtained: MCPClientMetadataDocument}); err != nil || c.ID != got[0].ID {
		t.Fatal("replace of a client that is not recorded", c, err)
	}
	// Naming the recorded client replaces exactly it, once, with its kind.
	if c, err := s.RecordMCPOAuthClient(ctx, "race", issuer, got[0].ID, MCPOAuthClientRecord{ID: "client-new", Obtained: MCPClientMetadataDocument}); err != nil || c.ID != "client-new" || c.SecretCT != nil || c.Obtained != MCPClientMetadataDocument {
		t.Fatal("stale replacement", c, err)
	}
	if c, err := s.RecordMCPOAuthClient(ctx, "race", issuer, got[0].ID, MCPOAuthClientRecord{ID: "client-newer", Obtained: MCPClientRegistered}); err != nil || c.ID != "client-new" {
		t.Fatal("a second replacement of the same stale client", c, err)
	}
	// An unknown kind is refused by the schema.
	if _, err := s.RecordMCPOAuthClient(ctx, "race-2", issuer, "", MCPOAuthClientRecord{ID: "client-x", Obtained: "guessed"}); err == nil {
		t.Fatal("unknown kind recorded")
	}
}

// TestMCPOAuthClientKindMigrationPostgres: migration 425 on a database of
// the previous release, whose recorded clients were all registrations
// (one with an ID shaped like a metadata document URL), marks them
// registered and keeps their values; a second run writes nothing; a row a
// previous-release replica writes after the step (no kind) reads as
// registered.
func TestMCPOAuthClientKindMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `ALTER TABLE gateway_mcp_oauth_clients DROP COLUMN obtained;
DELETE FROM gateway_schema_migrations WHERE version=425;
INSERT INTO gateway_mcp_oauth_clients(server_id,issuer,client_id,secret_ct) VALUES
 ('docs','https://as.example','dyn-1','\x0102'),
 ('look','https://as.example','https://gw.example/mcp/oauth/client-metadata.json',NULL)`); err != nil {
		t.Fatal(err)
	}
	type row struct {
		ID, Obtained, Xmin string
		Secret             []byte
	}
	read := func() map[string]row {
		rows, err := s.pool.Query(ctx, `SELECT server_id,client_id,COALESCE(obtained,''),secret_ct,xmin::text FROM gateway_mcp_oauth_clients ORDER BY server_id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]row{}
		for rows.Next() {
			var server string
			var r row
			if err := rows.Scan(&server, &r.ID, &r.Obtained, &r.Secret, &r.Xmin); err != nil {
				t.Fatal(err)
			}
			out[server] = r
		}
		return out
	}
	var after map[string]row
	for run := 1; run <= 2; run++ {
		if err := s.migrate(ctx); err != nil {
			t.Fatal("run", run, err)
		}
		got := read()
		if got["docs"].ID != "dyn-1" || string(got["docs"].Secret) != "\x01\x02" || got["docs"].Obtained != MCPClientRegistered ||
			got["look"].ID != "https://gw.example/mcp/oauth/client-metadata.json" || got["look"].Secret != nil || got["look"].Obtained != MCPClientRegistered {
			t.Fatalf("run %d: %+v", run, got)
		}
		if run == 2 && (got["docs"].Xmin != after["docs"].Xmin || got["look"].Xmin != after["look"].Xmin) {
			t.Fatal("the second run rewrote rows")
		}
		after = got
	}
	// A previous-release replica still serving writes rows without a kind.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_mcp_oauth_clients(server_id,issuer,client_id,secret_ct) VALUES('old','https://as.example','dyn-old','\x03') ON CONFLICT(server_id,issuer) DO UPDATE SET client_id=EXCLUDED.client_id,secret_ct=EXCLUDED.secret_ct,created_at=now()`); err != nil {
		t.Fatal(err)
	}
	if c, err := s.MCPOAuthClient(ctx, "old", "https://as.example"); err != nil || c.ID != "dyn-old" || c.Obtained != MCPClientRegistered {
		t.Fatal("row of a previous-release replica", c, err)
	}
}
