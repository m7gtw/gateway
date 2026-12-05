package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrPromptDelegationDisabled = errors.New("delegated prompt mutations are disabled")

type promptMutationProof struct {
	scoped  bool
	version int64
	context promptDelegationContext
}

func lockPromptActor(ctx context.Context, tx pgx.Tx, write bool) (string, string, error) {
	actor := auditActor(ctx)
	if actor == "bootstrap_admin" {
		return "admin", actor, nil
	}
	lock := " FOR SHARE"
	if write {
		lock = " FOR UPDATE"
	}
	var role string
	e := tx.QueryRow(ctx, `SELECT role FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL`+lock, actor).Scan(&role)
	if errors.Is(e, pgx.ErrNoRows) {
		return "", actor, ErrTeamForbidden
	}
	return role, actor, e
}
func promptDelegationConfig(ctx context.Context, tx pgx.Tx, write bool) (promptDelegationContext, int64, error) {
	v, ok := ctx.Value(promptDelegationContextKey{}).(promptDelegationContext)
	if !ok || v.config == nil {
		return v, 0, ErrPromptDelegationDenied
	}
	clause := " FOR SHARE"
	if write {
		clause = " FOR UPDATE"
	}
	var version int64
	if e := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`+clause).Scan(&version); e != nil {
		return v, 0, e
	}
	return v, version, nil
}
func promptDelegatedRights(ctx context.Context, tx pgx.Tx, v promptDelegationContext, user, team string) (map[string]bool, error) {
	out := map[string]bool{}
	c := v.config
	if !c.Features["prompt_scoped_write"] || !c.Features["prompt_management"] || !c.Features["prompt_registry"] || !c.Features["prompt_scoped_read"] || !c.Features["console_users"] || !c.Features["granular_rbac"] {
		return out, ErrPromptDelegationDisabled
	}
	state, e := readPromptDelegation(ctx, tx)
	if e != nil {
		return out, e
	}
	if !state.initialized || state.fingerprint != v.fingerprint {
		return out, ErrPromptDelegationBaseChanged
	}
	for _, row := range state.effective() {
		if row.Team == team {
			for _, action := range row.Actions {
				out[action] = true
			}
		}
	}
	for _, action := range config.PromptDelegationActions() {
		if !out[action] {
			continue
		}
		if e = checkCustomRoleActionLocked(ctx, tx, user, action); errors.Is(e, ErrCustomRoleDenied) {
			delete(out, action)
		} else if e != nil {
			return nil, e
		}
	}
	if !c.Features["prompt_scoped_publish"] {
		delete(out, "prompts:publish")
	}
	if c.Features["prompt_entitlements"] || c.Features["feature_plan_entitlements"] {
		policy := c.EntitlementPolicy()
		teams, e := entitledPromptTeams(ctx, tx, []string{team}, policy)
		if e != nil {
			return out, e
		}
		if len(teams) != 1 {
			return map[string]bool{}, nil
		}
		if policy.FeatureCeilings {
			allowed, e := entitledResourceTeams(ctx, tx, []string{team}, policy, "prompt_scoped_write")
			if e != nil {
				return out, e
			}
			if len(allowed) != 1 {
				return map[string]bool{}, nil
			}
			allowed, e = entitledResourceTeams(ctx, tx, []string{team}, policy, "prompt_scoped_publish")
			if e != nil {
				return out, e
			}
			if len(allowed) != 1 {
				delete(out, "prompts:publish")
			}
		}
	}
	return out, nil
}

// Scoped ownership and visibility are checked before caller CAS/fingerprint
// diagnostics. Global administrators keep the accepted mutation behavior.
func beginPromptMutation(ctx context.Context, tx pgx.Tx, id, team, action string, base PromptBase) (promptMutationProof, error) {
	proof := promptMutationProof{}
	role, user, e := lockPromptActor(ctx, tx, true)
	if e != nil {
		return proof, e
	}
	if role == "admin" {
		if e = lockPromptOwner(ctx, tx, team); e != nil {
			return proof, e
		}
		_, e = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('gateway-prompts:' || $1 || ':' || $2,0))`, team, id)
		return proof, e
	}
	if role != "user" && role != "team_admin" {
		return proof, ErrPromptDelegationDenied
	}
	proof.scoped = true
	// Control is exclusive from the start: publication may advance its version.
	v, observedVersion, e := promptDelegationConfig(ctx, tx, true)
	if e != nil {
		return proof, e
	}
	proof.context = v
	proof.version = observedVersion
	var member bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_effective_user_teams m JOIN gateway_teams t ON t.id=m.team_id WHERE m.user_id=$1 AND m.team_id=$2 AND t.deleted_at IS NULL)`, user, team).Scan(&member); e != nil {
		return proof, e
	}
	if !member {
		return proof, ErrPromptNotFound
	}
	if e = lockPromptOwner(ctx, tx, team); errors.Is(e, ErrIdentityNotFound) {
		return proof, ErrPromptNotFound
	} else if e != nil {
		return proof, e
	}
	if _, e = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('gateway-prompts:' || $1 || ':' || $2,0))`, team, id); e != nil {
		return proof, e
	}
	state, e := readPromptState(ctx, tx, id, team, true)
	if e == nil {
		if state.Disabled || state.Deleted {
			return proof, ErrPromptNotFound
		}
	} else if !errors.Is(e, ErrPromptNotFound) {
		return proof, e
	} else if action != "prompts:write" {
		return proof, ErrPromptNotFound
	}
	if base.Definition != nil && (base.Definition.Team != team || base.Definition.Disabled) {
		return proof, ErrPromptNotFound
	}
	if observedVersion != v.version {
		return proof, ErrConflict
	}
	if base.ExpectedFingerprint == nil || *base.ExpectedFingerprint != base.Fingerprint {
		return proof, ErrPromptBaseChanged
	}
	if e == nil && state.BaseFingerprint != base.Fingerprint {
		return proof, ErrPromptBaseChanged
	}
	rights, e := promptDelegatedRights(ctx, tx, v, user, team)
	if e != nil {
		return proof, e
	}
	if !rights[action] {
		return proof, ErrPromptDelegationDenied
	}
	return proof, nil
}
func promptMutationLicense(ctx context.Context, tx pgx.Tx, proof promptMutationProof, publish bool) error {
	if !proof.scoped {
		return nil
	}
	actions := []string{"prompt_scoped_write"}
	if publish {
		actions = append(actions, "prompt_scoped_publish")
	}
	return checkEntitlementGrant(ctx, tx, nil, actions)
}

// promptOperatorProtected: a model's system prompt pins the team's prompt
// (its owner team and ID) at another revision, or the change is
// destructive. A pin of another team's prompt of the same ID is another
// prompt's.
func promptOperatorProtected(c *config.Config, id, team string, targetRevision int, destructive bool) bool {
	for _, model := range c.Models {
		p := model.SystemPrompt
		if p == nil || p.PromptID != id || p.OwnerTeam != team {
			continue
		}
		if destructive || p.Revision != targetRevision {
			return true
		}
	}
	return false
}
func promptAvailabilityChange(ctx context.Context, tx pgx.Tx, proof promptMutationProof, id, request string) error {
	if !proof.scoped {
		return nil
	}
	// Fence a model candidate admitted before this publication: after waiting its
	// existing global CAS fails, rather than binding an obsolete publication.
	version := proof.version + 1
	if _, e := tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); e != nil {
		return e
	}
	_, e := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version)VALUES('prompt.availability','prompt:'||$1,$2,$3,$4)`, id, auditActor(ctx), request, version)
	return e
}
func promptReadLicense(c *config.Config, now time.Time, action string) bool {
	catalog, e := config.CompiledEnterpriseCatalog()
	if e != nil {
		return false
	}
	_, classified := catalog.Features[action]
	return !classified || c.LicenseView(now).EnterpriseAvailable
}

// PromptWriteAccess is advisory metadata only. Every mutation repeats these
// checks under its own live locks and rejects stale versions.
func (s *Store) PromptWriteAccess(ctx context.Context, ingress []string, bases []config.PromptDefinition) (PromptDelegatedAccess, error) {
	out := PromptDelegatedAccess{Teams: []string{}, Prompts: map[PromptRef]PromptActions{}}
	if len(ingress) == 0 {
		return out, nil
	}
	if len(ingress) > 20 || len(bases) > config.MaxPromptEntries {
		return out, ErrPromptCapacity
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	role, user, e := lockPromptActor(ctx, tx, false)
	if e != nil {
		return out, e
	}
	if role != "user" && role != "team_admin" {
		return out, tx.Commit(ctx)
	}
	v, observedVersion, e := promptDelegationConfig(ctx, tx, false)
	if e != nil {
		return out, e
	}
	if observedVersion != v.version {
		return out, ErrConflict
	}
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return out, e
	}
	rows, e := tx.Query(ctx, `SELECT t.id FROM gateway_teams t JOIN gateway_effective_user_teams m ON m.team_id=t.id WHERE m.user_id=$1 AND t.id=ANY($2::text[]) AND t.deleted_at IS NULL ORDER BY t.id FOR SHARE OF t`, user, ingress)
	if e != nil {
		return out, e
	}
	teams := []string{}
	for rows.Next() {
		var team string
		if e = rows.Scan(&team); e != nil {
			rows.Close()
			return out, e
		}
		teams = append(teams, team)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	rights := map[string]map[string]bool{}
	for _, team := range teams {
		r, err := promptDelegatedRights(ctx, tx, v, user, team)
		if errors.Is(err, ErrPromptDelegationBaseChanged) || errors.Is(err, ErrPromptDelegationDisabled) {
			return out, tx.Commit(ctx)
		}
		if err != nil {
			return out, err
		}
		if !promptReadLicense(v.config, now, "prompt_scoped_write") {
			r = map[string]bool{}
		}
		if !promptReadLicense(v.config, now, "prompt_scoped_publish") {
			delete(r, "prompts:publish")
		}
		rights[team] = r
		if r["prompts:write"] {
			out.Teams = append(out.Teams, team)
		}
	}
	baseMap := map[string]config.PromptDefinition{}
	for _, p := range bases {
		baseMap[p.ID] = p
	}
	rows, e = tx.Query(ctx, `SELECT `+promptStateColumns+` FROM gateway_prompt_states WHERE team=ANY($1) ORDER BY id,team LIMIT 1001`, teams)
	if e != nil {
		return out, e
	}
	count := 0
	persisted := map[PromptRef]bool{}
	for rows.Next() {
		p, err := scanPromptState(rows)
		if err != nil {
			rows.Close()
			return out, err
		}
		persisted[PromptRef{Team: p.Team, ID: p.ID}] = true
		if p.Disabled || p.Deleted {
			continue
		}
		count++
		if count > config.MaxPromptEntries {
			rows.Close()
			return out, ErrPromptCapacity
		}
		// A YAML definition is the base of its own team's prompt only.
		base := baseMap[p.ID]
		fp := ""
		if base.ID != "" && base.Team == p.Team {
			if base.Disabled {
				continue
			}
			fp, _ = config.PromptFingerprint(base)
		}
		if fp != p.BaseFingerprint {
			continue
		}
		r := rights[p.Team]
		pub := r["prompts:publish"]
		pinned := 0
		for _, model := range v.config.Models {
			ref := model.SystemPrompt
			if ref == nil || ref.PromptID != p.ID || ref.OwnerTeam != p.Team {
				continue
			}
			if ref.Revision < 1 || ref.Revision > p.RevisionCount || pinned != 0 && pinned != ref.Revision {
				pub = false
				break
			}
			pinned = ref.Revision
		}

		out.Prompts[PromptRef{Team: p.Team, ID: p.ID}] = PromptActions{Write: r["prompts:write"], Publish: pub, Delete: r["prompts:delete"] && (p.PublishedRevision == nil || r["prompts:publish"]) && !promptOperatorProtected(v.config, p.ID, p.Team, 0, true)}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	for _, p := range bases {
		ref := PromptRef{Team: p.Team, ID: p.ID}
		if _, ok := out.Prompts[ref]; ok || persisted[ref] || p.Disabled || !slices.Contains(teams, p.Team) {
			continue
		}
		out.Prompts[ref] = PromptActions{Write: rights[p.Team]["prompts:write"]}
	}
	return out, tx.Commit(ctx)
}
