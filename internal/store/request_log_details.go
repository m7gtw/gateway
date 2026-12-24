package store

import (
	"context"
	"strings"
	"time"
)

// RequestIdentity uses captured IDs. Labels come from the current directory
// and are only resolved within the recorded organization and team.
type RequestIdentity struct {
	Organization string `json:"organization_id,omitempty"`
	Team         string `json:"team,omitempty"`
	ProjectID    string `json:"project_id,omitempty"`
	KeyID        string `json:"key_id,omitempty"`
	OwnerKind    string `json:"owner_kind,omitempty"`
	OwnerID      string `json:"owner_id,omitempty"`
	CreatedBy    string `json:"created_by,omitempty"`
	Principal    string `json:"principal,omitempty"`
	RequestIdentityNames
}

type RequestIdentityNames struct {
	OrganizationName string `json:"organization_name,omitempty"`
	TeamName         string `json:"team_name,omitempty"`
	ProjectName      string `json:"project_name,omitempty"`
	OwnerName        string `json:"owner_name,omitempty"`
	CreatedByName    string `json:"created_by_name,omitempty"`
}

type RequestLogValuation struct {
	State                  string   `json:"state"`
	Reason                 string   `json:"reason,omitempty"`
	AmountUSD              *string  `json:"amount_usd,omitempty"`
	Basis                  []string `json:"basis,omitempty"`
	RateSnapshotID         string   `json:"rate_snapshot_id,omitempty"`
	OriginalRateSnapshotID string   `json:"original_rate_snapshot_id,omitempty"`
	Revalued               bool     `json:"revalued,omitempty"`
	PriceRule              string   `json:"price_rule,omitempty"`
}

type RequestLogDetails struct {
	RequestIdentityNames
	Valuation *RequestLogValuation `json:"valuation,omitempty"`
}

// RequestLogReference comes from an already authorized log row or span. The
// usage ID is shared by PostgreSQL and its analytics copy. Keep its scope
// and request identifiers in the join so a stale copy cannot attach another
// row's valuation after the underlying database changes.
type RequestLogReference struct {
	RequestIdentity
	UsageID   int64      `json:"usage_id"`
	RequestID string     `json:"request_id"`
	TraceID   string     `json:"trace_id"`
	StartedAt *time.Time `json:"started_at,omitempty"`
}

func LogReference(e UsageEvent, usageID int64) RequestLogReference {
	ref := RequestLogReference{
		RequestIdentity: RequestIdentity{Organization: e.Organization, Team: e.Team, ProjectID: e.ProjectID,
			KeyID: e.KeyID, OwnerKind: e.OwnerKind, OwnerID: e.OwnerID, CreatedBy: e.KeyCreatedBy, Principal: e.Principal},
		UsageID: usageID, RequestID: e.RequestID, TraceID: e.TraceID,
	}
	if usageID > 0 {
		ref.StartedAt = &e.At
	}
	return ref
}

type RequestLogFacts struct {
	Identity  RequestIdentity
	Valuation *RequestLogValuation
}

// RequestLogFacts resolves labels and optional valuation for one bounded page
// in one read. A historical row keeps its recorded IDs if directory entries
// have moved, or if its usage record is retained only in the analytics copy.
func (s *Store) RequestLogFacts(ctx context.Context, refs []RequestLogReference, valuation, prices bool) ([]RequestLogFacts, error) {
	out := make([]RequestLogFacts, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `WITH captured AS (
		SELECT item.n, coalesce(r.organization_id,'') AS organization_id, coalesce(r.team,'') AS team, e.id AS usage_id,
			coalesce(e.project_id,r.project_id,'') AS project_id, coalesce(e.owner_kind,r.owner_kind,'') AS owner_kind,
			coalesce(e.owner_id,r.owner_id,'') AS owner_id, coalesce(e.key_created_by,r.created_by,'') AS created_by
		FROM jsonb_array_elements($1::jsonb) WITH ORDINALITY AS item(value,n)
		CROSS JOIN LATERAL jsonb_to_record(item.value) AS r(usage_id bigint, request_id text, trace_id text, started_at timestamptz,
			organization_id text, team text, key_id text, project_id text, owner_kind text, owner_id text, created_by text)
		LEFT JOIN LATERAL (
			SELECT min(id) AS id FROM (
				SELECT u.id FROM gateway_usage_events u
				WHERE r.usage_id=0 AND r.started_at IS NOT NULL AND u.occurred_at=r.started_at
					AND u.request_id=r.request_id AND u.trace_id=r.trace_id AND u.team=coalesce(r.team,'')
					AND coalesce(u.organization_id,'')=coalesce(r.organization_id,'') AND u.key_id=coalesce(r.key_id,'')
				LIMIT 2
			) candidates HAVING count(*)=1
		) matched ON true
		LEFT JOIN gateway_usage_events e ON e.id=coalesce(nullif(r.usage_id,0),matched.id)
			AND e.request_id=r.request_id AND e.trace_id=r.trace_id AND (r.started_at IS NULL OR e.occurred_at=r.started_at)
			AND e.team=coalesce(r.team,'') AND coalesce(e.organization_id,'')=coalesce(r.organization_id,'') AND e.key_id=coalesce(r.key_id,'')
	)
	SELECT d.n,d.project_id,d.owner_kind,d.owner_id,d.created_by,
		coalesce(o.name,''),coalesce(t.name,''),coalesce(p.name,''),coalesce(u.name,w.name,''),
		coalesce(c.name,CASE d.created_by WHEN 'yaml' THEN 'YAML' WHEN 'admin' THEN 'Administrator' WHEN 'bootstrap_admin' THEN 'Administrator' WHEN 'system' THEN 'System' ELSE '' END),
		coalesce(v.state,''),coalesce(v.reason,''),v.amount_usd::text,v.basis,coalesce(v.rate_snapshot_id,''),
		coalesce(v.revaluation->>'original_rate_snapshot_id',''),v.revaluation IS NOT NULL,coalesce(rate.body->>'confidence','')
	FROM captured d
	LEFT JOIN gateway_teams t ON t.id=d.team AND (d.organization_id='' OR t.organization_id=d.organization_id)
	LEFT JOIN gateway_organizations o ON o.id=d.organization_id
	LEFT JOIN gateway_projects p ON p.team_id=t.id AND p.id=d.project_id
	LEFT JOIN gateway_console_users u ON d.owner_kind='user' AND u.id=d.owner_id
		AND (u.organization_id=coalesce(nullif(d.organization_id,''),t.organization_id)
			OR (u.organization_id IS NULL AND (t.id IS NOT NULL OR (d.team='' AND d.organization_id=''))))
	LEFT JOIN gateway_workloads w ON d.owner_kind='workload' AND w.id=d.owner_id AND w.team_id=t.id
	LEFT JOIN gateway_console_users c ON c.id=d.created_by
		AND (c.organization_id=coalesce(nullif(d.organization_id,''),t.organization_id)
			OR (c.organization_id IS NULL AND (t.id IS NOT NULL OR (d.team='' AND d.organization_id=''))))
	LEFT JOIN gateway_usage_valuations v ON $2 AND v.usage_id=d.usage_id
	LEFT JOIN gateway_usage_rate_snapshots rate ON rate.id=v.rate_snapshot_id`, refs, valuation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ordinal int
		var facts RequestLogFacts
		var cost RequestLogValuation
		var basis []string
		id := &facts.Identity
		if err := rows.Scan(&ordinal, &id.ProjectID, &id.OwnerKind, &id.OwnerID, &id.CreatedBy,
			&id.OrganizationName, &id.TeamName, &id.ProjectName, &id.OwnerName, &id.CreatedByName,
			&cost.State, &cost.Reason, &cost.AmountUSD, &basis, &cost.RateSnapshotID, &cost.OriginalRateSnapshotID, &cost.Revalued, &cost.PriceRule); err != nil {
			return nil, err
		}
		ref := refs[ordinal-1]
		id.Organization, id.Team, id.KeyID, id.Principal = ref.Organization, ref.Team, ref.KeyID, ref.Principal
		if cost.State != "" {
			cost.Basis = LogValuationBasis(basis, prices)
			facts.Valuation = &cost
		}
		out[ordinal-1] = facts
	}
	return out, rows.Err()
}

// LogValuationBasis retains the reason and measurement evidence for a
// valuation reader. Published unit rates require a separate permission.
func LogValuationBasis(basis []string, prices bool) []string {
	if !prices {
		for i, detail := range basis {
			if label, rate, ok := strings.Cut(detail, ": "); ok && strings.Contains(rate, " USD") {
				basis[i] = label
			}
		}
	}
	return basis
}
