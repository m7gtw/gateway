package store

import (
	"crypto/sha256"
	"errors"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/m7gtw/gateway/internal/config"
	"strings"
	"testing"
)

func quotaCapDigest(v string) []byte { h := sha256.Sum256([]byte(v)); return h[:] }

// Preserve immutable schema101's18→28 DDL proof separately from the current
// production68-charge profile introduced by scope migration123.
func TestQuotaChargeCapacityPostgresUpgradeAndAtomicReservation(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	freshHistory := pendingMigrationHistory(t, ctx, s)
	calendarRestore119(t, s, ctx)
	if _, err := s.pool.Exec(ctx, `ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check;ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=18 AND octet_length(charges::text)<=16384);DELETE FROM gateway_schema_migrations WHERE version=101`); err != nil {
		t.Fatal(err)
	}
	history := pendingMigrationHistory(t, ctx, s)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = migrateQuotaChargeCapacity(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var constraint string
	if err = s.pool.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid='gateway_quota_reservations'::regclass AND conname='gateway_quota_reservations_charges_check'`).Scan(&constraint); err != nil || !strings.Contains(constraint, "<= 28") {
		t.Fatal("immutable101 no longer installs28", err)
	}
	if err = s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	upgraded := pendingMigrationHistory(t, ctx, s)
	for id, stamp := range history {
		if upgraded[id] != stamp {
			t.Fatal("older history changed")
		}
	}
	if len(upgraded) != len(freshHistory) {
		t.Fatal("fresh/upgrade migration count differs")
	}
	var e error
	if e = s.EnsureDeclaredTeams(ctx, []config.Key{{Team: "quota_team"}}); e != nil {
		t.Fatal("declared_team")
	}
	person, e := s.CreateConsoleUser(ctx, "Charge cap user", "user", []string{"quota_team"}, quotaCapDigest("synthetic-quota-person"), "bootstrap_admin", "cap-person")
	if e != nil {
		t.Fatal("active_member")
	}
	key := ManagedKey{ID: "quota_key", Alias: "Quota key", Kind: "virtual", Principal: "cap", Team: "quota_team", AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}}
	if e = s.CreateManagedKey(ctx, key, quotaCapDigest("synthetic-quota-key"), "cap-key", 0); e != nil {
		t.Fatal("managed_key")
	}
	org, e := s.WriteQuotaAccount(ctx, QuotaAccount{Kind: "organization", Name: "Financial org"}, "cap-org")
	if e != nil {
		t.Fatal("financial_organization")
	}
	project, e := s.WriteQuotaAccount(ctx, QuotaAccount{Kind: "project", Name: "Financial project", ParentID: org.ID}, "cap-project")
	if e != nil {
		t.Fatal("financial_project")
	}
	if _, e = s.WriteQuotaAttribution(ctx, QuotaAttribution{KeyID: key.ID, UserID: person.ID, ProjectID: project.ID, OrganizationID: org.ID}, "cap-attribution"); e != nil {
		t.Fatal("explicit_financial_attribution")
	}
	pairs := [][2]string{{"key", key.ID}, {"team", key.Team}, {"model", "public"}, {"user", person.ID}, {"project", project.ID}, {"organization", org.ID}, {"end_user", key.Team}}
	q := config.QuotaConfig{Rates: []config.QuotaRate{{ProviderID: "provider", Model: "upstream", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "cap_approved"}}}
	for _, p := range pairs {
		q.Policies = append(q.Policies, config.QuotaPolicy{ID: "policy_" + p[0], Subject: p[0], SubjectID: p[1], TPM: 100000, TPD: 1000000, BudgetUSD: "1", BudgetPeriod: "day"})
	}
	duplicate := q.Policies[0]
	duplicate.ID = "duplicate_key"
	q.Policies = append(q.Policies, duplicate)
	if e = config.ValidateQuotaConfig(q); e != nil {
		t.Fatal("public_configuration_rejected")
	}
	a := QuotaAdmission{ID: strings.Repeat("b", 32), RequestID: "charge-cap-independent", TraceID: strings.Repeat("c", 32), KeyID: key.ID, TeamID: key.Team, Model: "public", ProviderID: "provider", UpstreamModel: "upstream", Connection: strings.Repeat("a", 64), EndUser: "user_one", InputTokens: 1, OutputTokens: 1, EnforceTPM: true, EnforceTPD: true, EnforceBudget: true}

	before := func() string {
		var value string
		if err := s.pool.QueryRow(ctx, `SELECT json_build_array((SELECT row_to_json(s) FROM gateway_quota_state s WHERE id=1),(SELECT count(*) FROM gateway_quota_counters),(SELECT count(*) FROM gateway_quota_reservations),(SELECT count(*) FROM gateway_quota_approved_rates))::text`).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	// The now-reachable68 profile must roll back all state under a bad67 cap.
	if _, err = s.pool.Exec(ctx, `ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check;ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=67 AND octet_length(charges::text)<=32768)`); err != nil {
		t.Fatal(err)
	}
	original := before()
	_, e = s.ReserveQuota(ctx, q, a)
	var pg *pgconn.PgError
	if !errors.As(e, &pg) || pg.Code != "23514" || pg.ConstraintName != "gateway_quota_reservations_charges_check" {
		t.Fatal("bad67 did not reject reachable68", e)
	}
	if before() != original {
		t.Fatal("failed reservation partially committed")
	}
	if _, err = s.pool.Exec(ctx, `ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check;ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=68 AND octet_length(charges::text)<=32768)`); err != nil {
		t.Fatal(err)
	}
	reservation, e := s.ReserveQuota(ctx, q, a)
	if e != nil || reservation == nil {
		t.Fatal("current68 reservation refused", e)
	}
	var charges, counters, bytes int
	if e = s.pool.QueryRow(ctx, `SELECT jsonb_array_length(charges),octet_length(charges::text),(SELECT count(*) FROM gateway_quota_counters) FROM gateway_quota_reservations WHERE id=$1`, a.ID).Scan(&charges, &bytes, &counters); e != nil || charges != 68 || counters != 68 || bytes > 32768 {
		t.Fatal("reachable68/dedup/bytes failed", e)
	}
	_, e = s.pool.Exec(ctx, `UPDATE gateway_quota_reservations SET charges=charges||jsonb_build_array(charges->0) WHERE id=$1`, a.ID)
	if !errors.As(e, &pg) || pg.Code != "23514" {
		t.Fatal("69th charge accepted")
	}
}
