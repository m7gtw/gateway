package store

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func lockSkillReferences(ctx context.Context, tx pgx.Tx, p config.SkillDefinition) error {
	ids := skillRefs(p)
	unique := []string{}
	for _, id := range ids {
		if len(unique) == 0 || unique[len(unique)-1] != id {
			unique = append(unique, id)
		}
	}
	rows, e := tx.Query(ctx, `SELECT id FROM gateway_teams WHERE id=ANY($1::text[]) AND deleted_at IS NULL ORDER BY id FOR SHARE`, unique)
	if e != nil {
		return e
	}
	count := 0
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			rows.Close()
			return e
		}
		count++
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	if count != len(unique) {
		return ErrIdentityNotFound
	}
	return nil
}
func skillWriteBase(bases []config.SkillDefinition, id, fingerprint string) (*config.SkillDefinition, error) {
	defs, meta, e := skillBases(bases)
	if e != nil {
		return nil, e
	}
	if meta[id].Fingerprint != fingerprint {
		return nil, ErrSkillBaseChanged
	}
	if p, ok := defs[id]; ok {
		return &p, nil
	}
	return nil, nil
}
func appendSkillRevision(ctx context.Context, tx pgx.Tx, p config.SkillDefinition, state SkillState, base string, source, requestID string) (SkillState, error) {
	p = config.CloneSkills([]config.SkillDefinition{p})[0]
	if state.RevisionCount >= config.MaxSkillRevisions {
		return state, ErrSkillCapacity
	}
	// Capacity includes latent YAML and tombstones; callers supply a catalog
	// already bounded by the union of the two sources before creating a new ID.
	state.ID = p.ID
	state.Team = p.Team
	state.Version++
	state.CurrentRevision++
	state.RevisionCount++
	state.Source = source
	state.Disabled = p.Disabled
	state.Deleted = false
	state.BaseFingerprint = base
	state.CurrentBaseFingerprint = base
	raw, e := json.Marshal(p)
	if e != nil {
		return state, e
	}
	hash, e := config.SkillFingerprint(p)
	if e != nil {
		return state, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_skill_states(id,team,version,current_revision,published_revision,revision_count,source,disabled,deleted,base_fingerprint) VALUES($1,$2,$3,$4,$5,$6,$7,$8,false,$9) ON CONFLICT(id) DO UPDATE SET version=EXCLUDED.version,current_revision=EXCLUDED.current_revision,published_revision=EXCLUDED.published_revision,revision_count=EXCLUDED.revision_count,source=EXCLUDED.source,disabled=EXCLUDED.disabled,deleted=false,base_fingerprint=EXCLUDED.base_fingerprint,updated_at=clock_timestamp()`, p.ID, p.Team, state.Version, state.CurrentRevision, state.PublishedRevision, state.RevisionCount, source, p.Disabled, base); e != nil {
		return state, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_skill_revisions(skill_id,revision,name,description,content_hash,files_sha256,source,body,actor,request_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, p.ID, state.CurrentRevision, p.Name, p.Description, hash, config.SkillFilesHash(p.Files), source, string(raw), auditActor(ctx), requestID); e != nil {
		return state, e
	}
	grants := append([]string{}, p.AllowedTeams...)
	sort.Strings(grants)
	for _, id := range grants {
		if _, e = tx.Exec(ctx, `INSERT INTO gateway_skill_grants(skill_id,revision,team_id) VALUES($1,$2,$3)`, p.ID, state.CurrentRevision, id); e != nil {
			return state, e
		}
	}
	state.Name = p.Name
	state.Description = p.Description
	state.ContentHash = hash
	state.OwnerActive = true
	state.ReferencesActive = true
	state.BaseChanged = false
	if e = tx.QueryRow(ctx, `SELECT updated_at FROM gateway_skill_states WHERE id=$1`, p.ID).Scan(&state.UpdatedAt); e != nil {
		return state, e
	}
	return state, nil
}
func auditSkill(ctx context.Context, tx pgx.Tx, state SkillState, action, request string) error {
	_, e := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,$5)`, action, "skill:"+state.ID, auditActor(ctx), request, state.Version)
	return e
}

func (s *Store) SaveSkill(ctx context.Context, bases []config.SkillDefinition, p config.SkillDefinition, version int64, fingerprint, request string) (SkillState, error) {
	if e := config.ValidateSkill(p); e != nil {
		return SkillState{}, e
	}
	if p.Published || version < 0 {
		return SkillState{}, ErrConflict
	}
	p = config.CloneSkills([]config.SkillDefinition{p})[0]
	base, e := skillWriteBase(bases, p.ID, fingerprint)
	if e != nil {
		return SkillState{}, e
	}
	if base != nil && base.Team != p.Team {
		return SkillState{}, ErrConflict
	}
	tx, _, e := s.skillTx(ctx, true, nil, nil)
	if e != nil {
		return SkillState{}, e
	}
	defer tx.Rollback(ctx)
	records, e := skillCatalog(ctx, tx, bases, nil)
	if e != nil {
		return SkillState{}, e
	}
	r, exists := records[p.ID]
	if exists && (r.State.Team != p.Team || r.State.Version != version) || !exists && version != 0 {
		return SkillState{}, ErrConflict
	}
	if !exists && len(records) >= config.MaxSkillEntries {
		return SkillState{}, ErrSkillCapacity
	}
	if e = lockSkillReferences(ctx, tx, p); e != nil {
		return SkillState{}, e
	}
	state := r.State
	if r.YAML != nil {
		state = SkillState{ID: p.ID, Team: p.Team}
	}
	if state.BaseFingerprint != fingerprint {
		state.PublishedRevision = nil
	}
	state, e = appendSkillRevision(ctx, tx, p, state, fingerprint, "console", request)
	if e != nil {
		return state, e
	}
	if e = auditSkill(ctx, tx, state, "skill.set", request); e != nil {
		return state, e
	}
	return state, tx.Commit(ctx)
}
func (s *Store) PublishSkill(ctx context.Context, bases []config.SkillDefinition, id string, version int64, fingerprint string, revision int, request string) (SkillState, error) {
	return s.PublishSkillChecked(ctx, bases, id, version, fingerprint, revision, request, nil)
}

// PublishSkillChecked publishes like PublishSkill after gate accepts the exact
// revision being published, read inside the same locked transaction, so a
// signature or content check cannot be raced by a concurrent save.
func (s *Store) PublishSkillChecked(ctx context.Context, bases []config.SkillDefinition, id string, version int64, fingerprint string, revision int, request string, gate func(config.SkillDefinition) error) (SkillState, error) {
	if version < 0 || revision < 0 {
		return SkillState{}, ErrConflict
	}
	_, e := skillWriteBase(bases, id, fingerprint)
	if e != nil {
		return SkillState{}, e
	}
	tx, _, e := s.skillTx(ctx, true, nil, nil)
	if e != nil {
		return SkillState{}, e
	}
	defer tx.Rollback(ctx)
	records, e := skillCatalog(ctx, tx, bases, nil)
	if e != nil {
		return SkillState{}, e
	}
	r, exists := records[id]
	if !exists {
		return SkillState{}, ErrSkillNotFound
	}
	state := r.State
	if state.Version != version {
		return state, ErrConflict
	}
	if state.Team == "" || state.Disabled || state.Deleted {
		return state, ErrSkillUnavailable
	}
	if state.BaseChanged {
		return state, ErrSkillBaseChanged
	}
	var p config.SkillDefinition
	if r.YAML != nil {
		if revision != 0 {
			return state, ErrSkillNotFound
		}
		p = *r.YAML
		if gate != nil {
			if e = gate(p); e != nil {
				return state, e
			}
		}
		if e = lockSkillReferences(ctx, tx, p); e != nil {
			return state, e
		}
		state, e = appendSkillRevision(ctx, tx, p, SkillState{ID: id, Team: p.Team}, fingerprint, "yaml", request)
		if e != nil {
			return state, e
		}
		revision = state.CurrentRevision
	} else {
		v, err := readSkillVersion(ctx, tx, id, revision)
		if err != nil {
			return state, err
		}
		p = v.Skill
		if p.Team != state.Team {
			return state, ErrConflict
		}
		if p.Disabled {
			return state, ErrSkillUnavailable
		}
		if gate != nil {
			if e = gate(p); e != nil {
				return state, e
			}
		}
		if e = lockSkillReferences(ctx, tx, p); e != nil {
			return state, e
		}
		state.Version++
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_skill_states SET published_revision=$2,version=$3,updated_at=clock_timestamp() WHERE id=$1`, id, revision, state.Version); e != nil {
		return state, e
	}
	state.PublishedRevision = &revision
	if e = tx.QueryRow(ctx, `SELECT updated_at FROM gateway_skill_states WHERE id=$1`, id).Scan(&state.UpdatedAt); e != nil {
		return state, e
	}
	if e = auditSkill(ctx, tx, state, "skill.publish", request); e != nil {
		return state, e
	}
	return state, tx.Commit(ctx)
}
func (s *Store) RemoveSkill(ctx context.Context, bases []config.SkillDefinition, id string, version int64, fingerprint, mode, request string) (SkillState, error) {
	if version < 0 || (mode != "disable" && mode != "revert") {
		return SkillState{}, ErrConflict
	}
	base, e := skillWriteBase(bases, id, fingerprint)
	if e != nil {
		return SkillState{}, e
	}
	tx, _, e := s.skillTx(ctx, true, nil, nil)
	if e != nil {
		return SkillState{}, e
	}
	defer tx.Rollback(ctx)
	records, e := skillCatalog(ctx, tx, bases, nil)
	if e != nil {
		return SkillState{}, e
	}
	r, exists := records[id]
	if !exists {
		return SkillState{}, ErrSkillNotFound
	}
	state := r.State
	if state.Version != version || base != nil && base.Team != state.Team {
		return state, ErrConflict
	}
	if mode == "revert" && base != nil {
		if e = lockSkillReferences(ctx, tx, *base); e != nil {
			return state, e
		}
		if r.YAML != nil {
			state = SkillState{ID: id, Team: base.Team}
		}
		state.PublishedRevision = nil
		state, e = appendSkillRevision(ctx, tx, *base, state, fingerprint, "yaml", request)
		if e != nil {
			return state, e
		}
		if base.Published && !base.Disabled {
			rev := state.CurrentRevision
			state.PublishedRevision = &rev
			if _, e = tx.Exec(ctx, `UPDATE gateway_skill_states SET published_revision=$2 WHERE id=$1`, id, rev); e != nil {
				return state, e
			}
		}
	} else {
		if r.YAML != nil {
			p := *r.YAML // Materialize once so removing the override cannot resurrect YAML.
			if e = lockSkillReferences(ctx, tx, p); e != nil {
				return state, e
			}
			state, e = appendSkillRevision(ctx, tx, p, SkillState{ID: id, Team: p.Team}, fingerprint, "console", request)
			if e != nil {
				return state, e
			}
		} else {
			state.Version++
		}
		state.Disabled = true
		state.Deleted = true
		state.PublishedRevision = nil
		if _, e = tx.Exec(ctx, `UPDATE gateway_skill_states SET disabled=true,deleted=true,published_revision=NULL,version=$2,updated_at=clock_timestamp() WHERE id=$1`, id, state.Version); e != nil {
			return state, e
		}
		if e = tx.QueryRow(ctx, `SELECT updated_at FROM gateway_skill_states WHERE id=$1`, id).Scan(&state.UpdatedAt); e != nil {
			return state, e
		}
	}
	if e = auditSkill(ctx, tx, state, "skill."+mode, request); e != nil {
		return state, e
	}
	return state, tx.Commit(ctx)
}
