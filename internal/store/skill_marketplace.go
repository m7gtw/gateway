package store

import (
	"context"
	"errors"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// GrantedSkill is one published skill revision a team may install.
type GrantedSkill struct {
	Revision    int
	ContentHash string
	Skill       config.SkillDefinition
}

// GrantedSkillsForTeam returns the current publications granted to one team,
// for an authenticated API key of that team: enabled, not deleted, owner and
// every grant active, unchanged YAML base, and, with entitlements, the team's
// plan includes skill_registry. It reads one REPEATABLE READ snapshot under
// the registry's shared lock, so a publication change is seen whole. The
// returned grants are reduced to the caller's team.
func (s *Store) GrantedSkillsForTeam(ctx context.Context, bases []config.SkillDefinition, team string, entitlements *config.PlanEntitlementsConfig) ([]GrantedSkill, error) {
	out := []GrantedSkill{}
	if team == "" {
		return out, ErrTeamForbidden
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, skillRegistryLock); err != nil {
		return nil, err
	}
	teams := []string{team}
	if entitlements != nil {
		if teams, err = entitledResourceTeams(ctx, tx, teams, *entitlements, "skill_registry"); err != nil {
			return nil, err
		}
		if len(teams) == 0 {
			return out, tx.Commit(ctx)
		}
	}
	records, err := skillCatalog(ctx, tx, bases, teams)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(records))
	for id := range records {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		r := records[id]
		if r.State.Disabled || r.State.Deleted || r.State.BaseChanged || !r.State.ReferencesActive {
			continue
		}
		var v config.SkillDefinition
		if r.YAML != nil {
			v = config.CloneSkills([]config.SkillDefinition{*r.YAML})[0]
		} else {
			stored, err := readSkillVersion(ctx, tx, id, r.Revision.Revision)
			if errors.Is(err, ErrSkillIntegrity) {
				// A tampered row is never served; the others still are.
				continue
			}
			if err != nil {
				return nil, err
			}
			v = stored.Skill
		}
		granted := skillIntersection(v.AllowedTeams, teams)
		if v.Team != r.State.Team || len(granted) == 0 {
			continue
		}
		v.AllowedTeams = granted
		out = append(out, GrantedSkill{Revision: r.Revision.Revision, ContentHash: r.Revision.ContentHash, Skill: v})
	}
	return out, tx.Commit(ctx)
}
