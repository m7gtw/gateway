package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"io"
	"sort"

	"github.com/jackc/pgx/v5"
)

func migrateTemporaryBudgetIncreases(ctx context.Context, tx pgx.Tx) error {
	for _, sql := range []string{
		`ALTER TABLE gateway_quota_state ADD COLUMN base_temporary_snapshot JSONB NOT NULL DEFAULT '[]'::jsonb CHECK(jsonb_typeof(base_temporary_snapshot)='array' AND jsonb_array_length(base_temporary_snapshot)<=128 AND octet_length(base_temporary_snapshot::text)<=262144)`,
		`ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_alert_policies_check;ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_alert_policies_check CHECK(jsonb_typeof(alert_policies)='array' AND jsonb_array_length(alert_policies)<=128 AND octet_length(alert_policies::text)<=262144)`,
		`CREATE TABLE gateway_quota_temporary_history(id BIGSERIAL PRIMARY KEY,policy_id TEXT NOT NULL,quota_version BIGINT NOT NULL,source TEXT NOT NULL CHECK(source IN('yaml','effective')),action TEXT NOT NULL,actor TEXT NOT NULL,request_id TEXT NOT NULL,trace_id TEXT NOT NULL,occurred_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),before_policy JSONB CHECK(before_policy IS NULL OR(jsonb_typeof(before_policy)='object' AND octet_length(before_policy::text)<=4096)),after_policy JSONB CHECK(after_policy IS NULL OR(jsonb_typeof(after_policy)='object' AND octet_length(after_policy::text)<=4096)))`,
		`CREATE INDEX gateway_quota_temporary_history_policy ON gateway_quota_temporary_history(policy_id,id DESC)`,
		`INSERT INTO gateway_schema_migrations(version)VALUES(122)`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return nil
}

type quotaTemporaryContext = quotarepo.QuotaTemporaryPolicyContext

func quotaTemporaryPolicyContext(p config.QuotaPolicy) quotaTemporaryContext {
	copy := config.CloneQuotaPolicies([]config.QuotaPolicy{p})[0]
	return quotaTemporaryContext{ID: p.ID, Subject: p.Subject, SubjectID: p.SubjectID, BudgetUSD: p.BudgetUSD, BudgetPeriod: p.BudgetPeriod, Disabled: p.Disabled, TemporaryBudgetIncrease: copy.TemporaryBudgetIncrease}
}
func quotaBaseTemporarySnapshot(policies []config.QuotaPolicy) []quotaTemporaryContext {
	out := []quotaTemporaryContext{}
	for _, p := range policies {
		if p.TemporaryBudgetIncrease != nil {
			out = append(out, quotaTemporaryPolicyContext(p))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
func decodeQuotaTemporarySnapshot(raw []byte) ([]quotaTemporaryContext, error) {
	var out []quotaTemporaryContext
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&out) != nil || out == nil || len(out) > 128 || d.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid adopted temporary budget snapshot")
	}
	seen := map[string]bool{}
	for _, p := range out {
		if p.TemporaryBudgetIncrease == nil || seen[p.ID] {
			return nil, errors.New("invalid adopted temporary budget snapshot")
		}
		seen[p.ID] = true
		subject, subjectID := p.Subject, p.SubjectID
		if subject == config.QuotaSubjectListSubject {
			// The snapshot keeps no list; the list is checked with
			// its policy.
			subject, subjectID = "key", "listed"
		}
		if config.ValidateQuotaConfig(config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: p.ID, Subject: subject, SubjectID: subjectID, BudgetUSD: p.BudgetUSD, BudgetPeriod: p.BudgetPeriod, Disabled: p.Disabled, TemporaryBudgetIncrease: p.TemporaryBudgetIncrease}}}) != nil {
			return nil, errors.New("invalid adopted temporary budget snapshot")
		}
	}
	return out, nil
}
func temporaryContextMap(contexts []quotaTemporaryContext) map[string]quotaTemporaryContext {
	out := map[string]quotaTemporaryContext{}
	for _, p := range contexts {
		out[p.ID] = p
	}
	return out
}
func quotaPolicyContextMap(policies []config.QuotaPolicy) map[string]quotaTemporaryContext {
	out := map[string]quotaTemporaryContext{}
	for _, p := range policies {
		out[p.ID] = quotaTemporaryPolicyContext(p)
	}
	return out
}

// A YAML record is a declaration/adoption event even when a console override
// masks it. An unknown/null side never asserts absence of an entire policy.
func writeQuotaTemporaryHistory(ctx context.Context, tx pgx.Tx, action, id, requestID string, version int64, before, after []config.QuotaPolicy, oldBase, newBase []quotaTemporaryContext) error {
	source := "effective"
	left, right := quotaPolicyContextMap(before), quotaPolicyContextMap(after)
	ids := []string{id}
	if action == "quota.base.adopt" {
		source = "yaml"
		left = temporaryContextMap(oldBase)
		right = quotaPolicyContextMap(after)
		// after here is the newly declared YAML, never composed effective overrides.
		all := map[string]bool{}
		for key := range left {
			all[key] = true
		}
		for _, p := range newBase {
			all[p.ID] = true
		}
		ids = nil
		for key := range all {
			ids = append(ids, key)
		}
		sort.Strings(ids)
	} else if action != "quota.policy.upsert" && action != "quota.policy.revert" {
		return nil
	}
	for _, policyID := range ids {
		l, lKnown := left[policyID]
		r, rKnown := right[policyID]
		if (!lKnown || l.TemporaryBudgetIncrease == nil) && (!rKnown || r.TemporaryBudgetIncrease == nil) {
			continue
		}
		var lRaw, rRaw []byte
		if lKnown {
			lRaw, _ = json.Marshal(l)
		}
		if rKnown {
			rRaw, _ = json.Marshal(r)
		}
		if bytes.Equal(lRaw, rRaw) {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_quota_temporary_history(policy_id,quota_version,source,action,actor,request_id,trace_id,before_policy,after_policy)VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, policyID, version, source, action, auditActor(ctx), requestID, quotaTemporaryHistoryTrace(ctx), lRaw, rRaw); err != nil {
			return err
		}
	}
	return nil
}
