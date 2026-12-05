package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestQuotaGovernanceSixSubjectsSoftAlertsAndHistoricalIdentityPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	conn := reviewQuotaConnection(t, url)
	// Seed a real managed identity and memberships; financial accounts are created through the public store commands.
	for _, sql := range []string{`INSERT INTO gateway_teams(id,name,source)VALUES('team_gov','Gov','console')`, `INSERT INTO gateway_console_users(id,name,role,token_sha256)VALUES('usr_gov','Gov user','user',decode(repeat('01',32),'hex'))`, `INSERT INTO gateway_console_user_teams(user_id,team_id)VALUES('usr_gov','team_gov')`, `INSERT INTO gateway_managed_keys(id,alias,kind,principal,team_id,secret_sha256,allowed_models,scopes)VALUES('key_gov','Gov key','virtual','app','team_gov',decode(repeat('02',32),'hex'),ARRAY['public'],ARRAY['route:chat'])`} {
		if _, e := conn.Exec(ctx, sql); e != nil {
			t.Fatal(e)
		}
	}
	org, e := db.WriteQuotaAccount(ctx, store.QuotaAccount{Kind: "organization", Name: "Org"}, "org-create")
	if e != nil {
		t.Fatal(e)
	}
	project, e := db.WriteQuotaAccount(ctx, store.QuotaAccount{Kind: "project", Name: "Project", ParentID: org.ID}, "project-create")
	if e != nil {
		t.Fatal(e)
	}
	attribution, e := db.WriteQuotaAttribution(ctx, store.QuotaAttribution{KeyID: "key_gov", UserID: "usr_gov", ProjectID: project.ID, OrganizationID: org.ID}, "bind")
	if e != nil {
		t.Fatal(e)
	}
	if !strings.HasPrefix(org.ID, "qa_") || org.ID == project.ID || attribution.Version != 1 {
		t.Fatal("database generated identities", org, project, attribution)
	}
	if _, e = db.WriteQuotaAttribution(ctx, store.QuotaAttribution{KeyID: "key_gov", ProjectID: project.ID, Version: 1}, "bad-parent"); !errors.Is(e, store.ErrQuotaGovernanceInvalid) {
		t.Fatal("mismatched parent", e)
	}
	q := authorQuotaBase()
	q.Policies = nil
	for subject, id := range map[string]string{"key": "key_gov", "team": "team_gov", "model": "public", "user": "usr_gov", "project": project.ID, "organization": org.ID} {
		q.Policies = append(q.Policies, config.QuotaPolicy{ID: subject + "_limit", Subject: subject, SubjectID: id, TPM: 100, BudgetUSD: "0.000025", BudgetPeriod: "day", SoftBudget: true, AlertThresholds: []int{80, 100}})
	}
	a := authorQuotaAdmission()
	a.KeyID = "key_gov"
	a.TeamID = "team_gov"
	a.InputTokens = 10
	a.OutputTokens = 10
	// Two requests exceed soft USD but remain inside every TPM ceiling; alerts are one per threshold/window/policy.
	for i := 0; i < 2; i++ {
		a.ID = corekit.RandomHex(16)
		r, e := db.ReserveQuota(ctx, q, a)
		if e != nil {
			t.Fatal(e)
		}
		one := int64(10)
		if e = db.SettleQuota(ctx, r.ID, &one, &one, true, false); e != nil {
			t.Fatal(e)
		}
	}
	alerts, e := db.QuotaAlerts(ctx, 100, 0)
	if e != nil {
		t.Fatal(e)
	}
	if len(alerts) != 12 {
		t.Fatalf("threshold alerts =%d want12: %+v", len(alerts), alerts)
	}
	// Reserved amounts, not final usage, cross threshold. Existing alert remains explicit evidence even after correction.
	for _, alert := range alerts {
		if alert.Basis != "reservation" || alert.CommittedUSD == "0" {
			t.Fatal(alert)
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := db.AcknowledgeQuotaAlert(ctx, alerts[0].ID, "ack"); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	var audit int
	if e = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action='quota.alert.ack'`).Scan(&audit); e != nil || audit != 1 {
		t.Fatal("ack not idempotent", audit, e)
	}
	// Rebinding doesn't rewrite historical charged identities.
	var captured []byte
	if e = conn.QueryRow(ctx, `SELECT attribution FROM gateway_quota_reservations ORDER BY created_at LIMIT 1`).Scan(&captured); e != nil {
		t.Fatal(e)
	}
	var old store.QuotaAttribution
	if e = json.Unmarshal(captured, &old); e != nil || old.ProjectID != project.ID {
		t.Fatal(string(captured), e)
	}
	project.Disabled = true
	project, e = db.WriteQuotaAccount(ctx, project, "project-disable")
	if e != nil {
		t.Fatal(e)
	}
	a.ID = corekit.RandomHex(16)
	if _, e = db.ReserveQuota(ctx, q, a); !errors.Is(e, store.ErrQuotaGovernanceInvalid) {
		t.Fatal("disabled attribution entity must fail closed", e)
	}
	if _, e = db.WriteQuotaAccount(ctx, store.QuotaAccount{ID: project.ID, Kind: "organization", Name: "promote", Version: project.Version}, "bad-kind"); !errors.Is(e, store.ErrQuotaGovernanceInvalid) {
		t.Fatal("kind mutated", e)
	}
}

func TestQuotaGovernanceModelHardLimitAndUnattributedInversePostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	ctx := context.Background()
	// The second admission must meet the first one's TPM window.
	withinOneQuotaMinute(t, databaseURL, 10*time.Second)
	q := authorQuotaBase()
	q.Policies = []config.QuotaPolicy{{ID: "model_limit", Subject: "model", SubjectID: "public", TPM: 50}, {ID: "user_limit", Subject: "user", SubjectID: "usr_other", TPM: 1}}
	a := authorQuotaAdmission()
	if _, e := db.ReserveQuota(ctx, q, a); e != nil {
		t.Fatal("unattributed unrelated ceiling", e)
	}
	a.ID = corekit.RandomHex(16)
	var exceeded *store.QuotaExceeded
	if _, e := db.ReserveQuota(ctx, q, a); !errors.As(e, &exceeded) || exceeded.PolicyID != "model_limit" {
		t.Fatal("public model limit", e)
	}
	a.ID = corekit.RandomHex(16)
	a.Model = "different"
	r, e := db.ReserveQuota(ctx, q, a)
	if e != nil || r != nil {
		t.Fatal("different alias must be unmatched", r, e)
	}
}

func TestQuotaGovernanceAdministrativeBoundaryAndVersionPostgres(t *testing.T) {
	f := newRotationFixture(t)
	f.server.base.Features["quota_management"] = true
	f.server.config.Store(f.server.base)
	body := `{"kind":"organization","name":"Finance org","version":0,"parent_id":"","disabled":false}`
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/quota-accounts", f.cookie, "wrong", body); got.Code != 403 {
		t.Fatal("CSRF", got.Code)
	}
	for _, bad := range []string{`{"kind":"organization","name":"bad"}`, `{"kind":"organization","name":"bad","version":null}`, `{"id":"qa_client","kind":"organization","name":"bad","version":0}`} {
		if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/quota-accounts", f.cookie, f.csrf, bad); got.Code != 400 {
			t.Fatal("invalid command", got.Code, got.Body.String())
		}
	}
	got := adminProviderRequest(f.server, "POST", "/api/v1/admin/quota-accounts", f.cookie, f.csrf, body)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	var account store.QuotaAccount
	if e := json.Unmarshal(got.Body.Bytes(), &account); e != nil {
		t.Fatal(e)
	}
	edit := `{"kind":"organization","name":"Renamed","version":1,"parent_id":"","disabled":false}`
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/quota-accounts/"+account.ID, f.cookie, f.csrf, edit); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/quota-accounts/"+account.ID, f.cookie, f.csrf, edit); got.Code != 409 {
		t.Fatal("stale account", got.Code)
	}
	if got := adminGet(f.server, "/api/v1/admin/quota-accounts", ""); got.Code != 401 {
		t.Fatal("anonymous inventory", got.Code)
	}
	if got := adminGet(f.server, "/api/v1/admin/quota-alerts?limit=101", f.cookie); got.Code != 400 {
		t.Fatal("unbounded alerts", got.Code)
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/quota-alerts/missing/ack", f.cookie, f.csrf, `{}`); got.Code != 404 {
		t.Fatal("missing alert", got.Code, got.Body.String())
	}
}
