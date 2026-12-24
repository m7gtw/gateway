package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestUsageValuationExactAndIncomplete(t *testing.T) {
	n := int64(3)
	zero := int64(0)
	negative := int64(-1)
	rate := &RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "0.1", OutputPerMillion: "0.2"}
	cases := []struct {
		name                 string
		input, output        *int64
		reason, state, total string
	}{
		{"exact", &n, &n, "", "known", "0.000000900000000000000000"},
		{"explicitzero", &zero, &zero, "", "known", "0.000000000000000000000000"},
		{"partial", &n, nil, "", "estimated", "0.000000500000000000000000"},
		{"absent", nil, nil, "", "estimated", "0.000000300000000000000000"},
		{"invalid", &negative, &n, "", "estimated", "0.000000700000000000000000"},
		{"stream", &n, &n, "stream_unvalued", "estimated", "0.000000900000000000000000"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := EvaluateUsage(UsageEvent{Status: 200, InputTokens: tc.input, OutputTokens: tc.output, EstimatedInput: 1, EstimatedOutput: 1}, rate, tc.reason)
			if v.State != tc.state {
				t.Fatalf("state=%s", v.State)
			}
			if tc.total == "" {
				if v.AmountUSD != nil {
					t.Fatal("incomplete event has amount")
				}
			} else if v.AmountUSD == nil || *v.AmountUSD != tc.total {
				t.Fatalf("amount=%v", v.AmountUSD)
			}
		})
	}
	if v := EvaluateUsage(UsageEvent{Status: 200, InputTokens: &n, OutputTokens: &n}, nil, ""); v.State != "unknown" || v.AmountUSD != nil {
		t.Fatal("unpriceable request received an amount")
	}
}

// A media answer is priced by its counted units, into the amount
// its unit bills (images output, speech and transcription input).
func TestUsageValuationMediaUnits(t *testing.T) {
	str := func(s string) *string { return &s }
	image := &RateSnapshot{Currency: "USD", Unit: "per_image", UnitPrice: "0.04"}
	v := EvaluateUsage(UsageEvent{Status: 200, MediaUnits: str("2")}, image, "")
	if v.State != "known" || v.Reason != "media_unit_estimate" || v.AmountUSD == nil || *v.AmountUSD != "0.080000000000000000000000" || v.OutputAmountUSD == nil || v.InputAmountUSD != nil {
		t.Fatalf("images %+v", v)
	}
	speech := &RateSnapshot{Currency: "USD", Unit: "per_character", UnitPrice: "0.00008"}
	v = EvaluateUsage(UsageEvent{Status: 200, MediaUnits: str("50")}, speech, "")
	if v.State != "known" || v.AmountUSD == nil || *v.AmountUSD != "0.004000000000000000000000" || v.InputAmountUSD == nil || v.OutputAmountUSD != nil {
		t.Fatalf("speech %+v", v)
	}
	seconds := &RateSnapshot{Currency: "USD", Unit: "per_audio_second", UnitPrice: "0.00007167"}
	if v = EvaluateUsage(UsageEvent{Status: 200, MediaUnits: str("2.5")}, seconds, ""); v.AmountUSD == nil || *v.AmountUSD != "0.000179175000000000000000" {
		t.Fatalf("transcription %+v", v)
	}
	video := &RateSnapshot{Currency: "USD", Unit: "per_video_second", UnitPrice: "0.12"}
	if v = EvaluateUsage(UsageEvent{Status: 202, MediaUnits: str("5")}, video, ""); v.State != "known" || v.AmountUSD == nil || *v.AmountUSD != "0.600000000000000000000000" || v.OutputAmountUSD == nil || v.InputAmountUSD != nil {
		t.Fatalf("video %+v", v)
	}
	// A margin applies to media as to tokens; the base stays visible.
	marked := *image
	marked.MarginPercent = "0.1"
	if v = EvaluateUsage(UsageEvent{Status: 200, MediaUnits: str("1")}, &marked, ""); v.AmountUSD == nil || *v.AmountUSD != "0.044000000000000000000000" || v.BaseAmountUSD == nil {
		t.Fatalf("margin %+v", v)
	}
	for name, tc := range map[string]struct {
		units  *string
		rate   *RateSnapshot
		reason string
	}{
		"no count":  {nil, image, "usage_unreported"},
		"bad count": {str("-1"), image, "invalid_counters"},
		"exponent":  {str("1e3"), image, "invalid_counters"},
	} {
		if v := EvaluateUsage(UsageEvent{Status: 200, MediaUnits: tc.units}, tc.rate, ""); v.State != "estimated" || v.AmountUSD == nil || len(v.Basis) == 0 || !strings.Contains(v.Basis[0], tc.reason) {
			t.Errorf("%s: %+v", name, v)
		}
	}
	for _, rate := range []*RateSnapshot{
		{Currency: "USD", Unit: "per_image", UnitPrice: "x"},
		{Currency: "EUR", Unit: "per_image", UnitPrice: "1"},
	} {
		if v := EvaluateUsage(UsageEvent{Status: 200, MediaUnits: str("1")}, rate, ""); v.State != "unknown" || v.Reason != "rate_unavailable" || v.AmountUSD != nil {
			t.Errorf("media without a comparable USD rate: %+v", v)
		}
	}
	if v := EvaluateUsage(UsageEvent{Status: 500, MediaUnits: str("1")}, image, ""); v.State != "estimated" || v.AmountUSD == nil {
		t.Fatal("failed media answer lacks an estimate", v.Reason)
	}
}

func TestRevalueUsagePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	org, err := s.CreateOrganization(ctx, "Revaluation North", false, nil, "org-north")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := s.CreateOrganization(ctx, "Revaluation South", false, nil, "org-south")
	if err != nil {
		t.Fatal(err)
	}
	team, err := s.CreateTeamInOrganization(ctx, "Revaluation Team", org.ID, "team")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateTeamInOrganization(ctx, "Revaluation Other Team", org.ID, "other-team")
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(t.Name()))
	user, err := s.CreateConsoleUser(ctx, "Revaluer", "team_admin", []string{team.ID}, digest[:], "bootstrap_admin", "create-revaluer")
	if err != nil {
		t.Fatal(err)
	}
	ctx = WithAuditActor(ctx, user.ID)
	var version int64
	if err := s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	proof := &RevaluationProof{Model: "target", Connection: "test-connection", Tokens: config.QuotaTokens{Input: 1000, Output: 500}}
	seed := func(i int, name, teamID, organization, state, reason string) {
		t.Helper()
		event := UsageEvent{At: at, RequestID: name, TraceID: fmt.Sprintf("%032x", i), Team: teamID,
			Organization: organization, Status: 200, Operation: "chat", Model: "alias", Provider: "provider"}
		value := UsageValuation{State: state, Reason: reason}
		if name != "missing-proof" {
			value.RevaluationProof = proof
		}
		if state == "known" {
			amount := "0.25"
			value.AmountUSD = &amount
		}
		if err := s.RecordValuedUsage(ctx, fmt.Sprintf("%032x", i), event, value); err != nil {
			t.Fatal(err)
		}
	}
	seed(1, "priced-later", team.ID, org.ID, "unknown", "rate_unavailable")
	seed(2, "known-cost", team.ID, org.ID, "known", "text_token_estimate")
	seed(3, "partial-cost", team.ID, org.ID, "partial", "partial_counters")
	seed(4, "covered-cost", team.ID, org.ID, "covered", "covered_by_subscription")
	seed(5, "provider-unproven", team.ID, org.ID, "unknown", "provider_usage_unproven")
	seed(6, "cache-hit", team.ID, org.ID, "unknown", "cache_hit")
	seed(7, "foreign-organization", team.ID, foreign.ID, "unknown", "rate_unavailable")
	seed(8, "foreign-team", other.ID, org.ID, "unknown", "rate_unavailable")
	seed(9, "missing-proof", team.ID, org.ID, "unknown", "rate_unavailable")
	// Seed the original proof linked to a formerly unvalued usage event.
	// Its token categories and original checksum must survive apply.
	measurement := QuotaMeasurement{ID: strings.Repeat("a", 32), ProviderID: "provider", UpstreamModel: "target",
		ResponseModel: "target", Connection: "test-connection", InputTokens: 1000, OutputTokens: 500}
	body, err := json.Marshal(measurement)
	if err != nil {
		t.Fatal(err)
	}
	checksum := sha256.Sum256(body)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_measurements(id,body,fingerprint) VALUES($1,$2,$3)`,
		measurement.ID, body, hex.EncodeToString(checksum[:])); err != nil {
		t.Fatal(err)
	}
	oneSend := 1
	if err := s.Record(ctx, UsageEvent{At: at, RequestID: "legacy", TraceID: fmt.Sprintf("%032x", 10),
		Team: team.ID, Organization: org.ID, Status: 200, Attempts: &oneSend, Operation: "chat", Model: "alias", Provider: "provider"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_usage_events SET quota_reservation_id=$1 WHERE request_id='legacy'`, measurement.ID); err != nil {
		t.Fatal(err)
	}
	budgetBefore := revalueQuotaSnapshot(t, s, ctx)
	proofSnapshot := func() string {
		t.Helper()
		var snapshot string
		if err := s.pool.QueryRow(ctx, `SELECT jsonb_build_array(e.event_fingerprint,v.revaluation_proof)::text
FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id='priced-later'`).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	originalProof := proofSnapshot()
	scope := RevalueScope{From: at.Add(-time.Minute), To: at.Add(time.Minute), Team: team.ID, Provider: "provider", Model: "alias"}
	access := RevalueAccess{Scoped: true, UserID: user.ID, Role: "team_admin"}
	run := func(fingerprint string) (RevalueResult, error) {
		return s.RevalueUsage(ctx, scope, access, version, fingerprint, "revalue-request",
			func(digest string) string { return digest },
			func(c RevalueCandidate, _ RevaluePriceRevision) (UsageValuation, string, int64) {
				if c.Proof == nil {
					return UsageValuation{}, "", 0
				}
				e := c.Event
				e.Tokens = &c.Proof.Tokens
				return EvaluateUsage(e, &RateSnapshot{Unit: "per_million_text_tokens", Currency: "USD",
					InputPerMillion: "1", OutputPerMillion: "2", Source: "manual"}, ""), "manual_current", 0
			})
	}
	preview, err := run("")
	if err != nil || preview.Count != 2 || preview.Skipped != 1 || preview.TotalUSD == nil || *preview.TotalUSD != "0.004000000000000000000000" {
		t.Fatalf("preview %+v %v", preview, err)
	}
	get := func(name string) ValuationRow {
		t.Helper()
		row, err := s.RequestValuation(ctx, name, nil)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	if get("priced-later").State != "unknown" || get("legacy").State != "unvalued" {
		t.Fatal("preview wrote valuations")
	}
	result, err := run(preview.Fingerprint)
	if err != nil || result.Added != 1 || result.Changed != 1 || result.Skipped != 1 {
		t.Fatalf("apply %+v %v", result, err)
	}
	for _, name := range []string{"priced-later", "legacy"} {
		row := get(name)
		if row.State != "known" || row.AmountUSD == nil || *row.AmountUSD != "0.002000000000000000000000" ||
			row.Revaluation == nil || row.Revaluation.By != user.ID || row.Revaluation.At.IsZero() || row.Revaluation.Source != "manual_current" {
			t.Fatalf("%s %+v", name, row)
		}
	}
	if row := get("known-cost"); row.AmountUSD == nil || *row.AmountUSD != "0.25" || row.Revaluation != nil {
		t.Fatalf("known valuation changed: %+v", row)
	}
	for name, state := range map[string]string{
		"foreign-organization": "unknown", "foreign-team": "unknown", "partial-cost": "partial",
		"covered-cost": "covered", "provider-unproven": "unknown", "cache-hit": "unknown", "missing-proof": "unknown",
	} {
		if row := get(name); row.State != state || row.Revaluation != nil {
			t.Fatalf("%s changed: %+v", name, row)
		}
	}
	if _, err := run(preview.Fingerprint); !errors.Is(err, ErrConflict) {
		t.Fatalf("original preview remained valid: %v", err)
	}
	again, err := run("")
	if err != nil || again.Count != 0 || again.TotalUSD != nil {
		t.Fatalf("second preview %+v %v", again, err)
	}
	if applied, err := run(again.Fingerprint); err != nil || applied.Added != 0 || applied.Changed != 0 {
		t.Fatalf("second apply %+v %v", applied, err)
	}
	audit, err := s.ListAudit(ctx, AuditFilter{From: at, To: time.Now().Add(time.Minute), Action: "valuation.revalue", Limit: 10})
	if err != nil || len(audit.Items) != 1 || audit.Items[0].Actor != user.ID || audit.Items[0].RequestID != "revalue-request" ||
		!strings.Contains(audit.Items[0].TargetID, `"changed":1`) {
		t.Fatalf("audit %+v %v", audit, err)
	}
	if proofSnapshot() != originalProof {
		t.Fatal("recalculation changed the original event fingerprint or proof")
	}
	if after := revalueQuotaSnapshot(t, s, ctx); after != budgetBefore {
		t.Fatal("recalculation changed budget state or measurement proof")
	}
}

func revalueQuotaSnapshot(t *testing.T, s *Store, ctx context.Context) string {
	t.Helper()
	var snapshot string
	if err := s.pool.QueryRow(ctx, `SELECT jsonb_build_array(
(SELECT jsonb_agg(to_jsonb(m) ORDER BY id) FROM gateway_quota_measurements m),
(SELECT jsonb_agg(to_jsonb(r) ORDER BY id) FROM gateway_quota_reservations r),
(SELECT jsonb_agg(to_jsonb(c) ORDER BY subject,subject_id,dimension,window_start) FROM gateway_quota_counters c))::text`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestUsageRevaluationMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	at := time.Now().UTC()
	event := UsageEvent{At: at, RequestID: "before-revaluation-schema", Operation: "chat", Model: "alias", Provider: "provider", Status: 200}
	eventID := strings.Repeat("1", 32)
	amount := "0.000025"
	valuation := UsageValuation{State: "known", Reason: "text_token_estimate", AmountUSD: &amount}
	if err := s.RecordValuedUsage(ctx, eventID, event, valuation); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		var row string
		if err := s.pool.QueryRow(ctx, `SELECT jsonb_build_array(e.event_fingerprint,v.amount_usd,v.revaluation_proof,v.revaluation)::text
FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.internal_event_id=$1`, eventID).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	before := snapshot()
	if _, err := s.pool.Exec(ctx, `ALTER TABLE gateway_usage_valuations DROP COLUMN revaluation_proof, DROP COLUMN revaluation;
DELETE FROM gateway_schema_migrations WHERE version=458`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	history := pendingMigrationHistory(t, ctx, s)
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if again := pendingMigrationHistory(t, ctx, s); history[458] == "" || again[458] != history[458] || snapshot() != before {
		t.Fatal("migration altered an original valuation or ran a second time")
	}
}

func TestEstimatedUsageSpendPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	org, err := s.CreateOrganization(ctx, "Estimated spend", false, nil, "estimated-org")
	if err != nil {
		t.Fatal(err)
	}
	team, err := s.CreateTeamInOrganization(ctx, "Estimated spend", org.ID, "estimated-team")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateOrganization(ctx, "Other spend", false, nil, "other-org")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Second)
	for i, tc := range []struct{ state, amount, organization string }{
		{"known", "0.25", org.ID}, {"estimated", "0.75", org.ID}, {"estimated", "4.00", other.ID},
	} {
		id := fmt.Sprintf("%032x", i+1)
		e := UsageEvent{At: at, RequestID: id, Team: team.ID, Organization: tc.organization, Status: 200, Operation: "chat"}
		v := UsageValuation{State: tc.state, Reason: "text_token_estimate", AmountUSD: &tc.amount}
		if tc.state == "estimated" {
			v.Reason, v.Basis = "same_provider_price_estimate", []string{"same provider rate"}
		}
		if err := s.RecordValuedUsage(ctx, id, e, v); err != nil {
			t.Fatal(err)
		}
	}
	report, err := s.UsageValuations(ctx, Filter{From: at.Add(-time.Second), To: at.Add(time.Second), Team: team.ID}, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if report.KnownAmountUSD == nil || trimDecimal(*report.KnownAmountUSD) != "1" || report.Coverage.Known != 1 ||
		report.Coverage.Estimated != 1 || report.Coverage.EstimatedShare == nil || trimDecimal(*report.Coverage.EstimatedShare) != "0.75" {
		t.Fatalf("scoped estimated spend: %+v", report)
	}
	if len(report.Items) != 2 || report.Items[0].State != "estimated" || len(report.Items[0].Basis) != 1 {
		t.Fatalf("scoped items did not preserve estimate provenance: %+v", report.Items)
	}
}

func TestEstimatedValuationMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	eventID := strings.Repeat("c", 32)
	event := UsageEvent{At: time.Now().UTC(), RequestID: "estimated-migration", Status: 200, Operation: "chat"}
	amount := "0.25"
	if err := s.RecordValuedUsage(ctx, eventID, event, UsageValuation{State: "known", Reason: "text_token_estimate", AmountUSD: &amount}); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		var value string
		err := s.pool.QueryRow(ctx, `SELECT jsonb_build_array(e.event_fingerprint,v.state,v.amount_usd)::text
FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.internal_event_id=$1`, eventID).Scan(&value)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := snapshot()
	_, err := s.pool.Exec(ctx, `ALTER TABLE gateway_usage_valuations
 DROP CONSTRAINT gateway_usage_valuations_state_check, DROP CONSTRAINT gateway_usage_valuations_amount_check,
 DROP CONSTRAINT gateway_usage_valuations_basis_check, DROP COLUMN basis,
 ADD CONSTRAINT gateway_usage_valuations_state_check CHECK(state IN ('known','partial','unknown','covered')),
 ADD CHECK((state='known')=(amount_usd IS NOT NULL));
ALTER TABLE gateway_usage_charge_lines
 DROP CONSTRAINT gateway_usage_charge_lines_state_check, DROP CONSTRAINT gateway_usage_charge_lines_priced_check,
 DROP CONSTRAINT gateway_usage_charge_lines_basis_check, DROP COLUMN basis,
 ADD CHECK(state IN ('known','unknown')), ADD CHECK((state='known')=(amount_usd IS NOT NULL));
DELETE FROM gateway_schema_migrations WHERE version IN (462,463)`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	history := pendingMigrationHistory(t, ctx, s)
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	again := pendingMigrationHistory(t, ctx, s)
	for _, version := range []int{462, 463} {
		if history[version] == "" || history[version] != again[version] {
			t.Fatalf("migration %d was absent or ran twice", version)
		}
	}
	if snapshot() != before {
		t.Fatal("migration changed the original exact valuation")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_usage_valuations SET state='estimated'`); err == nil {
		t.Fatal("migration admitted an estimated value without its basis")
	}
}

func TestValuationBackfillAddsAmountAndAuditsOnce(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_organizations(id,name,source) VALUES('org_a','A','console'),('org_b','B','console');
INSERT INTO gateway_quota_reservations(id,request_id,trace_id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,charges,organization_id)
VALUES(repeat('a',32),'recovery','recovery','key','platform','alias','matching','retained','reserved',3,100,'[]','org_a'),
      (repeat('b',32),'recovery','recovery','key','platform','alias','foreign','foreign','reserved',3,200,'[]','org_b');
INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,error_code,quota_reservation_id,organization_id,input_tokens,output_tokens)
VALUES(now(),'recovered-matching','recovery','app','key','platform','chat','alias','',502,1,'outcome_indeterminate',repeat('a',32),'org_a',3,2),
      (now(),'recovered-foreign','recovery','app','key','platform','chat','alias','',502,1,'outcome_indeterminate',repeat('b',32),'org_a',3,2)`); err != nil {
		t.Fatal(err)
	}
	in, out := int64(3), int64(2)
	e := UsageEvent{At: time.Now(), RequestID: "backfill", TraceID: "backfill", Principal: "app", KeyID: "key",
		Team: "platform", Operation: "chat", Model: "alias", Provider: "provider", Status: 200, InputTokens: &in, OutputTokens: &out}
	if err := s.Record(ctx, e); err != nil {
		t.Fatal(err)
	}
	rate := &RateSnapshot{ProviderID: "provider", ModelID: "upstream", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}
	resolve := func(row ValuationBackfillRow) (UsageValuation, string) {
		switch row.Event.RequestID {
		case "recovered-matching":
			if row.ReservedProvider != "matching" || row.ProviderModel != "retained" || row.ReservedAmount == nil {
				t.Fatalf("recovery lost its own reservation: %+v", row)
			}
		case "recovered-foreign":
			if row.ReservedProvider != "" || row.ProviderModel != "" || row.ReservedAmount != nil {
				t.Fatalf("recovery borrowed reservation evidence from another organization: %+v", row)
			}
			return UsageValuation{}, ""
		}
		row.Event.Status = 200
		v := EvaluateUsage(row.Event, rate, "")
		v.State, v.Reason, v.Basis = "estimated", "historical_rate_estimate", []string{"retained counters"}
		return v, "historical_backfill"
	}
	for pass, step := range []struct {
		includeOrdinary bool
		added           int
	}{{false, 1}, {false, 0}, {true, 1}, {true, 0}} {
		result, err := s.BackfillValuations(ctx, step.includeOrdinary, resolve)
		if err != nil {
			t.Fatal(err)
		}
		if result.Added != step.added || result.Changed != 0 {
			t.Fatalf("pass %d: %+v", pass, result)
		}
	}
	var amount string
	var audits int
	if err := s.pool.QueryRow(ctx, `SELECT v.amount_usd::text,(SELECT count(*) FROM gateway_identity_audit WHERE action='valuation.backfill')
  FROM gateway_usage_valuations v JOIN gateway_usage_events e ON e.id=v.usage_id WHERE e.request_id='backfill' AND e.team='platform'`).Scan(&amount, &audits); err != nil {
		t.Fatal(err)
	}
	if strings.TrimRight(amount, "0") != "0.000007" || audits != 2 {
		t.Fatalf("amount=%s audits=%d", amount, audits)
	}
}
