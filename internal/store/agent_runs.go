package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Agent runs (agent_recognition). A run is a session the gateway
// recognized as one coding-agent run: this table keeps what identifies it
// (the agent, how its ID was known, the run that spawned it, the keyed hash
// of the task the user typed and, only under agent_recognition.task_capture,
// that text encrypted with the content key) and a few counters for the
// list, with the tool call IDs it already counted (the latest
// AgentRunCountedCallLimit), so a step a later request sends again counts
// once. The steps of a run are spans, in whichever engine holds them; the
// money stays in the ledger. Rows name the organization they were recorded
// in and every team-scoped read applies the organization rule
// (organization_scope.go).
//
// The organization is part of the key: a team keeps its ID when it moves,
// so a run that goes on after the move becomes a second row, each read only
// from its own organization.
func migrateAgentRuns(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=220)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_agent_runs(
 team_id TEXT NOT NULL CHECK(char_length(team_id) BETWEEN 1 AND 256),
 run_id TEXT NOT NULL CHECK(char_length(run_id) BETWEEN 1 AND 128),
 organization_id TEXT NOT NULL DEFAULT '' CHECK(char_length(organization_id)<=256),
 key_id TEXT NOT NULL DEFAULT '' CHECK(char_length(key_id)<=256),
 principal TEXT NOT NULL DEFAULT '' CHECK(char_length(principal)<=256),
 agent TEXT NOT NULL DEFAULT '' CHECK(char_length(agent)<=64),
 agent_type TEXT NOT NULL DEFAULT '' CHECK(char_length(agent_type)<=64),
 run_basis TEXT NOT NULL CHECK(run_basis IN('client','declared','derived','transcript')),
 parent_run_id TEXT CHECK(char_length(parent_run_id) BETWEEN 1 AND 128),
 parent_basis TEXT CHECK(parent_basis IN('client','declared','inferred','transcript')),
 continues_run_id TEXT CHECK(char_length(continues_run_id) BETWEEN 1 AND 128),
 task_hash TEXT CHECK(char_length(task_hash) BETWEEN 1 AND 64),
 task_chars INT NOT NULL DEFAULT 0 CHECK(task_chars>=0),
 task_key_ref TEXT CHECK(task_key_ref ~ '^[0-9a-f]{16}$'),
 task_wrapped_key BYTEA,
 task_ciphertext BYTEA,
 task_expires_at TIMESTAMPTZ,
 first_at TIMESTAMPTZ NOT NULL,
 last_at TIMESTAMPTZ NOT NULL,
 model_calls INT NOT NULL DEFAULT 0 CHECK(model_calls>=0),
 tool_steps INT NOT NULL DEFAULT 0 CHECK(tool_steps>=0),
 turns INT NOT NULL DEFAULT 0 CHECK(turns>=0),
 compactions INT NOT NULL DEFAULT 0 CHECK(compactions>=0),
 errors INT NOT NULL DEFAULT 0 CHECK(errors>=0),
 window_id TEXT NOT NULL DEFAULT '' CHECK(char_length(window_id)<=64),
 from_traffic BOOLEAN NOT NULL DEFAULT false,
 from_transcript BOOLEAN NOT NULL DEFAULT false,
 first_request_id TEXT NOT NULL DEFAULT '' CHECK(char_length(first_request_id)<=128),
 first_trace_id TEXT NOT NULL DEFAULT '' CHECK(char_length(first_trace_id)<=64),
 counted_call_ids TEXT[] NOT NULL DEFAULT '{}' CHECK(cardinality(counted_call_ids)<=256),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 CHECK((task_ciphertext IS NULL)=(task_key_ref IS NULL) AND (task_ciphertext IS NULL)=(task_wrapped_key IS NULL)),
 PRIMARY KEY(team_id,run_id,organization_id));
CREATE INDEX gateway_agent_runs_recent_idx ON gateway_agent_runs(team_id,last_at DESC,run_id);
CREATE INDEX gateway_agent_runs_last_idx ON gateway_agent_runs(last_at DESC,run_id);
CREATE INDEX gateway_agent_runs_parent_idx ON gateway_agent_runs(team_id,parent_run_id) WHERE parent_run_id IS NOT NULL;
CREATE INDEX gateway_agent_runs_task_idx ON gateway_agent_runs(team_id,key_id,task_hash,last_at DESC) WHERE task_hash IS NOT NULL;
CREATE INDEX gateway_agent_runs_task_key_idx ON gateway_agent_runs(task_key_ref) WHERE task_key_ref IS NOT NULL;
CREATE INDEX gateway_agent_runs_task_expiry_idx ON gateway_agent_runs(task_expires_at) WHERE task_ciphertext IS NOT NULL;
CREATE INDEX gateway_agent_runs_generation_idx ON gateway_agent_runs(team_id,run_id text_pattern_ops);
INSERT INTO gateway_schema_migrations(version) VALUES(220)`)
	return err
}

// Agent run bases: how the gateway knew the run's ID, and how it knew the
// run that spawned it.
const (
	AgentRunBasisClient     = "client"     // the client's own ID, read from its request
	AgentRunBasisDeclared   = "declared"   // X-Gateway-Session-Id
	AgentRunBasisDerived    = "derived"    // a keyed digest the gateway computed
	AgentRunBasisTranscript = "transcript" // only a transcript upload named it
	AgentParentInferred     = "inferred"   // a spawn tool's task matched the run's
)

// AgentRunTask is the typed task text, sealed by the caller.
type AgentRunTask struct {
	Chars      int
	KeyRef     string
	WrappedKey []byte
	Ciphertext []byte
	ExpiresAt  time.Time
}

// AgentRunObservation is what one request, or one transcript upload, adds
// to a run.
type AgentRunObservation struct {
	TeamID, OrganizationID, RunID string
	KeyID, Principal              string
	Agent, AgentType              string
	RunBasis                      string
	ParentRunID, ParentBasis      string
	// TaskHash is the keyed hash of the task; Task its text, when kept.
	TaskHash string
	Task     *AgentRunTask
	// At is when the observation happened; Until, when later, the end of
	// what it covers (a transcript spans many steps).
	At, Until time.Time
	// The counters this observation adds.
	ModelCalls, ToolSteps, Turns, Errors int
	// CountedCallIDs are the call IDs of the tool steps in ToolSteps that
	// have one. The run remembers them, and one it already holds (two
	// requests of a run folded at once) is taken off the count.
	CountedCallIDs []string
	// WindowID names the context window the request was built from, and
	// Compacted says that window starts with a continuation of an earlier
	// one: a new compacted window counts one compaction.
	WindowID  string
	Compacted bool
	// Transcript marks a transcript upload; Compactions are the dividers
	// it reported itself.
	Transcript  bool
	Compactions int
	RequestID   string
	TraceID     string
	// SpawnTaskHashes are the task hashes of the subagents this request
	// shows the run started: runs of the same key with one of them and no
	// parent yet become its children. ContinuesLookup asks, for a derived
	// run that starts compacted, which run it continues. Both look back
	// LinkWindow.
	SpawnTaskHashes []string
	ContinuesLookup bool
	LinkWindow      time.Duration
}

const agentRunUpsert = `INSERT INTO gateway_agent_runs AS t(team_id,run_id,organization_id,key_id,principal,agent,agent_type,run_basis,parent_run_id,parent_basis,task_hash,task_chars,task_key_ref,task_wrapped_key,task_ciphertext,task_expires_at,
 first_at,last_at,model_calls,tool_steps,turns,compactions,errors,window_id,from_traffic,from_transcript,first_request_id,first_trace_id,counted_call_ids,counted_request_ids)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$29,$18,$19,$20,$21::int+CASE WHEN $28 AND $23<>'' THEN 1 ELSE 0 END,$22,$23,$24,$25,$26,$27,$30::text[],CASE WHEN $26<>'' THEN ARRAY[$26::text] ELSE '{}'::text[] END)
ON CONFLICT(team_id,run_id,organization_id) DO UPDATE SET
 key_id=CASE WHEN t.key_id='' THEN EXCLUDED.key_id ELSE t.key_id END,
 principal=CASE WHEN t.principal='' THEN EXCLUDED.principal ELSE t.principal END,
 agent=CASE WHEN t.agent='' OR (t.run_basis='transcript' AND EXCLUDED.agent<>'') THEN EXCLUDED.agent ELSE t.agent END,
 agent_type=CASE WHEN t.agent_type='' THEN EXCLUDED.agent_type ELSE t.agent_type END,
 run_basis=CASE WHEN t.run_basis='transcript' THEN EXCLUDED.run_basis ELSE t.run_basis END,
 parent_basis=CASE WHEN t.parent_run_id IS NULL AND (t.key_id='' OR t.key_id=EXCLUDED.key_id) THEN EXCLUDED.parent_basis ELSE t.parent_basis END,
 parent_run_id=coalesce(t.parent_run_id,CASE WHEN t.key_id='' OR t.key_id=EXCLUDED.key_id THEN EXCLUDED.parent_run_id END),
 task_chars=CASE WHEN t.task_hash IS NULL THEN EXCLUDED.task_chars ELSE t.task_chars END,
 task_key_ref=CASE WHEN t.task_hash IS NULL THEN EXCLUDED.task_key_ref ELSE t.task_key_ref END,
 task_wrapped_key=CASE WHEN t.task_hash IS NULL THEN EXCLUDED.task_wrapped_key ELSE t.task_wrapped_key END,
 task_ciphertext=CASE WHEN t.task_hash IS NULL THEN EXCLUDED.task_ciphertext ELSE t.task_ciphertext END,
 task_expires_at=CASE WHEN t.task_hash IS NULL THEN EXCLUDED.task_expires_at ELSE t.task_expires_at END,
 task_hash=coalesce(t.task_hash,EXCLUDED.task_hash),
 first_request_id=CASE WHEN EXCLUDED.first_at<t.first_at AND EXCLUDED.first_request_id<>'' OR t.first_request_id='' THEN EXCLUDED.first_request_id ELSE t.first_request_id END,
 first_trace_id=CASE WHEN EXCLUDED.first_at<t.first_at AND EXCLUDED.first_trace_id<>'' OR t.first_trace_id='' THEN EXCLUDED.first_trace_id ELSE t.first_trace_id END,
 first_at=CASE WHEN t.key_id='' OR t.key_id=EXCLUDED.key_id THEN least(t.first_at,EXCLUDED.first_at) ELSE t.first_at END,
 last_at=CASE WHEN t.key_id='' OR t.key_id=EXCLUDED.key_id THEN greatest(t.last_at,EXCLUDED.last_at) ELSE greatest(t.last_at,least(EXCLUDED.last_at,clock_timestamp())) END,
 model_calls=t.model_calls+CASE WHEN EXCLUDED.from_transcript AND t.from_traffic OR ($26<>'' AND $26=ANY(t.counted_request_ids)) THEN 0 ELSE EXCLUDED.model_calls END,
 tool_steps=t.tool_steps+CASE WHEN EXCLUDED.from_transcript AND t.from_traffic OR ($26<>'' AND $26=ANY(t.counted_request_ids)) THEN 0 ELSE EXCLUDED.tool_steps-(SELECT count(*) FROM unnest(EXCLUDED.counted_call_ids) x WHERE x=ANY(t.counted_call_ids))::int END,
 counted_call_ids=(SELECT CASE WHEN cardinality(q.ids)>256 THEN q.ids[cardinality(q.ids)-255:] ELSE q.ids END
  FROM (SELECT t.counted_call_ids||ARRAY(SELECT x FROM unnest(EXCLUDED.counted_call_ids) WITH ORDINALITY u(x,n) WHERE NOT x=ANY(t.counted_call_ids) ORDER BY n) AS ids) q),
 turns=t.turns+CASE WHEN EXCLUDED.from_transcript AND t.from_traffic OR ($26<>'' AND $26=ANY(t.counted_request_ids)) THEN 0 ELSE EXCLUDED.turns END,
 errors=t.errors+CASE WHEN EXCLUDED.from_transcript AND t.from_traffic OR ($26<>'' AND $26=ANY(t.counted_request_ids)) THEN 0 ELSE EXCLUDED.errors END,
 compactions=t.compactions+CASE WHEN EXCLUDED.from_transcript AND t.from_traffic OR ($26<>'' AND $26=ANY(t.counted_request_ids)) THEN 0 ELSE $21::int END+CASE WHEN $28 AND NOT ($26<>'' AND $26=ANY(t.counted_request_ids)) AND EXCLUDED.window_id<>'' AND t.window_id<>EXCLUDED.window_id THEN 1 ELSE 0 END,
 window_id=CASE WHEN EXCLUDED.window_id<>'' THEN EXCLUDED.window_id ELSE t.window_id END,
 counted_request_ids=CASE WHEN $26='' OR $26=ANY(t.counted_request_ids) THEN t.counted_request_ids
  WHEN cardinality(t.counted_request_ids)>=256 THEN t.counted_request_ids[cardinality(t.counted_request_ids)-254:]||ARRAY[$26::text]
  ELSE t.counted_request_ids||ARRAY[$26::text] END,
 from_traffic=t.from_traffic OR EXCLUDED.from_traffic,from_transcript=t.from_transcript OR EXCLUDED.from_transcript,
 updated_at=clock_timestamp()
RETURNING (xmax=0)`

// RecordAgentRun folds one observation into its run and applies the links
// it proves. A run's parent and its start are set only by the key that
// began it: another key of the team that names the run's ID adds its steps
// and counters and can neither move the run under another nor backdate it. It runs after the response, never on the request path. A
// transcript adds its counters only to a run the traffic did not count: the
// model calls it names are the requests the gateway already served.
func (s *Store) RecordAgentRun(ctx context.Context, o AgentRunObservation) error {
	if o.TeamID == "" || o.RunID == "" || len(o.RunID) > 128 || o.At.IsZero() {
		return errors.New("agent run requires a team, a run and a time")
	}
	switch o.RunBasis {
	case AgentRunBasisClient, AgentRunBasisDeclared, AgentRunBasisDerived, AgentRunBasisTranscript:
	default:
		return errors.New("agent run basis is not one the table accepts")
	}
	if o.ParentRunID == o.RunID {
		o.ParentRunID, o.ParentBasis = "", "" // a run is never its own parent
	}
	if o.ParentRunID == "" {
		o.ParentBasis = ""
	}
	var keyRef *string
	var wrapped, ciphertext []byte
	var expires *time.Time
	chars := 0
	if o.Task != nil && o.TaskHash != "" {
		keyRef, wrapped, ciphertext, expires, chars = &o.Task.KeyRef, o.Task.WrappedKey, o.Task.Ciphertext, &o.Task.ExpiresAt, o.Task.Chars
	}
	// A compacted window the run was not in yet counts one compaction: the
	// first one of a new row (the run begins with a continuation the
	// gateway did not see the start of), a changed one of a stored row.
	until := o.Until
	if until.Before(o.At) {
		until = o.At
	}
	ids := o.CountedCallIDs
	if len(ids) > AgentRunCountedCallLimit {
		ids = ids[len(ids)-AgentRunCountedCallLimit:]
	}
	if ids == nil {
		ids = []string{}
	}
	var inserted bool
	err := s.pool.QueryRow(ctx, agentRunUpsert, o.TeamID, o.RunID, o.OrganizationID, o.KeyID, o.Principal, o.Agent, o.AgentType, o.RunBasis, nullable(o.ParentRunID), nullable(o.ParentBasis), nullable(o.TaskHash), chars, keyRef, wrapped, ciphertext, expires,
		o.At, o.ModelCalls, o.ToolSteps, o.Turns, o.Compactions, o.Errors, o.WindowID, !o.Transcript, o.Transcript, o.RequestID, o.TraceID, o.Compacted, until, ids).Scan(&inserted)
	if err != nil {
		return err
	}
	since := o.At.Add(-o.LinkWindow)
	if len(o.SpawnTaskHashes) > 0 && o.LinkWindow > 0 && o.KeyID != "" {
		// Inferred: only runs of the same key, team and organization, with
		// no parent yet, seen inside the window, that began after this run
		// did (a subagent never precedes the run that spawned it) and are
		// not this run's own parent.
		if _, err := s.pool.Exec(ctx, `UPDATE gateway_agent_runs SET parent_run_id=$4,parent_basis='inferred',updated_at=clock_timestamp()
 WHERE team_id=$1 AND organization_id=$2 AND key_id=$3 AND run_id<>$4 AND parent_run_id IS NULL AND task_hash = ANY($5::text[]) AND last_at>=$6 AND last_at<=$7
 AND first_at>=(SELECT p.first_at FROM gateway_agent_runs p WHERE p.team_id=$1 AND p.organization_id=$2 AND p.run_id=$4)
 AND NOT EXISTS(SELECT 1 FROM gateway_agent_runs p WHERE p.team_id=$1 AND p.organization_id=$2 AND p.run_id=$4 AND p.parent_run_id=gateway_agent_runs.run_id)`,
			o.TeamID, o.OrganizationID, o.KeyID, o.RunID, o.SpawnTaskHashes, since, o.At.Add(time.Minute)); err != nil {
			return err
		}
	}
	if inserted && o.ContinuesLookup && o.LinkWindow > 0 && o.KeyID != "" {
		// A derived run that starts compacted continues an earlier run of
		// the same key and agent. It is named only when exactly one such
		// run was active in the window: two would be a guess.
		if _, err := s.pool.Exec(ctx, `UPDATE gateway_agent_runs r SET continues_run_id=c.run_id FROM (
 SELECT min(run_id) AS run_id FROM gateway_agent_runs WHERE team_id=$1 AND organization_id=$2 AND key_id=$3 AND agent=$5 AND run_id<>$4 AND parent_run_id IS NULL AND from_traffic AND last_at>=$6 AND last_at<=$7 HAVING count(*)=1) c
 WHERE r.team_id=$1 AND r.organization_id=$2 AND r.run_id=$4 AND r.continues_run_id IS NULL AND c.run_id IS NOT NULL`,
			o.TeamID, o.OrganizationID, o.KeyID, o.RunID, o.Agent, since, o.At); err != nil {
			return err
		}
	}
	return nil
}

// AgentRunCountedCallLimit is how many tool call IDs a run remembers as
// counted: the latest ones.
const AgentRunCountedCallLimit = 256

// AgentRunCountedCalls reads the tool call IDs a run already counted; none
// for a run not stored yet.
func (s *Store) AgentRunCountedCalls(ctx context.Context, team, organization, runID string) ([]string, error) {
	var ids []string
	err := s.pool.QueryRow(ctx, `SELECT counted_call_ids FROM gateway_agent_runs WHERE team_id=$1 AND run_id=$2 AND organization_id=$3`, team, runID, organization).Scan(&ids)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return ids, err
}

// NewestAgentRunGeneration reads the newest of the runs a derived ID names
// in one team and organization: base itself and base-g<N>. answered says
// that run has a model call that succeeded. An empty ID: none is stored.
// Only the derived runs of the asking key count: a run another key named
// with an ID of this shape is not a generation of this key's run.
func (s *Store) NewestAgentRunGeneration(ctx context.Context, team, organization, keyID, base string) (runID string, answered bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT run_id,model_calls>errors FROM gateway_agent_runs
 WHERE team_id=$1 AND organization_id=$2 AND run_id LIKE $3 ESCAPE '\' AND substr(run_id,char_length($4)+1) ~ '^(-g[0-9]+)?$'
 AND run_basis='derived' AND key_id=$5
 ORDER BY first_at DESC,char_length(run_id) DESC,run_id DESC LIMIT 1`, team, organization, escapeLike(base)+"%", base, keyID).Scan(&runID, &answered)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return runID, answered, err
}

// AgentRunHasTask reports whether a run already recorded how it began (its
// task hash). A run with no row yet has none.
func (s *Store) AgentRunHasTask(ctx context.Context, team, organization, runID string) (bool, error) {
	var has bool
	err := s.pool.QueryRow(ctx, `SELECT task_hash IS NOT NULL FROM gateway_agent_runs WHERE team_id=$1 AND organization_id=$2 AND run_id=$3`, team, organization, runID).Scan(&has)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return has, err
}

// ReserveAgentRunGeneration stores the row of a generation as it begins,
// with no call counted yet: the request that begins it is folded in after
// its response, and the run's next call may arrive before that. A row that
// exists is left as it is.
func (s *Store) ReserveAgentRunGeneration(ctx context.Context, o AgentRunObservation) error {
	if o.TeamID == "" || o.RunID == "" || len(o.RunID) > 128 || o.At.IsZero() {
		return errors.New("agent run requires a team, a run and a time")
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_agent_runs(team_id,run_id,organization_id,key_id,principal,agent,run_basis,first_at,last_at,from_traffic)
 VALUES($1,$2,$3,$4,$5,$6,'derived',$7,$7,true) ON CONFLICT(team_id,run_id,organization_id) DO NOTHING`, o.TeamID, o.RunID, o.OrganizationID, o.KeyID, o.Principal, o.Agent, o.At)
	return err
}

// AgentRun is one stored run.
type AgentRun struct {
	TeamID         string    `json:"team_id"`
	OrganizationID string    `json:"organization_id,omitempty"`
	RunID          string    `json:"run_id"`
	KeyID          string    `json:"key_id"`
	Principal      string    `json:"principal"`
	Agent          string    `json:"agent"`
	AgentType      string    `json:"agent_type,omitempty"`
	RunBasis       string    `json:"run_basis"`
	ParentRunID    string    `json:"parent_run_id,omitempty"`
	ParentBasis    string    `json:"parent_basis,omitempty"`
	ContinuesRunID string    `json:"continues_run_id,omitempty"`
	TaskHash       string    `json:"-"`
	TaskChars      int       `json:"-"`
	TaskKeyRef     string    `json:"-"`
	TaskWrappedKey []byte    `json:"-"`
	TaskCiphertext []byte    `json:"-"`
	TaskExpiresAt  time.Time `json:"-"`
	FirstAt        time.Time `json:"first_at"`
	LastAt         time.Time `json:"last_at"`
	ModelCalls     int       `json:"model_calls"`
	ToolSteps      int       `json:"tool_steps"`
	Turns          int       `json:"turns"`
	Compactions    int       `json:"compactions"`
	Errors         int       `json:"errors"`
	FromTraffic    bool      `json:"from_traffic"`
	FromTranscript bool      `json:"from_transcript"`
	FirstRequestID string    `json:"first_request_id,omitempty"`
	FirstTraceID   string    `json:"first_trace_id,omitempty"`
	// Children counts the runs this one spawned (lists only).
	Children int `json:"children"`
}

const agentRunColumns = `r.team_id,r.organization_id,r.run_id,r.key_id,r.principal,r.agent,r.agent_type,r.run_basis,coalesce(r.parent_run_id,''),coalesce(r.parent_basis,''),coalesce(r.continues_run_id,''),coalesce(r.task_hash,''),r.task_chars,
 coalesce(r.task_key_ref,''),CASE WHEN r.task_expires_at>now() THEN r.task_wrapped_key END,CASE WHEN r.task_expires_at>now() THEN r.task_ciphertext END,coalesce(r.task_expires_at,'epoch'),
 r.first_at,r.last_at,r.model_calls,r.tool_steps,r.turns,r.compactions,r.errors,r.from_traffic,r.from_transcript,r.first_request_id,r.first_trace_id`

func scanAgentRun(row pgx.Row, extra ...any) (AgentRun, error) {
	var a AgentRun
	dest := []any{&a.TeamID, &a.OrganizationID, &a.RunID, &a.KeyID, &a.Principal, &a.Agent, &a.AgentType, &a.RunBasis, &a.ParentRunID, &a.ParentBasis, &a.ContinuesRunID, &a.TaskHash, &a.TaskChars,
		&a.TaskKeyRef, &a.TaskWrappedKey, &a.TaskCiphertext, &a.TaskExpiresAt, &a.FirstAt, &a.LastAt, &a.ModelCalls, &a.ToolSteps, &a.Turns, &a.Compactions, &a.Errors, &a.FromTraffic, &a.FromTranscript, &a.FirstRequestID, &a.FirstTraceID}
	err := row.Scan(append(dest, extra...)...)
	return a, err
}

// agentRunScope is the reader's team scope of the table ($1: the reader's
// teams, NULL for an unscoped reader), with the organization rule.
var agentRunScope = teamScopeRows("r.team_id", "r.organization_id", "$1")

// AgentRunFilter narrows a list of runs. Teams is the reader's scope (nil:
// unscoped). Cursor is the last row of the previous page.
type AgentRunFilter struct {
	Teams     []string
	From, To  time.Time
	Team      string
	Agent     string
	KeyID     string
	Principal string
	// RunPrefix matches the start of a run ID.
	RunPrefix string
	// TaskHash matches runs whose task hashes to it (the caller hashes the
	// text a reader typed: the table holds no plain text to search).
	TaskHash string
	// Roots leaves out the runs another run spawned.
	Roots  bool
	Limit  int
	Cursor *AgentRunCursor
}

// AgentRunCursor is the keyset position of a list page.
type AgentRunCursor struct {
	LastAt time.Time `json:"t"`
	TeamID string    `json:"m"`
	RunID  string    `json:"r"`
}

// EncodeAgentRunCursor and ParseAgentRunCursor carry a cursor in a URL.
func EncodeAgentRunCursor(c AgentRunCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func ParseAgentRunCursor(raw string) (*AgentRunCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(b) > 1024 {
		return nil, errors.New("invalid cursor")
	}
	var c AgentRunCursor
	if err := json.Unmarshal(b, &c); err != nil || c.LastAt.IsZero() || c.RunID == "" {
		return nil, errors.New("invalid cursor")
	}
	return &c, nil
}

// escapeLike escapes a value for a LIKE prefix match.
func escapeLike(v string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(v)
}

// ListAgentRuns lists runs active in [From, To), most recent first. The
// team scope and the organization rule run in SQL before the page bound.
func (s *Store) ListAgentRuns(ctx context.Context, f AgentRunFilter) ([]AgentRun, error) {
	if f.Limit < 1 || f.Limit > 200 {
		f.Limit = 50
	}
	args := []any{f.Teams, f.From, f.To}
	where := agentRunScope + ` AND r.last_at>=$2 AND r.first_at<$3`
	add := func(clause string, v any) {
		args = append(args, v)
		where += fmt.Sprintf(clause, len(args))
	}
	if f.Team != "" {
		add(` AND r.team_id=$%d`, f.Team)
	}
	if f.Agent != "" {
		add(` AND r.agent=$%d`, f.Agent)
	}
	if f.KeyID != "" {
		add(` AND r.key_id=$%d`, f.KeyID)
	}
	if f.Principal != "" {
		add(` AND r.principal=$%d`, f.Principal)
	}
	if f.RunPrefix != "" {
		add(` AND r.run_id LIKE $%d ESCAPE '\'`, escapeLike(f.RunPrefix)+"%")
	}
	if f.TaskHash != "" {
		add(` AND r.task_hash=$%d`, f.TaskHash)
	}
	if f.Roots {
		where += ` AND r.parent_run_id IS NULL`
	}
	if f.Cursor != nil {
		args = append(args, f.Cursor.LastAt, f.Cursor.TeamID, f.Cursor.RunID)
		where += fmt.Sprintf(` AND (r.last_at,r.team_id,r.run_id)<($%d,$%d,$%d)`, len(args)-2, len(args)-1, len(args))
	}
	args = append(args, f.Limit)
	rows, err := s.pool.Query(ctx, `SELECT `+agentRunColumns+`,(SELECT count(*) FROM gateway_agent_runs c WHERE c.team_id=r.team_id AND c.organization_id=r.organization_id AND c.parent_run_id=r.run_id)::int
 FROM gateway_agent_runs r WHERE `+where+fmt.Sprintf(` ORDER BY r.last_at DESC,r.team_id DESC,r.run_id DESC LIMIT $%d`, len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentRun{}
	for rows.Next() {
		var children int
		a, err := scanAgentRun(rows, &children)
		if err != nil {
			return nil, err
		}
		a.Children = children
		out = append(out, a)
	}
	return out, rows.Err()
}

// AgentRunAgents lists the distinct agent names of the reader's runs in a
// range, for the list's filter.
func (s *Store) AgentRunAgents(ctx context.Context, teams []string, from, to time.Time) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT r.agent FROM gateway_agent_runs r WHERE `+agentRunScope+` AND r.last_at>=$2 AND r.first_at<$3 AND r.agent<>'' ORDER BY 1 LIMIT 100`, teams, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AgentRunFamilyLimit bounds the runs of one thread read.
const AgentRunFamilyLimit = 100

// ReadAgentRun reads a run a reader may see, the newest row when the ID is
// used by several of its teams and team names none. pgx.ErrNoRows when the
// reader sees none: a missing and a foreign run answer alike.
func (s *Store) ReadAgentRun(ctx context.Context, teams []string, team, runID string) (AgentRun, error) {
	return scanAgentRun(s.pool.QueryRow(ctx, `SELECT `+agentRunColumns+` FROM gateway_agent_runs r WHERE `+agentRunScope+` AND r.run_id=$2 AND ($3='' OR r.team_id=$3) ORDER BY r.last_at DESC LIMIT 1`, teams, runID, team))
}

// AgentRunFamily lists the runs a run spawned, directly or through its
// subagents (breadth first, at most AgentRunFamilyLimit, four levels), and
// the runs that continue it or that it continues, all in its own team and
// organization. truncated says the bound cut the list.
func (s *Store) AgentRunFamily(ctx context.Context, root AgentRun) (descendants, continuations []AgentRun, truncated bool, err error) {
	rows, err := s.pool.Query(ctx, `WITH RECURSIVE tree(run_id,depth) AS (
 SELECT r.run_id,1 FROM gateway_agent_runs r WHERE r.team_id=$1 AND r.organization_id=$2 AND r.parent_run_id=$3 AND r.run_id<>$3
 UNION ALL
 SELECT r.run_id,t.depth+1 FROM gateway_agent_runs r JOIN tree t ON r.parent_run_id=t.run_id WHERE r.team_id=$1 AND r.organization_id=$2 AND r.run_id<>$3 AND t.depth<4)
SELECT `+agentRunColumns+` FROM gateway_agent_runs r JOIN (SELECT run_id,min(depth) AS depth FROM tree GROUP BY run_id) t ON t.run_id=r.run_id
 WHERE r.team_id=$1 AND r.organization_id=$2 ORDER BY t.depth,r.first_at,r.run_id LIMIT $4`, root.TeamID, root.OrganizationID, root.RunID, AgentRunFamilyLimit+1)
	if err != nil {
		return nil, nil, false, err
	}
	for rows.Next() {
		a, err := scanAgentRun(rows)
		if err != nil {
			rows.Close()
			return nil, nil, false, err
		}
		descendants = append(descendants, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, false, err
	}
	if len(descendants) > AgentRunFamilyLimit {
		descendants, truncated = descendants[:AgentRunFamilyLimit], true
	}
	rows, err = s.pool.Query(ctx, `SELECT `+agentRunColumns+` FROM gateway_agent_runs r WHERE r.team_id=$1 AND r.organization_id=$2 AND (r.continues_run_id=$3 OR r.run_id=$4) AND r.run_id<>$3 ORDER BY r.first_at,r.run_id LIMIT 20`,
		root.TeamID, root.OrganizationID, root.RunID, root.ContinuesRunID)
	if err != nil {
		return nil, nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanAgentRun(rows)
		if err != nil {
			return nil, nil, false, err
		}
		continuations = append(continuations, a)
	}
	return descendants, continuations, truncated, rows.Err()
}

// PurgeAgentRuns removes the task text past its expiry and the runs whose
// last request is older than cutoff, at most batch rows each.
func (s *Store) PurgeAgentRuns(ctx context.Context, cutoff time.Time, batch int) (runs, tasks int64, err error) {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_agent_runs SET task_key_ref=NULL,task_wrapped_key=NULL,task_ciphertext=NULL,task_chars=0 WHERE ctid IN (
 SELECT ctid FROM gateway_agent_runs WHERE task_ciphertext IS NOT NULL AND task_expires_at<=now() LIMIT $1)`, batch)
	if err != nil {
		return 0, 0, err
	}
	tasks = tag.RowsAffected()
	tag, err = s.pool.Exec(ctx, `DELETE FROM gateway_agent_runs WHERE ctid IN (SELECT ctid FROM gateway_agent_runs WHERE last_at<$1 ORDER BY last_at LIMIT $2)`, cutoff, batch)
	if err != nil {
		return 0, tasks, err
	}
	return tag.RowsAffected(), tasks, nil
}

// DeleteAgentRunTasks removes the stored task text of a team's runs that
// began before a time (the zero time: all of them); the hash stays. It
// follows an erasure of the team's captured content: the task is content
// of the same requests.
func (s *Store) DeleteAgentRunTasks(ctx context.Context, team string, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_agent_runs SET task_key_ref=NULL,task_wrapped_key=NULL,task_ciphertext=NULL,task_chars=0
 WHERE team_id=$1 AND task_ciphertext IS NOT NULL AND ($2::timestamptz IS NULL OR first_at<$2)`, team, nullTime(before))
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// AgentRunTaskRead names one run whose task text a person is about to read.
type AgentRunTaskRead struct{ TeamID, RunID string }

// AuditAgentRunTaskReads records, before any text is shown, that the actor
// of ctx read the task text of the listed runs: one row per run in the
// trail a captured record's reveal writes to. A failure shows nothing.
func (s *Store) AuditAgentRunTaskReads(ctx context.Context, reads []AgentRunTaskRead, requestID string) error {
	if len(reads) == 0 {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, r := range reads {
		if err := contentAudit(ctx, tx, "agent_run_task.read", "run:"+r.RunID+" team:"+r.TeamID+" view:sent", requestID, 0); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// AgentTaskRewrapTransform returns a run's task data key wrapped under the
// current content key, as ContentRewrapTransform does for a capture.
type AgentTaskRewrapTransform func(run AgentRun) ([]byte, error)

// RewrapAgentRunTasks moves the task data key of every run not wrapped by
// currentRef to it, in batches, with the rules of RewrapContentCaptures: a
// check (Apply false) writes nothing; a key that is not configured or a
// wrap that does not authenticate is counted and left as it is; each
// update is a compare-and-swap on the old reference and wrapped key.
func (s *Store) RewrapAgentRunTasks(ctx context.Context, currentRef string, opt ContentRewrapOptions, transform AgentTaskRewrapTransform) (ContentRewrapResult, error) {
	var result ContentRewrapResult
	if opt.BatchSize < 1 || opt.BatchSize > 1000 || transform == nil || currentRef == "" {
		return result, errors.New("invalid content rewrap options")
	}
	after := [3]string{}
	for {
		rows, err := s.pool.Query(ctx, `SELECT `+agentRunColumns+`,r.task_wrapped_key FROM gateway_agent_runs r WHERE r.task_key_ref IS NOT NULL AND r.task_key_ref<>$1 AND (r.team_id,r.run_id,r.organization_id)>($2,$3,$4)
 ORDER BY r.team_id,r.run_id,r.organization_id LIMIT $5`, currentRef, after[0], after[1], after[2], opt.BatchSize)
		if err != nil {
			return result, safePostgresError("content rewrap", err)
		}
		var page []AgentRun
		for rows.Next() {
			var wrapped []byte
			a, err := scanAgentRun(rows, &wrapped)
			if err != nil {
				rows.Close()
				return result, safePostgresError("content rewrap", err)
			}
			// Expired text is rewrapped too: it needs its key until purged.
			a.TaskWrappedKey = wrapped
			page = append(page, a)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return result, safePostgresError("content rewrap", err)
		}
		if len(page) == 0 {
			break
		}
		result.Batches++
		for _, a := range page {
			result.Scanned++
			next, terr := transform(a)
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
			tag, uerr := s.pool.Exec(ctx, `UPDATE gateway_agent_runs SET task_key_ref=$1,task_wrapped_key=$2 WHERE team_id=$3 AND run_id=$4 AND organization_id=$5 AND task_key_ref=$6 AND task_wrapped_key=$7`,
				currentRef, next, a.TeamID, a.RunID, a.OrganizationID, a.TaskKeyRef, a.TaskWrappedKey)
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
		after = [3]string{last.TeamID, last.RunID, last.OrganizationID}
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_agent_runs WHERE task_key_ref=$1`, currentRef).Scan(&result.AlreadyCurrent); err != nil {
		return result, safePostgresError("content rewrap status", err)
	}
	result.Applied = opt.Apply
	return result, nil
}

// migrateAgentRunCountedRequests: a run remembers the last 256
// requests it counted, so the same observation folded twice (a usage write
// retried after a timeout, a replayed transcript line) adds nothing the
// second time. Existing runs start with none.
func migrateAgentRunCountedRequests(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_agent_runs ADD COLUMN IF NOT EXISTS counted_request_ids TEXT[] NOT NULL DEFAULT '{}' CHECK(cardinality(counted_request_ids)<=256);
INSERT INTO gateway_schema_migrations(version) VALUES(360)`)
	return err
}
