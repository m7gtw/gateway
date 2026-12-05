// Package planted is parsed, never compiled: the store architecture rules
// must report each statement marked "violation" below and nothing else.
package planted

import (
	"context"
	"fmt"
	"strings"
)

const eventMicros = `fromUnixTimestamp64Micro(?, 'UTC')`

func migrate(ctx context.Context, tx Tx) error {
	// violation: key of gateway_things(name)
	tx.Exec(ctx, `CREATE TABLE gateway_things(id TEXT PRIMARY KEY, team_id TEXT NOT NULL, organization_id TEXT, name TEXT NOT NULL, created_at TIMESTAMPTZ NOT NULL, UNIQUE(name))`)
	tx.Exec(ctx, `CREATE UNIQUE INDEX gateway_things_team_name ON gateway_things(team_id,name)`)
	// A key through an owned parent carries its owner.
	tx.Exec(ctx, `CREATE TABLE gateway_notes(id TEXT PRIMARY KEY, team_id TEXT NOT NULL, thing_id TEXT NOT NULL REFERENCES gateway_things(id), label TEXT NOT NULL, UNIQUE(thing_id,label))`)
	// violation: key of gateway_notes(label)
	tx.Exec(ctx, `CREATE UNIQUE INDEX gateway_notes_label ON gateway_notes(label)`)
	// A key a later migration replaces with one that carries the owner.
	tx.Exec(ctx, `CREATE TABLE gateway_marks(id TEXT PRIMARY KEY, team_id TEXT NOT NULL, mark TEXT NOT NULL, CONSTRAINT gateway_marks_mark_key UNIQUE(mark))`)
	tx.Exec(ctx, `ALTER TABLE gateway_marks DROP CONSTRAINT gateway_marks_mark_key, ADD CONSTRAINT gateway_marks_mark_key UNIQUE(team_id,mark)`)
	// violation: key of gateway_tags(tag), dropped and created again unchanged
	tx.Exec(ctx, `CREATE TABLE gateway_tags(id TEXT PRIMARY KEY, organization_id TEXT NOT NULL, tag TEXT NOT NULL, thing_id TEXT)`)
	for _, q := range []string{
		`CREATE UNIQUE INDEX gateway_tags_tag ON gateway_tags(tag)`,
		`DROP INDEX gateway_tags_tag`,
		`CREATE UNIQUE INDEX gateway_tags_tag ON gateway_tags(tag)`,
	} {
		tx.Exec(ctx, q)
	}
	// A table without an owner column is not checked.
	tx.Exec(ctx, `CREATE TABLE gateway_settings(name TEXT PRIMARY KEY, value TEXT NOT NULL, UNIQUE(value))`)
	// violation: deduplicating sort key of gateway_events_v1(event_id)
	tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS gateway_events_v1 (team_id String, event_id String, at DateTime64(6, 'UTC')) ENGINE = ReplacingMergeTree ORDER BY (event_id)`)
	return nil
}

// violation: tenant-filter
func (s *Store) ThingsNamed(ctx context.Context, name string) {
	s.pool.Query(ctx, `SELECT id FROM gateway_things WHERE name=$1`, name)
}

func (s *Store) ThingsOfTeam(ctx context.Context, team, name string) {
	s.pool.Query(ctx, `SELECT id FROM gateway_things WHERE team_id=$1 AND name=$2`, team, name)
}

// violation: tenant-filter (an aggregate)
func (s *Store) CountThings(ctx context.Context) {
	s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_things`)
}

// A point read is not a list.
func (s *Store) ThingName(ctx context.Context, id string) {
	s.pool.QueryRow(ctx, `SELECT name FROM gateway_things WHERE id=$1`, id)
}

func (s *Store) ThingsByID(ctx context.Context, ids []string) {
	s.pool.Query(ctx, `SELECT name FROM gateway_things WHERE id=ANY($1)`, ids)
}

func (s *Store) NotesOf(ctx context.Context, thing string) {
	s.pool.Query(ctx, `SELECT label FROM gateway_notes WHERE thing_id=$1`, thing)
}

func (s *Store) SettingsList(ctx context.Context) {
	s.pool.Query(ctx, `SELECT name,value FROM gateway_settings ORDER BY name`)
}

// The organization filter, through a local variable.
func (s *Store) ScopedThings(ctx context.Context, teams []string) {
	where := "t.name<>''"
	where += " AND " + teamRows("t.team_id", "t.organization_id", "$1")
	s.pool.Query(ctx, `SELECT t.id FROM gateway_things t WHERE `+where, teams)
}

func teamRows(team, column, teams string) string {
	return "(" + team + " = ANY(" + teams + "::text[]))"
}

// The owner, through a helper's first result and a closure.
func (s *Store) FilteredThings(ctx context.Context, f Filter) {
	w, args := thingWhere(f)
	s.pool.Query(ctx, "SELECT id FROM gateway_things WHERE "+w, args...)
}

func thingWhere(f Filter) (string, []any) {
	parts := []string{"name<>''"}
	var args []any
	add := func(clause string, v any) {
		args = append(args, v)
		parts = append(parts, strings.ReplaceAll(clause, "?", fmt.Sprint("$", len(args))))
	}
	add("team_id=?", f.Team)
	return strings.Join(parts, " AND "), args
}

func (s *Store) query(ctx context.Context, sql string, args ...any) {
	s.pool.Query(ctx, sql, args...)
}

// violation: tenant-filter, reported where the statement is written
func (s *Store) ThingsThroughWrapper(ctx context.Context) {
	s.query(ctx, `SELECT id FROM gateway_things ORDER BY name`)
}

// violation: identity-key on conflict target of gateway_things(name)
func (s *Store) UpsertThing(ctx context.Context) {
	s.pool.Exec(ctx, `INSERT INTO gateway_things(id,team_id,name) VALUES($1,$2,$3) ON CONFLICT (name) DO NOTHING`)
}

func (s *Store) UpsertTeamThing(ctx context.Context) {
	s.pool.Exec(ctx, `INSERT INTO gateway_things(id,team_id,name) VALUES($1,$2,$3) ON CONFLICT (team_id,name) DO NOTHING`)
}

// violation: identity-key page cursor (created_at,name)
func (s *Store) ThingPage(ctx context.Context) {
	s.pool.Query(ctx, `SELECT id FROM gateway_things WHERE team_id=$1 AND (created_at,name) < ($2,$3) ORDER BY created_at DESC,name DESC`)
}

func (s *Store) ThingPageByID(ctx context.Context) {
	s.pool.Query(ctx, `SELECT id FROM gateway_things WHERE team_id=$1 AND (created_at,id) < ($2,$3) ORDER BY created_at DESC,id DESC`)
}

// violation: identity-key page cursor (at,event_id)
func (k Sink) EventPage(ctx context.Context) {
	where := `has(?, team_id)`
	where += ` AND (at < ` + eventMicros + ` OR (at = ` + eventMicros + ` AND event_id < ?))`
	k.conn.Query(ctx, `SELECT event_id FROM gateway_events_v1 WHERE `+where+` ORDER BY at DESC, event_id DESC`)
}

func (k Sink) EventPageWithTeam(ctx context.Context) {
	where := `has(?, team_id)`
	where += ` AND (at < ` + eventMicros + ` OR (at = ` + eventMicros + ` AND (event_id < ? OR (event_id = ? AND toString(team_id) < ?))))`
	k.conn.Query(ctx, `SELECT event_id FROM gateway_events_v1 WHERE `+where+` ORDER BY at DESC, event_id DESC, team_id DESC`)
}

// violation: tenant-filter and identity-key batch joined on (g.name=k.n)
func (s *Store) StoredNames(ctx context.Context, names []string) {
	s.pool.Query(ctx, `SELECT g.name FROM gateway_things g JOIN unnest($1::text[]) AS k(n) ON g.name=k.n`, names)
}

func (s *Store) StoredTeamNames(ctx context.Context, names, teams []string) {
	s.pool.Query(ctx, `SELECT g.name FROM gateway_things g JOIN unnest($1::text[],$2::text[]) AS k(n,t) ON g.name=k.n AND g.team_id=k.t`, names, teams)
}

// violation: tenant-filter (a join on the owner and a test that it is set
// filter nothing)
func (s *Store) ThingsWithNotes(ctx context.Context) {
	s.pool.Query(ctx, `SELECT x.id FROM gateway_things x JOIN gateway_notes n ON n.team_id=x.team_id WHERE x.team_id<>''`)
}

// violation: tenant-filter (row IDs from an unfiltered subquery)
func (s *Store) ThingsLabelled(ctx context.Context, pattern string) {
	s.pool.Query(ctx, `SELECT id FROM gateway_things WHERE id IN (SELECT thing_id FROM gateway_notes WHERE label LIKE $1)`, pattern)
}

// violation: tenant-filter (thing_id is a parent's ID only where a table
// declares the reference: gateway_notes does, gateway_tags does not)
func (s *Store) TagsOfThing(ctx context.Context, thing string) {
	s.pool.Query(ctx, `SELECT tag FROM gateway_tags WHERE thing_id=$1`, thing)
}

// The owner, through a local closure.
func (s *Store) ThingsThroughClosure(ctx context.Context, teams []string) {
	scope := func(column string) string { return column + "=ANY($1)" }
	s.pool.Query(ctx, `SELECT id FROM gateway_things WHERE `+scope("team_id"), teams)
}

// The statements of a list of struct literals, each read on its own.
func (s *Store) EachStatement(ctx context.Context, team string) {
	for _, q := range []struct {
		kind, sql string
	}{
		{"scoped", `SELECT id FROM gateway_things WHERE team_id=$1`},
		// violation: tenant-filter
		{"open", `SELECT id FROM gateway_notes ORDER BY label`},
	} {
		s.pool.Query(ctx, q.sql, team)
	}
}

// violation: tenant-filter (a statement the source does not spell)
func (s *Store) FromAMap(ctx context.Context, kind string) {
	statements := map[string]string{"one": `SELECT id FROM gateway_things`}
	s.pool.Query(ctx, statements[kind])
}
