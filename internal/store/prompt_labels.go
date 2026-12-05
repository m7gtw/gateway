package store

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

// Prompt labels (prompt_labels): named pointers such as
// production and staging, each at one stored revision of a prompt, owned
// by the prompt's team. Deploy to moves a label; the move is audited and
// reported as prompt_label_deployed in the same transaction. A request
// rendered by label records the label it resolved (prompt_label).

// PromptLabel is one label of a prompt.
type PromptLabel struct {
	Label     string    `json:"label"`
	Revision  int       `json:"revision"`
	Version   int64     `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by,omitempty"`
}

// ErrPromptLabelConflict: the label moved since the caller read it.
var ErrPromptLabelConflict = errors.New("the prompt label moved since it was read")

// ErrPromptLabelCapacity: the prompt holds MaxPromptLabels labels.
var ErrPromptLabelCapacity = errors.New("the prompt holds the most labels it may")

// migratePromptLabels (v277) adds the labels table and the label a request
// resolved. The usage check is added NOT VALID: existing rows hold NULL,
// and the table is not scanned under the lock.
func migratePromptLabels(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=277)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_prompt_labels(
 prompt_id TEXT NOT NULL CHECK(char_length(prompt_id) BETWEEN 1 AND 64),
 label TEXT NOT NULL CHECK(label ~ '^[a-z][a-z0-9_-]{0,31}$'),
 team_id TEXT NOT NULL REFERENCES gateway_teams(id) ON DELETE CASCADE,
 revision INTEGER NOT NULL CHECK(revision BETWEEN 1 AND 100),
 version BIGINT NOT NULL DEFAULT 1 CHECK(version>0),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_by TEXT NOT NULL DEFAULT '' CHECK(char_length(updated_by)<=256),
 PRIMARY KEY(prompt_id,label));
CREATE INDEX gateway_prompt_labels_team_idx ON gateway_prompt_labels(team_id);
ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS prompt_label TEXT;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_prompt_label_check CHECK(prompt_label IS NULL OR char_length(prompt_label) BETWEEN 1 AND 32) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(277)`)
	return e
}

// PromptLabels lists the labels of the team's prompt.
func (s *Store) PromptLabels(ctx context.Context, id, team string) ([]PromptLabel, error) {
	rows, err := s.pool.Query(ctx, `SELECT label,revision,version,updated_at,updated_by FROM gateway_prompt_labels WHERE team_id=$1 AND prompt_id=$2 ORDER BY label`, team, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PromptLabel{}
	for rows.Next() {
		var l PromptLabel
		if err := rows.Scan(&l.Label, &l.Revision, &l.Version, &l.UpdatedAt, &l.UpdatedBy); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// PromptLabelDeploy is one Deploy to: the label moves to Revision, or to
// the revision FromLabel points at. Expected, when set, is the label's
// revision the caller saw (0: the label must not exist yet);
// ExpectedVersion, when set, the label's version (0: new), which also
// catches a move away and back. Base is the prompt's current YAML base and
// Profile what the caller's flags admit of a typed revision.
type PromptLabelDeploy struct {
	ID, Team, Label string
	Revision        int
	FromLabel       string
	Expected        *int
	ExpectedVersion *int64
	RequestID       string
	Base            PromptBase
	Profile         PromptProfileAccess
}

// DeployPromptLabel moves (or creates) a label of the team's prompt, in
// one transaction with its audit row and its prompt_label_deployed event.
// Moving a label is a publication: the same proof as PublishPrompt (the
// actor locked, the current delegation's publish right and license for a
// team member, the prompt enabled and on the current base, the profile
// rights of a typed revision). Deploying a label to the revision it
// already has changes nothing and reports nothing. It answers the label
// and the revision it pointed at before (0: new).
func (s *Store) DeployPromptLabel(ctx context.Context, d PromptLabelDeploy) (PromptLabel, int, error) {
	var empty PromptLabel
	if !config.ValidPromptLabel(d.Label) || (d.FromLabel != "" && !config.ValidPromptLabel(d.FromLabel)) || (d.FromLabel == "") == (d.Revision == 0) {
		return empty, 0, ErrPromptNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return empty, 0, err
	}
	defer tx.Rollback(ctx)
	proof, err := beginPromptMutation(ctx, tx, d.ID, d.Team, "prompts:publish", d.Base)
	if err != nil {
		return empty, 0, err
	}
	// The prompt row is locked: two moves of its labels are serialized.
	state, err := scanPromptState(tx.QueryRow(ctx, `SELECT `+promptStateColumns+` FROM gateway_prompt_states WHERE team=$1 AND id=$2 FOR UPDATE`, d.Team, d.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return empty, 0, ErrPromptNotFound
	} else if err != nil {
		return empty, 0, err
	}
	if state.Deleted || state.Disabled {
		return empty, 0, ErrPromptDisabled
	}
	if state.BaseFingerprint != d.Base.Fingerprint {
		return empty, 0, ErrPromptBaseChanged
	}
	revision := d.Revision
	if d.FromLabel != "" {
		if err = tx.QueryRow(ctx, `SELECT revision FROM gateway_prompt_labels WHERE team_id=$1 AND prompt_id=$2 AND label=$3`, d.Team, d.ID, d.FromLabel).Scan(&revision); errors.Is(err, pgx.ErrNoRows) {
			return empty, 0, ErrPromptNotFound
		} else if err != nil {
			return empty, 0, err
		}
	}
	v, err := promptVersion(ctx, tx, d.ID, d.Team, revision)
	if err != nil {
		return empty, 0, err
	}
	if v.Prompt.Team != d.Team {
		return empty, 0, ErrPromptNotFound
	}
	// A label renders what it points at: a disabled revision, one made on
	// another YAML base or a typed one the plan does not admit would only
	// answer not found.
	if v.Prompt.Disabled {
		return empty, 0, ErrPromptDisabled
	}
	if v.BaseFingerprint != d.Base.Fingerprint {
		return empty, 0, ErrPromptBaseChanged
	}
	access := d.Profile
	if proof.scoped {
		access.JSONSchema = proof.context.config.Features["prompt_json_schema"]
		if proof.context.config.Features["feature_plan_entitlements"] {
			policy := proof.context.config.EntitlementPolicy()
			access.Entitlements = &policy
		}
	}
	if err = promptMutationLicense(ctx, tx, proof, true); err != nil {
		return empty, 0, err
	}
	if err = checkPromptProfileAccess(ctx, tx, v.Prompt, access); err != nil {
		return empty, 0, err
	}
	var current PromptLabel
	err = tx.QueryRow(ctx, `SELECT label,revision,version,updated_at,updated_by FROM gateway_prompt_labels WHERE team_id=$1 AND prompt_id=$2 AND label=$3 FOR UPDATE`, d.Team, d.ID, d.Label).Scan(&current.Label, &current.Revision, &current.Version, &current.UpdatedAt, &current.UpdatedBy)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return empty, 0, err
	}
	previous := current.Revision
	if (d.Expected != nil && *d.Expected != previous) || (d.ExpectedVersion != nil && *d.ExpectedVersion != current.Version) {
		return empty, 0, ErrPromptLabelConflict
	}
	if previous == revision {
		// Already there: no move, no audit row, no event.
		return current, previous, tx.Commit(ctx)
	}
	if previous == 0 {
		var count int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_prompt_labels WHERE team_id=$1 AND prompt_id=$2`, d.Team, d.ID).Scan(&count); err != nil {
			return empty, 0, err
		}
		if count >= config.MaxPromptLabels {
			return empty, 0, ErrPromptLabelCapacity
		}
	}
	var out PromptLabel
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_prompt_labels(prompt_id,label,team_id,revision,updated_by) VALUES($1,$2,$3,$4,$5)
ON CONFLICT(team_id,prompt_id,label) DO UPDATE SET revision=EXCLUDED.revision,version=gateway_prompt_labels.version+1,updated_at=clock_timestamp(),updated_by=EXCLUDED.updated_by
RETURNING label,revision,version,updated_at,updated_by`, d.ID, d.Label, d.Team, revision, boundPromptText(auditActor(ctx))).Scan(&out.Label, &out.Revision, &out.Version, &out.UpdatedAt, &out.UpdatedBy); err != nil {
		return empty, 0, err
	}
	target := "prompt:" + d.ID + " label:" + d.Label + " revision:" + strconv.Itoa(revision) + " previous:" + strconv.Itoa(previous)
	if d.FromLabel != "" {
		target += " from:" + d.FromLabel
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES('prompt_label.deploy',$1,$2,$3)`, target, auditActor(ctx), d.RequestID); err != nil {
		return empty, 0, err
	}
	// The occurrence: the label's version and the moment of the move, so a
	// label removed and deployed again (its version restarting) is a new
	// event, while a retried statement of this one is not.
	dedupe := config.PromptLabelDeployedEvent + ":" + d.Team + ":" + d.ID + ":" + d.Label + ":" + strconv.FormatInt(out.Version, 10) + ":" + strconv.FormatInt(out.UpdatedAt.UnixNano(), 10)
	if err = recordPromptEventKeyed(ctx, tx, config.PromptLabelDeployedEvent, state, revision, previous, state.Name, d.RequestID, d.Label, dedupe); err != nil {
		return empty, 0, err
	}
	return out, previous, tx.Commit(ctx)
}

// RemovePromptLabel removes a label of the team's prompt, audited, with the
// same proof as a move; a label the prompt does not have is
// ErrPromptNotFound and writes nothing.
func (s *Store) RemovePromptLabel(ctx context.Context, id, team, label, requestID string, base PromptBase) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	proof, err := beginPromptMutation(ctx, tx, id, team, "prompts:publish", base)
	if err != nil {
		return err
	}
	if err = promptMutationLicense(ctx, tx, proof, true); err != nil {
		return err
	}
	var revision int
	if err = tx.QueryRow(ctx, `DELETE FROM gateway_prompt_labels WHERE team_id=$1 AND prompt_id=$2 AND label=$3 RETURNING revision`, team, id, label).Scan(&revision); errors.Is(err, pgx.ErrNoRows) {
		return ErrPromptNotFound
	} else if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES('prompt_label.remove',$1,$2,$3)`, "prompt:"+id+" label:"+label+" revision:"+strconv.Itoa(revision), auditActor(ctx), requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// promptHasLabels reports whether the team's prompt is live through labels.
func promptHasLabels(ctx context.Context, tx pgx.Tx, id, team string) (bool, error) {
	var has bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_prompt_labels WHERE team_id=$1 AND prompt_id=$2)`, team, id).Scan(&has)
	return has, err
}
