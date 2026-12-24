package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// IdentityDetailRead is an internal read plan. Scope is trusted authorization,
// not an HTTP filter; nil is global and an empty non-nil slice denies all rows.
type IdentityDetailRead = identityrepo.IdentityDetailRead

type IdentityDetailSnapshot = identityrepo.IdentityDetailSnapshot

// IdentityDetail reads exact metadata, team ceiling and bounded historical
// enrichment in one read-only snapshot. It never selects credential material.
func (s *Store) IdentityDetail(ctx context.Context, f IdentityDetailRead) (IdentityDetailSnapshot, error) {
	out := IdentityDetailSnapshot{Recent: []UsageEvent{}, Audit: []AuditEvent{}}
	if f.ID == "" || len(f.ID) > 64 || !f.From.Before(f.To) || f.To.Sub(f.From) > 90*24*time.Hour || (f.Kind != "keys" && f.Kind != "teams" && f.Kind != "users") {
		return out, ErrInventoryFilter
	}
	// A team role never reads a user detail; an organization admin
	// reads those of its organization's users, filtered below.
	if f.Kind == "users" && f.TeamIDs != nil && organizationScope(ctx) == "" {
		return out, ErrIdentityNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	var teamID string
	switch f.Kind {
	case "keys":
		v := &KeyInventoryItem{}
		var ownerKind, ownerID string
		err = tx.QueryRow(ctx, `SELECT k.id,k.alias,k.kind,k.principal,k.team_id,k.allowed_models,k.scopes,k.created_at,k.updated_at,k.expires_at,k.revoked_at,k.deleted_at,CASE WHEN k.deleted_at IS NOT NULL THEN 'deleted' WHEN k.revoked_at IS NOT NULL THEN 'revoked' WHEN k.disabled_at IS NOT NULL THEN 'disabled' WHEN k.expires_at<=now() THEN 'expired' ELSE 'active' END,coalesce(k.owner_kind,''),coalesce(k.owner_id,''),k.owner_version,k.allowed_source_cidrs,k.source_cidr_version,k.created_by,k.reason,k.tags,k.tags_version,`+keyOwnershipColumns+` FROM gateway_managed_keys k JOIN gateway_key_ownership own ON own.key_id=k.id AND own.key_team_id=k.team_id JOIN gateway_teams t ON t.id=k.team_id WHERE k.id=$1 AND (($3='' OR t.organization_id=$3) AND ($2::text[] IS NULL OR (k.team_id=ANY($2) AND k.deleted_at IS NULL AND t.deleted_at IS NULL)) OR `+departedTeam("k.team_id", "$2")+`)`, f.ID, f.TeamIDs, organizationScope(ctx)).Scan(append([]any{&v.ID, &v.Alias, &v.Kind, &v.Principal, &v.Team, &v.AllowedModels, &v.Scopes, &v.CreatedAt, &v.UpdatedAt, &v.ExpiresAt, &v.RevokedAt, &v.DeletedAt, &v.Status, &ownerKind, &ownerID, &v.OwnerVersion, &v.AllowedSourceCIDRs, &v.SourceCIDRVersion, &v.CreatedBy, &v.Reason, &v.Tags, &v.TagsVersion}, keyOwnershipTargets(&v.ManagedKey)...)...)
		if err == nil {
			v.AllowedSourceCIDRs, err = config.NormalizeSourceCIDRs(v.AllowedSourceCIDRs)
			if err != nil {
				err = errors.New("invalid persisted key source policy")
			}
		}
		v.Source = "console"
		v.Owner = ownerFromColumns(ownerKind, ownerID)
		out.Key = v
		teamID = v.Team
	case "teams":
		teamID = f.ID
	case "users":
		v := &ConsoleUser{}
		custom := customRoleUserData{}
		err = tx.QueryRow(ctx, `SELECT u.id,u.name,`+presentedRole+`,u.version,u.created_at,u.disabled_at,COALESCE(`+effectiveTeamsSQL+`,ARRAY[]::text[]) `+customRoleUserColumns+` FROM gateway_console_users u`+customRoleUserJoins+` WHERE u.id=$1 AND ($2='' OR u.organization_id=$2 AND NOT u.organization_admin)`, f.ID, organizationScope(ctx)).Scan(append([]any{&v.ID, &v.Name, &v.Role, &v.Version, &v.CreatedAt, &v.DisabledAt, &v.TeamIDs}, custom.targets()...)...)
		if err == nil {
			applyCustomRoleUser(ctx, v, custom)
		}
		out.User = v
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = ErrIdentityNotFound
		}
		return out, err
	}
	if teamID != "" {
		v := &TeamInventoryItem{}
		err = tx.QueryRow(ctx, `SELECT id,name,source,version,created_at,deleted_at FROM gateway_teams WHERE id=$1 AND ($2::text[] IS NULL OR (id=ANY($2) AND deleted_at IS NULL)) AND ($3='' OR organization_id=$3)`, teamID, f.TeamIDs, organizationScope(ctx)).Scan(&v.ID, &v.Name, &v.Source, &v.Version, &v.CreatedAt, &v.DeletedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			// A team that left the reader's organization: the reader
			// (an organization administrator) gets what the team
			// recorded there and what its organization kept of it (the
			// ID, the name it had and when it left), never the team's
			// or the key's configuration, which is another
			// organization's now.
			return s.departedIdentityDetail(ctx, tx, f, teamID, out)
		}
		if err != nil {
			return out, err
		}
		v.Status = "active"
		if v.DeletedAt != nil {
			v.Status = "deleted"
		}
		out.Team = v
		p := &config.TeamPolicy{Team: teamID}
		err = tx.QueryRow(ctx, `SELECT allowed_models,scopes FROM gateway_team_policy_overrides WHERE team_id=$1`, teamID).Scan(&p.AllowedModels, &p.Scopes)
		if err == nil {
			out.TeamPolicy = p
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return out, err
		}
	}
	filter := Filter{From: f.From, To: f.To, Team: teamID}
	if out.Key != nil {
		filter.KeyID = out.Key.ID
	}
	where, args := whereUsage, usageArgs(filter)
	usageAvailable := f.Kind != "users"
	if f.Kind == "users" && f.OwnerUsage {
		where, args, usageAvailable = whereUsage+` AND owner_kind='user' AND owner_id=$11`, append(args, f.ID), true
		if f.TeamIDs != nil {
			// An organization admin sees the user's usage on its own
			// organization's teams only, never its history elsewhere.
			// Of each team, the rows recorded in its current organization:
			// the totals and the rows listed below follow the other usage
			// reads.
			where, args = where+` AND `+teamRows("team", "organization_id", "$12"), append(args, f.TeamIDs)
		}
	}
	if usageAvailable && f.Summary {
		v := &Summary{}
		err = tx.QueryRow(ctx, `SELECT `+usageAggregates+` FROM gateway_usage_events WHERE `+where, args...).Scan(&v.Requests, &v.Success, &v.Errors, &v.InputTokens, &v.OutputTokens, &v.TokenReports, &v.AverageLatencyMS, &v.P95LatencyMS, &v.Calls)
		if err != nil {
			return out, err
		}
		out.Summary = v
	}
	if usageAvailable && f.Recent {
		rows, e := tx.Query(ctx, `SELECT occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,tags,coalesce(owner_kind,''),coalesce(owner_id,''),coalesce(project_id,''),coalesce(key_created_by,''),coalesce(end_user,''),ttfb_ms FROM gateway_usage_events WHERE `+where+` ORDER BY occurred_at DESC,id DESC LIMIT 51`, args...)
		if e != nil {
			return out, e
		}
		for rows.Next() {
			var v UsageEvent
			if e = rows.Scan(&v.At, &v.RequestID, &v.TraceID, &v.Principal, &v.KeyID, &v.Team, &v.Operation, &v.Model, &v.Provider, &v.Status, &v.DurationMS, &v.InputTokens, &v.OutputTokens, &v.Tags, &v.OwnerKind, &v.OwnerID, &v.ProjectID, &v.KeyCreatedBy, &v.EndUser, &v.TTFBMS); e != nil {
				rows.Close()
				return out, e
			}
			if len(out.Recent) == 50 {
				out.RecentMore = true
				break
			}
			out.Recent = append(out.Recent, v)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return out, e
		}
	}
	if f.Audit && f.TeamIDs == nil {
		actions := map[string][]string{
			"keys":  {"key.create", "key.revoke", "key.delete", "key.rotate", "key.owner", "key.ownership", "key.tags", "key.source_cidrs", "key.stream_settle", "key.cache_only", "key.cache_group"},
			"teams": {"team.create", "team.update", "team.delete", "team_policy.upsert", "team_policy.revert"},
			"users": {"console_user.create", "console_user.update", "console_user.disable"},
		}[f.Kind]
		rows, e := tx.Query(ctx, `SELECT occurred_at,source,action,target_id,actor,request_id,version,key_ownership FROM (SELECT id,occurred_at,'identity'::text source,action,target_id,actor,request_id,NULL::bigint version,key_ownership FROM gateway_identity_audit WHERE target_id=$1 AND occurred_at>=$2 AND occurred_at<$3 AND action=ANY($4) UNION ALL SELECT id,occurred_at,'control'::text source,action,target_id,actor,request_id,version,NULL::jsonb FROM gateway_control_audit WHERE target_id=$1 AND occurred_at>=$2 AND occurred_at<$3 AND action=ANY($4)) events ORDER BY occurred_at DESC,source DESC,id DESC LIMIT 51`, f.ID, f.From, f.To, actions)
		if e != nil {
			return out, e
		}
		for rows.Next() {
			var v AuditEvent
			if e = rows.Scan(&v.At, &v.Source, &v.Action, &v.TargetID, &v.Actor, &v.RequestID, &v.Version, &v.KeyOwnership); e != nil {
				rows.Close()
				return out, e
			}
			if len(out.Audit) == 50 {
				out.AuditMore = true
				break
			}
			out.Audit = append(out.Audit, v)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return out, e
		}
	}
	return out, tx.Commit(ctx)
}

// departedTeam matches a team that left an organization the reader scope
// reads whole (OrganizationScope) or reads that team of
// (OrganizationTeamScope).
func departedTeam(team, scope string) string {
	return `EXISTS(SELECT 1 FROM gateway_team_departures d WHERE d.team_id=` + team + ` AND (('org:'||d.organization_id)=ANY(` + scope + `) OR ('org:'||d.organization_id||'/'||d.team_id)=ANY(` + scope + `)))`
}

// departedIdentityDetail is the detail of a team (or of a key of a team)
// that left the reader's organization: the usage it recorded there, under
// the same filter as every other read through the organization.
func (s *Store) departedIdentityDetail(ctx context.Context, tx pgx.Tx, f IdentityDetailRead, teamID string, out IdentityDetailSnapshot) (IdentityDetailSnapshot, error) {
	_, organizations, pairs := SplitReaderScope(f.TeamIDs)
	for _, pair := range pairs {
		if pair[1] == teamID {
			organizations = append(organizations, pair[0])
		}
	}
	v := &TeamInventoryItem{}
	v.ID, v.Status = teamID, "left"
	var organization string
	err := tx.QueryRow(ctx, `SELECT d.organization_id,d.team_name,d.left_at FROM gateway_team_departures d WHERE d.team_id=$1 AND d.organization_id=ANY($2) ORDER BY d.left_at DESC LIMIT 1`, teamID, organizations).Scan(&organization, &v.Name, &v.LeftAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return IdentityDetailSnapshot{}, ErrIdentityNotFound
	}
	if err != nil {
		return IdentityDetailSnapshot{}, err
	}
	out.Team = v
	if out.Key != nil {
		// A key is this reader's only when it served requests recorded in
		// its organization, and then only what the request log names of
		// it: a key the team got in its new organization reads as
		// missing, like any other organization's key. The organization on
		// the row is the whole test: the gateway reads the team's
		// organization on every request, so a row is stamped with the
		// organization that admitted it (the former one for a request that
		// started before the move committed, the new one after). No time
		// bound against left_at:
		// occurred_at is the gateway's clock and left_at the database's,
		// and a gateway clock a moment ahead turned the key that served
		// the organization into a missing one.
		key := &KeyInventoryItem{}
		key.ID, key.Team, key.Status, key.Source = out.Key.ID, teamID, "left", "console"
		err = tx.QueryRow(ctx, `SELECT principal FROM gateway_usage_events WHERE team=$1 AND key_id=$2 AND organization_id=$3 ORDER BY occurred_at DESC LIMIT 1`, teamID, key.ID, organization).Scan(&key.Principal)
		if errors.Is(err, pgx.ErrNoRows) {
			return IdentityDetailSnapshot{}, ErrIdentityNotFound
		}
		if err != nil {
			return IdentityDetailSnapshot{}, err
		}
		out.Key = key
	}
	filter := Filter{From: f.From, To: f.To, Team: RecordedTeamFilter(organization, teamID)}
	if out.Key != nil {
		filter.KeyID = out.Key.ID
	}
	where, args := whereUsage, usageArgs(filter)
	if f.Summary {
		summary := &Summary{}
		if err = tx.QueryRow(ctx, `SELECT `+usageAggregates+` FROM gateway_usage_events WHERE `+where, args...).Scan(&summary.Requests, &summary.Success, &summary.Errors, &summary.InputTokens, &summary.OutputTokens, &summary.TokenReports, &summary.AverageLatencyMS, &summary.P95LatencyMS, &summary.Calls); err != nil {
			return IdentityDetailSnapshot{}, err
		}
		out.Summary = summary
	}
	if f.Recent {
		rows, err := tx.Query(ctx, `SELECT occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,tags,coalesce(owner_kind,''),coalesce(owner_id,''),coalesce(project_id,''),coalesce(key_created_by,''),coalesce(end_user,''),ttfb_ms FROM gateway_usage_events WHERE `+where+` ORDER BY occurred_at DESC,id DESC LIMIT 51`, args...)
		if err != nil {
			return IdentityDetailSnapshot{}, err
		}
		defer rows.Close()
		for rows.Next() {
			var e UsageEvent
			if err = rows.Scan(&e.At, &e.RequestID, &e.TraceID, &e.Principal, &e.KeyID, &e.Team, &e.Operation, &e.Model, &e.Provider, &e.Status, &e.DurationMS, &e.InputTokens, &e.OutputTokens, &e.Tags, &e.OwnerKind, &e.OwnerID, &e.ProjectID, &e.KeyCreatedBy, &e.EndUser, &e.TTFBMS); err != nil {
				return IdentityDetailSnapshot{}, err
			}
			if len(out.Recent) == 50 {
				out.RecentMore = true
				break
			}
			out.Recent = append(out.Recent, e)
		}
		if err = rows.Err(); err != nil {
			return IdentityDetailSnapshot{}, err
		}
	}
	return out, nil
}
