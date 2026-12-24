package store

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

// Topics (flag topics). Units (traces, sessions, agent runs) are
// described per facet by a summary model, the summaries are embedded and
// clustered into topics, and later units are assigned to the published
// topics. Everything here lives in the database whatever engine holds the
// spans: it is small and transactional (a fit publishes its topics and
// their assignments in one transaction).
//
// The tenant rule: a map belongs to one team or to one organization, and
// every row below a map (unit, summary, run, topic, assignment) records the
// team and the organization it was read in. A fit reads only the units of
// its own map; no statement joins two organizations.
//
//   - gateway_topic_maps: a live map or a snapshot, its filter, sampling,
//     facets and state;
//   - gateway_topic_units: the units a map selected, and whether each was
//     summarised;
//   - gateway_topic_summaries: one row per unit, facet and facet version:
//     the state, the label, the summary text (sealed under the content
//     key), the embedding and the helper call that wrote it. Summaries are
//     shared by the maps of a team: a second map reuses them for free;
//   - gateway_topic_runs: each fit of a map;
//   - gateway_topics: a published topic, with a stable ID across refits;
//   - gateway_topic_assignments: the topic of each unit per map and facet;
//   - gateway_topic_facets: a team's own facets;
//   - gateway_topic_settings: the settings API's replacement of the YAML
//     block.

// Topic map kinds, units and states.
const (
	TopicMapLive     = "live"
	TopicMapSnapshot = "snapshot"

	TopicUnitTrace   = "trace"
	TopicUnitSession = "session"
	TopicUnitRun     = "run"

	TopicScopeTeam         = "team"
	TopicScopeOrganization = "organization"

	// TopicMapActive: the worker selects, summarises, assigns and refits.
	TopicMapActive = "active"
	// TopicMapPaused: an operator paused it.
	TopicMapPaused = "paused"
	// TopicMapPausedBudget: the daily budget was reached.
	TopicMapPausedBudget = "paused_budget"
	// TopicMapPausedProvider: a model call failed in a way a retry will
	// not heal (a credential, a missing price, a refused model).
	TopicMapPausedProvider = "paused_provider"
	// TopicMapComplete: a snapshot that was fitted; it is frozen.
	TopicMapComplete = "complete"
	// TopicMapFailed: a snapshot whose fit could not run.
	TopicMapFailed = "failed"
)

// TopicUnits lists the unit types, in display order.
var TopicUnits = []string{TopicUnitTrace, TopicUnitSession, TopicUnitRun}

// migrateTopics (v255) creates the Topics tables.
func migrateTopics(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=255)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_topic_settings(
 id SMALLINT PRIMARY KEY CHECK(id=1),
 body JSONB NOT NULL,
 version BIGINT NOT NULL DEFAULT 1 CHECK(version>0),
 updated_by TEXT NOT NULL DEFAULT '',
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE TABLE gateway_topic_facets(
 id TEXT PRIMARY KEY CHECK(id ~ '^tf_[0-9a-f]{16}$'),
 team_id TEXT NOT NULL CHECK(team_id<>''),
 organization_id TEXT NOT NULL DEFAULT '',
 key TEXT NOT NULL CHECK(key ~ '^[a-z][a-z0-9_]{1,31}$'),
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 60),
 prompt TEXT NOT NULL CHECK(char_length(prompt) BETWEEN 1 AND 4000),
 labels TEXT[] NOT NULL DEFAULT '{}' CHECK(cardinality(labels)<=16),
 version INT NOT NULL DEFAULT 1 CHECK(version>0),
 created_by TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(team_id,key));
CREATE TABLE gateway_topic_maps(
 id TEXT PRIMARY KEY CHECK(id ~ '^tm_[0-9a-f]{16}$'),
 scope TEXT NOT NULL CHECK(scope IN('team','organization')),
 organization_id TEXT NOT NULL DEFAULT '',
 team_id TEXT NOT NULL DEFAULT '',
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 120),
 kind TEXT NOT NULL CHECK(kind IN('live','snapshot')),
 unit TEXT NOT NULL CHECK(unit IN('trace','session','run')),
 filter TEXT NOT NULL DEFAULT '' CHECK(char_length(filter)<=4000),
 sample_rate DOUBLE PRECISION NOT NULL DEFAULT 1 CHECK(sample_rate>0 AND sample_rate<=1),
 facets TEXT[] NOT NULL CHECK(cardinality(facets) BETWEEN 1 AND 8),
 window_from TIMESTAMPTZ,
 window_to TIMESTAMPTZ,
 small_sample BOOLEAN NOT NULL DEFAULT false,
 summarise_new INT NOT NULL DEFAULT 0 CHECK(summarise_new>=0),
 budget_usd_per_day NUMERIC CHECK(budget_usd_per_day>=0),
 status TEXT NOT NULL DEFAULT 'active' CHECK(status IN('active','paused','paused_budget','paused_provider','complete','failed')),
 status_reason TEXT NOT NULL DEFAULT '' CHECK(char_length(status_reason)<=300),
 cursor_at TIMESTAMPTZ,
 selected_until TIMESTAMPTZ,
 fit_requested_at TIMESTAMPTZ,
 fit_kind TEXT NOT NULL DEFAULT '' CHECK(fit_kind IN('','setup','refit','refresh','snapshot')),
 last_fit_at TIMESTAMPTZ,
 last_refresh_at TIMESTAMPTZ,
 next_refit_at TIMESTAMPTZ,
 new_summaries INT NOT NULL DEFAULT 0 CHECK(new_summaries>=0),
 lease_owner TEXT,
 lease_until TIMESTAMPTZ,
 created_by TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 CHECK((scope='team' AND team_id<>'') OR (scope='organization' AND team_id='' AND organization_id<>'')),
 CHECK(kind='live' OR (window_from IS NOT NULL AND window_to IS NOT NULL AND window_to>window_from)));
CREATE UNIQUE INDEX gateway_topic_maps_name ON gateway_topic_maps(scope,organization_id,team_id,lower(name));
CREATE INDEX gateway_topic_maps_work ON gateway_topic_maps(lease_until) WHERE status='active';
CREATE TABLE gateway_topic_units(
 map_id TEXT NOT NULL REFERENCES gateway_topic_maps(id) ON DELETE CASCADE,
 team_id TEXT NOT NULL,
 unit_id TEXT NOT NULL CHECK(char_length(unit_id) BETWEEN 1 AND 256),
 organization_id TEXT NOT NULL DEFAULT '',
 unit_start TIMESTAMPTZ NOT NULL,
 unit_end TIMESTAMPTZ NOT NULL,
 state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN('pending','done','skipped','failed')),
 reason TEXT NOT NULL DEFAULT '' CHECK(char_length(reason)<=120),
 attempts INT NOT NULL DEFAULT 0 CHECK(attempts>=0),
 next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 backfill BOOLEAN NOT NULL DEFAULT false,
 PRIMARY KEY(map_id,team_id,unit_id));
CREATE INDEX gateway_topic_units_pending ON gateway_topic_units(map_id,next_attempt_at) WHERE state='pending';
CREATE INDEX gateway_topic_units_start ON gateway_topic_units(unit_start);
CREATE TABLE gateway_topic_summaries(
 team_id TEXT NOT NULL,
 unit_type TEXT NOT NULL CHECK(unit_type IN('trace','session','run')),
 unit_id TEXT NOT NULL,
 facet TEXT NOT NULL CHECK(char_length(facet) BETWEEN 1 AND 64),
 facet_version INT NOT NULL CHECK(facet_version>0),
 organization_id TEXT NOT NULL DEFAULT '',
 state TEXT NOT NULL CHECK(state IN('applicable','not_applicable','insufficient_input','input_too_large','content_not_captured','failed')),
 label TEXT NOT NULL DEFAULT '' CHECK(char_length(label)<=80),
 key_ref TEXT,
 wrapped_key BYTEA,
 ciphertext BYTEA,
 embedding BYTEA,
 embedding_model TEXT NOT NULL DEFAULT '',
 embedding_dims INT NOT NULL DEFAULT 0 CHECK(embedding_dims>=0),
 summary_model TEXT NOT NULL DEFAULT '',
 request_id TEXT NOT NULL DEFAULT '',
 unit_start TIMESTAMPTZ NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 expires_at TIMESTAMPTZ NOT NULL,
 PRIMARY KEY(team_id,unit_type,unit_id,facet,facet_version),
 CHECK((ciphertext IS NULL)=(key_ref IS NULL) AND (ciphertext IS NULL)=(wrapped_key IS NULL)),
 CHECK(embedding IS NULL OR (embedding_dims>0 AND octet_length(embedding)=4*embedding_dims)));
CREATE INDEX gateway_topic_summaries_expiry ON gateway_topic_summaries(expires_at);
CREATE INDEX gateway_topic_summaries_key ON gateway_topic_summaries(key_ref) WHERE key_ref IS NOT NULL;
CREATE TABLE gateway_topic_runs(
 id TEXT PRIMARY KEY CHECK(id ~ '^tr_[0-9a-f]{16}$'),
 map_id TEXT NOT NULL REFERENCES gateway_topic_maps(id) ON DELETE CASCADE,
 kind TEXT NOT NULL CHECK(kind IN('setup','refit','refresh','snapshot')),
 status TEXT NOT NULL CHECK(status IN('running','succeeded','failed','skipped')),
 detail JSONB NOT NULL DEFAULT '{}',
 error TEXT NOT NULL DEFAULT '' CHECK(char_length(error)<=300),
 started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 finished_at TIMESTAMPTZ);
CREATE INDEX gateway_topic_runs_map ON gateway_topic_runs(map_id,started_at DESC);
CREATE TABLE gateway_topics(
 id TEXT PRIMARY KEY CHECK(id ~ '^tp_[0-9a-f]{16}$'),
 map_id TEXT NOT NULL REFERENCES gateway_topic_maps(id) ON DELETE CASCADE,
 facet TEXT NOT NULL,
 facet_version INT NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN('cluster','label','group')),
 label TEXT NOT NULL DEFAULT '',
 parent_id TEXT,
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 120),
 description TEXT NOT NULL DEFAULT '' CHECK(char_length(description)<=400),
 name_pinned BOOLEAN NOT NULL DEFAULT false,
 named BOOLEAN NOT NULL DEFAULT false,
 centroid BYTEA,
 radius REAL,
 member_count INT NOT NULL DEFAULT 0 CHECK(member_count>=0),
 representatives JSONB NOT NULL DEFAULT '[]',
 run_id TEXT NOT NULL,
 version INT NOT NULL DEFAULT 1 CHECK(version>0),
 findings_muted BOOLEAN NOT NULL DEFAULT false,
 first_seen_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 retired_at TIMESTAMPTZ,
 merged_into TEXT);
CREATE UNIQUE INDEX gateway_topics_name ON gateway_topics(map_id,facet,lower(name)) WHERE retired_at IS NULL;
CREATE INDEX gateway_topics_map ON gateway_topics(map_id,facet) WHERE retired_at IS NULL;
CREATE TABLE gateway_topic_assignments(
 map_id TEXT NOT NULL REFERENCES gateway_topic_maps(id) ON DELETE CASCADE,
 facet TEXT NOT NULL,
 team_id TEXT NOT NULL,
 unit_id TEXT NOT NULL,
 unit_type TEXT NOT NULL CHECK(unit_type IN('trace','session','run')),
 organization_id TEXT NOT NULL DEFAULT '',
 topic_id TEXT NOT NULL DEFAULT '',
 run_id TEXT NOT NULL DEFAULT '',
 distance REAL,
 runner_up REAL,
 origin TEXT NOT NULL CHECK(origin IN('initial','online')),
 x REAL,
 y REAL,
 unit_start TIMESTAMPTZ NOT NULL,
 assigned_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 mirrored BOOLEAN NOT NULL DEFAULT false,
 PRIMARY KEY(map_id,facet,team_id,unit_id));
CREATE INDEX gateway_topic_assignments_topic ON gateway_topic_assignments(topic_id,unit_start DESC) WHERE topic_id<>'';
CREATE INDEX gateway_topic_assignments_unit ON gateway_topic_assignments(team_id,unit_id);
CREATE INDEX gateway_topic_assignments_mirror ON gateway_topic_assignments(assigned_at) WHERE NOT mirrored;
INSERT INTO gateway_schema_migrations(version) VALUES(255)`)
	return e
}

// TopicHelperKinds are the helper sub-kinds of Topics' own model calls, so
// that their spend is its own line next to evaluation spend.
var TopicHelperKinds = []string{"topic_summary", "topic_embedding", "topic_naming"}

// migrateTopicHelperKinds (v256) admits the three helper kinds. The CHECK
// is replaced NOT VALID, as it was added: existing rows satisfy the wider
// list, and the table is not scanned under the lock.
func migrateTopicHelperKinds(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=256)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_events DROP CONSTRAINT IF EXISTS gateway_usage_events_helper_kind_check;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_helper_kind_check CHECK(helper_kind IS NULL OR (origin='helper' AND helper_kind IN ('guardrail','classifier','summary','ask_ai','cache_embedding','tool_search','vector_store','model_test','topic_summary','topic_embedding','topic_naming'))) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(256)`)
	return e
}

// migrateTopicMirrorErasures (257) records what the analytics store's
// copy of the assignments must lose: the units an erasure removed, and a
// reset that removed everything. The worker applies each row there and
// deletes it; the database stays the authority meanwhile. It also lets a
// reverted settings row keep its version with no body.
func migrateTopicMirrorErasures(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=257)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_topic_mirror_erasures(
 id BIGSERIAL PRIMARY KEY,
 team_id TEXT NOT NULL DEFAULT '' CHECK(char_length(team_id)<=64),
 unit_ids TEXT[] NOT NULL DEFAULT '{}',
 everything BOOLEAN NOT NULL DEFAULT false,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 CHECK(everything OR (team_id<>'' AND cardinality(unit_ids)>0)));
-- A revert keeps the row with no body, so versions only grow and an
-- editor who read an older one can never match a newer history.
ALTER TABLE gateway_topic_settings ALTER COLUMN body DROP NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(257)`)
	return e
}

// TopicMirrorErasure is one row of gateway_topic_mirror_erasures.
type TopicMirrorErasure struct {
	ID         int64
	TeamID     string
	UnitIDs    []string
	Everything bool
	CreatedAt  time.Time
}

// PendingTopicMirrorErasures lists the oldest erasures the analytics store
// has not applied yet.
func (s *Store) PendingTopicMirrorErasures(ctx context.Context, limit int) ([]TopicMirrorErasure, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,team_id,unit_ids,everything,created_at FROM gateway_topic_mirror_erasures ORDER BY id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TopicMirrorErasure{}
	for rows.Next() {
		var e TopicMirrorErasure
		if err := rows.Scan(&e.ID, &e.TeamID, &e.UnitIDs, &e.Everything, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// DropTopicMirrorErasures removes every pending erasure: a gateway whose
// spans stay in the database has no copy to apply them to.
func (s *Store) DropTopicMirrorErasures(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM gateway_topic_mirror_erasures`)
	return err
}

// DoneTopicMirrorErasure removes an erasure the analytics store applied.
func (s *Store) DoneTopicMirrorErasure(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM gateway_topic_mirror_erasures WHERE id=$1`, id)
	return err
}

// --- identifiers ---

func newTopicID(prefix string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + "_" + hex.EncodeToString(b[:]), nil
}

// NewTopicRunID mints a run ID; the gateway names its naming calls by it.
func NewTopicRunID() (string, error) { return newTopicID("tr") }

// NewTopicIDValue mints a topic ID.
func NewTopicIDValue() (string, error) { return newTopicID("tp") }

// --- vectors ---

// EncodeVector writes a vector as little-endian float32 bytes.
func EncodeVector(v []float32) []byte {
	if len(v) == 0 {
		return nil
	}
	out := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(out[4*i:], math.Float32bits(x))
	}
	return out
}

// DecodeVector reads EncodeVector's output; nil for bytes that are not a
// whole number of float32s.
func DecodeVector(b []byte) []float32 {
	if len(b) == 0 || len(b)%4 != 0 {
		return nil
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return out
}

// --- visibility ---

// TopicVisibility is what a caller may see or change: everything (All), or
// the team-scoped maps of Teams (while each team is in the organization the
// map was created in) and the organization-scoped maps of Organization.
// Recorded and Pairs are for reads only, the former-organization rule of
// every recorded row: Recorded also shows every team map created in
// Organization, whichever organization its team is in now, and Pairs the
// team maps one team created in one organization (store.SplitReaderScope).
// A write leaves both off, so nobody changes a map of a team that is not
// theirs.
type TopicVisibility struct {
	All          bool
	Teams        []string
	Organization string
	Recorded     bool
	Pairs        [][2]string
}

// TopicReadVisibility is the read visibility of a reader scope (nil: every
// map): its teams, the organizations it reads whole (their organization
// maps and every team map created there) and its (organization, team)
// pairs. organization, when not empty, adds the organization maps of the
// reader's own organization when its scope does not read it whole (a team
// of now that its plan left out still leaves the organization's own maps
// in view).
func TopicReadVisibility(scope []string, organization string) TopicVisibility {
	if scope == nil {
		return TopicVisibility{All: true}
	}
	teams, organizations, pairs := SplitReaderScope(scope)
	v := TopicVisibility{Teams: teams, Organization: organization, Pairs: pairs}
	if len(organizations) > 0 {
		// A reader scope names at most its own organization whole.
		v.Organization, v.Recorded = organizations[0], true
	}
	return v
}

// Allows reports whether a map of the given scope is inside v.
func (v TopicVisibility) Allows(scope, organization, team string) bool {
	if v.All {
		return true
	}
	switch scope {
	case TopicScopeTeam:
		if v.Recorded && v.Organization != "" && v.Organization == organization {
			return true
		}
		for _, p := range v.Pairs {
			if p[0] == organization && p[1] == team {
				return true
			}
		}
		return containsString(v.Teams, team)
	case TopicScopeOrganization:
		return v.Organization != "" && v.Organization == organization
	}
	return false
}

// clause is the predicate of v over a map alias (with its dot). A
// team-scoped map counts only while its team is in the organization the
// map was created in: a team that moves to another organization leaves its
// maps, topics and summaries behind, as every other recorded row, where the
// administrator of that organization still reads them (Recorded, Pairs).
func (v TopicVisibility) clause(alias string, args *[]any) string {
	if v.All {
		return "true"
	}
	teams := v.Teams
	if teams == nil {
		teams = []string{}
	}
	*args = append(*args, teams, v.Organization)
	n := len(*args)
	t, o := "$"+strconv.Itoa(n-1), "$"+strconv.Itoa(n)
	out := "((" + alias + "scope='team' AND " + alias + "team_id=ANY(" + t + "::text[]) AND " + alias + "organization_id=COALESCE((SELECT gt.organization_id FROM gateway_teams gt WHERE gt.id=" + alias + "team_id),'')) OR (" + alias + "scope='organization' AND " + o + "<>'' AND " + alias + "organization_id=" + o + ")"
	if v.Recorded {
		out += " OR (" + alias + "scope='team' AND " + o + "<>'' AND " + alias + "organization_id=" + o + ")"
	}
	if len(v.Pairs) > 0 {
		pairs := make([]string, 0, len(v.Pairs))
		for _, p := range v.Pairs {
			pairs = append(pairs, p[0]+"/"+p[1])
		}
		*args = append(*args, pairs)
		out += " OR (" + alias + "scope='team' AND " + alias + "organization_id<>'' AND " + alias + "organization_id||'/'||" + alias + "team_id=ANY($" + strconv.Itoa(len(*args)) + "::text[]))"
	}
	return out + ")"
}

func topicAudit(ctx context.Context, tx pgx.Tx, action, id, requestID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES($1,$2,$3,$4)`, action, id, auditActor(ctx), requestID)
	return err
}

// --- settings ---

// TopicSettings reads the settings API's replacement of the YAML block:
// nil when the YAML is in force, with version 0 before any write and the
// version of the last revert after one.
func (s *Store) TopicSettings(ctx context.Context) (*config.TopicsConfig, int64, error) {
	var raw []byte
	var version int64
	err := s.pool.QueryRow(ctx, `SELECT body,version FROM gateway_topic_settings WHERE id=1`).Scan(&raw, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if raw == nil {
		return nil, version, nil
	}
	var value config.TopicsConfig
	if json.Unmarshal(raw, &value) != nil || value.Validate() != nil {
		return nil, version, errors.New("invalid persisted topics settings")
	}
	return &value, version, nil
}

// SetTopicSettings stores (value) or removes (nil) the replacement at the
// version the editor read (0: none stored), with the actor's audit row.
func (s *Store) SetTopicSettings(ctx context.Context, value *config.TopicsConfig, expected int64, requestID string) (int64, error) {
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
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('gateway_topic_settings'))`); err != nil {
		return 0, err
	}
	var version int64
	stored := false
	err = tx.QueryRow(ctx, `SELECT version,body IS NOT NULL FROM gateway_topic_settings WHERE id=1`).Scan(&version, &stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	if version != expected {
		return version, ErrConflict
	}
	action := "topics.settings.revert"
	if value == nil {
		if !stored {
			return version, ErrIdentityNotFound
		}
		// The row stays with no body and the next version: versions only
		// grow, so no editor's older read matches what comes after.
		version++
		if _, err = tx.Exec(ctx, `UPDATE gateway_topic_settings SET body=NULL,version=$1,updated_by=$2,updated_at=clock_timestamp() WHERE id=1`, version, auditActor(ctx)); err != nil {
			return 0, err
		}
	} else {
		action = "topics.settings.set"
		raw, err := json.Marshal(value)
		if err != nil {
			return 0, err
		}
		version++
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_topic_settings(id,body,version,updated_by) VALUES(1,$1,$2,$3)
ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,version=EXCLUDED.version,updated_by=EXCLUDED.updated_by,updated_at=clock_timestamp()`, raw, version, auditActor(ctx)); err != nil {
			return 0, err
		}
	}
	if err = topicAudit(ctx, tx, action, "topics", requestID); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

// --- custom facets ---

// TopicFacetRow is a team's own facet.
type TopicFacetRow struct {
	ID             string    `json:"id"`
	TeamID         string    `json:"team_id"`
	OrganizationID string    `json:"organization_id,omitempty"`
	Key            string    `json:"key"`
	Name           string    `json:"name"`
	Prompt         string    `json:"prompt"`
	Labels         []string  `json:"labels"`
	Version        int       `json:"version"`
	CreatedBy      string    `json:"created_by,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

const topicFacetColumns = `f.id,f.team_id,f.organization_id,f.key,f.name,f.prompt,f.labels,f.version,f.created_by,f.created_at,f.updated_at`

func scanTopicFacet(row pgx.Row) (TopicFacetRow, error) {
	var f TopicFacetRow
	err := row.Scan(&f.ID, &f.TeamID, &f.OrganizationID, &f.Key, &f.Name, &f.Prompt, &f.Labels, &f.Version, &f.CreatedBy, &f.CreatedAt, &f.UpdatedAt)
	if f.Labels == nil {
		f.Labels = []string{}
	}
	return f, err
}

// ListTopicFacets lists the custom facets of the caller's teams, each only
// while its team is in the organization it was written in.
func (s *Store) ListTopicFacets(ctx context.Context, all bool, teams []string) ([]TopicFacetRow, error) {
	if teams == nil {
		teams = []string{}
	}
	rows, err := s.pool.Query(ctx, `SELECT `+topicFacetColumns+` FROM gateway_topic_facets f
WHERE $1 OR (f.team_id=ANY($2::text[]) AND f.organization_id=COALESCE((SELECT gt.organization_id FROM gateway_teams gt WHERE gt.id=f.team_id),'')) ORDER BY f.team_id,f.key`, all, teams)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TopicFacetRow{}
	for rows.Next() {
		f, err := scanTopicFacet(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// MaxTopicFacetsPerTeam bounds a team's own facets.
const MaxTopicFacetsPerTeam = 20

// SaveTopicFacet creates a team's facet, or writes a new version of it: a
// change of the prompt or the labels raises the version, so summaries of
// the old wording are never mixed with the new one in a fit. A change of
// the name alone keeps the version.
func (s *Store) SaveTopicFacet(ctx context.Context, f TopicFacetRow, requestID string) (TopicFacetRow, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return f, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('gateway_topic_facets:'||$1))`, f.TeamID); err != nil {
		return f, err
	}
	var org string
	if err = tx.QueryRow(ctx, `SELECT COALESCE(organization_id,'') FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL`, f.TeamID).Scan(&org); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return f, ErrIdentityNotFound
		}
		return f, err
	}
	if f.Labels == nil {
		f.Labels = []string{}
	}
	existing, err := scanTopicFacet(tx.QueryRow(ctx, `SELECT `+topicFacetColumns+` FROM gateway_topic_facets f WHERE f.team_id=$1 AND f.key=$2 FOR UPDATE`, f.TeamID, f.Key))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		var n int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_topic_facets WHERE team_id=$1`, f.TeamID).Scan(&n); err != nil {
			return f, err
		}
		if n >= MaxTopicFacetsPerTeam {
			return f, ErrTopicLimit
		}
		if f.ID, err = newTopicID("tf"); err != nil {
			return f, err
		}
		out, err := scanTopicFacet(tx.QueryRow(ctx, `INSERT INTO gateway_topic_facets AS f(id,team_id,organization_id,key,name,prompt,labels,created_by) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+topicFacetColumns,
			f.ID, f.TeamID, org, f.Key, f.Name, f.Prompt, f.Labels, auditActor(ctx)))
		if err != nil {
			return f, err
		}
		if err = topicAudit(ctx, tx, "topic_facet.create", out.ID, requestID); err != nil {
			return f, err
		}
		return out, tx.Commit(ctx)
	case err != nil:
		return f, err
	}
	version := existing.Version
	if existing.Prompt != f.Prompt || strings.Join(existing.Labels, "\x00") != strings.Join(f.Labels, "\x00") {
		version++
	}
	out, err := scanTopicFacet(tx.QueryRow(ctx, `UPDATE gateway_topic_facets f SET name=$2,prompt=$3,labels=$4,version=$5,organization_id=$6,updated_at=clock_timestamp() WHERE f.id=$1 RETURNING `+topicFacetColumns,
		existing.ID, f.Name, f.Prompt, f.Labels, version, org))
	if err != nil {
		return f, err
	}
	if err = topicAudit(ctx, tx, "topic_facet.update", out.ID, requestID); err != nil {
		return f, err
	}
	return out, tx.Commit(ctx)
}

// DeleteTopicFacet removes a team's facet. A map that still names it keeps
// its published topics and summarises nothing more for it.
func (s *Store) DeleteTopicFacet(ctx context.Context, team, key, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var id string
	err = tx.QueryRow(ctx, `DELETE FROM gateway_topic_facets WHERE team_id=$1 AND key=$2 RETURNING id`, team, key).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	}
	if err != nil {
		return err
	}
	if err = topicAudit(ctx, tx, "topic_facet.delete", id, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// --- maps ---

// ErrTopicLimit: a bound of Topics was reached (maps per team, facets per
// team).
var ErrTopicLimit = errors.New("topics limit reached")

// ErrTopicCooldown: a manual refresh asked within the cooldown.
var ErrTopicCooldown = errors.New("topic map was refreshed recently")

// TopicMap is a live map or a snapshot.
type TopicMap struct {
	ID             string     `json:"id"`
	Scope          string     `json:"scope"`
	OrganizationID string     `json:"organization_id,omitempty"`
	TeamID         string     `json:"team_id,omitempty"`
	Name           string     `json:"name"`
	Kind           string     `json:"kind"`
	Unit           string     `json:"unit"`
	Filter         string     `json:"filter"`
	SampleRate     float64    `json:"sample_rate"`
	Facets         []string   `json:"facets"`
	WindowFrom     *time.Time `json:"window_from,omitempty"`
	WindowTo       *time.Time `json:"window_to,omitempty"`
	SmallSample    bool       `json:"small_sample"`
	SummariseNew   int        `json:"summarise_new"`
	BudgetUSD      *string    `json:"budget_usd_per_day,omitempty"`
	Status         string     `json:"status"`
	StatusReason   string     `json:"status_reason,omitempty"`
	CursorAt       *time.Time `json:"-"`
	SelectedUntil  *time.Time `json:"selected_until,omitempty"`
	FitRequestedAt *time.Time `json:"fit_requested_at,omitempty"`
	FitKind        string     `json:"fit_kind,omitempty"`
	LastFitAt      *time.Time `json:"last_fit_at,omitempty"`
	LastRefreshAt  *time.Time `json:"last_refresh_at,omitempty"`
	NextRefitAt    *time.Time `json:"next_refit_at,omitempty"`
	NewSummaries   int        `json:"new_summaries"`
	CreatedBy      string     `json:"created_by,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

const topicMapColumns = `m.id,m.scope,m.organization_id,m.team_id,m.name,m.kind,m.unit,m.filter,m.sample_rate,m.facets,m.window_from,m.window_to,m.small_sample,m.summarise_new,m.budget_usd_per_day::text,m.status,m.status_reason,m.cursor_at,m.selected_until,m.fit_requested_at,m.fit_kind,m.last_fit_at,m.last_refresh_at,m.next_refit_at,m.new_summaries,m.created_by,m.created_at,m.updated_at`

func scanTopicMap(row pgx.Row) (TopicMap, error) {
	var m TopicMap
	err := row.Scan(&m.ID, &m.Scope, &m.OrganizationID, &m.TeamID, &m.Name, &m.Kind, &m.Unit, &m.Filter, &m.SampleRate, &m.Facets, &m.WindowFrom, &m.WindowTo, &m.SmallSample, &m.SummariseNew, &m.BudgetUSD, &m.Status, &m.StatusReason,
		&m.CursorAt, &m.SelectedUntil, &m.FitRequestedAt, &m.FitKind, &m.LastFitAt, &m.LastRefreshAt, &m.NextRefitAt, &m.NewSummaries, &m.CreatedBy, &m.CreatedAt, &m.UpdatedAt)
	return m, err
}

// CreateTopicMap stores a map. The team's (or the organization's) current
// organization is read here, under the lock that also counts its maps, so
// the bound holds across replicas. A new live map asks for its setup fit.
func (s *Store) CreateTopicMap(ctx context.Context, m TopicMap, maxMaps int, requestID string) (TopicMap, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return m, err
	}
	defer tx.Rollback(ctx)
	owner := m.Scope + ":" + m.OrganizationID + ":" + m.TeamID
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('gateway_topic_maps:'||$1))`, owner); err != nil {
		return m, err
	}
	if m.Scope == TopicScopeTeam {
		if err = tx.QueryRow(ctx, `SELECT COALESCE(organization_id,'') FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL`, m.TeamID).Scan(&m.OrganizationID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return m, ErrIdentityNotFound
			}
			return m, err
		}
	} else {
		var one int
		if err = tx.QueryRow(ctx, `SELECT 1 FROM gateway_organizations WHERE id=$1`, m.OrganizationID).Scan(&one); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return m, ErrIdentityNotFound
			}
			return m, err
		}
	}
	var n int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_topic_maps WHERE scope=$1 AND organization_id=$2 AND team_id=$3`, m.Scope, m.OrganizationID, m.TeamID).Scan(&n); err != nil {
		return m, err
	}
	if n >= maxMaps {
		return m, ErrTopicLimit
	}
	if m.ID, err = newTopicID("tm"); err != nil {
		return m, err
	}
	fitKind := "setup"
	if m.Kind == TopicMapSnapshot {
		fitKind = "snapshot"
	}
	out, err := scanTopicMap(tx.QueryRow(ctx, `INSERT INTO gateway_topic_maps AS m(id,scope,organization_id,team_id,name,kind,unit,filter,sample_rate,facets,window_from,window_to,small_sample,summarise_new,budget_usd_per_day,fit_requested_at,fit_kind,created_by)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15::numeric,clock_timestamp(),$16,$17) RETURNING `+topicMapColumns,
		m.ID, m.Scope, m.OrganizationID, m.TeamID, m.Name, m.Kind, m.Unit, m.Filter, m.SampleRate, m.Facets, m.WindowFrom, m.WindowTo, m.SmallSample, m.SummariseNew, m.BudgetUSD, fitKind, auditActor(ctx)))
	if uniqueViolation(err) {
		return m, ErrIdentityExists
	}
	if err != nil {
		return m, err
	}
	if err = topicAudit(ctx, tx, "topic_map.create", out.ID, requestID); err != nil {
		return m, err
	}
	return out, tx.Commit(ctx)
}

// ListTopicMaps lists the maps inside v, newest first.
func (s *Store) ListTopicMaps(ctx context.Context, v TopicVisibility) ([]TopicMap, error) {
	args := []any{}
	rows, err := s.pool.Query(ctx, `SELECT `+topicMapColumns+` FROM gateway_topic_maps m WHERE `+v.clause("m.", &args)+` ORDER BY m.created_at DESC,m.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TopicMap{}
	for rows.Next() {
		m, err := scanTopicMap(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// TopicMapByID reads one map inside v; ErrIdentityNotFound for a missing
// and for a foreign one alike.
func (s *Store) TopicMapByID(ctx context.Context, id string, v TopicVisibility) (TopicMap, error) {
	args := []any{id}
	m, err := scanTopicMap(s.pool.QueryRow(ctx, `SELECT `+topicMapColumns+` FROM gateway_topic_maps m WHERE m.id=$1 AND `+v.clause("m.", &args), args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrIdentityNotFound
	}
	return m, err
}

// TopicMapPatch changes a map; nil fields keep their value.
type TopicMapPatch struct {
	Name       *string
	Filter     *string
	SampleRate *float64
	Facets     []string
	// BudgetUSD: nil keeps, a pointer to "" clears, else the new cap.
	BudgetUSD *string
	// Status is active or paused: the operator's switch.
	Status *string
}

// UpdateTopicMap applies a patch to a map inside v. Resuming a paused map
// is the explicit action that clears a budget or provider pause.
func (s *Store) UpdateTopicMap(ctx context.Context, id string, p TopicMapPatch, v TopicVisibility, requestID string) (TopicMap, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return TopicMap{}, err
	}
	defer tx.Rollback(ctx)
	args := []any{id}
	m, err := scanTopicMap(tx.QueryRow(ctx, `SELECT `+topicMapColumns+` FROM gateway_topic_maps m WHERE m.id=$1 AND `+v.clause("m.", &args)+` FOR UPDATE`, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrIdentityNotFound
	}
	if err != nil {
		return m, err
	}
	if m.Kind == TopicMapSnapshot && (p.Filter != nil || p.SampleRate != nil || p.Facets != nil || p.Status != nil) {
		// A snapshot is frozen: only its name and its budget change.
		return m, ErrEvalState
	}
	if p.Name != nil {
		m.Name = *p.Name
	}
	if p.Filter != nil {
		m.Filter = *p.Filter
	}
	if p.SampleRate != nil {
		m.SampleRate = *p.SampleRate
	}
	if p.Facets != nil {
		m.Facets = p.Facets
	}
	if p.BudgetUSD != nil {
		m.BudgetUSD = p.BudgetUSD
		if *p.BudgetUSD == "" {
			m.BudgetUSD = nil
		}
	}
	reason := m.StatusReason
	if p.Status != nil {
		m.Status, reason = *p.Status, ""
	}
	out, err := scanTopicMap(tx.QueryRow(ctx, `UPDATE gateway_topic_maps m SET name=$2,filter=$3,sample_rate=$4,facets=$5,budget_usd_per_day=$6::numeric,status=$7,status_reason=$8,updated_at=clock_timestamp() WHERE m.id=$1 RETURNING `+topicMapColumns,
		id, m.Name, m.Filter, m.SampleRate, m.Facets, m.BudgetUSD, m.Status, reason))
	if uniqueViolation(err) {
		return m, ErrIdentityExists
	}
	if err != nil {
		return m, err
	}
	if err = topicAudit(ctx, tx, "topic_map.update", id, requestID); err != nil {
		return m, err
	}
	return out, tx.Commit(ctx)
}

// DeleteTopicMap removes a map inside v with its units, runs, topics and
// assignments. Summaries stay: they belong to the team's units, are
// reused by its other maps and expire on their own.
func (s *Store) DeleteTopicMap(ctx context.Context, id string, v TopicVisibility, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	args := []any{id}
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_topic_maps m WHERE m.id=$1 AND `+v.clause("m.", &args), args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if err = topicAudit(ctx, tx, "topic_map.delete", id, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RequestTopicFit asks the worker for a manual refresh of a live map, at
// most once per cooldown (on the database clock, so replicas agree).
func (s *Store) RequestTopicFit(ctx context.Context, id string, cooldown time.Duration, v TopicVisibility, requestID string) (TopicMap, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return TopicMap{}, err
	}
	defer tx.Rollback(ctx)
	args := []any{id}
	m, err := scanTopicMap(tx.QueryRow(ctx, `SELECT `+topicMapColumns+` FROM gateway_topic_maps m WHERE m.id=$1 AND `+v.clause("m.", &args)+` FOR UPDATE`, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrIdentityNotFound
	}
	if err != nil {
		return m, err
	}
	if m.Kind != TopicMapLive || m.Status != TopicMapActive {
		return m, ErrEvalState
	}
	out, err := scanTopicMap(tx.QueryRow(ctx, `UPDATE gateway_topic_maps m SET fit_requested_at=clock_timestamp(),fit_kind='refresh',last_refresh_at=clock_timestamp(),updated_at=clock_timestamp()
WHERE m.id=$1 AND (m.last_refresh_at IS NULL OR m.last_refresh_at<=clock_timestamp()-make_interval(secs=>$2)) RETURNING `+topicMapColumns, id, cooldown.Seconds()))
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrTopicCooldown
	}
	if err != nil {
		return m, err
	}
	if err = topicAudit(ctx, tx, "topic_map.refresh", id, requestID); err != nil {
		return m, err
	}
	return out, tx.Commit(ctx)
}

// TopicMapLease bounds how long a claimed map is another replica's to
// leave alone; the worker renews it while it works.
const TopicMapLease = 3 * time.Minute

// ClaimTopicMaps leases up to limit maps that have work: active live maps,
// and snapshots waiting for their fit. Maps whose team left the
// organization they were created in are never claimed. SKIP LOCKED lets
// replicas claim without waiting on each other.
func (s *Store) ClaimTopicMaps(ctx context.Context, owner string, limit int) ([]TopicMap, error) {
	rows, err := s.pool.Query(ctx, `UPDATE gateway_topic_maps m SET lease_owner=$1,lease_until=clock_timestamp()+make_interval(secs=>$2) WHERE m.id IN (
 SELECT c.id FROM gateway_topic_maps c WHERE c.status='active' AND (c.lease_until IS NULL OR c.lease_until<clock_timestamp())
 AND (c.scope='organization' OR c.organization_id=(SELECT COALESCE(gt.organization_id,'') FROM gateway_teams gt WHERE gt.id=c.team_id AND gt.deleted_at IS NULL))
 ORDER BY c.lease_until NULLS FIRST,c.id FOR UPDATE SKIP LOCKED LIMIT $3) RETURNING `+topicMapColumns, owner, TopicMapLease.Seconds(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TopicMap{}
	for rows.Next() {
		m, err := scanTopicMap(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// RenewTopicMapLease extends a lease the owner still holds; false means
// the worker must stop (the map was deleted, paused or taken).
func (s *Store) RenewTopicMapLease(ctx context.Context, id, owner string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_topic_maps SET lease_until=clock_timestamp()+make_interval(secs=>$3) WHERE id=$1 AND lease_owner=$2 AND status='active'`, id, owner, TopicMapLease.Seconds())
	return err == nil && tag.RowsAffected() == 1, err
}

// ReleaseTopicMap frees a lease. rest, when positive, keeps the map out of
// the next claims for that long (a tick with nothing to do).
func (s *Store) ReleaseTopicMap(ctx context.Context, id, owner string, rest time.Duration) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_topic_maps SET lease_owner=NULL,lease_until=CASE WHEN $3>0 THEN clock_timestamp()+make_interval(secs=>$3) ELSE NULL END WHERE id=$1 AND lease_owner=$2`, id, owner, rest.Seconds())
	return err
}

// SetTopicMapStatus is the worker's state change (a budget or provider
// pause, a snapshot that completed or failed). It never reactivates a map.
func (s *Store) SetTopicMapStatus(ctx context.Context, id, status, reason string) (changed bool, err error) {
	if len(reason) > 300 {
		reason = reason[:300]
	}
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_topic_maps SET status=$2,status_reason=$3,updated_at=clock_timestamp() WHERE id=$1 AND status='active' AND $2<>'active'`, id, status, reason)
	return err == nil && tag.RowsAffected() == 1, err
}

// PauseTopicMaps pauses every active map of an owner (an organization, or a
// team of a gateway without organizations) for one reason, and returns the
// maps it paused: the budget of the owner was reached.
func (s *Store) PauseTopicMaps(ctx context.Context, organization, team, status, reason string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `UPDATE gateway_topic_maps SET status=$3,status_reason=$4,updated_at=clock_timestamp()
WHERE status='active' AND ((organization_id<>'' AND organization_id=$1) OR (organization_id='' AND $1='' AND team_id=$2)) RETURNING id`, organization, team, status, reason)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// AdvanceTopicMap records the worker's progress on a map: the selection
// watermark and how far the selection has read.
func (s *Store) AdvanceTopicMap(ctx context.Context, id string, cursor, selectedUntil time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_topic_maps SET cursor_at=$2,selected_until=$3 WHERE id=$1`, id, cursor, selectedUntil)
	return err
}

// ScheduleTopicRefit sets when a live map is fitted next.
func (s *Store) ScheduleTopicRefit(ctx context.Context, id string, next time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_topic_maps SET next_refit_at=$2 WHERE id=$1`, id, next)
	return err
}

// AskTopicFit asks for a fit of the given kind unless one is already asked.
func (s *Store) AskTopicFit(ctx context.Context, id, kind string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_topic_maps SET fit_requested_at=clock_timestamp(),fit_kind=$2 WHERE id=$1 AND fit_requested_at IS NULL`, id, kind)
	return err
}

// --- units ---

// TopicUnit is one unit a map selected.
type TopicUnit struct {
	MapID          string    `json:"map_id"`
	TeamID         string    `json:"team_id"`
	UnitID         string    `json:"unit_id"`
	OrganizationID string    `json:"organization_id,omitempty"`
	Start          time.Time `json:"unit_start"`
	End            time.Time `json:"unit_end"`
	State          string    `json:"state"`
	Reason         string    `json:"reason,omitempty"`
	Attempts       int       `json:"attempts"`
	Backfill       bool      `json:"backfill,omitempty"`
}

// AddTopicUnits records units a map selected; a unit already there keeps
// its row. It returns how many were new.
func (s *Store) AddTopicUnits(ctx context.Context, units []TopicUnit) (int, error) {
	if len(units) == 0 {
		return 0, nil
	}
	batch := &pgx.Batch{}
	for _, u := range units {
		batch.Queue(`INSERT INTO gateway_topic_units(map_id,team_id,unit_id,organization_id,unit_start,unit_end,backfill) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, u.MapID, u.TeamID, u.UnitID, u.OrganizationID, u.Start, u.End, u.Backfill)
	}
	res := s.pool.SendBatch(ctx, batch)
	defer res.Close()
	added := 0
	for range units {
		tag, err := res.Exec()
		if err != nil {
			return added, err
		}
		added += int(tag.RowsAffected())
	}
	return added, nil
}

// PendingTopicUnits lists units of a map that are due to be summarised,
// the newest first: a reader of a live map cares about now.
func (s *Store) PendingTopicUnits(ctx context.Context, mapID string, limit int) ([]TopicUnit, error) {
	rows, err := s.pool.Query(ctx, `SELECT map_id,team_id,unit_id,organization_id,unit_start,unit_end,state,reason,attempts,backfill FROM gateway_topic_units
WHERE map_id=$1 AND state='pending' AND next_attempt_at<=clock_timestamp() ORDER BY unit_start DESC LIMIT $2`, mapID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TopicUnit{}
	for rows.Next() {
		var u TopicUnit
		if err := rows.Scan(&u.MapID, &u.TeamID, &u.UnitID, &u.OrganizationID, &u.Start, &u.End, &u.State, &u.Reason, &u.Attempts, &u.Backfill); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// StartTopicUnitAttempt records that attempt number attempt of a pending
// unit begins, before any paid call: the attempt is counted and the unit
// is held for hold. An attempt whose outcome cannot be written afterwards
// (a slow database) is then never run again under the same number, so its
// calls' request IDs stay unique and the attempts stay bounded. False when
// the unit is no longer pending at that attempt (another pass took it).
func (s *Store) StartTopicUnitAttempt(ctx context.Context, mapID, team, unitID string, attempt int, hold time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_topic_units SET attempts=attempts+1,next_attempt_at=clock_timestamp()+make_interval(secs=>$5) WHERE map_id=$1 AND team_id=$2 AND unit_id=$3 AND state='pending' AND attempts=$4`, mapID, team, unitID, attempt, hold.Seconds())
	return err == nil && tag.RowsAffected() == 1, err
}

// FinishTopicUnit records what became of a unit: done, skipped (with the
// reason), failed for good, or pending again after retry. The attempt was
// counted when it started (StartTopicUnitAttempt).
func (s *Store) FinishTopicUnit(ctx context.Context, mapID, team, unitID, state, reason string, retry time.Duration) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_topic_units SET state=$4,reason=$5,next_attempt_at=clock_timestamp()+make_interval(secs=>$6) WHERE map_id=$1 AND team_id=$2 AND unit_id=$3`, mapID, team, unitID, state, reason, retry.Seconds())
	return err
}

// TopicUnitCounts counts a map's units by state and reason.
type TopicUnitCounts struct {
	Pending int            `json:"pending"`
	Done    int            `json:"done"`
	Skipped int            `json:"skipped"`
	Failed  int            `json:"failed"`
	Reasons map[string]int `json:"reasons,omitempty"`
	// BackfillPending: units of the setup backfill not yet settled.
	BackfillPending int `json:"-"`
	BackfillTotal   int `json:"-"`
}

// CountTopicUnits counts a map's units.
func (s *Store) CountTopicUnits(ctx context.Context, mapID string) (TopicUnitCounts, error) {
	out := TopicUnitCounts{Reasons: map[string]int{}}
	rows, err := s.pool.Query(ctx, `SELECT state,reason,count(*),count(*) FILTER (WHERE backfill) FROM gateway_topic_units WHERE map_id=$1 GROUP BY state,reason`, mapID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var state, reason string
		var n, backfill int
		if err := rows.Scan(&state, &reason, &n, &backfill); err != nil {
			return out, err
		}
		out.BackfillTotal += backfill
		switch state {
		case "pending":
			out.Pending += n
			out.BackfillPending += backfill
		case "done":
			out.Done += n
		case "skipped":
			out.Skipped += n
		case "failed":
			out.Failed += n
		}
		if reason != "" && state != "pending" {
			out.Reasons[reason] += n
		}
	}
	return out, rows.Err()
}

// --- summaries ---

// TopicSummary is one unit's summary for one facet. Text is never in the
// row in clear: Ciphertext is the summary sealed under the content key,
// with its wrapped data key.
type TopicSummary struct {
	TeamID         string
	UnitType       string
	UnitID         string
	Facet          string
	FacetVersion   int
	OrganizationID string
	State          string
	Label          string
	KeyRef         string
	WrappedKey     []byte
	Ciphertext     []byte
	Embedding      []float32
	EmbeddingModel string
	SummaryModel   string
	RequestID      string
	UnitStart      time.Time
	CreatedAt      time.Time
	ExpiresAt      time.Time
}

// UpsertTopicSummaries writes summaries; a later write of the same unit,
// facet and version replaces the earlier one (a failed call retried, an
// embedding added).
func (s *Store) UpsertTopicSummaries(ctx context.Context, rows []TopicSummary) error {
	if len(rows) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, r := range rows {
		var keyRef *string
		if len(r.Ciphertext) > 0 {
			keyRef = &r.KeyRef
		}
		var emb []byte
		if len(r.Embedding) > 0 {
			emb = EncodeVector(r.Embedding)
		}
		batch.Queue(`INSERT INTO gateway_topic_summaries(team_id,unit_type,unit_id,facet,facet_version,organization_id,state,label,key_ref,wrapped_key,ciphertext,embedding,embedding_model,embedding_dims,summary_model,request_id,unit_start,expires_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
ON CONFLICT(team_id,unit_type,unit_id,facet,facet_version) DO UPDATE SET organization_id=EXCLUDED.organization_id,state=EXCLUDED.state,label=EXCLUDED.label,key_ref=EXCLUDED.key_ref,wrapped_key=EXCLUDED.wrapped_key,ciphertext=EXCLUDED.ciphertext,
 embedding=EXCLUDED.embedding,embedding_model=EXCLUDED.embedding_model,embedding_dims=EXCLUDED.embedding_dims,summary_model=EXCLUDED.summary_model,request_id=EXCLUDED.request_id,created_at=clock_timestamp(),expires_at=EXCLUDED.expires_at`,
			r.TeamID, r.UnitType, r.UnitID, r.Facet, r.FacetVersion, r.OrganizationID, r.State, r.Label, keyRef, nullBytes(r.WrappedKey), nullBytes(r.Ciphertext), emb, r.EmbeddingModel, len(r.Embedding), r.SummaryModel, r.RequestID, r.UnitStart, r.ExpiresAt)
	}
	res := s.pool.SendBatch(ctx, batch)
	defer res.Close()
	for range rows {
		if _, err := res.Exec(); err != nil {
			return err
		}
	}
	return nil
}

func nullBytes(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return b
}

const topicSummaryColumns = `s.team_id,s.unit_type,s.unit_id,s.facet,s.facet_version,s.organization_id,s.state,s.label,coalesce(s.key_ref,''),s.wrapped_key,s.ciphertext,s.embedding,s.embedding_model,s.summary_model,s.request_id,s.unit_start,s.created_at,s.expires_at`

func scanTopicSummary(row pgx.Row, vector bool) (TopicSummary, error) {
	var r TopicSummary
	var emb []byte
	err := row.Scan(&r.TeamID, &r.UnitType, &r.UnitID, &r.Facet, &r.FacetVersion, &r.OrganizationID, &r.State, &r.Label, &r.KeyRef, &r.WrappedKey, &r.Ciphertext, &emb, &r.EmbeddingModel, &r.SummaryModel, &r.RequestID, &r.UnitStart, &r.CreatedAt, &r.ExpiresAt)
	if vector {
		r.Embedding = DecodeVector(emb)
	}
	return r, err
}

// FacetVersion names a facet at a version.
type FacetVersion struct {
	Key     string
	Version int
}

// UnitTopicSummaries reads the stored, unexpired summaries of one unit for
// the given facets at their current versions, in the unit's own
// organization: what a map already has and need not pay for again.
func (s *Store) UnitTopicSummaries(ctx context.Context, team, organization, unitType, unitID string, facets []FacetVersion) (map[string]TopicSummary, error) {
	keys, versions := make([]string, len(facets)), make([]int32, len(facets))
	for i, f := range facets {
		keys[i], versions[i] = f.Key, int32(f.Version) // #nosec G115 -- a facet version is a small counter
	}
	rows, err := s.pool.Query(ctx, `SELECT `+topicSummaryColumns+` FROM gateway_topic_summaries s JOIN unnest($5::text[],$6::int[]) AS f(key,version) ON f.key=s.facet AND f.version=s.facet_version
WHERE s.team_id=$1 AND s.organization_id=$2 AND s.unit_type=$3 AND s.unit_id=$4 AND s.expires_at>clock_timestamp()`, team, organization, unitType, unitID, keys, versions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]TopicSummary{}
	for rows.Next() {
		r, err := scanTopicSummary(rows, true)
		if err != nil {
			return nil, err
		}
		out[r.Facet] = r
	}
	return out, rows.Err()
}

// TopicCohortRow is one unit of a fit's cohort.
type TopicCohortRow struct {
	TeamID, UnitID, OrganizationID string
	State, Label                   string
	Embedding                      []float32
	UnitStart                      time.Time
}

// TopicCohort reads the cohort of one fit: the summaries, for one facet
// and version, of the units the map itself selected, inside the window,
// newest first, at most limit+1 rows (the caller reads the extra one as
// "truncated"). Only the map's own units are read, each in the
// organization the unit was selected in: a fit never loads a row of
// another organization, or of a unit the map's filter did not choose.
// model and dims keep embeddings of another model out (a model-free facet
// passes "").
func (s *Store) TopicCohort(ctx context.Context, m TopicMap, facet FacetVersion, from, to time.Time, model string, dims, limit int) ([]TopicCohortRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT s.team_id,s.unit_id,s.organization_id,s.state,s.label,s.embedding,s.unit_start
FROM gateway_topic_units u JOIN gateway_topic_summaries s ON s.team_id=u.team_id AND s.unit_id=u.unit_id AND s.organization_id=u.organization_id
WHERE u.map_id=$1 AND u.state='done' AND u.unit_start>=$5 AND u.unit_start<$6 AND s.unit_type=$2 AND s.facet=$3 AND s.facet_version=$4 AND s.expires_at>clock_timestamp()
 AND s.state='applicable' AND ($7='' OR (s.embedding_model=$7 AND ($8=0 OR s.embedding_dims=$8)))
ORDER BY s.unit_start DESC,s.team_id,s.unit_id LIMIT $9`, m.ID, m.Unit, facet.Key, facet.Version, from, to, model, dims, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TopicCohortRow{}
	for rows.Next() {
		var r TopicCohortRow
		var emb []byte
		if err := rows.Scan(&r.TeamID, &r.UnitID, &r.OrganizationID, &r.State, &r.Label, &emb, &r.UnitStart); err != nil {
			return nil, err
		}
		r.Embedding = DecodeVector(emb)
		out = append(out, r)
	}
	return out, rows.Err()
}

// TopicSummaryFilter selects stored summaries of a map for a listing.
type TopicSummaryFilter struct {
	Map     TopicMap
	Facet   string
	TopicID string
	// Outliers: only units assigned to no topic.
	Outliers bool
	UnitIDs  []string
	// Units narrows to these units by team and ID: a session ID two teams
	// of an organization map both use names two units.
	Units []TopicRepresentative
	Limit int
	// After pages by (unit_start, TopicPageKey), newest first.
	AfterStart *time.Time
	AfterUnit  string
}

// TopicPageKey is the second half of a page cursor of a map's units: the
// unit, its team and (for a list of every facet) the facet, the whole key
// of a row, so two teams' units with one ID are neither skipped nor shown
// twice. Team IDs hold no slash, so the key is unambiguous.
func TopicPageKey(unit, team, facet string) string {
	if facet == "" {
		return unit + "/" + team
	}
	return unit + "/" + team + "/" + facet
}

// TopicSummaryRow is a summary with its unit's assignment in the map.
type TopicSummaryRow struct {
	TopicSummary
	TopicID  string
	Origin   string
	Distance *float32
	X, Y     *float32
	Assigned bool
}

// ListTopicSummaries lists the summaries of a map's units for one facet at
// the facet's newest stored version, with each unit's assignment, newest
// first. The text stays sealed: the gateway opens it only for a reader who
// may read the unit's content.
func (s *Store) ListTopicSummaries(ctx context.Context, f TopicSummaryFilter) ([]TopicSummaryRow, error) {
	args := []any{f.Map.ID, f.Map.Unit, f.Facet}
	where := ""
	if f.TopicID != "" {
		args = append(args, f.TopicID)
		where += ` AND a.topic_id=$` + strconv.Itoa(len(args))
	}
	if f.Outliers {
		where += ` AND a.topic_id='' AND a.unit_id IS NOT NULL`
	}
	if f.UnitIDs != nil {
		args = append(args, f.UnitIDs)
		where += ` AND u.unit_id=ANY($` + strconv.Itoa(len(args)) + `::text[])`
	}
	if f.Units != nil {
		keys := make([]string, 0, len(f.Units))
		for _, u := range f.Units {
			keys = append(keys, u.TeamID+"/"+u.UnitID)
		}
		args = append(args, keys)
		where += ` AND u.team_id||'/'||u.unit_id=ANY($` + strconv.Itoa(len(args)) + `::text[])`
	}
	if f.AfterStart != nil {
		args = append(args, *f.AfterStart, f.AfterUnit)
		where += ` AND (u.unit_start,u.unit_id||'/'||u.team_id)<($` + strconv.Itoa(len(args)-1) + `::timestamptz,$` + strconv.Itoa(len(args)) + `)`
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `SELECT `+topicSummaryColumns+`,coalesce(a.topic_id,''),coalesce(a.origin,''),a.distance,a.x,a.y,a.unit_id IS NOT NULL
FROM gateway_topic_units u
JOIN gateway_topic_summaries s ON s.team_id=u.team_id AND s.unit_id=u.unit_id AND s.organization_id=u.organization_id AND s.unit_type=$2 AND s.facet=$3
 AND s.facet_version=(SELECT max(v.facet_version) FROM gateway_topic_summaries v WHERE v.team_id=s.team_id AND v.unit_type=s.unit_type AND v.unit_id=s.unit_id AND v.facet=s.facet)
LEFT JOIN gateway_topic_assignments a ON a.map_id=u.map_id AND a.facet=$3 AND a.team_id=u.team_id AND a.unit_id=u.unit_id
WHERE u.map_id=$1 AND s.expires_at>clock_timestamp()`+where+` ORDER BY u.unit_start DESC,u.unit_id||'/'||u.team_id DESC LIMIT `+strconv.Itoa(limit+1), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TopicSummaryRow{}
	for rows.Next() {
		var r TopicSummaryRow
		var emb []byte
		if err := rows.Scan(&r.TeamID, &r.UnitType, &r.UnitID, &r.Facet, &r.FacetVersion, &r.OrganizationID, &r.State, &r.Label, &r.KeyRef, &r.WrappedKey, &r.Ciphertext, &emb, &r.EmbeddingModel, &r.SummaryModel, &r.RequestID, &r.UnitStart, &r.CreatedAt, &r.ExpiresAt,
			&r.TopicID, &r.Origin, &r.Distance, &r.X, &r.Y, &r.Assigned); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TopicEmbeddingLock reports the embedding model and dimensions the stored
// summaries were embedded with, and how many there are: while any exist,
// the settings may not name another model or size.
func (s *Store) TopicEmbeddingLock(ctx context.Context) (model string, dims int, count int64, err error) {
	err = s.pool.QueryRow(ctx, `SELECT embedding_model,embedding_dims,count(*) FROM gateway_topic_summaries WHERE embedding IS NOT NULL AND expires_at>clock_timestamp() GROUP BY 1,2 ORDER BY 3 DESC LIMIT 1`).Scan(&model, &dims, &count)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, 0, nil
	}
	return model, dims, count, err
}

// ResetTopics deletes every stored summary, assignment and topic and asks
// each live map for a new setup: the explicit step that unlocks the
// embedding model. Maps, facets and settings stay.
func (s *Store) ResetTopics(ctx context.Context, requestID string) (summaries int64, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_topic_summaries`)
	if err != nil {
		return 0, err
	}
	for _, stmt := range []string{`DELETE FROM gateway_topic_assignments`, `DELETE FROM gateway_topics`, `DELETE FROM gateway_topic_units`,
		`UPDATE gateway_topic_maps SET cursor_at=NULL,selected_until=NULL,new_summaries=0,last_fit_at=NULL,fit_requested_at=CASE WHEN kind='live' THEN clock_timestamp() END,fit_kind=CASE WHEN kind='live' THEN 'setup' ELSE '' END`} {
		if _, err = tx.Exec(ctx, stmt); err != nil {
			return 0, err
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_topic_mirror_erasures(everything) VALUES(true)`); err != nil {
		return 0, err
	}
	if err = topicAudit(ctx, tx, "topics.reset", "topics", requestID); err != nil {
		return 0, err
	}
	return tag.RowsAffected(), tx.Commit(ctx)
}

// --- runs ---

// TopicRun is one fit of a map.
type TopicRun struct {
	ID         string          `json:"id"`
	MapID      string          `json:"map_id"`
	Kind       string          `json:"kind"`
	Status     string          `json:"status"`
	Detail     json.RawMessage `json:"detail"`
	Error      string          `json:"error,omitempty"`
	StartedAt  time.Time       `json:"started_at"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
}

// StartTopicRun records the start of a fit and clears the map's request.
func (s *Store) StartTopicRun(ctx context.Context, id, mapID, kind string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_topic_runs(id,map_id,kind,status) VALUES($1,$2,$3,'running')`, id, mapID, kind); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_topic_maps SET fit_requested_at=NULL,fit_kind='' WHERE id=$1`, mapID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// FinishTopicRun records how a fit ended. A fit that published resets the
// map's count of new summaries and stamps its last fit.
func (s *Store) FinishTopicRun(ctx context.Context, id, mapID, status string, detail any, message string) error {
	raw, err := json.Marshal(detail)
	if err != nil || len(raw) > 64<<10 {
		raw = []byte(`{}`)
	}
	if len(message) > 300 {
		message = message[:300]
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `UPDATE gateway_topic_runs SET status=$2,detail=$3,error=$4,finished_at=clock_timestamp() WHERE id=$1`, id, status, raw, message); err != nil {
		return err
	}
	if status == "succeeded" {
		if _, err = tx.Exec(ctx, `UPDATE gateway_topic_maps SET last_fit_at=clock_timestamp(),new_summaries=0 WHERE id=$1`, mapID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// CloseStaleTopicRuns fails the runs of a map that a stopped replica left
// running: a claim of the map means no fit of it is in flight.
func (s *Store) CloseStaleTopicRuns(ctx context.Context, mapID string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_topic_runs SET status='failed',error='the replica that ran this fit stopped',finished_at=clock_timestamp() WHERE map_id=$1 AND status='running'`, mapID)
	return err
}

// ListTopicRuns lists a map's fits, newest first.
func (s *Store) ListTopicRuns(ctx context.Context, mapID string, limit int) ([]TopicRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `SELECT id,map_id,kind,status,detail,error,started_at,finished_at FROM gateway_topic_runs WHERE map_id=$1 ORDER BY started_at DESC,id LIMIT $2`, mapID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TopicRun{}
	for rows.Next() {
		var r TopicRun
		if err := rows.Scan(&r.ID, &r.MapID, &r.Kind, &r.Status, &r.Detail, &r.Error, &r.StartedAt, &r.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- topics ---

// Topic kinds.
const (
	// TopicKindCluster: a fitted cluster of a free-text facet, or of the
	// inside of one label.
	TopicKindCluster = "cluster"
	// TopicKindLabel: one label of a fixed-label facet.
	TopicKindLabel = "label"
	// TopicKindGroup: a parent the naming model proposed over several
	// topics; it holds no unit of its own.
	TopicKindGroup = "group"
)

// TopicRepresentative is a unit that represents a topic.
type TopicRepresentative struct {
	TeamID string `json:"team_id"`
	UnitID string `json:"unit_id"`
}

// Topic is a published topic.
type Topic struct {
	ID              string                `json:"id"`
	MapID           string                `json:"map_id"`
	Facet           string                `json:"facet"`
	FacetVersion    int                   `json:"facet_version"`
	Kind            string                `json:"kind"`
	Label           string                `json:"label,omitempty"`
	ParentID        string                `json:"parent_id,omitempty"`
	Name            string                `json:"name"`
	Description     string                `json:"description"`
	NamePinned      bool                  `json:"name_pinned"`
	Named           bool                  `json:"named"`
	Centroid        []float32             `json:"-"`
	Radius          float32               `json:"-"`
	MemberCount     int                   `json:"member_count"`
	Representatives []TopicRepresentative `json:"-"`
	RunID           string                `json:"run_id"`
	Version         int                   `json:"version"`
	FindingsMuted   bool                  `json:"findings_muted"`
	FirstSeenAt     time.Time             `json:"first_seen_at"`
	UpdatedAt       time.Time             `json:"updated_at"`
	RetiredAt       *time.Time            `json:"retired_at,omitempty"`
	MergedInto      string                `json:"merged_into,omitempty"`
}

const topicColumns = `t.id,t.map_id,t.facet,t.facet_version,t.kind,t.label,coalesce(t.parent_id,''),t.name,t.description,t.name_pinned,t.named,t.centroid,coalesce(t.radius,0),t.member_count,t.representatives,t.run_id,t.version,t.findings_muted,t.first_seen_at,t.updated_at,t.retired_at,coalesce(t.merged_into,'')`

func scanTopic(row pgx.Row, vector bool) (Topic, error) {
	var t Topic
	var centroid, reps []byte
	err := row.Scan(&t.ID, &t.MapID, &t.Facet, &t.FacetVersion, &t.Kind, &t.Label, &t.ParentID, &t.Name, &t.Description, &t.NamePinned, &t.Named, &centroid, &t.Radius, &t.MemberCount, &reps, &t.RunID, &t.Version, &t.FindingsMuted, &t.FirstSeenAt, &t.UpdatedAt, &t.RetiredAt, &t.MergedInto)
	if err != nil {
		return t, err
	}
	if vector {
		t.Centroid = DecodeVector(centroid)
	}
	_ = json.Unmarshal(reps, &t.Representatives)
	return t, nil
}

// ListTopics lists the topics of a map (one facet, or every facet for "").
// retired adds the topics a refit left without a successor.
func (s *Store) ListTopics(ctx context.Context, mapID, facet string, retired, vectors bool) ([]Topic, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+topicColumns+` FROM gateway_topics t WHERE t.map_id=$1 AND ($2='' OR t.facet=$2) AND ($3 OR t.retired_at IS NULL) ORDER BY t.facet,t.member_count DESC,t.name,t.id`, mapID, facet, retired)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Topic{}
	for rows.Next() {
		t, err := scanTopic(rows, vectors)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TopicByID reads a topic and its map, inside v.
func (s *Store) TopicByID(ctx context.Context, id string, v TopicVisibility) (Topic, TopicMap, error) {
	args := []any{id}
	row := s.pool.QueryRow(ctx, `SELECT `+topicColumns+`,`+topicMapColumns+` FROM gateway_topics t JOIN gateway_topic_maps m ON m.id=t.map_id WHERE t.id=$1 AND `+v.clause("m.", &args), args...)
	var t Topic
	var m TopicMap
	var centroid, reps []byte
	err := row.Scan(&t.ID, &t.MapID, &t.Facet, &t.FacetVersion, &t.Kind, &t.Label, &t.ParentID, &t.Name, &t.Description, &t.NamePinned, &t.Named, &centroid, &t.Radius, &t.MemberCount, &reps, &t.RunID, &t.Version, &t.FindingsMuted, &t.FirstSeenAt, &t.UpdatedAt, &t.RetiredAt, &t.MergedInto,
		&m.ID, &m.Scope, &m.OrganizationID, &m.TeamID, &m.Name, &m.Kind, &m.Unit, &m.Filter, &m.SampleRate, &m.Facets, &m.WindowFrom, &m.WindowTo, &m.SmallSample, &m.SummariseNew, &m.BudgetUSD, &m.Status, &m.StatusReason,
		&m.CursorAt, &m.SelectedUntil, &m.FitRequestedAt, &m.FitKind, &m.LastFitAt, &m.LastRefreshAt, &m.NextRefitAt, &m.NewSummaries, &m.CreatedBy, &m.CreatedAt, &m.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, m, ErrIdentityNotFound
	}
	if err != nil {
		return t, m, err
	}
	_ = json.Unmarshal(reps, &t.Representatives)
	return t, m, nil
}

// TopicPatch changes what a person may change of a topic.
type TopicPatch struct {
	Name          *string
	Description   *string
	NamePinned    *bool
	FindingsMuted *bool
}

// UpdateTopic renames, pins or mutes a topic inside v. A name a person
// gives is pinned unless the patch says otherwise: no refit rewrites it.
func (s *Store) UpdateTopic(ctx context.Context, id string, p TopicPatch, v TopicVisibility, requestID string) (Topic, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Topic{}, err
	}
	defer tx.Rollback(ctx)
	args := []any{id}
	t, err := scanTopic(tx.QueryRow(ctx, `SELECT `+topicColumns+` FROM gateway_topics t JOIN gateway_topic_maps m ON m.id=t.map_id WHERE t.id=$1 AND t.retired_at IS NULL AND `+v.clause("m.", &args)+` FOR UPDATE OF t`, args...), false)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrIdentityNotFound
	}
	if err != nil {
		return t, err
	}
	if p.Name != nil && *p.Name != t.Name {
		if t.Kind == TopicKindLabel {
			// A label's topic is named by its label.
			return t, ErrEvalState
		}
		t.Name, t.NamePinned, t.Named = *p.Name, true, true
	}
	if p.Description != nil {
		t.Description = *p.Description
	}
	if p.NamePinned != nil {
		t.NamePinned = *p.NamePinned
	}
	if p.FindingsMuted != nil {
		t.FindingsMuted = *p.FindingsMuted
	}
	out, err := scanTopic(tx.QueryRow(ctx, `UPDATE gateway_topics t SET name=$2,description=$3,name_pinned=$4,named=$5,findings_muted=$6,updated_at=clock_timestamp() WHERE t.id=$1 RETURNING `+topicColumns, id, t.Name, t.Description, t.NamePinned, t.Named, t.FindingsMuted), false)
	if uniqueViolation(err) {
		return t, ErrIdentityExists
	}
	if err != nil {
		return t, err
	}
	if err = topicAudit(ctx, tx, "topic.update", id, requestID); err != nil {
		return t, err
	}
	return out, tx.Commit(ctx)
}

// MergeTopics moves the units of one topic into another topic of the same
// map and facet, and retires the first. The next fit may separate them
// again; until then the merged topic also takes what the retired one's
// centroid would have taken, because its units now vote for it.
func (s *Store) MergeTopics(ctx context.Context, fromID, intoID string, v TopicVisibility, requestID string) (Topic, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Topic{}, err
	}
	defer tx.Rollback(ctx)
	args := []any{[]string{fromID, intoID}}
	rows, err := tx.Query(ctx, `SELECT `+topicColumns+` FROM gateway_topics t JOIN gateway_topic_maps m ON m.id=t.map_id WHERE t.id=ANY($1::text[]) AND t.retired_at IS NULL AND `+v.clause("m.", &args)+` ORDER BY t.id FOR UPDATE OF t`, args...)
	if err != nil {
		return Topic{}, err
	}
	found := map[string]Topic{}
	for rows.Next() {
		t, err := scanTopic(rows, false)
		if err != nil {
			rows.Close()
			return Topic{}, err
		}
		found[t.ID] = t
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return Topic{}, err
	}
	from, okFrom := found[fromID]
	into, okInto := found[intoID]
	if !okFrom || !okInto {
		return Topic{}, ErrIdentityNotFound
	}
	if fromID == intoID || from.MapID != into.MapID || from.Facet != into.Facet || from.Kind != TopicKindCluster || into.Kind != TopicKindCluster {
		return Topic{}, ErrEvalState
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_topic_assignments SET topic_id=$2,mirrored=false,assigned_at=clock_timestamp() WHERE map_id=$3 AND facet=$4 AND topic_id=$1`, fromID, intoID, from.MapID, from.Facet); err != nil {
		return Topic{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_topics SET retired_at=clock_timestamp(),merged_into=$2,member_count=0,updated_at=clock_timestamp() WHERE id=$1`, fromID, intoID); err != nil {
		return Topic{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_topics SET parent_id=$2 WHERE parent_id=$1`, fromID, intoID); err != nil {
		return Topic{}, err
	}
	out, err := scanTopic(tx.QueryRow(ctx, `UPDATE gateway_topics t SET member_count=(SELECT count(*) FROM gateway_topic_assignments a WHERE a.map_id=t.map_id AND a.facet=t.facet AND a.topic_id=t.id),updated_at=clock_timestamp() WHERE t.id=$1 RETURNING `+topicColumns, intoID), false)
	if err != nil {
		return Topic{}, err
	}
	if err = topicAudit(ctx, tx, "topic.merge", fromID, requestID); err != nil {
		return Topic{}, err
	}
	return out, tx.Commit(ctx)
}

// TopicAssignment is one unit's place in a map's facet.
type TopicAssignment struct {
	MapID          string    `json:"map_id"`
	Facet          string    `json:"facet"`
	TeamID         string    `json:"team_id"`
	UnitID         string    `json:"unit_id"`
	UnitType       string    `json:"unit_type"`
	OrganizationID string    `json:"organization_id,omitempty"`
	TopicID        string    `json:"topic_id"`
	RunID          string    `json:"run_id,omitempty"`
	Distance       *float32  `json:"distance,omitempty"`
	RunnerUp       *float32  `json:"runner_up_distance,omitempty"`
	Origin         string    `json:"origin"`
	X              *float32  `json:"x,omitempty"`
	Y              *float32  `json:"y,omitempty"`
	UnitStart      time.Time `json:"unit_start"`
	AssignedAt     time.Time `json:"assigned_at"`
}

// TopicFit is what one fit of one facet publishes.
type TopicFit struct {
	Map          TopicMap
	Facet        string
	FacetVersion int
	RunID        string
	// Topics are the fit's topics: Topic.ID names a continued topic or is
	// a fresh ID for a new one.
	Topics []Topic
	// Assignments place every unit of the cohort: in a topic, or with an
	// empty TopicID as an outlier.
	Assignments []TopicAssignment
}

// PublishTopicFit replaces a map's topics and assignments of one facet by
// a fit's, in one transaction: a reader sees the old map or the new one,
// never a mix. A continued topic keeps its ID, its first-seen time and,
// when its name is pinned, its name; a topic with no successor is retired,
// never deleted (its ID may still be in a saved query). Units the fit did
// not read (assigned online since the cohort was taken) are left as they
// are when their topic survives, and become unassigned otherwise.
func (s *Store) PublishTopicFit(ctx context.Context, f TopicFit) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// The map row is the lock of its publication.
	var one int
	if err = tx.QueryRow(ctx, `SELECT 1 FROM gateway_topic_maps WHERE id=$1 FOR UPDATE`, f.Map.ID).Scan(&one); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrIdentityNotFound
		}
		return err
	}
	keep := make([]string, 0, len(f.Topics))
	for _, t := range f.Topics {
		keep = append(keep, t.ID)
	}
	// Retire first: a new topic may take the name of one that ends here.
	if _, err = tx.Exec(ctx, `UPDATE gateway_topics SET retired_at=clock_timestamp(),member_count=0,updated_at=clock_timestamp() WHERE map_id=$1 AND facet=$2 AND retired_at IS NULL AND NOT (id=ANY($3::text[]))`, f.Map.ID, f.Facet, keep); err != nil {
		return err
	}
	// Names move in two steps, so that two continued topics may swap theirs
	// without meeting the unique index halfway.
	if _, err = tx.Exec(ctx, `UPDATE gateway_topics SET name=id WHERE map_id=$1 AND facet=$2 AND retired_at IS NULL AND NOT name_pinned AND id=ANY($3::text[])`, f.Map.ID, f.Facet, keep); err != nil {
		return err
	}
	for _, t := range f.Topics {
		reps, _ := json.Marshal(t.Representatives)
		if t.Representatives == nil {
			reps = []byte(`[]`)
		}
		var parent *string
		if t.ParentID != "" {
			parent = &t.ParentID
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_topics(id,map_id,facet,facet_version,kind,label,parent_id,name,description,named,centroid,radius,member_count,representatives,run_id)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
ON CONFLICT(id) DO UPDATE SET facet_version=EXCLUDED.facet_version,kind=EXCLUDED.kind,label=EXCLUDED.label,parent_id=EXCLUDED.parent_id,
 name=CASE WHEN gateway_topics.name_pinned THEN gateway_topics.name ELSE EXCLUDED.name END,
 description=CASE WHEN gateway_topics.name_pinned AND gateway_topics.description<>'' THEN gateway_topics.description ELSE EXCLUDED.description END,
 named=gateway_topics.name_pinned OR EXCLUDED.named,centroid=EXCLUDED.centroid,radius=EXCLUDED.radius,member_count=EXCLUDED.member_count,representatives=EXCLUDED.representatives,
 run_id=EXCLUDED.run_id,version=gateway_topics.version+1,updated_at=clock_timestamp(),retired_at=NULL,merged_into=NULL
WHERE gateway_topics.map_id=EXCLUDED.map_id AND gateway_topics.facet=EXCLUDED.facet`,
			t.ID, f.Map.ID, f.Facet, f.FacetVersion, t.Kind, t.Label, parent, t.Name, t.Description, t.Named, EncodeVector(t.Centroid), t.Radius, t.MemberCount, reps, f.RunID); err != nil {
			if uniqueViolation(err) {
				return ErrIdentityExists
			}
			return err
		}
	}
	// Assignments: the cohort's rows replace what was there; rows of units
	// outside the cohort keep a surviving topic and lose a retired one.
	if _, err = tx.Exec(ctx, `UPDATE gateway_topic_assignments SET topic_id='',mirrored=false,assigned_at=clock_timestamp() WHERE map_id=$1 AND facet=$2 AND topic_id<>'' AND NOT (topic_id=ANY($3::text[]))`, f.Map.ID, f.Facet, keep); err != nil {
		return err
	}
	const chunk = 500
	for start := 0; start < len(f.Assignments); start += chunk {
		batch := &pgx.Batch{}
		part := f.Assignments[start:min(start+chunk, len(f.Assignments))]
		for _, a := range part {
			batch.Queue(`INSERT INTO gateway_topic_assignments(map_id,facet,team_id,unit_id,unit_type,organization_id,topic_id,run_id,distance,runner_up,origin,x,y,unit_start)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'initial',$11,$12,$13)
ON CONFLICT(map_id,facet,team_id,unit_id) DO UPDATE SET topic_id=EXCLUDED.topic_id,run_id=EXCLUDED.run_id,distance=EXCLUDED.distance,runner_up=EXCLUDED.runner_up,origin='initial',x=EXCLUDED.x,y=EXCLUDED.y,
 organization_id=EXCLUDED.organization_id,unit_start=EXCLUDED.unit_start,assigned_at=clock_timestamp(),mirrored=false`,
				f.Map.ID, f.Facet, a.TeamID, a.UnitID, f.Map.Unit, a.OrganizationID, a.TopicID, f.RunID, a.Distance, a.RunnerUp, a.X, a.Y, a.UnitStart)
		}
		res := tx.SendBatch(ctx, batch)
		for range part {
			if _, err = res.Exec(); err != nil {
				res.Close()
				return err
			}
		}
		if err = res.Close(); err != nil {
			return err
		}
	}
	// The count a reader sees is the count of assignments, online ones
	// included.
	if _, err = tx.Exec(ctx, `UPDATE gateway_topics t SET member_count=c.n FROM (SELECT topic_id,count(*) AS n FROM gateway_topic_assignments WHERE map_id=$1 AND facet=$2 AND topic_id<>'' GROUP BY topic_id) c
WHERE t.id=c.topic_id AND t.map_id=$1 AND t.facet=$2 AND t.kind<>'group' AND t.member_count<>c.n`, f.Map.ID, f.Facet); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AssignTopicUnits writes online assignments: a unit that arrived after
// the map was published, placed by the serving rule. A unit the map
// already placed keeps its place; the count of its topic follows. It
// returns the assignments that were new.
func (s *Store) AssignTopicUnits(ctx context.Context, rows []TopicAssignment) ([]TopicAssignment, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var added []TopicAssignment
	for _, a := range rows {
		tag, err := tx.Exec(ctx, `INSERT INTO gateway_topic_assignments(map_id,facet,team_id,unit_id,unit_type,organization_id,topic_id,run_id,distance,runner_up,origin,unit_start)
SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'online',$11 WHERE $7='' OR EXISTS(SELECT 1 FROM gateway_topics t WHERE t.id=$7 AND t.map_id=$1 AND t.facet=$2 AND t.retired_at IS NULL)
ON CONFLICT(map_id,facet,team_id,unit_id) DO NOTHING`, a.MapID, a.Facet, a.TeamID, a.UnitID, a.UnitType, a.OrganizationID, a.TopicID, a.RunID, a.Distance, a.RunnerUp, a.UnitStart)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 {
			continue
		}
		added = append(added, a)
		if a.TopicID != "" {
			if _, err = tx.Exec(ctx, `UPDATE gateway_topics SET member_count=member_count+1 WHERE id=$1`, a.TopicID); err != nil {
				return nil, err
			}
		}
	}
	return added, tx.Commit(ctx)
}

// NoteTopicSummaries adds to a live map's count of summaries since its
// last fit: what tells the scheduled refit there is something new.
func (s *Store) NoteTopicSummaries(ctx context.Context, mapID string, n int) error {
	if n <= 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE gateway_topic_maps SET new_summaries=new_summaries+$2 WHERE id=$1`, mapID, n)
	return err
}

// TopicAssignmentFilter selects assignments of a map for a listing.
type TopicAssignmentFilter struct {
	MapID, Facet, TopicID string
	Outliers, Mapped      bool
	Limit                 int
	AfterStart            *time.Time
	AfterUnit             string
}

// ListTopicAssignments lists a map's assignments, newest unit first.
// Mapped keeps only the rows with coordinates: the scatter's points.
func (s *Store) ListTopicAssignments(ctx context.Context, f TopicAssignmentFilter) ([]TopicAssignment, error) {
	args := []any{f.MapID, f.Facet}
	where := ""
	if f.TopicID != "" {
		args = append(args, f.TopicID)
		where += ` AND topic_id=$` + strconv.Itoa(len(args))
	}
	if f.Outliers {
		where += ` AND topic_id=''`
	}
	if f.Mapped {
		where += ` AND x IS NOT NULL`
	}
	if f.AfterStart != nil {
		args = append(args, *f.AfterStart, f.AfterUnit)
		where += ` AND (unit_start,unit_id||'/'||team_id||'/'||facet)<($` + strconv.Itoa(len(args)-1) + `::timestamptz,$` + strconv.Itoa(len(args)) + `)`
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT map_id,facet,team_id,unit_id,unit_type,organization_id,topic_id,run_id,distance,runner_up,origin,x,y,unit_start,assigned_at FROM gateway_topic_assignments
WHERE map_id=$1 AND ($2='' OR facet=$2)`+where+` ORDER BY unit_start DESC,unit_id||'/'||team_id||'/'||facet DESC LIMIT `+strconv.Itoa(limit), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TopicAssignment{}
	for rows.Next() {
		var a TopicAssignment
		if err := rows.Scan(&a.MapID, &a.Facet, &a.TeamID, &a.UnitID, &a.UnitType, &a.OrganizationID, &a.TopicID, &a.RunID, &a.Distance, &a.RunnerUp, &a.Origin, &a.X, &a.Y, &a.UnitStart, &a.AssignedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// TopicFacetCounts counts a map's assignments of each facet.
type TopicFacetCounts struct {
	Assigned int `json:"assigned"`
	Outliers int `json:"outliers"`
	Mapped   int `json:"mapped"`
	Online   int `json:"online"`
}

// CountTopicAssignments counts a map's assignments per facet.
func (s *Store) CountTopicAssignments(ctx context.Context, mapID string) (map[string]TopicFacetCounts, error) {
	rows, err := s.pool.Query(ctx, `SELECT facet,count(*) FILTER (WHERE topic_id<>''),count(*) FILTER (WHERE topic_id=''),count(*) FILTER (WHERE x IS NOT NULL),count(*) FILTER (WHERE origin='online') FROM gateway_topic_assignments WHERE map_id=$1 GROUP BY facet`, mapID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]TopicFacetCounts{}
	for rows.Next() {
		var facet string
		var c TopicFacetCounts
		if err := rows.Scan(&facet, &c.Assigned, &c.Outliers, &c.Mapped, &c.Online); err != nil {
			return nil, err
		}
		out[facet] = c
	}
	return out, rows.Err()
}

// UnitTopic is a unit's topic in one live map and facet.
type UnitTopic struct {
	MapID     string `json:"map_id"`
	MapName   string `json:"map_name"`
	Facet     string `json:"facet"`
	TopicID   string `json:"topic_id,omitempty"`
	TopicName string `json:"topic_name,omitempty"`
	Outlier   bool   `json:"outlier,omitempty"`
}

// UnitTopics lists the topics of units in the live maps inside v: the
// chips of a trace or a session, and what an evaluator rule's topic term
// reads. ids are trace IDs, or session and run IDs.
func (s *Store) UnitTopics(ctx context.Context, team string, ids []string, v TopicVisibility) (map[string][]UnitTopic, error) {
	out := map[string][]UnitTopic{}
	if len(ids) == 0 {
		return out, nil
	}
	args := []any{team, ids}
	rows, err := s.pool.Query(ctx, `SELECT a.unit_id,a.map_id,m.name,a.facet,a.topic_id,coalesce(t.name,'') FROM gateway_topic_assignments a
JOIN gateway_topic_maps m ON m.id=a.map_id AND m.kind='live' AND m.organization_id=a.organization_id
LEFT JOIN gateway_topics t ON t.id=a.topic_id AND t.retired_at IS NULL
WHERE a.team_id=$1 AND a.unit_id=ANY($2::text[]) AND `+v.clause("m.", &args)+` ORDER BY a.unit_id,m.name,a.facet`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var unit string
		var u UnitTopic
		if err := rows.Scan(&unit, &u.MapID, &u.MapName, &u.Facet, &u.TopicID, &u.TopicName); err != nil {
			return nil, err
		}
		u.Outlier = u.TopicID == "" || u.TopicName == ""
		if u.Outlier {
			u.TopicID = ""
		}
		out[unit] = append(out[unit], u)
	}
	return out, rows.Err()
}

// ResolvedTopics is a topic term resolved against the maps a reader sees.
type ResolvedTopics struct {
	TopicIDs           []string
	MapIDs             []string
	ByTrace, BySession bool
}

// ResolveTopics finds the topics a term names, in the maps inside v. A
// name is looked up in live maps, without case (prefix: its start); an ID
// names one topic of any map, a snapshot's included. With neither, it
// lists the live maps that carry the facet (the outlier and none modes)
// and their topics (the any mode).
func (s *Store) ResolveTopics(ctx context.Context, v TopicVisibility, facet, name string, prefix bool, id string) (ResolvedTopics, error) {
	var out ResolvedTopics
	args := []any{}
	vis := v.clause("m.", &args)
	var rows pgx.Rows
	var err error
	switch {
	case id != "":
		args = append(args, id)
		rows, err = s.pool.Query(ctx, `SELECT t.id,m.id,m.unit FROM gateway_topics t JOIN gateway_topic_maps m ON m.id=t.map_id WHERE `+vis+` AND t.retired_at IS NULL AND t.id=$`+strconv.Itoa(len(args)), args...)
	case name != "":
		args = append(args, facet, strings.ToLower(name), prefix)
		n := len(args)
		rows, err = s.pool.Query(ctx, `SELECT t.id,m.id,m.unit FROM gateway_topics t JOIN gateway_topic_maps m ON m.id=t.map_id WHERE `+vis+` AND m.kind='live' AND t.retired_at IS NULL AND t.kind<>'group' AND t.facet=$`+strconv.Itoa(n-2)+
			` AND (lower(t.name)=$`+strconv.Itoa(n-1)+` OR ($`+strconv.Itoa(n)+` AND starts_with(lower(t.name),$`+strconv.Itoa(n-1)+`)))`, args...)
	default:
		args = append(args, facet)
		rows, err = s.pool.Query(ctx, `SELECT coalesce(t.id,''),m.id,m.unit FROM gateway_topic_maps m LEFT JOIN gateway_topics t ON t.map_id=m.id AND t.facet=$`+strconv.Itoa(len(args))+` AND t.retired_at IS NULL AND t.kind<>'group'
WHERE `+vis+` AND m.kind='live' AND $`+strconv.Itoa(len(args))+`=ANY(m.facets)`, args...)
	}
	if err != nil {
		return out, err
	}
	defer rows.Close()
	maps := map[string]bool{}
	for rows.Next() {
		var topic, mapID, unit string
		if err := rows.Scan(&topic, &mapID, &unit); err != nil {
			return out, err
		}
		if topic != "" {
			out.TopicIDs = append(out.TopicIDs, topic)
		}
		if !maps[mapID] {
			maps[mapID] = true
			out.MapIDs = append(out.MapIDs, mapID)
		}
		if unit == TopicUnitTrace {
			out.ByTrace = true
		} else {
			out.BySession = true
		}
	}
	return out, rows.Err()
}

// --- the analytics store mirror ---

// UnmirroredTopicAssignments lists assignments the analytics store does
// not hold yet (or holds an older topic of), oldest change first.
func (s *Store) UnmirroredTopicAssignments(ctx context.Context, limit int) ([]TopicAssignment, error) {
	rows, err := s.pool.Query(ctx, `SELECT map_id,facet,team_id,unit_id,unit_type,organization_id,topic_id,run_id,distance,runner_up,origin,x,y,unit_start,assigned_at FROM gateway_topic_assignments WHERE NOT mirrored ORDER BY assigned_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TopicAssignment{}
	for rows.Next() {
		var a TopicAssignment
		if err := rows.Scan(&a.MapID, &a.Facet, &a.TeamID, &a.UnitID, &a.UnitType, &a.OrganizationID, &a.TopicID, &a.RunID, &a.Distance, &a.RunnerUp, &a.Origin, &a.X, &a.Y, &a.UnitStart, &a.AssignedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// MarkTopicAssignmentsMirrored marks rows as copied, unless they changed
// since they were read (their assigned_at moved): those are copied again.
func (s *Store) MarkTopicAssignmentsMirrored(ctx context.Context, rows []TopicAssignment) error {
	if len(rows) == 0 {
		return nil
	}
	maps, facets, teams, units := make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows))
	at := make([]time.Time, len(rows))
	for i, a := range rows {
		maps[i], facets[i], teams[i], units[i], at[i] = a.MapID, a.Facet, a.TeamID, a.UnitID, a.AssignedAt
	}
	_, err := s.pool.Exec(ctx, `UPDATE gateway_topic_assignments a SET mirrored=true FROM unnest($1::text[],$2::text[],$3::text[],$4::text[],$5::timestamptz[]) AS k(map_id,facet,team_id,unit_id,at)
WHERE a.map_id=k.map_id AND a.facet=k.facet AND a.team_id=k.team_id AND a.unit_id=k.unit_id AND a.assigned_at=k.at`, maps, facets, teams, units, at)
	return err
}

// --- retention ---

// PurgeTopics removes what has outlived its retention: summaries past
// their expiry (never later than the content record they were read from),
// and the units and assignments of units older than the retention. A
// retired topic is removed once nothing is assigned to it and it has been
// retired for the retention too. It returns the summaries removed.
func (s *Store) PurgeTopics(ctx context.Context, retention time.Duration, batch int) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_topic_summaries WHERE ctid IN (SELECT ctid FROM gateway_topic_summaries WHERE expires_at<=clock_timestamp() LIMIT $1)`, batch)
	if err != nil {
		return 0, err
	}
	secs := retention.Seconds()
	for _, stmt := range []string{
		`DELETE FROM gateway_topic_assignments WHERE ctid IN (SELECT a.ctid FROM gateway_topic_assignments a JOIN gateway_topic_maps m ON m.id=a.map_id AND m.kind='live' WHERE a.unit_start<clock_timestamp()-make_interval(secs=>$1) LIMIT $2)`,
		`DELETE FROM gateway_topic_units WHERE ctid IN (SELECT u.ctid FROM gateway_topic_units u JOIN gateway_topic_maps m ON m.id=u.map_id AND m.kind='live' WHERE u.unit_start<clock_timestamp()-make_interval(secs=>$1) LIMIT $2)`,
		`DELETE FROM gateway_topics t WHERE t.retired_at<clock_timestamp()-make_interval(secs=>$1) AND $2>0 AND NOT EXISTS(SELECT 1 FROM gateway_topic_assignments a WHERE a.topic_id=t.id)`,
		`DELETE FROM gateway_topic_runs WHERE ctid IN (SELECT ctid FROM gateway_topic_runs WHERE started_at<clock_timestamp()-make_interval(secs=>$1)*3 LIMIT $2)`,
		// A gateway whose spans are in the database never applies these;
		// one with the analytics store applies them within a worker tick.
		`DELETE FROM gateway_topic_mirror_erasures WHERE created_at<clock_timestamp()-make_interval(secs=>$1) AND $2>0`,
	} {
		if _, err = s.pool.Exec(ctx, stmt, secs, batch); err != nil {
			return tag.RowsAffected(), err
		}
	}
	// Counts follow what the purge removed.
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_topics t SET member_count=c.n FROM (SELECT t2.id,count(a.unit_id) AS n FROM gateway_topics t2 LEFT JOIN gateway_topic_assignments a ON a.topic_id=t2.id WHERE t2.retired_at IS NULL AND t2.kind<>'group' GROUP BY t2.id) c WHERE t.id=c.id AND t.member_count<>c.n`); err != nil {
		return tag.RowsAffected(), err
	}
	return tag.RowsAffected(), nil
}

// DeleteTopicUnitsOf removes what Topics holds about units of a team: the
// erasure of an end user's requests removes the summaries read from them.
// ids are trace IDs, session IDs and run IDs.
func deleteTopicUnitsOf(ctx context.Context, tx pgx.Tx, team string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	for _, stmt := range []string{
		`DELETE FROM gateway_topic_summaries WHERE team_id=$1 AND unit_id=ANY($2::text[])`,
		`DELETE FROM gateway_topic_assignments WHERE team_id=$1 AND unit_id=ANY($2::text[])`,
		`DELETE FROM gateway_topic_units WHERE team_id=$1 AND unit_id=ANY($2::text[])`,
		// The analytics store's copy loses them too (the worker applies it).
		`INSERT INTO gateway_topic_mirror_erasures(team_id,unit_ids) VALUES($1,$2::text[])`,
	} {
		if _, err := tx.Exec(ctx, stmt, team, ids); err != nil {
			return err
		}
	}
	return nil
}

// --- spend ---

// TopicSpend is what Topics' own model calls cost, from the ledger.
type TopicSpend struct {
	LedgerCost
	ByStage map[string]LedgerCost `json:"by_stage,omitempty"`
	// StaleUnvalued counts calls older than two minutes that still have no
	// known valuation: spend that cannot be measured, so cannot be bounded.
	StaleUnvalued int `json:"-"`
}

// TopicPrincipal is the principal of a map's helper calls: the ledger rows
// of a map are found by it.
func TopicPrincipal(mapID string) string { return "topics:" + mapID }

// topicStageOf names the stage of a helper call from the request ID the
// gateway minted for it.
const topicStageExpr = `CASE WHEN starts_with(e.request_id,'topics.summary.') THEN 'summary' WHEN starts_with(e.request_id,'topics.embedding.') THEN 'embedding' WHEN starts_with(e.request_id,'topics.naming.') THEN 'naming' ELSE 'other' END`

// TopicLedgerSpend sums the valued cost of Topics' helper calls since a
// time: of the given teams (the budget of an organization), or of one map
// (mapID). Unknown is never zero: a call with no valuation is counted in
// UnvaluedRequests and makes the state partial or unknown. Only answered
// calls are read: a call the provider refused was not billed.
func (s *Store) TopicLedgerSpend(ctx context.Context, teams []string, mapID string, since time.Time) (TopicSpend, error) {
	out := TopicSpend{ByStage: map[string]LedgerCost{}}
	principal := "topics:"
	rows, err := s.pool.Query(ctx, `WITH ev AS (
 SELECT e.id,e.occurred_at,`+topicStageExpr+` AS stage FROM gateway_usage_events e
 WHERE e.occurred_at>=$1 AND starts_with(e.principal,$2) AND ($3='' OR e.principal=$2||$3) AND ($4::text[] IS NULL OR e.team=ANY($4::text[])) AND e.status BETWEEN 200 AND 399
), val AS (
 SELECT ev.stage,ev.occurred_at,v.state,CASE WHEN v.state IN ('known','estimated') THEN v.amount_usd ELSE (SELECT sum(l.amount_usd) FROM gateway_usage_charge_lines l WHERE l.usage_id=ev.id AND l.state IN ('known','estimated')) END AS known
 FROM ev LEFT JOIN gateway_usage_valuations v ON v.usage_id=ev.id
)
SELECT COALESCE(stage,''),GROUPING(stage)=1,count(*),count(*) FILTER (WHERE state IS DISTINCT FROM 'known'),COALESCE(sum(known),0)::text,count(known),count(*) FILTER (WHERE state IS DISTINCT FROM 'known' AND known IS NULL AND occurred_at<clock_timestamp()-interval '2 minutes') FROM val GROUP BY GROUPING SETS ((stage),())`, since, principal, mapID, teams)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var stage, amount string
		var whole bool
		var requests, unvalued, known, stale int
		if err := rows.Scan(&stage, &whole, &requests, &unvalued, &amount, &known, &stale); err != nil {
			return out, err
		}
		if whole {
			out.StaleUnvalued = stale
		}
		c := LedgerCost{KnownUSD: amount, Requests: requests, UnvaluedRequests: unvalued}
		if requests > 0 {
			c.State = ledgerState(requests, unvalued, known)
		}
		if whole {
			out.LedgerCost = c
		} else {
			out.ByStage[stage] = c
		}
	}
	return out, rows.Err()
}

// ActiveOrganizationTeams lists the teams of an organization that are not
// deleted: the teams an organization-scoped map reads.
func (s *Store) ActiveOrganizationTeams(ctx context.Context, organization string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM gateway_teams WHERE organization_id=$1 AND deleted_at IS NULL ORDER BY id`, organization)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// AgentRunUnits keeps, of the given session IDs of a team, those that are
// recognized agent runs: the units of a map of runs.
func (s *Store) AgentRunUnits(ctx context.Context, team string, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT run_id FROM gateway_agent_runs WHERE team_id=$1 AND run_id=ANY($2::text[])`, team, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// TopicRequestFacts are the facts of a stored request an evaluator rule may
// filter on, read back when a rule waits for the request's topic.
type TopicRequestFacts struct {
	RequestID, Model, KeyID, EndUser, SessionID string
	// TraceID is the request's trace: where an evaluator of a trace or of
	// a span targeted at the topic finds it.
	TraceID string
	Tags    map[string]string
}

// TopicUnitRequests reads the client requests of a unit from the request
// log with the facts an evaluator rule filters on: the requests of a
// trace, or of a session or run. The gateway's own helper and judge calls
// are left out.
func (s *Store) TopicUnitRequests(ctx context.Context, team, unitType, unitID string, limit int) ([]TopicRequestFacts, error) {
	column := "trace_id"
	if unitType != TopicUnitTrace {
		column = "session_id"
	}
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (request_id) request_id,coalesce(requested_model,model,''),coalesce(key_id,''),coalesce(end_user,''),coalesce(session_id,''),coalesce(tags,'{}'::jsonb),coalesce(trace_id,'') FROM gateway_usage_events
WHERE team=$1 AND `+column+`=$2 AND coalesce(origin,'app') NOT IN ('helper','evaluation') AND parent_request_id IS NULL`+inCurrentOrganization("organization_id")+` ORDER BY request_id,occurred_at DESC LIMIT $3`, team, unitID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TopicRequestFacts
	for rows.Next() {
		var f TopicRequestFacts
		var tags []byte
		if err := rows.Scan(&f.RequestID, &f.Model, &f.KeyID, &f.EndUser, &f.SessionID, &tags, &f.TraceID); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(tags, &f.Tags)
		out = append(out, f)
	}
	return out, rows.Err()
}

// TopicSummaryRewrapTransform returns a summary's data key wrapped under
// the current content key, as ContentRewrapTransform does for a capture.
type TopicSummaryRewrapTransform func(r TopicSummary) ([]byte, error)

// RewrapTopicSummaries moves the data key of every summary not wrapped by
// currentRef to it, in batches, with the rules of RewrapContentCaptures: a
// check (Apply false) writes nothing; a key that is not configured or a
// wrap that does not authenticate is counted and left as it is; each
// update is a compare-and-swap on the old reference and wrapped key.
func (s *Store) RewrapTopicSummaries(ctx context.Context, currentRef string, opt ContentRewrapOptions, transform TopicSummaryRewrapTransform) (ContentRewrapResult, error) {
	var result ContentRewrapResult
	if opt.BatchSize < 1 || opt.BatchSize > 1000 || transform == nil || currentRef == "" {
		return result, errors.New("invalid content rewrap options")
	}
	after := [5]string{}
	for {
		rows, err := s.pool.Query(ctx, `SELECT `+topicSummaryColumns+` FROM gateway_topic_summaries s WHERE s.key_ref IS NOT NULL AND s.key_ref<>$1 AND (s.team_id,s.unit_type,s.unit_id,s.facet,s.facet_version::text)>($2,$3,$4,$5,$6)
 ORDER BY s.team_id,s.unit_type,s.unit_id,s.facet,s.facet_version::text LIMIT $7`, currentRef, after[0], after[1], after[2], after[3], after[4], opt.BatchSize)
		if err != nil {
			return result, safePostgresError("content rewrap", err)
		}
		var page []TopicSummary
		for rows.Next() {
			r, err := scanTopicSummary(rows, false)
			if err != nil {
				rows.Close()
				return result, safePostgresError("content rewrap", err)
			}
			page = append(page, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return result, safePostgresError("content rewrap", err)
		}
		if len(page) == 0 {
			break
		}
		result.Batches++
		for _, r := range page {
			result.Scanned++
			next, terr := transform(r)
			if errors.Is(terr, ErrContentRewrapUnknownKey) {
				result.UnknownKey++
				continue
			}
			if terr != nil {
				result.Unreadable++
				continue
			}
			result.Pending++
			if !opt.Apply {
				clear(next)
				continue
			}
			tag, uerr := s.pool.Exec(ctx, `UPDATE gateway_topic_summaries SET key_ref=$1,wrapped_key=$2 WHERE team_id=$3 AND unit_type=$4 AND unit_id=$5 AND facet=$6 AND facet_version=$7 AND key_ref=$8 AND wrapped_key=$9`,
				currentRef, next, r.TeamID, r.UnitType, r.UnitID, r.Facet, r.FacetVersion, r.KeyRef, r.WrappedKey)
			clear(next)
			if uerr != nil {
				return result, safePostgresError("content rewrap", uerr)
			}
			if tag.RowsAffected() == 1 {
				result.Rewrapped++
			} else {
				result.Vanished++
			}
		}
		last := page[len(page)-1]
		after = [5]string{last.TeamID, last.UnitType, last.UnitID, last.Facet, strconv.Itoa(last.FacetVersion)}
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_topic_summaries WHERE key_ref=$1`, currentRef).Scan(&result.AlreadyCurrent); err != nil {
		return result, safePostgresError("content rewrap status", err)
	}
	result.Applied = opt.Apply
	return result, nil
}
