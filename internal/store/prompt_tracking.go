package store

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

// Prompt revision on traffic and prompt events.
//
// gateway_usage_events.prompt_id, prompt_revision and prompt_source hold
// the registry prompt a request was built from and how the gateway knows
// it (rendered, declared or system); they are written only with
// features.prompt_tracking on and are not part of the fingerprints, like
// the origin.
//
// A prompt event is a row of gateway_alert_events written in the same
// transaction as the change it reports, so every path that changes the
// registry (console, admin API, team-delegated writes) reports it once
// and only when it commits. gateway_prompt_yaml_seen remembers the YAML
// prompt IDs already reported, so a prompt added to the configuration file
// is reported once across replicas and restarts.

// migratePromptTracking (v275) adds the request log columns and the YAML
// prompt memory. The columns are nullable with no default (no table
// rewrite) and the CHECK is NOT VALID: older rows hold NULL, which it
// accepts.
func migratePromptTracking(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=275)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS prompt_id TEXT, ADD COLUMN IF NOT EXISTS prompt_revision INTEGER, ADD COLUMN IF NOT EXISTS prompt_source TEXT;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_prompt_check CHECK((prompt_id IS NULL OR char_length(prompt_id) BETWEEN 1 AND 64) AND (prompt_revision IS NULL OR prompt_revision BETWEEN 1 AND 100) AND (prompt_source IS NULL OR prompt_source IN ('rendered','declared','system'))) NOT VALID;
CREATE TABLE gateway_prompt_yaml_seen(
 prompt_id TEXT PRIMARY KEY CHECK(char_length(prompt_id)<=64),
 team_id TEXT NOT NULL DEFAULT '' CHECK(char_length(team_id)<=64),
 seen_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
INSERT INTO gateway_schema_migrations(version) VALUES(275)`)
	return e
}

// PromptEventPaths are the ways a registry change is made, as an event
// names them.
const (
	PromptPathConsole = "console"
	PromptPathAPI     = "api"
	PromptPathYAML    = "yaml"
)

// PromptEventContext asks the registry writes made with it to report
// their prompt events (features.prompt_events on): Stored are the events
// an enabled alert channel subscribes to, written to gateway_alert_events
// for delivery; every event is also handed to the context's sink, for the
// alert rules of the prompts signal. Path is how the change was made.
type PromptEventContext struct {
	Stored map[string]bool
	Path   string
}

type promptEventKey struct{}

// WithPromptEvents asks the registry writes made with ctx to record their
// prompt events.
func WithPromptEvents(ctx context.Context, p PromptEventContext) context.Context {
	return context.WithValue(ctx, promptEventKey{}, p)
}

func promptEventsOf(ctx context.Context) (PromptEventContext, bool) {
	p, ok := ctx.Value(promptEventKey{}).(PromptEventContext)
	return p, ok
}

// PromptEvent is one recorded prompt event, for the caller's realtime
// alert rules after the commit.
type PromptEvent struct {
	Event        string
	ID           string
	PromptID     string
	Team         string
	Organization string
	Name         string
	Revision     int
	Previous     int
	// Label is the label a prompt_label_deployed event moved.
	Label     string
	Path      string
	Actor     string
	RequestID string
}

// Detail is the event's bounded metadata: identifiers and numbers, never
// the prompt's text or variables.
func (e PromptEvent) Detail() map[string]string {
	d := map[string]string{"prompt_id": e.PromptID, "team": e.Team, "path": e.Path}
	set := func(k, v string) {
		if v != "" {
			d[k] = v
		}
	}
	set("organization", e.Organization)
	set("name", e.Name)
	set("actor", e.Actor)
	set("request_id", e.RequestID)
	set("label", e.Label)
	if e.Revision > 0 {
		d["revision"] = strconv.Itoa(e.Revision)
	}
	if e.Previous > 0 {
		d["previous_revision"] = strconv.Itoa(e.Previous)
	}
	return d
}

// boundPromptText keeps a detail value within 128 characters.
func boundPromptText(v string) string {
	r := []rune(v)
	if len(r) > 128 {
		return string(r[:128])
	}
	return v
}

type promptEventsKey struct{}

// promptEventSink collects the events a transaction recorded; the caller
// reads them after the commit (PromptEventsRecorded).
type promptEventSink struct{ events []PromptEvent }

// WithPromptEventSink returns a context whose registry writes report the
// events they recorded to the returned function, once committed.
func WithPromptEventSink(ctx context.Context) (context.Context, func() []PromptEvent) {
	sink := &promptEventSink{}
	return context.WithValue(ctx, promptEventsKey{}, sink), func() []PromptEvent { return sink.events }
}

// recordPromptEvent writes one prompt event in tx when ctx asks for it.
// The dedupe key names the occurrence (event, the prompt's team and ID,
// version), so a retried statement cannot report it twice and two teams'
// prompts of the same ID never share one.
func recordPromptEvent(ctx context.Context, tx pgx.Tx, event string, state PromptState, revision, previous int, name, requestID string) error {
	return recordPromptEventKeyed(ctx, tx, event, state, revision, previous, name, requestID, "", event+":"+state.Team+":"+state.ID+":"+strconv.FormatInt(state.Version, 10))
}

// recordPromptEventKeyed is recordPromptEvent with a label and the
// occurrence's own dedupe key (a label's move is keyed by the label's
// version, not the prompt's).
func recordPromptEventKeyed(ctx context.Context, tx pgx.Tx, event string, state PromptState, revision, previous int, name, requestID, label, dedupe string) error {
	p, ok := promptEventsOf(ctx)
	if !ok {
		return nil
	}
	var organization string
	if err := tx.QueryRow(ctx, `SELECT coalesce(organization_id,'') FROM gateway_teams WHERE id=$1`, state.Team).Scan(&organization); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	ev := PromptEvent{Event: event, PromptID: state.ID, Team: state.Team, Organization: organization, Name: boundPromptText(name), Revision: revision, Previous: previous, Label: label, Path: p.Path, Actor: boundPromptText(auditActor(ctx)), RequestID: boundPromptText(requestID)}
	if p.Stored[event] {
		raw, err := json.Marshal(ev.Detail())
		if err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, `INSERT INTO gateway_alert_events(event,subject,detail,dedupe_key) VALUES($1,$2,$3,$4) ON CONFLICT(dedupe_key) DO NOTHING RETURNING id`, event, state.ID, raw, dedupe).Scan(&ev.ID); errors.Is(err, pgx.ErrNoRows) {
			// Already recorded by an earlier attempt of this occurrence.
			return nil
		} else if err != nil {
			return err
		}
	}
	if sink, ok := ctx.Value(promptEventsKey{}).(*promptEventSink); ok {
		sink.events = append(sink.events, ev)
	}
	return nil
}

// ReconcileYAMLPrompts records prompt_created for the prompts of the
// configuration file that no earlier run reported. The first run after
// the migration only takes the inventory (a baseline row with an empty
// ID marks it taken), so prompts that existed before are not reported as
// new. Concurrent replicas insert each ID once: only the replica whose
// insert wins reports it.
func (s *Store) ReconcileYAMLPrompts(ctx context.Context, prompts []config.PromptDefinition) ([]PromptEvent, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(714662128)`); err != nil {
		return nil, err
	}
	var baseline bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_prompt_yaml_seen WHERE prompt_id='')`).Scan(&baseline); err != nil {
		return nil, err
	}
	var out []PromptEvent
	for _, p := range prompts {
		tag, err := tx.Exec(ctx, `INSERT INTO gateway_prompt_yaml_seen(prompt_id,team_id) VALUES($1,$2) ON CONFLICT(prompt_id) DO NOTHING`, p.ID, p.Team)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 || !baseline {
			continue
		}
		// A YAML prompt its team already holds as a console prompt is that
		// prompt, already reported when it was created.
		var stored bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_prompt_states WHERE team=$1 AND id=$2 AND NOT deleted)`, p.Team, p.ID).Scan(&stored); err != nil {
			return nil, err
		}
		if stored {
			continue
		}
		sink := &promptEventSink{}
		evCtx := context.WithValue(WithAuditActor(ctx, "configuration"), promptEventsKey{}, sink)
		if err = recordPromptEvent(evCtx, tx, config.PromptCreatedEvent, PromptState{ID: p.ID, Team: p.Team}, 0, 0, p.Name, ""); err != nil {
			return nil, err
		}
		out = append(out, sink.events...)
	}
	if !baseline {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_prompt_yaml_seen(prompt_id) VALUES('') ON CONFLICT DO NOTHING`); err != nil {
			return nil, err
		}
	}
	return out, tx.Commit(ctx)
}

// PromptRevisionForTeam reads one stored revision of a prompt the team
// owns, for the gateway's own reads of recorded traffic (an evaluator's
// prompt variables): no console actor is involved, and a prompt of another
// team reads as not found.
func (s *Store) PromptRevisionForTeam(ctx context.Context, id, team string, revision int) (PromptVersion, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return PromptVersion{}, err
	}
	defer tx.Rollback(ctx)
	var stored bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_prompt_states WHERE team=$1 AND id=$2 AND NOT deleted)`, team, id).Scan(&stored); err != nil {
		return PromptVersion{}, err
	}
	if !stored {
		return PromptVersion{}, ErrPromptNotFound
	}
	v, err := promptVersion(ctx, tx, id, team, revision)
	if err != nil {
		return v, err
	}
	if v.Prompt.Team != team {
		return PromptVersion{}, ErrPromptNotFound
	}
	return v, tx.Commit(ctx)
}

type unchangedSavesKey struct{}

// WithUnchangedSaves makes a prompt save that repeats the current draft
// exactly a no-op (prompt_tracking on): no revision, no audit, no event.
func WithUnchangedSaves(ctx context.Context) context.Context {
	return context.WithValue(ctx, unchangedSavesKey{}, true)
}

func unchangedSaves(ctx context.Context) bool {
	v, _ := ctx.Value(unchangedSavesKey{}).(bool)
	return v
}

// The indexes of the prompt traffic reads: the prompt page's
// figures filter one prompt over a range, the list's 7-day counts every
// tracked request of a range. Both are partial (only rows that recorded a
// prompt) and built CONCURRENTLY by EnsurePromptIndexes once
// prompt_tracking is on, never in a migration transaction: on a large
// request log a plain build would hold every write for its whole length.
var promptIndexes = []struct{ name, def string }{
	{"gateway_usage_events_prompt_idx", "ON gateway_usage_events(prompt_id,occurred_at) WHERE prompt_id IS NOT NULL"},
	{"gateway_usage_events_prompt_time_idx", "ON gateway_usage_events(occurred_at) WHERE prompt_id IS NOT NULL"},
}

// promptIndexLock serializes the builds across replicas.
const promptIndexLock = 714662129

// EnsurePromptIndexes builds the prompt indexes that are missing or were
// left invalid by a failed build. ready is false when another replica holds
// the build.
func (s *Store) EnsurePromptIndexes(ctx context.Context) (ready bool, err error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	var locked bool
	if err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext(current_schema())::bigint*1000000+$1)`, promptIndexLock).Scan(&locked); err != nil {
		return false, err
	}
	if !locked {
		return false, nil
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext(current_schema())::bigint*1000000+$1)`, promptIndexLock)
	}()
	// An index built CONCURRENTLY waits for every older transaction: the
	// pool's statement and lock ceilings would end it half built.
	if _, err = conn.Exec(ctx, `SET statement_timeout=0; SET lock_timeout=0`); err != nil {
		return false, err
	}
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), `RESET statement_timeout; RESET lock_timeout`) }()
	for _, ix := range promptIndexes {
		var valid *bool
		if err = conn.QueryRow(ctx, `SELECT (SELECT i.indisvalid FROM pg_index i WHERE i.indexrelid=to_regclass($1))`, ix.name).Scan(&valid); err != nil {
			return false, err
		}
		if valid != nil && *valid {
			continue
		}
		if valid != nil {
			if _, err = conn.Exec(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+ix.name); err != nil {
				return false, err
			}
		}
		if _, err = conn.Exec(ctx, `CREATE INDEX CONCURRENTLY IF NOT EXISTS `+ix.name+` `+ix.def); err != nil {
			return false, err
		}
	}
	return true, nil
}
