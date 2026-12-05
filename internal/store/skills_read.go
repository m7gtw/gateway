package store

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

const skillRegistryLock int64 = 714662145

// A caller's authenticated user is locked before the registry and team rows.
// Membership edits use the same user-first order. Registry reads use one RR
// snapshot; the shared advisory lock prevents content/publication changes.
func (s *Store) skillTx(ctx context.Context, write bool, scope []string, entitlements *config.PlanEntitlementsConfig) (pgx.Tx, []string, error) {
	opts := pgx.TxOptions{}
	if !write {
		opts.IsoLevel = pgx.RepeatableRead
	}
	tx, e := s.pool.BeginTx(ctx, opts)
	if e != nil {
		return nil, nil, e
	}
	fail := func(err error) (pgx.Tx, []string, error) { tx.Rollback(ctx); return nil, nil, err }
	actor := auditActor(ctx)
	teams := scope
	// The shared viewer token reads globally like
	// the bootstrap administrator but never writes.
	if actor == "bootstrap_admin" || actor == "bootstrap_viewer" {
		if scope != nil || (write && actor != "bootstrap_admin") {
			return fail(ErrTeamForbidden)
		}
	} else {
		var role string
		lock := " FOR SHARE"
		if write {
			lock = " FOR UPDATE"
		}
		if e = tx.QueryRow(ctx, `SELECT role FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL`+lock, actor).Scan(&role); e != nil {
			if errors.Is(e, pgx.ErrNoRows) {
				e = ErrTeamForbidden
			}
			return fail(e)
		}
		if write && role != "admin" {
			return fail(ErrTeamForbidden)
		}
		if scope == nil {
			if role != "admin" && role != "viewer" {
				return fail(ErrTeamForbidden)
			}
		} else {
			if write || len(scope) == 0 || len(scope) > 20 || (role != "user" && role != "team_admin" && role != "team_viewer") {
				return fail(ErrTeamForbidden)
			}
			teams = []string{}
			rows, err := tx.Query(ctx, `SELECT m.team_id FROM gateway_effective_user_teams m JOIN gateway_teams t ON t.id=m.team_id AND t.deleted_at IS NULL WHERE m.user_id=$1 AND m.team_id=ANY($2) ORDER BY m.team_id`, actor, scope)
			if err != nil {
				return fail(err)
			}
			for rows.Next() {
				var id string
				if err = rows.Scan(&id); err != nil {
					rows.Close()
					return fail(err)
				}
				teams = append(teams, id)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return fail(err)
			}
			if len(teams) == 0 {
				return fail(ErrTeamForbidden)
			}
		}
	}
	q := `SELECT pg_advisory_xact_lock_shared($1)`
	if write {
		q = `SELECT pg_advisory_xact_lock($1)`
	}
	if _, e = tx.Exec(ctx, q, skillRegistryLock); e != nil {
		return fail(e)
	}
	if !write && teams != nil && entitlements != nil {
		teams, e = entitledResourceTeams(ctx, tx, teams, *entitlements, "skill_registry")
		if e != nil {
			return fail(e)
		}
	}
	return tx, teams, nil
}

type skillBaseMeta struct {
	Team        string `json:"team"`
	Fingerprint string `json:"fingerprint"`
	Disabled    bool   `json:"disabled"`
}
type skillRecord struct {
	State    SkillState
	Revision SkillRevision
	YAML     *config.SkillDefinition
}

func skillBases(entries []config.SkillDefinition) (map[string]config.SkillDefinition, map[string]skillBaseMeta, error) {
	if e := config.ValidateSkills(entries); e != nil {
		return nil, nil, e
	}
	defs := map[string]config.SkillDefinition{}
	meta := map[string]skillBaseMeta{}
	for _, v := range config.CloneSkills(entries) {
		fp, e := config.SkillFingerprint(v)
		if e != nil {
			return nil, nil, e
		}
		defs[v.ID] = v
		meta[v.ID] = skillBaseMeta{v.Team, fp, v.Disabled}
	}
	return defs, meta, nil
}
func activeSkillTeams(ctx context.Context, tx pgx.Tx, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	rows, e := tx.Query(ctx, `SELECT id FROM gateway_teams WHERE id=ANY($1::text[]) AND deleted_at IS NULL`, ids)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			return nil, e
		}
		out[id] = true
	}
	return out, rows.Err()
}
func skillRefs(v config.SkillDefinition) []string {
	ids := append([]string{v.Team}, v.AllowedTeams...)
	sort.Strings(ids)
	return ids
}
func skillAllActive(v config.SkillDefinition, active map[string]bool) bool {
	for _, id := range skillRefs(v) {
		if !active[id] {
			return false
		}
	}
	return true
}
func skillIntersection(a, b []string) []string {
	out := []string{}
	for _, id := range a {
		for _, other := range b {
			if id == other {
				out = append(out, id)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

func skillCatalog(ctx context.Context, tx pgx.Tx, bases []config.SkillDefinition, scope []string) (map[string]skillRecord, error) {
	defs, meta, e := skillBases(bases)
	if e != nil {
		return nil, e
	}
	raw, _ := json.Marshal(meta)
	// Metadata comes from the selected revision. Scoped readers do not receive
	// current draft names, version counters, grants or unpublished history.
	rows, e := tx.Query(ctx, `SELECT s.id,s.team,v.name,v.description,s.version,s.current_revision,s.published_revision,s.revision_count,s.source,s.disabled,s.deleted,s.base_fingerprint,s.updated_at,
 EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=s.team AND t.deleted_at IS NULL),
 NOT EXISTS(SELECT 1 FROM gateway_skill_grants g JOIN gateway_teams t ON t.id=g.team_id WHERE g.skill_id=s.id AND g.revision=v.revision AND t.deleted_at IS NOT NULL),
 v.revision,v.content_hash,v.files_sha256,v.source,v.created_at
 FROM gateway_skill_states s JOIN gateway_skill_revisions v ON v.skill_id=s.id AND v.revision=CASE WHEN $1::text[] IS NULL THEN s.current_revision ELSE s.published_revision END
 WHERE ($1::text[] IS NULL OR (NOT s.disabled AND NOT s.deleted AND s.published_revision IS NOT NULL
 AND EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=s.team AND t.deleted_at IS NULL)
 AND NOT EXISTS(SELECT 1 FROM gateway_skill_grants g JOIN gateway_teams t ON t.id=g.team_id WHERE g.skill_id=s.id AND g.revision=v.revision AND t.deleted_at IS NOT NULL)
 AND EXISTS(SELECT 1 FROM gateway_skill_grants g JOIN gateway_teams t ON t.id=g.team_id AND t.deleted_at IS NULL WHERE g.skill_id=s.id AND g.revision=s.published_revision AND g.team_id=ANY($1))
 AND s.base_fingerprint=COALESCE($2::jsonb->s.id->>'fingerprint','')
 AND (NOT ($2::jsonb ? s.id) OR ($2::jsonb->s.id->>'team'=s.team AND NOT ($2::jsonb->s.id->>'disabled')::boolean)))) ORDER BY s.id LIMIT 1001`, scope, string(raw))
	if e != nil {
		return nil, e
	}
	records := map[string]skillRecord{}
	for rows.Next() {
		var r skillRecord
		s := &r.State
		v := &r.Revision
		if e = rows.Scan(&s.ID, &s.Team, &s.Name, &s.Description, &s.Version, &s.CurrentRevision, &s.PublishedRevision, &s.RevisionCount, &s.Source, &s.Disabled, &s.Deleted, &s.BaseFingerprint, &s.UpdatedAt, &s.OwnerActive, &s.ReferencesActive, &v.Revision, &v.ContentHash, &v.FilesSHA256, &v.Source, &v.CreatedAt); e != nil {
			rows.Close()
			return nil, e
		}
		s.ReferencesActive = s.ReferencesActive && s.OwnerActive
		s.ContentHash = v.ContentHash
		s.CurrentBaseFingerprint = meta[s.ID].Fingerprint
		s.BaseChanged = s.BaseFingerprint != s.CurrentBaseFingerprint
		if scope != nil {
			s.Version = 0
			s.CurrentRevision = v.Revision
			s.RevisionCount = 1
			s.BaseChanged = false
			s.Source = v.Source
		}
		records[s.ID] = r
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	if len(records) > config.MaxSkillEntries {
		return nil, ErrSkillCapacity
	}
	// Persisted IDs suppress bare YAML even when their state is hidden by scope.
	ids := []string{}
	refs := []string{}
	for id, v := range defs {
		ids = append(ids, id)
		refs = append(refs, skillRefs(v)...)
	}
	persisted := map[string]bool{}
	rows, e = tx.Query(ctx, `SELECT id FROM gateway_skill_states WHERE id=ANY($1::text[])`, ids)
	if e != nil {
		return nil, e
	}
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			rows.Close()
			return nil, e
		}
		persisted[id] = true
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	active, e := activeSkillTeams(ctx, tx, refs)
	if e != nil {
		return nil, e
	}
	for id, v := range defs {
		if persisted[id] {
			continue
		}
		allActive := skillAllActive(v, active)
		if scope != nil && (v.Disabled || !v.Published || !allActive || len(skillIntersection(v.AllowedTeams, scope)) == 0) {
			continue
		}
		fp := meta[id].Fingerprint
		pub := (*int)(nil)
		if v.Published {
			x := 0
			pub = &x
		}
		copy := v
		records[id] = skillRecord{State: SkillState{ID: id, Team: v.Team, Name: v.Name, Description: v.Description, PublishedRevision: pub, Source: "yaml", Disabled: v.Disabled, BaseFingerprint: fp, CurrentBaseFingerprint: fp, OwnerActive: active[v.Team], ReferencesActive: allActive, ContentHash: fp}, Revision: SkillRevision{Revision: 0, ContentHash: fp, FilesSHA256: config.SkillFilesHash(v.Files), Source: "yaml"}, YAML: &copy}
	}
	if len(records) > config.MaxSkillEntries {
		return nil, ErrSkillCapacity
	}
	return records, nil
}

func (s *Store) SkillInventory(ctx context.Context, bases []config.SkillDefinition, scope []string, f SkillFilter, entitlements *config.PlanEntitlementsConfig) (SkillPage, error) {
	out := SkillPage{Items: []SkillState{}, Limit: f.Limit, Offset: f.Offset}
	if f.Limit < 1 || f.Limit > 100 || f.Offset < 0 || f.Offset > 10000 || len(f.Search) > 128 || !utf8.ValidString(f.Search) || strings.ContainsRune(f.Search, 0) {
		return out, ErrInventoryFilter
	}
	tx, teams, e := s.skillTx(ctx, false, scope, entitlements)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	records, e := skillCatalog(ctx, tx, bases, teams)
	if e != nil {
		return out, e
	}
	items := []SkillState{}
	needle := strings.ToLower(f.Search)
	for _, r := range records {
		v := r.State
		if (f.Team == "" || v.Team == f.Team) && (needle == "" || strings.Contains(strings.ToLower(v.ID), needle) || strings.Contains(strings.ToLower(v.Name), needle)) {
			items = append(items, v)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	out.Total = len(items)
	start := min(f.Offset, len(items))
	end := min(start+f.Limit, len(items))
	out.Items = append(out.Items, items[start:end]...)
	out.Truncated = end < len(items)
	return out, tx.Commit(ctx)
}

func readSkillVersion(ctx context.Context, tx pgx.Tx, id string, revision int) (SkillVersion, error) {
	v := SkillVersion{}
	var raw string
	e := tx.QueryRow(ctx, `SELECT revision,content_hash,files_sha256,source,created_at,body FROM gateway_skill_revisions WHERE skill_id=$1 AND revision=$2`, id, revision).Scan(&v.Revision, &v.ContentHash, &v.FilesSHA256, &v.Source, &v.CreatedAt, &raw)
	if errors.Is(e, pgx.ErrNoRows) {
		return v, ErrSkillNotFound
	}
	if e != nil {
		return v, e
	}
	if len(raw) > config.MaxSkillJSONBytes {
		return v, ErrSkillCapacity
	}
	v.Skill, e = config.DecodeSkillJSON([]byte(raw))
	if e != nil {
		v.Skill = config.SkillDefinition{}
		return v, ErrSkillIntegrity
	}
	fp, e := config.SkillFingerprint(v.Skill)
	if e != nil || v.Skill.ID != id || fp != v.ContentHash || config.SkillFilesHash(v.Skill.Files) != v.FilesSHA256 {
		v.Skill = config.SkillDefinition{}
		return v, ErrSkillIntegrity
	}
	return v, nil
}
func skillSelected(ctx context.Context, tx pgx.Tx, bases []config.SkillDefinition, scope []string, id string, revision int) (SkillState, SkillVersion, error) {
	records, e := skillCatalog(ctx, tx, bases, scope)
	if e != nil {
		return SkillState{}, SkillVersion{}, e
	}
	r, ok := records[id]
	if !ok {
		return SkillState{}, SkillVersion{}, ErrSkillNotFound
	}
	if scope != nil && revision >= 0 && revision != r.Revision.Revision {
		return SkillState{}, SkillVersion{}, ErrSkillNotFound
	}
	v := SkillVersion{}
	if r.YAML != nil {
		if revision > 0 {
			return r.State, v, ErrSkillNotFound
		}
		v = SkillVersion{SkillRevision: r.Revision, Skill: config.CloneSkills([]config.SkillDefinition{*r.YAML})[0]}
	} else {
		if revision < 0 {
			revision = r.Revision.Revision
		}
		v, e = readSkillVersion(ctx, tx, id, revision)
		if e != nil {
			return r.State, v, e
		}
	}
	if v.Skill.Team != r.State.Team {
		return r.State, v, ErrConflict
	}
	if scope != nil {
		if len(skillIntersection(v.Skill.AllowedTeams, scope)) == 0 {
			return SkillState{}, SkillVersion{}, ErrSkillNotFound
		}
		v.Skill.AllowedTeams = skillIntersection(v.Skill.AllowedTeams, scope)
	}
	return r.State, v, nil
}
func (s *Store) SkillDetail(ctx context.Context, bases []config.SkillDefinition, scope []string, id string, revision int, entitlements *config.PlanEntitlementsConfig) (SkillDetail, error) {
	out := SkillDetail{}
	tx, teams, e := s.skillTx(ctx, false, scope, entitlements)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	state, v, e := skillSelected(ctx, tx, bases, teams, id, revision)
	if e != nil {
		return out, e
	}
	out = SkillDetail{Entry: state, Skill: v.Skill, FilesSHA256: v.FilesSHA256}
	if teams == nil {
		for _, base := range bases {
			if base.ID == id {
				copy := config.CloneSkills([]config.SkillDefinition{base})[0]
				out.DeclaredBase = &copy
				break
			}
		}
	}
	return out, tx.Commit(ctx)
}
func (s *Store) SkillVersion(ctx context.Context, bases []config.SkillDefinition, scope []string, id string, revision int, entitlements *config.PlanEntitlementsConfig) (SkillVersion, error) {
	tx, teams, e := s.skillTx(ctx, false, scope, entitlements)
	if e != nil {
		return SkillVersion{}, e
	}
	defer tx.Rollback(ctx)
	_, v, e := skillSelected(ctx, tx, bases, teams, id, revision)
	if e != nil {
		return v, e
	}
	return v, tx.Commit(ctx)
}
func (s *Store) SkillVersions(ctx context.Context, bases []config.SkillDefinition, scope []string, id string, entitlements *config.PlanEntitlementsConfig) (SkillHistory, error) {
	out := SkillHistory{Items: []SkillRevision{}}
	tx, teams, e := s.skillTx(ctx, false, scope, entitlements)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	records, e := skillCatalog(ctx, tx, bases, teams)
	if e != nil {
		return out, e
	}
	r, ok := records[id]
	if !ok {
		return out, ErrSkillNotFound
	}
	out.Entry = r.State
	if r.YAML != nil || teams != nil {
		out.Items = append(out.Items, r.Revision)
	} else {
		rows, err := tx.Query(ctx, `SELECT revision,content_hash,files_sha256,source,created_at FROM gateway_skill_revisions WHERE skill_id=$1 ORDER BY revision DESC LIMIT 101`, id)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var v SkillRevision
			if err = rows.Scan(&v.Revision, &v.ContentHash, &v.FilesSHA256, &v.Source, &v.CreatedAt); err != nil {
				rows.Close()
				return out, err
			}
			out.Items = append(out.Items, v)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
		if len(out.Items) > config.MaxSkillRevisions {
			return out, ErrSkillCapacity
		}
	}
	return out, tx.Commit(ctx)
}
