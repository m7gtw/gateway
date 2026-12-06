package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Extension plugins (features.extensions). A plugin has versions; each
// version is a signed manifest plus a WebAssembly module, stored as bytes.
// A version is approved only with a signature by a boot-trusted key, and only
// an approved version can be activated. owner_team is NULL for a plugin the
// global administrator installed and the submitting team for a team
// submission, which then runs only for that team. Bindings are the teams'
// choice of a plugin with their egress (a subset of the signed manifest's)
// and their encrypted secrets. Nothing here executes code.

var (
	ErrExtensionNotFound  = errors.New("extension not found")
	ErrExtensionVersion   = errors.New("extension version state does not allow this change")
	ErrExtensionOwner     = errors.New("extension belongs to another owner")
	ErrExtensionTeam      = errors.New("unknown or deleted team")
	ErrExtensionDuplicate = errors.New("extension version already exists")
)

// ExtensionVersion is one stored version, without its module bytes.
type ExtensionVersion struct {
	ExtensionID     string          `json:"extension_id"`
	Version         string          `json:"version"`
	Manifest        json.RawMessage `json:"manifest"`
	ModuleSHA256    string          `json:"module_sha256"`
	ModuleBytes     int             `json:"module_bytes"`
	SignatureKeyID  string          `json:"signature_key_id,omitempty"`
	Signature       string          `json:"-"`
	Status          string          `json:"status"`
	Source          string          `json:"source"`
	SubmittedBy     string          `json:"submitted_by"`
	SubmittedTeam   string          `json:"submitted_team,omitempty"`
	SubmissionNotes string          `json:"submission_notes,omitempty"`
	ReviewedBy      string          `json:"reviewed_by,omitempty"`
	ReviewNotes     string          `json:"review_notes,omitempty"`
	ReviewedAt      *time.Time      `json:"reviewed_at,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
}

// ExtensionBinding is one team's use of a plugin.
type ExtensionBinding struct {
	ExtensionID string    `json:"extension_id"`
	TeamID      string    `json:"team_id"`
	Enabled     bool      `json:"enabled"`
	Egress      []string  `json:"egress"`
	Secrets     []string  `json:"secrets"`
	UpdatedBy   string    `json:"updated_by"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Extension is a plugin with its versions and bindings.
type Extension struct {
	ID              string             `json:"id"`
	Kind            string             `json:"kind"`
	OwnerTeam       string             `json:"owner_team,omitempty"`
	ActiveVersion   string             `json:"active_version,omitempty"`
	PreviousVersion string             `json:"previous_version,omitempty"`
	Revision        int64              `json:"revision"`
	CreatedAt       time.Time          `json:"created_at"`
	UpdatedAt       time.Time          `json:"updated_at"`
	Versions        []ExtensionVersion `json:"versions"`
	Bindings        []ExtensionBinding `json:"bindings"`
}

// v156: plugins, versions, team bindings and per-team encrypted secrets.
func migrateExtensions(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=156)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_extensions(
 id TEXT PRIMARY KEY CHECK(id ~ '^[a-z][a-z0-9-]{1,63}$'),
 kind TEXT NOT NULL CHECK(kind IN('guardrail')),
 owner_team TEXT CHECK(owner_team IS NULL OR char_length(owner_team) BETWEEN 1 AND 128),
 active_version TEXT,
 previous_version TEXT,
 revision BIGINT NOT NULL DEFAULT 1,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE TABLE gateway_extension_versions(
 extension_id TEXT NOT NULL REFERENCES gateway_extensions(id) ON DELETE CASCADE,
 version TEXT NOT NULL CHECK(version ~ '^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$'),
 manifest JSONB NOT NULL,
 module BYTEA NOT NULL,
 module_sha256 TEXT NOT NULL CHECK(module_sha256 ~ '^[0-9a-f]{64}$'),
 module_bytes INTEGER NOT NULL CHECK(module_bytes>0),
 signature_key_id TEXT NOT NULL DEFAULT '',
 signature TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL CHECK(status IN('pending_review','approved','rejected')),
 source TEXT NOT NULL CHECK(source IN('admin','submission')),
 submitted_by TEXT NOT NULL,
 submitted_team TEXT CHECK(submitted_team IS NULL OR char_length(submitted_team) BETWEEN 1 AND 128),
 submission_notes TEXT NOT NULL DEFAULT '' CHECK(char_length(submission_notes)<=500),
 reviewed_by TEXT NOT NULL DEFAULT '',
 review_notes TEXT NOT NULL DEFAULT '' CHECK(char_length(review_notes)<=500),
 reviewed_at TIMESTAMPTZ,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 PRIMARY KEY(extension_id, version),
 CHECK(status<>'approved' OR (signature_key_id<>'' AND signature<>'')),
 CHECK((source='submission')=(submitted_team IS NOT NULL)));
CREATE TABLE gateway_extension_bindings(
 extension_id TEXT NOT NULL REFERENCES gateway_extensions(id) ON DELETE CASCADE,
 team_id TEXT NOT NULL CHECK(char_length(team_id) BETWEEN 1 AND 128),
 enabled BOOLEAN NOT NULL DEFAULT true,
 egress TEXT[] NOT NULL DEFAULT '{}' CHECK(cardinality(egress)<=16),
 updated_by TEXT NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 PRIMARY KEY(extension_id, team_id));
CREATE TABLE gateway_extension_secrets(
 extension_id TEXT NOT NULL,
 team_id TEXT NOT NULL,
 name TEXT NOT NULL CHECK(name ~ '^[A-Z][A-Z0-9_]{0,63}$'),
 ciphertext BYTEA NOT NULL,
 updated_by TEXT NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 PRIMARY KEY(extension_id, team_id, name),
 FOREIGN KEY(extension_id, team_id) REFERENCES gateway_extension_bindings(extension_id, team_id) ON DELETE CASCADE);
INSERT INTO gateway_schema_migrations(version) VALUES(156)`)
	return e
}

func extensionAudit(ctx context.Context, tx pgx.Tx, action, target, actor, requestID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ($1,$2,$3,$4)`, "extension."+action, target, actor, requestID)
	return err
}

// ExtensionVersionInput is a new version. An admin upload arrives signed and
// approved; a submission arrives unsigned and pending_review.
type ExtensionVersionInput struct {
	ExtensionID, Version, Kind string
	Manifest                   json.RawMessage
	Module                     []byte
	ModuleSHA256               string
	SignatureKeyID, Signature  string
	// SubmittedTeam is empty for an admin upload.
	SubmittedTeam, SubmittedBy, Notes string
}

// CreateExtensionVersion stores a version, creating the plugin on first use.
// A submission may only add versions to a plugin its team owns, and an admin
// upload never takes over a team's plugin.
func (s *Store) CreateExtensionVersion(ctx context.Context, in ExtensionVersionInput, requestID string) (ExtensionVersion, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ExtensionVersion{}, err
	}
	defer tx.Rollback(ctx)
	var owner *string
	if in.SubmittedTeam != "" {
		owner = &in.SubmittedTeam
		var active bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL)`, in.SubmittedTeam).Scan(&active); err != nil {
			return ExtensionVersion{}, err
		}
		if !active {
			return ExtensionVersion{}, ErrExtensionTeam
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_extensions(id,kind,owner_team) VALUES($1,$2,$3) ON CONFLICT (id) DO NOTHING`, in.ExtensionID, in.Kind, owner); err != nil {
		return ExtensionVersion{}, err
	}
	var kind string
	var current *string
	if err = tx.QueryRow(ctx, `SELECT kind, owner_team FROM gateway_extensions WHERE id=$1 FOR UPDATE`, in.ExtensionID).Scan(&kind, &current); err != nil {
		return ExtensionVersion{}, err
	}
	switch {
	case kind != in.Kind:
		return ExtensionVersion{}, ErrExtensionOwner
	case in.SubmittedTeam != "" && (current == nil || *current != in.SubmittedTeam):
		return ExtensionVersion{}, ErrExtensionOwner
	case in.SubmittedTeam == "" && current != nil:
		return ExtensionVersion{}, ErrExtensionOwner
	}
	status, source := "approved", "admin"
	if in.SubmittedTeam != "" {
		status, source = "pending_review", "submission"
	}
	var reviewedBy string
	var reviewedAt *time.Time
	if status == "approved" {
		now := time.Now()
		reviewedBy, reviewedAt = in.SubmittedBy, &now
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_extension_versions(extension_id,version,manifest,module,module_sha256,module_bytes,signature_key_id,signature,status,source,submitted_by,submitted_team,submission_notes,reviewed_by,reviewed_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`, in.ExtensionID, in.Version, in.Manifest, in.Module, in.ModuleSHA256, len(in.Module), in.SignatureKeyID, in.Signature, status, source, in.SubmittedBy, owner, in.Notes, reviewedBy, reviewedAt)
	if uniqueViolation(err) {
		return ExtensionVersion{}, ErrExtensionDuplicate
	}
	if err != nil {
		return ExtensionVersion{}, err
	}
	if err = extensionAudit(ctx, tx, map[bool]string{true: "submit", false: "upload"}[source == "submission"], in.ExtensionID+"@"+in.Version, in.SubmittedBy, requestID); err != nil {
		return ExtensionVersion{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return ExtensionVersion{}, err
	}
	return s.ExtensionVersionMeta(ctx, in.ExtensionID, in.Version)
}

const versionColumns = `extension_id,version,manifest,module_sha256,module_bytes,signature_key_id,signature,status,source,submitted_by,COALESCE(submitted_team,''),submission_notes,reviewed_by,review_notes,reviewed_at,created_at`

func scanVersion(row pgx.Row) (ExtensionVersion, error) {
	var v ExtensionVersion
	err := row.Scan(&v.ExtensionID, &v.Version, &v.Manifest, &v.ModuleSHA256, &v.ModuleBytes, &v.SignatureKeyID, &v.Signature, &v.Status, &v.Source, &v.SubmittedBy, &v.SubmittedTeam, &v.SubmissionNotes, &v.ReviewedBy, &v.ReviewNotes, &v.ReviewedAt, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrExtensionNotFound
	}
	return v, err
}

// ExtensionVersionMeta reads one version without its module.
func (s *Store) ExtensionVersionMeta(ctx context.Context, id, version string) (ExtensionVersion, error) {
	return scanVersion(s.pool.QueryRow(ctx, `SELECT `+versionColumns+` FROM gateway_extension_versions WHERE extension_id=$1 AND version=$2`, id, version))
}

// ExtensionModule reads a version's module bytes.
func (s *Store) ExtensionModule(ctx context.Context, id, version string) ([]byte, error) {
	var module []byte
	err := s.pool.QueryRow(ctx, `SELECT module FROM gateway_extension_versions WHERE extension_id=$1 AND version=$2`, id, version).Scan(&module)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrExtensionNotFound
	}
	return module, err
}

// ReviewExtensionVersion approves (with the reviewer's trusted signature) or
// rejects a pending submission. The signature covers the stored manifest and
// module digest; the caller verified it before this call.
func (s *Store) ReviewExtensionVersion(ctx context.Context, id, version string, approve bool, keyID, signature, actor, notes, requestID string) (ExtensionVersion, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ExtensionVersion{}, err
	}
	defer tx.Rollback(ctx)
	status := "rejected"
	if approve {
		status = "approved"
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_extension_versions SET status=$3, signature_key_id=CASE WHEN $3='approved' THEN $4 ELSE signature_key_id END, signature=CASE WHEN $3='approved' THEN $5 ELSE signature END, reviewed_by=$6, review_notes=$7, reviewed_at=now()
WHERE extension_id=$1 AND version=$2 AND status='pending_review'`, id, version, status, keyID, signature, actor, notes)
	if err != nil {
		return ExtensionVersion{}, err
	}
	if tag.RowsAffected() != 1 {
		if _, err := s.ExtensionVersionMeta(ctx, id, version); err != nil {
			return ExtensionVersion{}, err
		}
		return ExtensionVersion{}, ErrExtensionVersion
	}
	action := "reject"
	if approve {
		action = "approve"
	}
	if err = extensionAudit(ctx, tx, action, id+"@"+version, actor, requestID); err != nil {
		return ExtensionVersion{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return ExtensionVersion{}, err
	}
	return s.ExtensionVersionMeta(ctx, id, version)
}

// ActivateExtensionVersion points the plugin at an approved version (an
// upgrade, or a rollback to an older one); an empty version deactivates it.
// The previous active version is kept for a one-step rollback.
func (s *Store) ActivateExtensionVersion(ctx context.Context, id, version, actor, requestID string) (Extension, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Extension{}, err
	}
	defer tx.Rollback(ctx)
	var active *string
	if err = tx.QueryRow(ctx, `SELECT active_version FROM gateway_extensions WHERE id=$1 FOR UPDATE`, id).Scan(&active); errors.Is(err, pgx.ErrNoRows) {
		return Extension{}, ErrExtensionNotFound
	} else if err != nil {
		return Extension{}, err
	}
	var target *string
	if version != "" {
		var status string
		if err = tx.QueryRow(ctx, `SELECT status FROM gateway_extension_versions WHERE extension_id=$1 AND version=$2`, id, version).Scan(&status); errors.Is(err, pgx.ErrNoRows) {
			return Extension{}, ErrExtensionNotFound
		} else if err != nil {
			return Extension{}, err
		}
		if status != "approved" {
			return Extension{}, ErrExtensionVersion
		}
		target = &version
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_extensions SET previous_version=CASE WHEN active_version IS DISTINCT FROM $2 THEN active_version ELSE previous_version END, active_version=$2, revision=revision+1, updated_at=now() WHERE id=$1`, id, target); err != nil {
		return Extension{}, err
	}
	action := "activate"
	if version == "" {
		action, version = "deactivate", "-"
	}
	if err = extensionAudit(ctx, tx, action, id+"@"+version, actor, requestID); err != nil {
		return Extension{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return Extension{}, err
	}
	items, err := s.ListExtensions(ctx, nil, id)
	if err != nil || len(items) == 0 {
		return Extension{}, errors.Join(err, ErrExtensionNotFound)
	}
	return items[0], nil
}

// ListExtensions returns plugins with versions and bindings. teams nil means
// every plugin; otherwise only global plugins and those owned by the teams,
// with only those teams' bindings. only, when set, selects one plugin.
func (s *Store) ListExtensions(ctx context.Context, teams []string, only string) ([]Extension, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,kind,COALESCE(owner_team,''),COALESCE(active_version,''),COALESCE(previous_version,''),revision,created_at,updated_at FROM gateway_extensions
WHERE ($1::text[] IS NULL OR owner_team IS NULL OR owner_team=ANY($1)) AND ($2='' OR id=$2) ORDER BY id`, teams, only)
	if err != nil {
		return nil, err
	}
	items := []Extension{}
	index := map[string]int{}
	for rows.Next() {
		var e Extension
		if err = rows.Scan(&e.ID, &e.Kind, &e.OwnerTeam, &e.ActiveVersion, &e.PreviousVersion, &e.Revision, &e.CreatedAt, &e.UpdatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		e.Versions, e.Bindings = []ExtensionVersion{}, []ExtensionBinding{}
		index[e.ID] = len(items)
		items = append(items, e)
	}
	rows.Close()
	if err = rows.Err(); err != nil || len(items) == 0 {
		return items, err
	}
	ids := make([]string, 0, len(items))
	for _, e := range items {
		ids = append(ids, e.ID)
	}
	vrows, err := s.pool.Query(ctx, `SELECT `+versionColumns+` FROM gateway_extension_versions WHERE extension_id=ANY($1) ORDER BY extension_id, created_at DESC, version DESC`, ids)
	if err != nil {
		return nil, err
	}
	for vrows.Next() {
		v, err := scanVersion(vrows)
		if err != nil {
			vrows.Close()
			return nil, err
		}
		items[index[v.ExtensionID]].Versions = append(items[index[v.ExtensionID]].Versions, v)
	}
	vrows.Close()
	if err = vrows.Err(); err != nil {
		return nil, err
	}
	brows, err := s.pool.Query(ctx, `SELECT b.extension_id,b.team_id,b.enabled,b.egress,COALESCE(array_agg(x.name ORDER BY x.name) FILTER (WHERE x.name IS NOT NULL),'{}'),b.updated_by,b.updated_at
FROM gateway_extension_bindings b LEFT JOIN gateway_extension_secrets x ON x.extension_id=b.extension_id AND x.team_id=b.team_id
WHERE b.extension_id=ANY($1) AND ($2::text[] IS NULL OR b.team_id=ANY($2)) GROUP BY b.extension_id,b.team_id ORDER BY b.extension_id,b.team_id`, ids, teams)
	if err != nil {
		return nil, err
	}
	defer brows.Close()
	for brows.Next() {
		var b ExtensionBinding
		if err = brows.Scan(&b.ExtensionID, &b.TeamID, &b.Enabled, &b.Egress, &b.Secrets, &b.UpdatedBy, &b.UpdatedAt); err != nil {
			return nil, err
		}
		items[index[b.ExtensionID]].Bindings = append(items[index[b.ExtensionID]].Bindings, b)
	}
	return items, brows.Err()
}

// ExtensionTarget is what one execution needs, read live in one query: the
// active version and the calling team's binding.
type ExtensionTarget struct {
	ID, Kind, OwnerTeam, ActiveVersion, ModuleSHA256 string
	Manifest                                         json.RawMessage
	Signature, SignatureKeyID                        string
	Bound, Enabled                                   bool
	Egress, Secrets                                  []string
}

// ExtensionTargetFor reads the active version of id and team's binding.
func (s *Store) ExtensionTargetFor(ctx context.Context, id, team string) (ExtensionTarget, error) {
	var t ExtensionTarget
	var enabled *bool
	err := s.pool.QueryRow(ctx, `SELECT e.id,e.kind,COALESCE(e.owner_team,''),COALESCE(e.active_version,''),COALESCE(v.module_sha256,''),COALESCE(v.manifest,'null'::jsonb),COALESCE(v.signature,''),COALESCE(v.signature_key_id,''),
 b.enabled, COALESCE(b.egress,'{}'), COALESCE((SELECT array_agg(name ORDER BY name) FROM gateway_extension_secrets x WHERE x.extension_id=e.id AND x.team_id=$2),'{}')
FROM gateway_extensions e
LEFT JOIN gateway_extension_versions v ON v.extension_id=e.id AND v.version=e.active_version AND v.status='approved'
LEFT JOIN gateway_extension_bindings b ON b.extension_id=e.id AND b.team_id=$2
WHERE e.id=$1`, id, team).Scan(&t.ID, &t.Kind, &t.OwnerTeam, &t.ActiveVersion, &t.ModuleSHA256, &t.Manifest, &t.Signature, &t.SignatureKeyID, &enabled, &t.Egress, &t.Secrets)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrExtensionNotFound
	}
	if enabled != nil {
		t.Bound, t.Enabled = true, *enabled
	}
	return t, err
}

// UpsertExtensionBinding records a team's choice of a plugin and its egress.
// The caller checks the egress against the signed manifest.
func (s *Store) UpsertExtensionBinding(ctx context.Context, id, team string, enabled bool, egress []string, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var active bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL)`, team).Scan(&active); err != nil {
		return err
	}
	if !active {
		return ErrExtensionTeam
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_extension_bindings(extension_id,team_id,enabled,egress,updated_by) VALUES($1,$2,$3,$4,$5)
ON CONFLICT (extension_id,team_id) DO UPDATE SET enabled=EXCLUDED.enabled, egress=EXCLUDED.egress, updated_by=EXCLUDED.updated_by, updated_at=now()`, id, team, enabled, egress, actor); err != nil {
		return err
	}
	if err = extensionAudit(ctx, tx, "bind", id+":"+team, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeleteExtensionBinding removes a team's binding and its secrets.
func (s *Store) DeleteExtensionBinding(ctx context.Context, id, team, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_extension_bindings WHERE extension_id=$1 AND team_id=$2`, id, team)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrExtensionNotFound
	}
	if err = extensionAudit(ctx, tx, "unbind", id+":"+team, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SetExtensionSecret stores a team's encrypted secret; the binding must exist.
func (s *Store) SetExtensionSecret(ctx context.Context, id, team, name string, ciphertext []byte, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `INSERT INTO gateway_extension_secrets(extension_id,team_id,name,ciphertext,updated_by) VALUES($1,$2,$3,$4,$5)
ON CONFLICT (extension_id,team_id,name) DO UPDATE SET ciphertext=EXCLUDED.ciphertext, updated_by=EXCLUDED.updated_by, updated_at=now()`, id, team, name, ciphertext, actor)
	if err != nil {
		var fk interface{ SQLState() string }
		if errors.As(err, &fk) && fk.SQLState() == "23503" {
			return ErrExtensionNotFound
		}
		return err
	}
	if err = extensionAudit(ctx, tx, "secret_set", id+":"+team+":"+name, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeleteExtensionSecret removes one secret.
func (s *Store) DeleteExtensionSecret(ctx context.Context, id, team, name, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_extension_secrets WHERE extension_id=$1 AND team_id=$2 AND name=$3`, id, team, name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrExtensionNotFound
	}
	if err = extensionAudit(ctx, tx, "secret_delete", id+":"+team+":"+name, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ExtensionSecretCiphertext reads one team's secret; nil when absent.
func (s *Store) ExtensionSecretCiphertext(ctx context.Context, id, team, name string) ([]byte, error) {
	var ct []byte
	err := s.pool.QueryRow(ctx, `SELECT ciphertext FROM gateway_extension_secrets WHERE extension_id=$1 AND team_id=$2 AND name=$3`, id, team, name).Scan(&ct)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return ct, err
}

// ExtensionExecution is the audit row of one execution: who, what, how long
// and how it ended; never input, output or secrets.
type ExtensionExecution struct {
	ID           string          `json:"id"`
	Runtime      string          `json:"runtime"`
	Hook         string          `json:"hook"`
	ExtensionID  string          `json:"extension_id,omitempty"`
	Version      string          `json:"version,omitempty"`
	ModuleSHA256 string          `json:"module_sha256,omitempty"`
	TeamID       string          `json:"team_id"`
	KeyID        string          `json:"key_id,omitempty"`
	Outcome      string          `json:"outcome"`
	Verdict      string          `json:"verdict,omitempty"`
	DurationMS   int             `json:"duration_ms"`
	HTTPCalls    int             `json:"http_calls"`
	HTTPDenied   int             `json:"http_denied"`
	OutputBytes  int             `json:"output_bytes"`
	Steps        json.RawMessage `json:"steps,omitempty"`
	RequestID    string          `json:"request_id,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
}

// v157: one row per execution, plugin or code mode program.
func migrateExtensionExecutions(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=157)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_extension_executions(
 id TEXT PRIMARY KEY CHECK(id ~ '^xe_[0-9a-f]{32}$'),
 runtime TEXT NOT NULL CHECK(runtime IN('wasm','javascript')),
 hook TEXT NOT NULL CHECK(hook IN('guardrail_input','guardrail_output','code_mode')),
 extension_id TEXT NOT NULL DEFAULT '',
 version TEXT NOT NULL DEFAULT '',
 module_sha256 TEXT NOT NULL DEFAULT '',
 team_id TEXT NOT NULL DEFAULT '' CHECK(char_length(team_id)<=128),
 key_id TEXT NOT NULL DEFAULT '' CHECK(char_length(key_id)<=128),
 outcome TEXT NOT NULL CHECK(outcome ~ '^[a-z][a-z0-9_]{0,47}$'),
 verdict TEXT NOT NULL DEFAULT '' CHECK(verdict ~ '^[a-z_]{0,16}$'),
 duration_ms INTEGER NOT NULL CHECK(duration_ms>=0),
 http_calls INTEGER NOT NULL DEFAULT 0,
 http_denied INTEGER NOT NULL DEFAULT 0,
 output_bytes INTEGER NOT NULL DEFAULT 0,
 steps JSONB,
 request_id TEXT NOT NULL DEFAULT '' CHECK(char_length(request_id)<=200),
 created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE INDEX gateway_extension_executions_time ON gateway_extension_executions(created_at DESC, id DESC);
CREATE INDEX gateway_extension_executions_team ON gateway_extension_executions(team_id, created_at DESC);
INSERT INTO gateway_schema_migrations(version) VALUES(157)`)
	return e
}

// v158: MCP code mode records each tool call of a program in the
// MCP execution trail with surface code_mode and the run ID as session.
func migrateCodeModeSurface(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=158)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_mcp_executions DROP CONSTRAINT IF EXISTS gateway_mcp_executions_surface_check;
ALTER TABLE gateway_mcp_executions ADD CONSTRAINT gateway_mcp_executions_surface_check CHECK(surface IN('rest','mcp','code_mode'));
INSERT INTO gateway_schema_migrations(version) VALUES(158)`)
	return e
}

// RecordExtensionExecution writes one audit row.
//
// The write is idempotent on the execution's ID: a retry of a write that did
// commit (its answer timed out) records nothing more. A non-zero CreatedAt
// (a retried record) keeps the time of the execution rather than of the
// retry.
func (s *Store) RecordExtensionExecution(ctx context.Context, x ExtensionExecution) error {
	var steps, created any
	if len(x.Steps) > 0 {
		steps = x.Steps
	}
	if !x.CreatedAt.IsZero() {
		created = x.CreatedAt
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_extension_executions(id,runtime,hook,extension_id,version,module_sha256,team_id,key_id,outcome,verdict,duration_ms,http_calls,http_denied,output_bytes,steps,request_id,created_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,COALESCE($17::timestamptz,now())) ON CONFLICT (id) DO NOTHING`, x.ID, x.Runtime, x.Hook, x.ExtensionID, x.Version, x.ModuleSHA256, x.TeamID, x.KeyID, x.Outcome, x.Verdict, x.DurationMS, x.HTTPCalls, x.HTTPDenied, x.OutputBytes, steps, x.RequestID, created)
	return err
}

// PruneExtensionExecutions deletes up to batch records older than the
// retention and returns how many it removed.
func (s *Store) PruneExtensionExecutions(ctx context.Context, days, batch int) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_extension_executions WHERE id IN (SELECT id FROM gateway_extension_executions WHERE created_at < now() - make_interval(days => $1) ORDER BY created_at LIMIT $2)`, days, batch)
	return tag.RowsAffected(), err
}

// ListExtensionExecutions returns recent rows, newest first; teams nil means
// every team.
func (s *Store) ListExtensionExecutions(ctx context.Context, teams []string, hook string, limit int) ([]ExtensionExecution, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,runtime,hook,extension_id,version,module_sha256,team_id,key_id,outcome,verdict,duration_ms,http_calls,http_denied,output_bytes,steps,request_id,created_at
FROM gateway_extension_executions WHERE ($1::text[] IS NULL OR team_id=ANY($1)) AND ($2='' OR hook=$2) ORDER BY created_at DESC, id DESC LIMIT $3`, teams, hook, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExtensionExecution{}
	for rows.Next() {
		var x ExtensionExecution
		var steps []byte
		if err = rows.Scan(&x.ID, &x.Runtime, &x.Hook, &x.ExtensionID, &x.Version, &x.ModuleSHA256, &x.TeamID, &x.KeyID, &x.Outcome, &x.Verdict, &x.DurationMS, &x.HTTPCalls, &x.HTTPDenied, &x.OutputBytes, &steps, &x.RequestID, &x.CreatedAt); err != nil {
			return nil, err
		}
		x.Steps = steps
		out = append(out, x)
	}
	return out, rows.Err()
}
