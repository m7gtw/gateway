package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"sort"

	"github.com/jackc/pgx/v5"
)

var ErrPublicHubOverrideNotFound = errors.New("public_hub override not found")

// v114: one console override of the public hub listings (mcp_servers, agents,
// skills). Absent means the YAML declaration applies.
func migratePublicHub(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_public_hub_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL); INSERT INTO gateway_schema_migrations(version) VALUES(114)`)
	return err
}

func publicHubOverride(ctx context.Context, tx pgx.Tx) (*config.PublicHubListings, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_public_hub_override WHERE id=1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var value config.PublicHubListings
	if json.Unmarshal(raw, &value) != nil || value.Validate() != nil {
		return nil, errors.New("invalid persisted public_hub override")
	}
	return &value, nil
}

// SetPublicHubListings replaces (or, with nil, reverts) the console override
// under the global configuration CAS lock with a committed actor audit.
func (s *Store) SetPublicHubListings(ctx context.Context, value *config.PublicHubListings, expected int64, requestID string) (int64, error) {
	if value != nil {
		if err := value.Validate(); err != nil {
			return 0, err
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expected {
		return version, ErrConflict
	}
	action := "public_hub.revert"
	if value == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_public_hub_override WHERE id=1`)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return version, ErrPublicHubOverrideNotFound
		}
	} else {
		action = "public_hub.set"
		raw, err := json.Marshal(value.Clone())
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_public_hub_override(id,body) VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`, raw); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'public_hub',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

// PublicHubSkill is the allowlisted projection of one distributable skill:
// metadata of the published revision only, never the owner team, grants,
// draft text, file contents or revision authors.
type PublicHubSkill struct {
	ID          string
	Name        string
	Description string
	Revision    int
	FilesSHA256 string
	Files       []string
}

// PublishedSkillsForHub returns, among ids, the skills a scoped reader could
// receive in principle: enabled, not deleted, with a published revision, an
// active owner, at least one grant to an active team, no grant to a deleted
// team and an unchanged YAML base. Plan entitlements are not applied: the
// listing grants nothing, and each reader's own entitlements still do. It
// needs no actor because it reveals only what the operator chose to list.
func (s *Store) PublishedSkillsForHub(ctx context.Context, bases []config.SkillDefinition, ids []string) ([]PublicHubSkill, error) {
	out := []PublicHubSkill{}
	if len(ids) == 0 {
		return out, nil
	}
	defs, meta, err := skillBases(bases)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(meta)
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT s.id,v.revision,v.content_hash,v.files_sha256,v.body FROM gateway_skill_states s JOIN gateway_skill_revisions v ON v.skill_id=s.id AND v.revision=s.published_revision
 WHERE s.id=ANY($1::text[]) AND NOT s.disabled AND NOT s.deleted AND s.published_revision IS NOT NULL
 AND EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=s.team AND t.deleted_at IS NULL)
 AND NOT EXISTS(SELECT 1 FROM gateway_skill_grants g JOIN gateway_teams t ON t.id=g.team_id WHERE g.skill_id=s.id AND g.revision=v.revision AND t.deleted_at IS NOT NULL)
 AND EXISTS(SELECT 1 FROM gateway_skill_grants g JOIN gateway_teams t ON t.id=g.team_id AND t.deleted_at IS NULL WHERE g.skill_id=s.id AND g.revision=s.published_revision)
 AND s.base_fingerprint=COALESCE($2::jsonb->s.id->>'fingerprint','')
 AND (NOT ($2::jsonb ? s.id) OR ($2::jsonb->s.id->>'team'=s.team AND NOT ($2::jsonb->s.id->>'disabled')::boolean))
 ORDER BY s.id`, ids, string(raw))
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for rows.Next() {
		var item PublicHubSkill
		var body, contentHash string
		if err = rows.Scan(&item.ID, &item.Revision, &contentHash, &item.FilesSHA256, &body); err != nil {
			rows.Close()
			return nil, err
		}
		if len(body) > config.MaxSkillJSONBytes {
			rows.Close()
			return nil, ErrSkillCapacity
		}
		def, e := config.DecodeSkillJSON([]byte(body))
		fp, fe := config.SkillFingerprint(def)
		if e != nil || fe != nil || fp != contentHash || def.ID != item.ID || config.SkillFilesHash(def.Files) != item.FilesSHA256 {
			rows.Close()
			return nil, ErrConflict
		}
		item.Name, item.Description, item.Files = def.Name, def.Description, skillFilePaths(def)
		out = append(out, item)
		seen[item.ID] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	// Bare YAML skills are distributable only while declared published,
	// enabled and with every referenced team active, and never persisted.
	wanted := map[string]bool{}
	for _, id := range ids {
		wanted[id] = true
	}
	yamlIDs, refs := []string{}, []string{}
	for id, v := range defs {
		if wanted[id] && !seen[id] && v.Published && !v.Disabled && len(v.AllowedTeams) > 0 {
			yamlIDs = append(yamlIDs, id)
			refs = append(refs, skillRefs(v)...)
		}
	}
	if len(yamlIDs) > 0 {
		persisted := map[string]bool{}
		rows, err = tx.Query(ctx, `SELECT id FROM gateway_skill_states WHERE id=ANY($1::text[])`, yamlIDs)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			persisted[id] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		active, err := activeSkillTeams(ctx, tx, refs)
		if err != nil {
			return nil, err
		}
		for _, id := range yamlIDs {
			v := defs[id]
			if persisted[id] || !skillAllActive(v, active) {
				continue
			}
			out = append(out, PublicHubSkill{ID: id, Name: v.Name, Description: v.Description, Revision: 0, FilesSHA256: config.SkillFilesHash(v.Files), Files: skillFilePaths(v)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, tx.Commit(ctx)
}

func skillFilePaths(v config.SkillDefinition) []string {
	paths := make([]string, 0, len(v.Files))
	for _, f := range v.Files {
		paths = append(paths, f.Path)
	}
	sort.Strings(paths)
	return paths
}
