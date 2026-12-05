package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

// Evaluation monitors (features.evaluation_monitors).
//
// gateway_monitors holds the monitors created through the API (the YAML
// ones live in the configuration); gateway_monitor_states one row per
// monitor of either source: its state, last value, schedule, lease and
// mute; gateway_monitor_transitions every change of state and every
// notification, with the numbers that caused it. A monitor belongs to one
// team. Every read takes a MonitorVisibility applied in WHERE, and the
// transitions, which are recorded data, also follow the organization rule
// of recorded data (organization_scope.go): a team that moved does not
// read what its monitors saw under its former organization.

// v245: monitors, their state and their transitions.
func migrateMonitors(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=245)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_monitors(
 id TEXT PRIMARY KEY CHECK(id ~ '^[a-z][a-z0-9_-]{0,63}$'),
 team_id TEXT NOT NULL CHECK(char_length(team_id) BETWEEN 1 AND 64),
 body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=16384),
 version BIGINT NOT NULL DEFAULT 1 CHECK(version>=1),
 created_by TEXT NOT NULL DEFAULT '' CHECK(char_length(created_by)<=256),
 updated_by TEXT NOT NULL DEFAULT '' CHECK(char_length(updated_by)<=256),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE INDEX gateway_monitors_team ON gateway_monitors(team_id);
CREATE TABLE gateway_monitor_states(
 monitor_id TEXT PRIMARY KEY CHECK(char_length(monitor_id) BETWEEN 1 AND 64),
 team_id TEXT NOT NULL DEFAULT '' CHECK(char_length(team_id)<=64),
 organization_id TEXT NOT NULL DEFAULT '' CHECK(char_length(organization_id)<=64),
 state TEXT NOT NULL DEFAULT 'ok' CHECK(state IN('ok','warn','alert')),
 no_data BOOLEAN NOT NULL DEFAULT false,
 value DOUBLE PRECISION,
 sample_count BIGINT NOT NULL DEFAULT 0 CHECK(sample_count>=0),
 step_at TIMESTAMPTZ,
 state_since TIMESTAMPTZ,
 evaluated_at TIMESTAMPTZ,
 error_class TEXT CHECK(error_class IS NULL OR error_class ~ '^[a-z][a-z0-9_]{0,63}$'),
 read_store TEXT CHECK(read_store IS NULL OR char_length(read_store)<=32),
 duration_ms INTEGER CHECK(duration_ms IS NULL OR duration_ms>=0),
 notified_at TIMESTAMPTZ,
 notifications INTEGER NOT NULL DEFAULT 0 CHECK(notifications>=0),
 next_due_at TIMESTAMPTZ,
 lease_token TEXT CHECK(lease_token IS NULL OR char_length(lease_token)=32),
 lease_until TIMESTAMPTZ,
 muted_until TIMESTAMPTZ,
 muted_by TEXT NOT NULL DEFAULT '' CHECK(char_length(muted_by)<=256),
 CHECK((lease_token IS NULL)=(lease_until IS NULL)));
CREATE TABLE gateway_monitor_transitions(
 id TEXT PRIMARY KEY DEFAULT 'mtr_'||replace(gen_random_uuid()::text,'-',''),
 monitor_id TEXT NOT NULL CHECK(char_length(monitor_id) BETWEEN 1 AND 64),
 team_id TEXT NOT NULL CHECK(char_length(team_id) BETWEEN 1 AND 64),
 organization_id TEXT NOT NULL DEFAULT '' CHECK(char_length(organization_id)<=64),
 at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 kind TEXT NOT NULL CHECK(kind IN('alert','warn','recovered','renotify','test')),
 from_state TEXT NOT NULL CHECK(from_state IN('ok','warn','alert')),
 to_state TEXT NOT NULL CHECK(to_state IN('ok','warn','alert')),
 value DOUBLE PRECISION,
 sample_count BIGINT NOT NULL DEFAULT 0 CHECK(sample_count>=0),
 window_from TIMESTAMPTZ NOT NULL,
 window_to TIMESTAMPTZ NOT NULL,
 detail JSONB NOT NULL DEFAULT '{}' CHECK(jsonb_typeof(detail)='object' AND octet_length(detail::text)<=16384),
 channels TEXT[] NOT NULL DEFAULT '{}',
 muted BOOLEAN NOT NULL DEFAULT false);
CREATE INDEX gateway_monitor_transitions_monitor ON gateway_monitor_transitions(monitor_id,at DESC,id DESC);
CREATE INDEX gateway_monitor_transitions_at ON gateway_monitor_transitions(at);
INSERT INTO gateway_schema_migrations(version) VALUES(245)`)
	return err
}

// MonitorVisibility is the monitors a caller may see or change: all of
// them, or those of Teams.
type MonitorVisibility struct {
	All   bool
	Teams []string
}

// Allows reports whether a team's monitor is inside v.
func (v MonitorVisibility) Allows(team string) bool {
	return v.All || containsString(v.Teams, team)
}

// teams is the bind value of v: NULL for every team.
func (v MonitorVisibility) teams() any {
	if v.All {
		return nil
	}
	if v.Teams == nil {
		return []string{}
	}
	return v.Teams
}

// StoredMonitor is a monitor kept in the database.
type StoredMonitor struct {
	config.Monitor
	Version   int64     `json:"version"`
	CreatedBy string    `json:"created_by,omitempty"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// MaxStoredMonitors bounds the stored monitors of the whole gateway.
const MaxStoredMonitors = 5000

// ErrMonitorLimit is a create beyond the team's or the gateway's bound.
var ErrMonitorLimit = errors.New("monitor limit reached")

// NewMonitorID returns a fresh identifier for a stored monitor. Stored
// monitors never take a caller's identifier: a global name space of chosen
// names would tell one tenant which names another uses.
func NewMonitorID() (string, error) {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "mon_" + hex.EncodeToString(b[:]), nil
}

func monitorAudit(ctx context.Context, tx pgx.Tx, action, id, requestID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES($1,$2,$3,$4)`, action, id, auditActor(ctx), requestID)
	return err
}

const monitorColumns = `id,team_id,body,version,created_by,updated_by,created_at,updated_at`

func scanMonitor(row pgx.Row) (StoredMonitor, error) {
	var m StoredMonitor
	var body []byte
	var id, team string
	if err := row.Scan(&id, &team, &body, &m.Version, &m.CreatedBy, &m.UpdatedBy, &m.CreatedAt, &m.UpdatedAt); err != nil {
		return m, err
	}
	if err := json.Unmarshal(body, &m.Monitor); err != nil {
		return m, err
	}
	// The columns are the authority for identity and team.
	m.ID, m.TeamID, m.Source = id, team, "console"
	return m, nil
}

func monitorBody(m config.Monitor) ([]byte, error) {
	m.Source = ""
	return json.Marshal(m)
}

// ListMonitors returns the stored monitors inside v, oldest first.
func (s *Store) ListMonitors(ctx context.Context, v MonitorVisibility) ([]StoredMonitor, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+monitorColumns+` FROM gateway_monitors WHERE ($1::text[] IS NULL OR team_id = ANY($1::text[])) ORDER BY created_at,id LIMIT `+strconv.Itoa(MaxStoredMonitors), v.teams())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StoredMonitor{}
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// StoredMonitorByID returns one stored monitor inside v, or
// ErrIdentityNotFound.
func (s *Store) StoredMonitorByID(ctx context.Context, id string, v MonitorVisibility) (StoredMonitor, error) {
	m, err := scanMonitor(s.pool.QueryRow(ctx, `SELECT `+monitorColumns+` FROM gateway_monitors WHERE id=$1 AND ($2::text[] IS NULL OR team_id = ANY($2::text[]))`, id, v.teams()))
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrIdentityNotFound
	}
	return m, err
}

// CreateMonitor stores a new monitor under m.ID and audits it. declared is
// how many monitors the team already has in YAML and perTeam the bound of
// both sources together.
func (s *Store) CreateMonitor(ctx context.Context, m config.Monitor, declared, perTeam int, requestID string) (StoredMonitor, error) {
	body, err := monitorBody(m)
	if err != nil {
		return StoredMonitor{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return StoredMonitor{}, err
	}
	defer tx.Rollback(ctx)
	// One writer at a time decides the limit.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(720186245)`); err != nil {
		return StoredMonitor{}, err
	}
	var total, owned int
	if err = tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE team_id=$1) FROM gateway_monitors`, m.TeamID).Scan(&total, &owned); err != nil {
		return StoredMonitor{}, err
	}
	if owned+declared >= perTeam || total >= MaxStoredMonitors {
		return StoredMonitor{}, ErrMonitorLimit
	}
	actor := auditActor(ctx)
	out, err := scanMonitor(tx.QueryRow(ctx, `INSERT INTO gateway_monitors(id,team_id,body,created_by,updated_by) VALUES($1,$2,$3,$4,$4) RETURNING `+monitorColumns, m.ID, m.TeamID, body, actor))
	if err != nil {
		if uniqueViolation(err) {
			return StoredMonitor{}, ErrIdentityExists
		}
		return StoredMonitor{}, err
	}
	if err = monitorAudit(ctx, tx, "monitor.create", m.ID, requestID); err != nil {
		return StoredMonitor{}, err
	}
	return out, tx.Commit(ctx)
}

// UpdateMonitor replaces the body of a monitor inside v at the expected
// version. A stored monitor never changes team: moving it would hand its
// history to another reader. The edited monitor is judged afresh: its
// state returns to ok and it is due at once.
func (s *Store) UpdateMonitor(ctx context.Context, m config.Monitor, expected int64, v MonitorVisibility, requestID string) (StoredMonitor, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return StoredMonitor{}, err
	}
	defer tx.Rollback(ctx)
	current, err := scanMonitor(tx.QueryRow(ctx, `SELECT `+monitorColumns+` FROM gateway_monitors WHERE id=$1 AND ($2::text[] IS NULL OR team_id = ANY($2::text[])) FOR UPDATE`, m.ID, v.teams()))
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredMonitor{}, ErrIdentityNotFound
	}
	if err != nil {
		return StoredMonitor{}, err
	}
	if current.Version != expected {
		return StoredMonitor{}, ErrConflict
	}
	m.TeamID = current.TeamID
	body, err := monitorBody(m)
	if err != nil {
		return StoredMonitor{}, err
	}
	out, err := scanMonitor(tx.QueryRow(ctx, `UPDATE gateway_monitors SET body=$2,version=version+1,updated_by=$3,updated_at=clock_timestamp() WHERE id=$1 RETURNING `+monitorColumns, m.ID, body, auditActor(ctx)))
	if err != nil {
		return StoredMonitor{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_monitor_states SET next_due_at=NULL,state='ok',no_data=false,value=NULL,sample_count=0,state_since=NULL,notified_at=NULL,notifications=0,error_class=NULL,lease_token=NULL,lease_until=NULL WHERE monitor_id=$1`, m.ID); err != nil {
		return StoredMonitor{}, err
	}
	if err = monitorAudit(ctx, tx, "monitor.update", m.ID, requestID); err != nil {
		return StoredMonitor{}, err
	}
	return out, tx.Commit(ctx)
}

// DeleteMonitor removes a monitor inside v at the expected version, with
// its state. Its transitions stay as history until they age out.
func (s *Store) DeleteMonitor(ctx context.Context, id string, expected int64, v MonitorVisibility, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var version int64
	err = tx.QueryRow(ctx, `SELECT version FROM gateway_monitors WHERE id=$1 AND ($2::text[] IS NULL OR team_id = ANY($2::text[])) FOR UPDATE`, id, v.teams()).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	}
	if err != nil {
		return err
	}
	if version != expected {
		return ErrConflict
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_monitors WHERE id=$1`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_monitor_states WHERE monitor_id=$1`, id); err != nil {
		return err
	}
	if err = monitorAudit(ctx, tx, "monitor.delete", id, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MonitorState is a monitor's last judgement, schedule and mute.
type MonitorState struct {
	MonitorID string `json:"-"`
	// Team is the team the state was written for: a monitor ID that now
	// belongs to another team starts from nothing.
	Team string `json:"-"`
	// Organization is the organization the team was in when the state was
	// written; a reader of another organization gets an empty state.
	Organization string `json:"-"`
	State        string `json:"state"`
	// NoData: the last window held fewer results than min_count.
	NoData        bool       `json:"no_data"`
	Value         *float64   `json:"value,omitempty"`
	Count         int64      `json:"count"`
	StepAt        *time.Time `json:"step_at,omitempty"`
	StateSince    *time.Time `json:"state_since,omitempty"`
	EvaluatedAt   *time.Time `json:"evaluated_at,omitempty"`
	ErrorClass    string     `json:"error_class,omitempty"`
	ReadStore     string     `json:"read_store,omitempty"`
	DurationMS    *int       `json:"duration_ms,omitempty"`
	NotifiedAt    *time.Time `json:"notified_at,omitempty"`
	Notifications int        `json:"notifications"`
	NextDueAt     *time.Time `json:"next_due_at,omitempty"`
	MutedUntil    *time.Time `json:"muted_until,omitempty"`
	MutedBy       string     `json:"muted_by,omitempty"`
}

// MonitorStates reads the state of the given monitors; a monitor never
// judged has no entry.
func (s *Store) MonitorStates(ctx context.Context, ids []string) (map[string]MonitorState, error) {
	out := map[string]MonitorState{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT monitor_id,team_id,organization_id,state,no_data,value,sample_count,step_at,state_since,evaluated_at,COALESCE(error_class,''),COALESCE(read_store,''),duration_ms,notified_at,notifications,next_due_at,
 CASE WHEN muted_until>clock_timestamp() THEN muted_until END,CASE WHEN muted_until>clock_timestamp() THEN muted_by ELSE '' END
 FROM gateway_monitor_states WHERE monitor_id=ANY($1::text[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var st MonitorState
		if err := rows.Scan(&st.MonitorID, &st.Team, &st.Organization, &st.State, &st.NoData, &st.Value, &st.Count, &st.StepAt, &st.StateSince, &st.EvaluatedAt, &st.ErrorClass, &st.ReadStore, &st.DurationMS, &st.NotifiedAt, &st.Notifications, &st.NextDueAt, &st.MutedUntil, &st.MutedBy); err != nil {
			return nil, err
		}
		out[st.MonitorID] = st
	}
	return out, rows.Err()
}

// ErrMonitorNotDue: the monitor is not due, or another replica holds it.
var ErrMonitorNotDue = errors.New("monitor not due")

// ClaimMonitor takes the monitor's lease when it is due and no unexpired
// lease exists, on the database clock, so across replicas one process
// judges a monitor at a time. It returns the database time of the claim
// and the state the judgement starts from.
func (s *Store) ClaimMonitor(ctx context.Context, id, team, token string, lease time.Duration) (time.Time, MonitorState, error) {
	var st MonitorState
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_monitor_states(monitor_id,team_id) VALUES($1,$2) ON CONFLICT(monitor_id) DO NOTHING`, id, team); err != nil {
		return time.Time{}, st, err
	}
	var now time.Time
	err := s.pool.QueryRow(ctx, `UPDATE gateway_monitor_states SET lease_token=$2,lease_until=clock_timestamp()+make_interval(secs=>$3)
WHERE monitor_id=$1 AND (next_due_at IS NULL OR next_due_at<=clock_timestamp()) AND (lease_until IS NULL OR lease_until<=clock_timestamp())
RETURNING clock_timestamp(),team_id,organization_id,state,no_data,value,sample_count,step_at,state_since,notified_at,notifications,CASE WHEN muted_until>clock_timestamp() THEN muted_until END`, id, token, lease.Seconds()).
		Scan(&now, &st.Team, &st.Organization, &st.State, &st.NoData, &st.Value, &st.Count, &st.StepAt, &st.StateSince, &st.NotifiedAt, &st.Notifications, &st.MutedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, st, ErrMonitorNotDue
	}
	st.MonitorID = id
	return now, st, err
}

// MonitorTransition is one change of a monitor's state, or one
// notification of a state it stayed in.
type MonitorTransition struct {
	ID           string `json:"id"`
	MonitorID    string `json:"monitor_id"`
	TeamID       string `json:"team_id"`
	Organization string `json:"-"`
	// Kind is alert, warn, recovered, renotify or test.
	Kind       string          `json:"kind"`
	From       string          `json:"from"`
	To         string          `json:"to"`
	At         time.Time       `json:"at"`
	Value      *float64        `json:"value,omitempty"`
	Count      int64           `json:"count"`
	WindowFrom time.Time       `json:"window_from"`
	WindowTo   time.Time       `json:"window_to"`
	Detail     json.RawMessage `json:"detail,omitempty"`
	// Channels are the channels the transition was queued for; Muted says
	// the monitor was muted, so nothing was sent.
	Channels []string `json:"channels"`
	Muted    bool     `json:"muted"`
}

// MonitorStep is what a finished judgement records.
type MonitorStep struct {
	Team, Organization string
	State              string
	NoData             bool
	Value              *float64
	Count              int64
	StepAt             time.Time
	// StateSince is when the monitor entered State.
	StateSince            time.Time
	ErrorClass, ReadStore string
	Duration              time.Duration
	NextDue               time.Time
	// Transition, when set, is recorded; with Notify it is also queued
	// for Channels as Event, and counted as a notification.
	Transition *MonitorTransition
	Notify     bool
	Event      string
	Channels   []string
}

// FinishMonitor stores the judgement and the next due time while this
// replica still holds the lease, and, in the same transaction, the
// transition with its channel event and one delivery per channel: a
// transition is never recorded without its notification, nor sent twice.
func (s *Store) FinishMonitor(ctx context.Context, id, token string, step MonitorStep) (*MonitorTransition, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	notified := 0
	if step.Transition != nil && step.Notify {
		notified = 1
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_monitor_states SET team_id=$3,organization_id=$4,state=$5,no_data=$6,value=$7,sample_count=$8,step_at=$9,state_since=$10,error_class=NULLIF($11,''),read_store=NULLIF($12,''),duration_ms=$13,
 evaluated_at=clock_timestamp(),next_due_at=$14,notified_at=CASE WHEN $15=1 THEN clock_timestamp() ELSE notified_at END,notifications=CASE WHEN $5='ok' THEN 0 ELSE notifications+$15 END,lease_token=NULL,lease_until=NULL
WHERE monitor_id=$1 AND lease_token=$2 AND lease_until>clock_timestamp()`, id, token, step.Team, step.Organization, step.State, step.NoData, step.Value, step.Count, step.StepAt, step.StateSince, step.ErrorClass, step.ReadStore, step.Duration.Milliseconds(), step.NextDue, notified)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() != 1 {
		return nil, ErrConflict
	}
	var out *MonitorTransition
	if step.Transition != nil {
		t := *step.Transition
		t.MonitorID, t.TeamID, t.Organization = id, step.Team, step.Organization
		if !step.Notify {
			t.Channels = nil
		} else {
			t.Channels = step.Channels
		}
		if err = insertMonitorTransition(ctx, tx, &t, step.Event); err != nil {
			return nil, err
		}
		out = &t
	}
	return out, tx.Commit(ctx)
}

// insertMonitorTransition writes a transition and, when it names channels
// and an event, the channel event and one outbox delivery per channel.
func insertMonitorTransition(ctx context.Context, tx pgx.Tx, t *MonitorTransition, event string) error {
	detail := t.Detail
	if len(detail) == 0 {
		detail = json.RawMessage(`{}`)
	}
	channels := t.Channels
	if channels == nil {
		channels = []string{}
	}
	if err := tx.QueryRow(ctx, `INSERT INTO gateway_monitor_transitions(monitor_id,team_id,organization_id,kind,from_state,to_state,value,sample_count,window_from,window_to,detail,channels,muted)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING id,at`, t.MonitorID, t.TeamID, t.Organization, t.Kind, t.From, t.To, t.Value, t.Count, t.WindowFrom, t.WindowTo, detail, channels, t.Muted).Scan(&t.ID, &t.At); err != nil {
		return err
	}
	if len(channels) == 0 || event == "" {
		return nil
	}
	// The event names the transition; the dispatcher reads the numbers
	// from the transition itself, so the payload is typed and unbounded
	// by the event's small detail.
	raw, err := json.Marshal(map[string]string{"transition_id": t.ID, "monitor_id": t.MonitorID, "team": t.TeamID, "state": t.To, "kind": t.Kind})
	if err != nil {
		return err
	}
	var eventID string
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_alert_events(event,subject,detail,dedupe_key) VALUES($1,$2,$3,$4) RETURNING id`, event, t.MonitorID, raw, "monitor:"+t.ID).Scan(&eventID); err != nil {
		return err
	}
	for _, ch := range channels {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_alert_deliveries(channel_id,alert_id,event) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, ch, eventID, event); err != nil {
			return err
		}
	}
	return nil
}

// RecordMonitorTest writes a test transition (Test notification) and
// queues it for channels: the same path a real one takes.
func (s *Store) RecordMonitorTest(ctx context.Context, t MonitorTransition, event string) (MonitorTransition, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return t, err
	}
	defer tx.Rollback(ctx)
	t.Kind = "test"
	if err = insertMonitorTransition(ctx, tx, &t, event); err != nil {
		return t, err
	}
	return t, tx.Commit(ctx)
}

// CloseMonitor returns a monitor that is in warn or alert to ok outside a
// judgement (it was paused, edited, deleted, or its team lost the right
// or moved organization), ending any judgement in flight, and records the
// recovery; with an event and channels it also queues the recovery for
// them, so what was announced is closed. It reports the state the monitor
// was in and how many notifications it had sent; "" when it was not in
// warn or alert.
func (s *Store) CloseMonitor(ctx context.Context, id string, t MonitorTransition, event string, notify func(notifications int) []string) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var state string
	var notifications int
	var value *float64
	var count int64
	err = tx.QueryRow(ctx, `SELECT state,notifications,value,sample_count FROM gateway_monitor_states WHERE monitor_id=$1 FOR UPDATE`, id).Scan(&state, &notifications, &value, &count)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && state == "ok" {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_monitor_states SET state='ok',no_data=false,state_since=clock_timestamp(),notified_at=NULL,notifications=0,next_due_at=NULL,lease_token=NULL,lease_until=NULL WHERE monitor_id=$1`, id); err != nil {
		return "", err
	}
	t.MonitorID, t.Kind, t.From, t.To, t.Value, t.Count = id, "recovered", state, "ok", value, count
	t.Channels = nil
	if notify != nil {
		t.Channels = notify(notifications)
	}
	if err = insertMonitorTransition(ctx, tx, &t, event); err != nil {
		return "", err
	}
	return state, tx.Commit(ctx)
}

const monitorTransitionColumns = `id,monitor_id,team_id,organization_id,kind,from_state,to_state,at,value,sample_count,window_from,window_to,detail,channels,muted`

func scanMonitorTransition(row pgx.Row) (MonitorTransition, error) {
	var t MonitorTransition
	err := row.Scan(&t.ID, &t.MonitorID, &t.TeamID, &t.Organization, &t.Kind, &t.From, &t.To, &t.At, &t.Value, &t.Count, &t.WindowFrom, &t.WindowTo, &t.Detail, &t.Channels, &t.Muted)
	if t.Channels == nil {
		t.Channels = []string{}
	}
	return t, err
}

// MonitorTransitions lists a monitor's transitions inside v, newest first:
// those recorded in the team's current organization.
func (s *Store) MonitorTransitions(ctx context.Context, id string, v MonitorVisibility, limit int) ([]MonitorTransition, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT `+monitorTransitionColumns+` FROM gateway_monitor_transitions tr WHERE tr.monitor_id=$1 AND ($2::text[] IS NULL OR tr.team_id = ANY($2::text[])) AND `+inOrganizationOf("tr.organization_id", "tr.team_id")+` ORDER BY tr.at DESC,tr.id DESC LIMIT $3`, id, v.teams(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MonitorTransition{}
	for rows.Next() {
		t, err := scanMonitorTransition(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// MonitorTransitionByID reads one transition for the dispatcher (no
// reader: the delivery was queued for the monitor's own channels).
func (s *Store) MonitorTransitionByID(ctx context.Context, id string) (MonitorTransition, error) {
	t, err := scanMonitorTransition(s.pool.QueryRow(ctx, `SELECT `+monitorTransitionColumns+` FROM gateway_monitor_transitions WHERE id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrIdentityNotFound
	}
	return t, err
}

// MuteMonitor silences a monitor's notifications until the given time (nil
// ends the mute) and audits it. The caller has already checked that the
// monitor is inside the session's scope.
func (s *Store) MuteMonitor(ctx context.Context, id, team string, until *time.Time, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_monitor_states(monitor_id,team_id,muted_until,muted_by) VALUES($1,$2,$3,$4)
ON CONFLICT(monitor_id) DO UPDATE SET muted_until=EXCLUDED.muted_until,muted_by=EXCLUDED.muted_by`, id, team, until, auditActor(ctx)); err != nil {
		return err
	}
	action := "monitor.mute"
	if until == nil {
		action = "monitor.unmute"
	}
	if err = monitorAudit(ctx, tx, action, id, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PruneMonitors drops the state of monitors that exist in neither source
// (keep lists the YAML monitor IDs) and the transitions older than the
// given age. It returns the IDs whose state it dropped: their alerts are
// the caller's to close.
func (s *Store) PruneMonitors(ctx context.Context, keep []string, olderThan time.Duration) ([]string, error) {
	if keep == nil {
		keep = []string{}
	}
	rows, err := s.pool.Query(ctx, `DELETE FROM gateway_monitor_states st WHERE NOT (st.monitor_id=ANY($1::text[])) AND NOT EXISTS(SELECT 1 FROM gateway_monitors m WHERE m.id=st.monitor_id) AND (st.lease_until IS NULL OR st.lease_until<=clock_timestamp()) RETURNING st.monitor_id`, keep)
	if err != nil {
		return nil, err
	}
	removed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	_, err = s.pool.Exec(ctx, `DELETE FROM gateway_monitor_transitions WHERE at<clock_timestamp()-make_interval(secs=>$1)`, olderThan.Seconds())
	return removed, err
}

// MonitorCounts counts the stored monitors of each team inside v, for the
// per-team bound and the lists that show how many monitors an evaluator
// has.
func (s *Store) MonitorCounts(ctx context.Context, v MonitorVisibility) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT team_id,count(*) FROM gateway_monitors WHERE ($1::text[] IS NULL OR team_id = ANY($1::text[])) GROUP BY team_id`, v.teams())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var team string
		var n int
		if err := rows.Scan(&team, &n); err != nil {
			return nil, err
		}
		out[team] = n
	}
	return out, rows.Err()
}

// MonitorDelivery is how one channel's delivery of a transition went.
type MonitorDelivery struct {
	ChannelID      string     `json:"channel_id"`
	Status         string     `json:"status"`
	Attempts       int        `json:"attempts"`
	LastHTTPStatus *int       `json:"last_http_status,omitempty"`
	LastErrorClass string     `json:"last_error_class,omitempty"`
	DeliveredAt    *time.Time `json:"delivered_at,omitempty"`
}

// MonitorDeliveries reads the outbox deliveries of the given transitions,
// by transition ID. The caller has already limited the transitions to the
// reader's.
func (s *Store) MonitorDeliveries(ctx context.Context, transitions []string) (map[string][]MonitorDelivery, error) {
	out := map[string][]MonitorDelivery{}
	if len(transitions) == 0 {
		return out, nil
	}
	keys := make([]string, len(transitions))
	for i, id := range transitions {
		keys[i] = "monitor:" + id
	}
	rows, err := s.pool.Query(ctx, `SELECT substr(e.dedupe_key,9),d.channel_id,d.status,d.attempts,d.last_http_status,COALESCE(d.last_error_class,''),d.delivered_at
FROM gateway_alert_events e JOIN gateway_alert_deliveries d ON d.alert_id=e.id WHERE e.dedupe_key=ANY($1::text[]) ORDER BY d.channel_id`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var d MonitorDelivery
		if err := rows.Scan(&id, &d.ChannelID, &d.Status, &d.Attempts, &d.LastHTTPStatus, &d.LastErrorClass, &d.DeliveredAt); err != nil {
			return nil, err
		}
		out[id] = append(out[id], d)
	}
	return out, rows.Err()
}
