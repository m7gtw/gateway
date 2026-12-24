package store

import (
	"context"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

var ErrWorkloadInUse = identityrepo.ErrWorkloadInUse
var ErrOwnerInvalid = identityrepo.ErrOwnerInvalid

// Lock order for ownership: team -> workload -> managed key. Key creation
// already holds actor user -> control -> team before it reads the workload, and
// owner users are read without a row lock: ownership is attribution, not
// authorization, so a concurrent membership edit cannot widen access.

type WorkloadRecord = identityrepo.WorkloadRecord

type WorkloadFilter = identityrepo.WorkloadFilter

type WorkloadPage = identityrepo.WorkloadPage

type WorkloadInput = identityrepo.WorkloadInput

const workloadColumns = `w.id,w.team_id,w.name,w.description,coalesce(w.responsible_user_id,''),CASE WHEN w.responsible_user_id IS NULL THEN '' WHEN u.disabled_at IS NULL THEN 'active' ELSE 'disabled' END,CASE WHEN w.disabled_at IS NULL THEN 'active' ELSE 'disabled' END,w.source,w.version,(SELECT count(*) FROM gateway_managed_keys k WHERE k.owner_kind='workload' AND k.owner_id=w.id AND k.revoked_at IS NULL AND k.deleted_at IS NULL),w.created_at,w.updated_at,w.disabled_at`

func scanWorkload(row pgx.Row) (WorkloadRecord, error) {
	var w WorkloadRecord
	err := row.Scan(&w.ID, &w.Team, &w.Name, &w.Description, &w.Responsible, &w.ResponsibleState, &w.Status, &w.Source, &w.Version, &w.ActiveKeys, &w.CreatedAt, &w.UpdatedAt, &w.DisabledAt)
	w.Disabled = w.DisabledAt != nil
	return w, err
}

func ValidateWorkloadFilter(f WorkloadFilter) error { return identityrepo.ValidateWorkloadFilter(f) }

// ListWorkloads applies trusted scope and filters before count and page in one
// snapshot, so totals never include rows the caller cannot read.
func (s *Store) ListWorkloads(ctx context.Context, f WorkloadFilter) (WorkloadPage, error) {
	page := WorkloadPage{Items: []WorkloadRecord{}, Limit: f.Limit, Offset: f.Offset}
	if err := ValidateWorkloadFilter(f); err != nil {
		return page, err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return page, err
	}
	defer tx.Rollback(ctx)
	where := ` FROM gateway_workloads w JOIN gateway_teams t ON t.id=w.team_id LEFT JOIN gateway_console_users u ON u.id=w.responsible_user_id WHERE w.deleted_at IS NULL AND t.deleted_at IS NULL AND ($1::text[] IS NULL OR w.team_id=ANY($1)) AND ($2='' OR w.team_id=$2) AND ($3='all' OR ($3='active' AND w.disabled_at IS NULL) OR ($3='disabled' AND w.disabled_at IS NOT NULL)) AND ($4='' OR w.name ILIKE $4 ESCAPE '\' OR w.id=$5)`
	search := ""
	if f.Search != "" {
		search = inventorySearch(f.Search)
	}
	args := []any{f.TeamIDs, f.Team, f.Status, search, f.Search}
	if err = tx.QueryRow(ctx, `SELECT count(*)`+where, args...).Scan(&page.Total); err != nil {
		return page, err
	}
	rows, err := tx.Query(ctx, `SELECT `+workloadColumns+where+` ORDER BY w.name,w.id LIMIT $6 OFFSET $7`, append(args, f.Limit, f.Offset)...)
	if err != nil {
		return page, err
	}
	for rows.Next() {
		w, e := scanWorkload(rows)
		if e != nil {
			rows.Close()
			return page, e
		}
		page.Items = append(page.Items, w)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return page, err
	}
	return page, tx.Commit(ctx)
}

// Workload returns one active workload and up to 100 managed keys it owns,
// including revoked ones so the operator can see the full attribution trail.
func (s *Store) Workload(ctx context.Context, id string, teamIDs []string) (WorkloadRecord, []ManagedKey, error) {
	keys := []ManagedKey{}
	if !config.ValidWorkloadID(id) {
		return WorkloadRecord{}, keys, ErrIdentityNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return WorkloadRecord{}, keys, err
	}
	defer tx.Rollback(ctx)
	w, err := scanWorkload(tx.QueryRow(ctx, `SELECT `+workloadColumns+` FROM gateway_workloads w JOIN gateway_teams t ON t.id=w.team_id LEFT JOIN gateway_console_users u ON u.id=w.responsible_user_id WHERE w.id=$1 AND w.deleted_at IS NULL AND t.deleted_at IS NULL AND ($2::text[] IS NULL OR w.team_id=ANY($2))`, id, teamIDs))
	if errors.Is(err, pgx.ErrNoRows) {
		return w, keys, ErrIdentityNotFound
	}
	if err != nil {
		return w, keys, err
	}
	rows, err := tx.Query(ctx, `SELECT `+managedKeyColumns+` FROM gateway_managed_keys WHERE owner_kind='workload' AND owner_id=$1 AND deleted_at IS NULL ORDER BY created_at DESC,id DESC LIMIT 100`, id)
	if err != nil {
		return w, keys, err
	}
	for rows.Next() {
		k, e := scanManagedKey(rows, false)
		if e != nil {
			rows.Close()
			return w, keys, e
		}
		keys = append(keys, k)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return w, keys, err
	}
	return w, keys, tx.Commit(ctx)
}

func ownerFromColumns(kind, id string) *config.KeyOwner {
	if kind == "" || id == "" {
		return nil
	}
	return &config.KeyOwner{Kind: kind, ID: id}
}

func lockActiveTeam(ctx context.Context, tx pgx.Tx, teamID string) error {
	var active bool
	err := tx.QueryRow(ctx, `SELECT deleted_at IS NULL FROM gateway_teams WHERE id=$1 FOR SHARE`, teamID).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !active) {
		return ErrIdentityNotFound
	}
	return err
}

func validateResponsible(ctx context.Context, tx pgx.Tx, userID string) error {
	if userID == "" {
		return nil
	}
	if !config.ValidConsoleUserID(userID) {
		return ErrOwnerInvalid
	}
	var active bool
	err := tx.QueryRow(ctx, `SELECT disabled_at IS NULL FROM gateway_console_users WHERE id=$1`, userID).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !active) {
		return ErrOwnerInvalid
	}
	return err
}

// validateOwnerTx proves the reference against the authoritative directory.
// The caller has already locked the key team; a workload is share-locked here.
func validateOwnerTx(ctx context.Context, tx pgx.Tx, teamID string, owner *config.KeyOwner) error {
	if owner == nil {
		return nil
	}
	if config.ValidateOwnerShape(owner) != nil {
		return ErrOwnerInvalid
	}
	if owner.Kind == config.OwnerKindWorkload {
		var team string
		var active bool
		err := tx.QueryRow(ctx, `SELECT team_id,disabled_at IS NULL AND deleted_at IS NULL FROM gateway_workloads WHERE id=$1 AND team_id=$2 FOR SHARE`, owner.ID, teamID).Scan(&team, &active)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (!active || team != teamID)) {
			return ErrOwnerInvalid
		}
		return err
	}
	var role string
	var active, member bool
	err := tx.QueryRow(ctx, `SELECT u.role,u.disabled_at IS NULL,EXISTS(SELECT 1 FROM gateway_effective_user_teams m WHERE m.user_id=u.id AND m.team_id=$2) FROM gateway_console_users u JOIN gateway_teams t ON t.id=$2 WHERE u.id=$1 AND (u.organization_id IS NULL OR u.organization_id=t.organization_id)`, owner.ID, teamID).Scan(&role, &active, &member)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrOwnerInvalid
	}
	if err != nil {
		return err
	}
	// Team-scoped roles may own keys only in their own teams; global console
	// roles have no memberships. Ownership grants nothing by itself; with
	// the scope mcp:management the key acts as its owner on the management
	// MCP tools, which check the membership again on every call.
	scoped := role == "user" || role == "team_viewer" || role == "team_admin"
	if !active || (scoped && !member) {
		return ErrOwnerInvalid
	}
	return nil
}

func (s *Store) CreateWorkload(ctx context.Context, id, teamID string, in WorkloadInput, requestID string) (WorkloadRecord, error) {
	if !config.ValidWorkloadID(id) || !strings.HasPrefix(id, "wl_") || !config.ValidWorkloadText(in.Name, in.Description) {
		return WorkloadRecord{}, ErrInventoryFilter
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return WorkloadRecord{}, err
	}
	defer tx.Rollback(ctx)
	if err = lockActiveTeam(ctx, tx, teamID); err != nil {
		return WorkloadRecord{}, err
	}
	if err = validateResponsible(ctx, tx, in.Responsible); err != nil {
		return WorkloadRecord{}, err
	}
	var disabled any
	if in.Disabled {
		disabled = time.Now().UTC()
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_workloads(id,team_id,name,description,responsible_user_id,source,disabled_at) VALUES($1,$2,$3,$4,NULLIF($5,''),'console',$6)`, id, teamID, in.Name, in.Description, in.Responsible, disabled); err != nil {
		return WorkloadRecord{}, duplicate(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('workload.create',$1,$2,$3)`, id, auditActor(ctx), requestID); err != nil {
		return WorkloadRecord{}, err
	}
	w, err := scanWorkload(tx.QueryRow(ctx, `SELECT `+workloadColumns+` FROM gateway_workloads w LEFT JOIN gateway_console_users u ON u.id=w.responsible_user_id WHERE w.id=$1`, id))
	if err != nil {
		return w, err
	}
	return w, tx.Commit(ctx)
}

// lockWorkload resolves the team first so every writer acquires team -> workload.
func lockWorkload(ctx context.Context, tx pgx.Tx, id string, teamIDs []string) (string, string, int64, error) {
	var team string
	err := tx.QueryRow(ctx, `SELECT team_id FROM gateway_workloads WHERE id=$1 AND deleted_at IS NULL AND ($2::text[] IS NULL OR team_id=ANY($2))`, id, teamIDs).Scan(&team)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", 0, ErrIdentityNotFound
	}
	if err != nil {
		return "", "", 0, err
	}
	if err = lockActiveTeam(ctx, tx, team); err != nil {
		return "", "", 0, err
	}
	var source string
	var version int64
	err = tx.QueryRow(ctx, `SELECT source,version FROM gateway_workloads WHERE id=$1 AND team_id=$2 AND deleted_at IS NULL FOR UPDATE`, id, team).Scan(&source, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", 0, ErrIdentityNotFound
	}
	return team, source, version, err
}

func (s *Store) UpdateWorkload(ctx context.Context, id string, in WorkloadInput, version int64, requestID string) (WorkloadRecord, error) {
	if !config.ValidWorkloadText(in.Name, in.Description) {
		return WorkloadRecord{}, ErrInventoryFilter
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return WorkloadRecord{}, err
	}
	defer tx.Rollback(ctx)
	_, source, current, err := lockWorkload(ctx, tx, id, nil)
	if err != nil {
		return WorkloadRecord{}, err
	}
	if source != "console" {
		return WorkloadRecord{}, ErrIdentityDeclared
	}
	if current != version {
		return WorkloadRecord{}, ErrConflict
	}
	if err = validateResponsible(ctx, tx, in.Responsible); err != nil {
		return WorkloadRecord{}, err
	}
	var wasDisabled bool
	if err = tx.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM gateway_workloads WHERE id=$1`, id).Scan(&wasDisabled); err != nil {
		return WorkloadRecord{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_workloads SET name=$2,description=$3,responsible_user_id=NULLIF($4,''),disabled_at=CASE WHEN $5 THEN coalesce(disabled_at,now()) ELSE NULL END,version=version+1,updated_at=now() WHERE id=$1`, id, in.Name, in.Description, in.Responsible, in.Disabled); err != nil {
		return WorkloadRecord{}, err
	}
	action := "workload.update"
	if in.Disabled && !wasDisabled {
		action = "workload.disable"
	} else if !in.Disabled && wasDisabled {
		action = "workload.enable"
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ($1,$2,$3,$4)`, action, id, auditActor(ctx), requestID); err != nil {
		return WorkloadRecord{}, err
	}
	w, err := scanWorkload(tx.QueryRow(ctx, `SELECT `+workloadColumns+` FROM gateway_workloads w LEFT JOIN gateway_console_users u ON u.id=w.responsible_user_id WHERE w.id=$1`, id))
	if err != nil {
		return w, err
	}
	return w, tx.Commit(ctx)
}

// DeleteWorkload is logical and requires that no active managed key still
// points to it; historical usage keeps the captured owner ID.
func (s *Store) DeleteWorkload(ctx context.Context, id, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, source, _, err := lockWorkload(ctx, tx, id, nil)
	if err != nil {
		return err
	}
	if source != "console" {
		return ErrIdentityDeclared
	}
	var inUse bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_managed_keys WHERE owner_kind='workload' AND owner_id=$1 AND revoked_at IS NULL AND deleted_at IS NULL)`, id).Scan(&inUse); err != nil {
		return err
	}
	if inUse {
		return ErrWorkloadInUse
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_workloads SET deleted_at=now(),version=version+1,updated_at=now() WHERE id=$1`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('workload.delete',$1,$2,$3)`, id, auditActor(ctx), requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RevokeWorkloadKeys is the explicit kill switch: it revokes every active
// managed key owned by the workload in one transaction and audits each key.
// Declarative YAML keys cannot be revoked here; the caller reports them.
func (s *Store) RevokeWorkloadKeys(ctx context.Context, id, requestID string) ([]string, error) {
	revoked := []string{}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return revoked, err
	}
	defer tx.Rollback(ctx)
	if _, _, _, err = lockWorkload(ctx, tx, id, nil); err != nil {
		return revoked, err
	}
	rows, err := tx.Query(ctx, `UPDATE gateway_managed_keys SET revoked_at=now(),updated_at=clock_timestamp() WHERE id IN (SELECT id FROM gateway_managed_keys WHERE owner_kind='workload' AND owner_id=$1 AND revoked_at IS NULL AND deleted_at IS NULL ORDER BY id FOR UPDATE) RETURNING id`, id)
	if err != nil {
		return revoked, err
	}
	for rows.Next() {
		var keyID string
		if err = rows.Scan(&keyID); err != nil {
			rows.Close()
			return revoked, err
		}
		revoked = append(revoked, keyID)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return revoked, err
	}
	for _, keyID := range revoked {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('key.revoke',$1,$2,$3)`, keyID, auditActor(ctx), requestID); err != nil {
			return revoked, err
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('workload.revoke_keys',$1,$2,$3)`, id, auditActor(ctx), requestID); err != nil {
		return revoked, err
	}
	return revoked, tx.Commit(ctx)
}

// SetManagedKeyOwner rebinds attribution for future requests only. Events and
// receipts already persisted keep the owner captured when they were accepted.
func (s *Store) SetManagedKeyOwner(ctx context.Context, keyID string, owner *config.KeyOwner, version int64, refuse []string, requestID string) (ManagedKey, error) {
	var k ManagedKey
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return k, err
	}
	defer tx.Rollback(ctx)
	var team string
	err = tx.QueryRow(ctx, `SELECT team_id FROM gateway_managed_keys WHERE id=$1 AND deleted_at IS NULL`, keyID).Scan(&team)
	if errors.Is(err, pgx.ErrNoRows) {
		return k, ErrIdentityNotFound
	}
	if err != nil {
		return k, err
	}
	if err = keySecurityAdmin(ctx, tx); err != nil {
		return k, err
	}
	if err = keySecurityControl(ctx, tx); err != nil {
		return k, err
	}
	if err = enforceKeyPolicy(ctx, owner, nil, true, false); err != nil {
		return k, err
	}
	if err = lockActiveTeam(ctx, tx, team); err != nil {
		return k, err
	}
	if err = validateOwnerTx(ctx, tx, team, owner); err != nil {
		return k, err
	}
	var current int64
	var scopes []string
	err = tx.QueryRow(ctx, `SELECT owner_version,scopes FROM gateway_managed_keys WHERE id=$1 AND team_id=$2 AND deleted_at IS NULL FOR UPDATE`, keyID, team).Scan(&current, &scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return k, ErrIdentityNotFound
	}
	if err != nil {
		return k, err
	}
	// A key that acts as its owner on the gateway's own tools is rebound
	// only by who could grant its scope (refuse is empty for them).
	if err = refuseGatewayToolScope(scopes, refuse); err != nil {
		return k, err
	}
	if current != version {
		return k, ErrConflict
	}
	kind, id := "", ""
	if owner != nil {
		kind, id = owner.Kind, owner.ID
	}
	k, err = scanManagedKey(tx.QueryRow(ctx, `UPDATE gateway_managed_keys SET owner_kind=NULLIF($2,''),owner_id=NULLIF($3,''),owner_version=owner_version+1,updated_at=CASE WHEN (owner_kind,owner_id) IS DISTINCT FROM (NULLIF($2,''),NULLIF($3,'')) THEN clock_timestamp() ELSE updated_at END WHERE id=$1 RETURNING `+managedKeyColumns, keyID, kind, id), false)
	if err != nil {
		return k, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('key.owner',$1,$2,$3)`, keyID, auditActor(ctx), requestID); err != nil {
		return k, err
	}
	return k, tx.Commit(ctx)
}

// EnsureDeclaredWorkloads reconciles YAML workloads. References to console
// users must already exist; YAML never creates or enables a user. A declared
// workload cannot move teams because keys already bound to it would diverge.
func (s *Store) EnsureDeclaredWorkloads(ctx context.Context, c *config.Config) error {
	refs := c.DeclaredUserReferences()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = lockDeclaredSeeding(ctx, tx); err != nil {
		return err
	}
	if len(refs) > 0 {
		var found int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_console_users WHERE id=ANY($1)`, refs).Scan(&found); err != nil {
			return err
		}
		if found != len(refs) {
			return fmt.Errorf("YAML references %d unknown console user(s); create them before declaring ownership", len(refs)-found)
		}
	}
	// The teams, one read of every declared workload and one pipelined batch
	// of writes, so the round trips do not grow with the declaration.
	ids := make([]string, 0, len(c.Workloads))
	teams := make([]string, 0, len(c.Workloads))
	for _, w := range c.Workloads {
		ids = append(ids, w.ID)
		teams = append(teams, w.Team)
	}
	if err = insertDeclaredTeams(ctx, tx, teams); err != nil {
		return err
	}
	type current struct{ team, source string }
	existing := map[string]current{}
	rows, err := tx.Query(ctx, `SELECT id,team_id,source FROM gateway_workloads WHERE id=ANY($1) ORDER BY id FOR UPDATE`, ids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var w current
		if err = rows.Scan(&id, &w.team, &w.source); err != nil {
			rows.Close()
			return err
		}
		existing[id] = w
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	b := &pgx.Batch{}
	now := time.Now().UTC()
	for _, w := range c.Workloads {
		if found, ok := existing[w.ID]; ok && (found.source != "yaml" || found.team != w.Team) {
			return fmt.Errorf("workload %q conflicts with an existing workload or changed team", w.ID)
		}
		var disabled any
		if w.Disabled {
			disabled = now
		}
		b.Queue(`INSERT INTO gateway_workloads(id,team_id,name,description,responsible_user_id,source,disabled_at) VALUES($1,$2,$3,$4,NULLIF($5,''),'yaml',$6)
ON CONFLICT(id) DO UPDATE SET name=EXCLUDED.name,description=EXCLUDED.description,responsible_user_id=EXCLUDED.responsible_user_id,disabled_at=CASE WHEN $7 THEN coalesce(gateway_workloads.disabled_at,EXCLUDED.disabled_at) ELSE NULL END,deleted_at=NULL,
version=CASE WHEN (gateway_workloads.name,gateway_workloads.description,coalesce(gateway_workloads.responsible_user_id,''),gateway_workloads.disabled_at IS NOT NULL,gateway_workloads.deleted_at IS NOT NULL) IS DISTINCT FROM (EXCLUDED.name,EXCLUDED.description,coalesce(EXCLUDED.responsible_user_id,''),$7,false) THEN gateway_workloads.version+1 ELSE gateway_workloads.version END,updated_at=now()`, w.ID, w.Team, w.Name, w.Description, w.Responsible, disabled, w.Disabled)
	}
	b.Queue(`UPDATE gateway_workloads SET deleted_at=now(),version=version+1,updated_at=now() WHERE source='yaml' AND deleted_at IS NULL AND NOT (id=ANY($1))`, ids)
	if err = sendBatch(ctx, tx, b, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
