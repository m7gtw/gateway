package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// Routing versions (routing_versions). Every model save made with a
// routing version marker records the saved model as an immutable version of
// its alias, inside the same transaction as the save and the control
// version bump. The first recorded save of an alias also records the model
// it replaced as the baseline, so the edit before the first save can be
// rolled back too. A rollback is a new save of an earlier body: it gets its
// own version and audit row; nothing is rewritten.

var ErrRoutingVersionNotFound = errors.New("routing version not found")

// MaxRoutingVersions is how many versions an alias keeps; older ones are
// pruned on the next save.
const MaxRoutingVersions = 50

const (
	RoutingVersionBaseline     = "baseline"
	RoutingVersionSave         = "save"
	RoutingVersionRollback     = "rollback"
	RoutingVersionAutoRollback = "auto_rollback"
)

type RoutingVersion struct {
	Alias          string          `json:"alias"`
	Version        int64           `json:"version"`
	Source         string          `json:"source"`
	RolledBackFrom *int64          `json:"rolled_back_from,omitempty"`
	Actor          string          `json:"actor"`
	RequestID      string          `json:"request_id"`
	ControlVersion int64           `json:"control_version"`
	CreatedAt      time.Time       `json:"created_at"`
	Body           json.RawMessage `json:"model"`
}

// RoutingVersionWrite marks a model save to be versioned.
type RoutingVersionWrite struct {
	Source string
	// RolledBackFrom is the version a rollback restores.
	RolledBackFrom int64
	// Previous is the alias before the save, recorded as the baseline when
	// the alias has no version yet; nil for a new alias.
	Previous *config.Model
}

type routingVersionKey struct{}

// WithRoutingVersion asks UpsertModel to record the saved model as a
// routing version.
func WithRoutingVersion(ctx context.Context, w RoutingVersionWrite) context.Context {
	return context.WithValue(ctx, routingVersionKey{}, &w)
}

// RoutingVersionOf returns the marker set by WithRoutingVersion.
func RoutingVersionOf(ctx context.Context) *RoutingVersionWrite {
	w, _ := ctx.Value(routingVersionKey{}).(*RoutingVersionWrite)
	return w
}

func migrateRoutingVersions(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=187)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_routing_versions (
  alias TEXT NOT NULL,
  version BIGINT NOT NULL CHECK (version > 0),
  body JSONB NOT NULL,
  source TEXT NOT NULL CHECK (source IN ('baseline','save','rollback','auto_rollback')),
  rolled_back_from BIGINT,
  actor TEXT NOT NULL DEFAULT '',
  request_id TEXT NOT NULL DEFAULT '',
  control_version BIGINT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY (alias, version)
);
INSERT INTO gateway_schema_migrations(version) VALUES(187)`)
	return e
}

// recordRoutingVersion runs inside UpsertModel's transaction, after the
// control version moved to control.
func recordRoutingVersion(ctx context.Context, tx pgx.Tx, w *RoutingVersionWrite, model config.Model, body []byte, control int64, requestID string) error {
	var latest int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(max(version),0) FROM gateway_routing_versions WHERE alias=$1`, model.ID).Scan(&latest); err != nil {
		return err
	}
	if latest == 0 && w.Previous != nil && w.Previous.ID == model.ID {
		previous, err := json.Marshal(w.Previous)
		if err != nil {
			return err
		}
		latest++
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_routing_versions (alias,version,body,source,actor,request_id,control_version) VALUES ($1,$2,$3,'baseline','','',$4)`, model.ID, latest, previous, control-1); err != nil {
			return err
		}
	}
	source := w.Source
	if source != RoutingVersionRollback && source != RoutingVersionAutoRollback {
		source = RoutingVersionSave
	}
	var from *int64
	if source == RoutingVersionRollback && w.RolledBackFrom > 0 {
		from = &w.RolledBackFrom
	}
	latest++
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_routing_versions (alias,version,body,source,rolled_back_from,actor,request_id,control_version) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, model.ID, latest, body, source, from, auditActor(ctx), requestID, control); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM gateway_routing_versions WHERE alias=$1 AND version <= $2`, model.ID, latest-MaxRoutingVersions)
	return err
}

// routingAuditAction names the control audit row of a versioned save.
func routingAuditAction(ctx context.Context) string {
	if w := RoutingVersionOf(ctx); w != nil {
		switch w.Source {
		case RoutingVersionRollback:
			return "model.rollback"
		case RoutingVersionAutoRollback:
			return "model.auto_rollback"
		}
	}
	return "model.upsert"
}

// ListRoutingVersions returns an alias's versions, newest first.
func (s *Store) ListRoutingVersions(ctx context.Context, alias string) ([]RoutingVersion, error) {
	rows, err := s.pool.Query(ctx, `SELECT alias,version,source,rolled_back_from,actor,request_id,control_version,created_at,body FROM gateway_routing_versions WHERE alias=$1 ORDER BY version DESC LIMIT $2`, alias, MaxRoutingVersions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RoutingVersion{}
	for rows.Next() {
		var v RoutingVersion
		if err := rows.Scan(&v.Alias, &v.Version, &v.Source, &v.RolledBackFrom, &v.Actor, &v.RequestID, &v.ControlVersion, &v.CreatedAt, &v.Body); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// RoutingVersionBody returns one version's model.
func (s *Store) RoutingVersionBody(ctx context.Context, alias string, version int64) (config.Model, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT body FROM gateway_routing_versions WHERE alias=$1 AND version=$2`, alias, version).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return config.Model{}, ErrRoutingVersionNotFound
	}
	if err != nil {
		return config.Model{}, err
	}
	var m config.Model
	if err := json.Unmarshal(raw, &m); err != nil {
		return config.Model{}, err
	}
	return m, nil
}
