package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"strings"

	"github.com/jackc/pgx/v5"
)

// InventoryFilter describes a bounded SQL inventory. Membership scope is a
// separate, trusted argument; TeamID is only an additional narrowing filter.
type InventoryFilter = identityrepo.InventoryFilter

type InventoryPage[T any] = identityrepo.InventoryPage[T]

type TeamInventoryItem = identityrepo.TeamInventoryItem

type KeyInventoryItem = identityrepo.KeyInventoryItem

var ErrInventoryFilter = identityrepo.ErrInventoryFilter

// ValidateInventoryFilter is also called by storage, so bypassing the HTTP
// parser cannot produce unbounded queries. Empty status selects current rows:
// all nondeleted keys/users, and active teams. Deleted rows require explicit
// status=deleted; all intentionally means all current identities.
func ValidateInventoryFilter(kind string, f InventoryFilter) error {
	return identityrepo.ValidateInventoryFilter(kind, f)
}

func inventorySearch(search string) string {
	// ESCAPE '\' makes %, _ and backslash literal even when combined.
	return "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(search) + "%"
}

// inventoryRead keeps count, page and membership enrichment in one database
// snapshot. It never obtains a write lock or modifies identity state.
func inventoryRead[T any](ctx context.Context, s *Store, f InventoryFilter, read func(pgx.Tx, *InventoryPage[T]) error) (InventoryPage[T], error) {
	page := InventoryPage[T]{Items: []T{}, Limit: f.Limit, Offset: f.Offset}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return page, err
	}
	defer tx.Rollback(ctx)
	if err = read(tx, &page); err != nil {
		return page, err
	}
	page.Truncated = int64(page.Offset)+int64(len(page.Items)) < page.Total
	if err = tx.Commit(ctx); err != nil {
		return page, err
	}
	return page, nil
}

// inventoryOrderSQL uses only closed enum mappings, never client SQL. The ID
// tie-breaker follows the same direction so equal names/timestamps stay stable.
func inventoryOrderSQL(kind string, f InventoryFilter) string {
	prefix, name := "t.", "name"
	switch kind {
	case "keys":
		prefix, name = "k.", "alias"
	case "users":
		prefix = "u."
	}
	column := "created_at"
	switch f.Sort {
	case "name":
		column = name
	case "id":
		column = "id"
	case "updated_at":
		column = "updated_at"
	}
	direction := " DESC"
	if f.Order == "asc" {
		direction = " ASC"
	}
	order := " ORDER BY " + prefix + column + direction
	if column == "updated_at" {
		order += " NULLS LAST"
	}
	if column != "id" {
		order += "," + prefix + "id" + direction
	}
	return order
}

const teamInventoryWhere = ` WHERE ($1::text[] IS NULL OR t.id=ANY($1))
 AND ($2::text='' OR t.id=$2)
 AND ($3::text='%%' OR t.id ILIKE $3 ESCAPE '\' OR t.name ILIKE $3 ESCAPE '\')
 AND (CASE WHEN $4::text='deleted' THEN t.deleted_at IS NOT NULL ELSE t.deleted_at IS NULL END)
 AND ($5::text='' OR t.source=$5) AND ($6='' OR t.organization_id=$6)`

// ListTeamInventory filters authorized memberships before count and page. nil
// scope means a previously authorized global caller; an empty slice sees none.
func (s *Store) ListTeamInventory(ctx context.Context, f InventoryFilter, teamIDs []string) (InventoryPage[TeamInventoryItem], error) {
	if err := ValidateInventoryFilter("teams", f); err != nil {
		return InventoryPage[TeamInventoryItem]{}, err
	}
	return inventoryRead(ctx, s, f, func(tx pgx.Tx, p *InventoryPage[TeamInventoryItem]) error {
		args := []any{teamIDs, f.TeamID, inventorySearch(f.Search), f.Status, f.Source, f.OrganizationID}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM gateway_teams t`+teamInventoryWhere, args...).Scan(&p.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT t.id,t.name,t.source,t.version,t.created_at,t.deleted_at,t.organization_id,t.require_end_user,t.required_tags FROM gateway_teams t`+teamInventoryWhere+inventoryOrderSQL("teams", f)+` LIMIT $7 OFFSET $8`, append(args, f.Limit, f.Offset)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v TeamInventoryItem
			var requireEndUser bool
			var requiredTags []string
			if err := rows.Scan(&v.ID, &v.Name, &v.Source, &v.Version, &v.CreatedAt, &v.DeletedAt, &v.OrganizationID, &requireEndUser, &requiredTags); err != nil {
				return err
			}
			v.Require = requirementFromColumns(requireEndUser, requiredTags)
			v.Status = "active"
			if v.DeletedAt != nil {
				v.Status = "deleted"
			}
			p.Items = append(p.Items, v)
		}
		return rows.Err()
	})
}

const keyInventoryWhere = ` WHERE ($1::text[] IS NULL OR k.team_id=ANY($1))
 AND ($2::text='' OR k.team_id=$2)
 AND ($3::text='%%' OR k.id ILIKE $3 ESCAPE '\' OR k.alias ILIKE $3 ESCAPE '\' OR k.principal ILIKE $3 ESCAPE '\')
 AND (CASE $4::text
 WHEN 'deleted' THEN k.deleted_at IS NOT NULL
 WHEN 'active' THEN k.deleted_at IS NULL AND k.revoked_at IS NULL AND k.disabled_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>now())
 WHEN 'revoked' THEN k.deleted_at IS NULL AND k.revoked_at IS NOT NULL
 WHEN 'expired' THEN k.deleted_at IS NULL AND k.revoked_at IS NULL AND k.expires_at<=now()
 ELSE k.deleted_at IS NULL END)
 AND ($5::text='' OR k.kind=$5)
 AND ($6='' OR own.organization_id=$6)
 AND ($7='' OR own.project_ref=$7)
 AND ($8='' OR k.owner_id=$8)
 AND ($9='' OR k.created_by=$9)
 AND ($10='' OR own.organization_id=$10)`

func (s *Store) ListManagedKeyInventory(ctx context.Context, f InventoryFilter, teamIDs []string) (InventoryPage[KeyInventoryItem], error) {
	if err := ValidateInventoryFilter("keys", f); err != nil {
		return InventoryPage[KeyInventoryItem]{}, err
	}
	return inventoryRead(ctx, s, f, func(tx pgx.Tx, p *InventoryPage[KeyInventoryItem]) error {
		args := []any{teamIDs, f.TeamID, inventorySearch(f.Search), f.Status, f.Kind, f.OrganizationID, f.ProjectID, f.OwnerID, f.CreatedBy, organizationScope(ctx)}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM gateway_managed_keys k JOIN gateway_key_ownership own ON own.key_id=k.id AND own.key_team_id=k.team_id`+keyInventoryWhere, args...).Scan(&p.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT k.id,k.alias,k.kind,k.principal,k.team_id,k.allowed_models,k.scopes,k.created_at,k.updated_at,k.expires_at,k.revoked_at,k.deleted_at,CASE WHEN k.deleted_at IS NOT NULL THEN 'deleted' WHEN k.revoked_at IS NOT NULL THEN 'revoked' WHEN k.disabled_at IS NOT NULL THEN 'disabled' WHEN k.expires_at<=now() THEN 'expired' ELSE 'active' END,coalesce(k.owner_kind,''),coalesce(k.owner_id,''),k.owner_version,k.require_end_user,k.required_tags,k.require_version,k.allowed_source_cidrs,k.source_cidr_version,k.created_by,k.reason,k.tags,k.tags_version,`+keyOwnershipColumns+` FROM gateway_managed_keys k JOIN gateway_key_ownership own ON own.key_id=k.id AND own.key_team_id=k.team_id`+keyInventoryWhere+inventoryOrderSQL("keys", f)+` LIMIT $11 OFFSET $12`, append(args, f.Limit, f.Offset)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v KeyInventoryItem
			var ownerKind, ownerID string
			var requireEndUser bool
			var requiredTags []string
			if err := rows.Scan(append([]any{&v.ID, &v.Alias, &v.Kind, &v.Principal, &v.Team, &v.AllowedModels, &v.Scopes, &v.CreatedAt, &v.UpdatedAt, &v.ExpiresAt, &v.RevokedAt, &v.DeletedAt, &v.Status, &ownerKind, &ownerID, &v.OwnerVersion, &requireEndUser, &requiredTags, &v.RequireVersion, &v.AllowedSourceCIDRs, &v.SourceCIDRVersion, &v.CreatedBy, &v.Reason, &v.Tags, &v.TagsVersion}, keyOwnershipTargets(&v.ManagedKey)...)...); err != nil {
				return err
			}
			v.AllowedSourceCIDRs, err = config.NormalizeSourceCIDRs(v.AllowedSourceCIDRs)
			if err != nil {
				return errors.New("invalid persisted key source policy")
			}
			v.Require = requirementFromColumns(requireEndUser, requiredTags)
			v.Source = "console"
			v.Owner = ownerFromColumns(ownerKind, ownerID)
			p.Items = append(p.Items, v)
		}
		return rows.Err()
	})
}

const userInventoryWhere = ` WHERE ($1::text='' OR EXISTS(SELECT 1 FROM gateway_effective_user_teams m JOIN gateway_teams t ON t.id=m.team_id AND t.deleted_at IS NULL WHERE m.user_id=u.id AND m.team_id=$1))
 AND ($2::text='%%' OR u.id ILIKE $2 ESCAPE '\' OR u.name ILIKE $2 ESCAPE '\')
 AND (CASE $3::text WHEN 'active' THEN u.disabled_at IS NULL WHEN 'disabled' THEN u.disabled_at IS NOT NULL ELSE true END)
 AND ($4::text='' OR CASE WHEN u.organization_admin THEN 'org_admin' ELSE u.role END=$4)
 AND ($5::text='' OR u.organization_id=$5 AND NOT u.organization_admin)`

// ListConsoleUserInventory is a global administrative inventory. The API must
// authorize global users:manage; membership input here is a filter, not a grant.
func (s *Store) ListConsoleUserInventory(ctx context.Context, f InventoryFilter) (InventoryPage[ConsoleUser], error) {
	if err := ValidateInventoryFilter("users", f); err != nil {
		return InventoryPage[ConsoleUser]{}, err
	}
	return inventoryRead(ctx, s, f, func(tx pgx.Tx, p *InventoryPage[ConsoleUser]) error {
		// An organization admin's inventory is its organization's users.
		args := []any{f.TeamID, inventorySearch(f.Search), f.Status, f.Role, organizationScope(ctx)}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM gateway_console_users u`+userInventoryWhere, args...).Scan(&p.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT u.id,u.name,`+presentedRole+`,u.version,u.created_at,u.disabled_at,COALESCE(`+effectiveTeamsSQL+`,ARRAY[]::text[]),CASE WHEN EXISTS(SELECT 1 FROM gateway_scim_users s WHERE s.user_id=u.id) THEN 'scim' WHEN EXISTS(SELECT 1 FROM gateway_federated_identities f WHERE f.user_id=u.id) THEN 'jit' ELSE '' END,COALESCE((SELECT f.state FROM gateway_federated_identities f WHERE f.user_id=u.id),''),COALESCE((SELECT f.protocol FROM gateway_federated_identities f WHERE f.user_id=u.id),'') FROM gateway_console_users u`+userInventoryWhere+inventoryOrderSQL("users", f)+` LIMIT $6 OFFSET $7`, append(args, f.Limit, f.Offset)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v ConsoleUser
			if err := rows.Scan(&v.ID, &v.Name, &v.Role, &v.Version, &v.CreatedAt, &v.DisabledAt, &v.TeamIDs, &v.Provisioning, &v.Approval, &v.Federation); err != nil {
				return err
			}
			p.Items = append(p.Items, v)
		}
		return rows.Err()
	})
}
