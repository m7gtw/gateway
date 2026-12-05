package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// Skill submissions: a team member proposes a skill, the built-in
// content scan result is stored with the exact content hash it covered, and
// a global admin who is not the submitter approves (appending and publishing
// that revision in the registry transaction) or rejects it. A failed scan
// can only be rejected.

const (
	MaxSkillSubmissions        = 10000
	MaxOpenSubmissionsPerActor = 20
	// skillSubmissionLockSpace is the first key of the per-submitter
	// advisory lock; the second is hashtext(actor).
	skillSubmissionLockSpace int32 = 714662146
)

var (
	ErrSkillSubmissionNotFound = errors.New("skill submission not found")
	ErrSkillSubmissionState    = errors.New("skill submission is not pending")
	ErrSkillSelfReview         = errors.New("a submitter cannot review their own submission")
	ErrSkillScanFailed         = errors.New("skill content scan failed")
)

// v131: submissions with their scan verdict and review outcome.
func migrateSkillSubmissions(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_skill_submissions(
 id TEXT PRIMARY KEY CHECK(id ~ '^sub_[a-f0-9]{24}$'),
 skill_id TEXT NOT NULL CHECK(char_length(skill_id) BETWEEN 1 AND 64),
 team TEXT NOT NULL REFERENCES gateway_teams(id),
 submitted_by TEXT NOT NULL CHECK(char_length(submitted_by) BETWEEN 1 AND 256),
 status TEXT NOT NULL CHECK(status IN('pending','scan_failed','approved','rejected')),
 version BIGINT NOT NULL CHECK(version>0),
 name TEXT NOT NULL,
 body TEXT NOT NULL CHECK(octet_length(body)<=524288 AND jsonb_typeof(body::jsonb)='object'),
 content_hash TEXT NOT NULL CHECK(content_hash ~ '^[a-f0-9]{64}$'),
 files_sha256 TEXT NOT NULL CHECK(files_sha256 ~ '^[a-f0-9]{64}$'),
 scan_passed BOOLEAN NOT NULL,
 scanner TEXT NOT NULL CHECK(char_length(scanner) BETWEEN 1 AND 64),
 scan_findings JSONB NOT NULL CHECK(jsonb_typeof(scan_findings)='array' AND jsonb_array_length(scan_findings)<=100),
 scan_truncated BOOLEAN NOT NULL,
 scanned_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 reviewed_by TEXT,
 reviewed_at TIMESTAMPTZ,
 reason TEXT CHECK(reason IS NULL OR char_length(reason) BETWEEN 1 AND 500),
 published_revision INTEGER,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 request_id TEXT NOT NULL,
 CHECK((status IN('pending','scan_failed'))=(reviewed_by IS NULL)),
 CHECK(status<>'pending' OR scan_passed),
 CHECK(status<>'approved' OR (scan_passed AND published_revision IS NOT NULL)));
CREATE INDEX gateway_skill_submissions_status_idx ON gateway_skill_submissions(status,created_at DESC);
CREATE INDEX gateway_skill_submissions_actor_idx ON gateway_skill_submissions(submitted_by,created_at DESC);
INSERT INTO gateway_schema_migrations(version) VALUES(131)`)
	return err
}

type SkillSubmission struct {
	ID                string                  `json:"id"`
	SkillID           string                  `json:"skill_id"`
	Team              string                  `json:"team"`
	Name              string                  `json:"name"`
	SubmittedBy       string                  `json:"submitted_by"`
	Status            string                  `json:"status"`
	Version           int64                   `json:"version"`
	ContentHash       string                  `json:"content_hash"`
	FilesSHA256       string                  `json:"files_sha256"`
	Scan              config.SkillScanResult  `json:"scan"`
	ScannedAt         *time.Time              `json:"scanned_at,omitempty"`
	ReviewedBy        string                  `json:"reviewed_by,omitempty"`
	ReviewedAt        *time.Time              `json:"reviewed_at,omitempty"`
	Reason            string                  `json:"reason,omitempty"`
	PublishedRevision *int                    `json:"published_revision"`
	CreatedAt         *time.Time              `json:"created_at,omitempty"`
	Skill             *config.SkillDefinition `json:"skill,omitempty"`
	Own               bool                    `json:"own"`
	SkillState        *SkillState             `json:"registry_entry,omitempty"`
}

type SkillSubmissionPage struct {
	Items     []SkillSubmission `json:"items"`
	Total     int               `json:"total"`
	Limit     int               `json:"limit"`
	Offset    int               `json:"offset"`
	Truncated bool              `json:"truncated"`
	Reviewer  bool              `json:"reviewer"`
}

func newSubmissionID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "sub_" + hex.EncodeToString(b[:]), nil
}

// submissionActor returns the live role of the caller and, for scoped roles,
// its active team memberships. Bootstrap administrators act as admin.
func submissionActor(ctx context.Context, tx pgx.Tx, lock string) (string, string, map[string]bool, error) {
	actor := auditActor(ctx)
	switch actor {
	case "bootstrap_admin":
		return actor, "admin", nil, nil
	case "bootstrap_viewer":
		return actor, "viewer", nil, nil
	case "":
		return "", "", nil, ErrTeamForbidden
	}
	var role string
	if err := tx.QueryRow(ctx, `SELECT role FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL`+lock, actor).Scan(&role); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = ErrTeamForbidden
		}
		return "", "", nil, err
	}
	teams := map[string]bool{}
	if role == "user" || role == "team_admin" || role == "team_viewer" {
		rows, err := tx.Query(ctx, `SELECT m.team_id FROM gateway_effective_user_teams m JOIN gateway_teams t ON t.id=m.team_id AND t.deleted_at IS NULL WHERE m.user_id=$1`, actor)
		if err != nil {
			return "", "", nil, err
		}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return "", "", nil, err
			}
			teams[id] = true
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return "", "", nil, err
		}
	}
	return actor, role, teams, nil
}

func auditSubmission(ctx context.Context, tx pgx.Tx, id, action, request string, version int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,$5)`, action, "skill_submission:"+id, auditActor(ctx), request, version)
	return err
}

// CreateSkillSubmission stores a proposal with its scan. A scoped member may
// only submit for, and propose grants to, its own active teams; the skill ID
// may be new or an existing skill of the same owner team.
func (s *Store) CreateSkillSubmission(ctx context.Context, bases []config.SkillDefinition, p config.SkillDefinition, scan config.SkillScanResult, request string) (SkillSubmission, error) {
	out := SkillSubmission{}
	if err := config.ValidateSkill(p); err != nil || p.Published {
		return out, ErrConflict
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	actor, role, teams, err := submissionActor(ctx, tx, " FOR SHARE")
	if err != nil {
		return out, err
	}
	if role != "admin" && role != "user" && role != "team_admin" {
		return out, ErrTeamForbidden
	}
	if role != "admin" {
		if !teams[p.Team] {
			return out, ErrTeamForbidden
		}
		for _, id := range p.AllowedTeams {
			if !teams[id] {
				return out, ErrTeamForbidden
			}
		}
	}
	// Registry lock before team rows, the order every registry writer uses.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, skillRegistryLock); err != nil {
		return out, err
	}
	if err = lockSkillReferences(ctx, tx, p); err != nil {
		return out, err
	}
	records, err := skillCatalog(ctx, tx, bases, nil)
	if err != nil {
		return out, err
	}
	// An existing skill keeps its owner: a submission cannot move it.
	if r, ok := records[p.ID]; ok && r.State.Team != p.Team {
		return out, ErrConflict
	}
	// Serialize one submitter's creates so the open-submission cap holds
	// under concurrent requests (shared locks above do not exclude each other).
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2))`, skillSubmissionLockSpace, actor); err != nil {
		return out, err
	}
	var total, open int
	if err = tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE submitted_by=$1 AND status IN('pending','scan_failed')) FROM gateway_skill_submissions`, actor).Scan(&total, &open); err != nil {
		return out, err
	}
	if total >= MaxSkillSubmissions || open >= MaxOpenSubmissionsPerActor {
		return out, ErrSkillCapacity
	}
	id, err := newSubmissionID()
	if err != nil {
		return out, err
	}
	hash, err := config.SkillFingerprint(p)
	if err != nil {
		return out, err
	}
	raw, _ := json.Marshal(p)
	findings, _ := json.Marshal(scan.Findings)
	status := "pending"
	if !scan.Passed {
		status = "scan_failed"
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_skill_submissions(id,skill_id,team,submitted_by,status,version,name,body,content_hash,files_sha256,scan_passed,scanner,scan_findings,scan_truncated,request_id) VALUES($1,$2,$3,$4,$5,1,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		id, p.ID, p.Team, actor, status, p.Name, string(raw), hash, config.SkillFilesHash(p.Files), scan.Passed, scan.Scanner, string(findings), scan.Truncated, request); err != nil {
		return out, err
	}
	if err = auditSubmission(ctx, tx, id, "skill_submission.create", request, 1); err != nil {
		return out, err
	}
	out, err = readSubmission(ctx, tx, id, true)
	if err != nil {
		return out, err
	}
	out.Own = true
	return out, tx.Commit(ctx)
}

const submissionColumns = `id,skill_id,team,submitted_by,status,version,name,content_hash,files_sha256,scan_passed,scanner,scan_findings,scan_truncated,scanned_at,COALESCE(reviewed_by,''),reviewed_at,COALESCE(reason,''),published_revision,created_at`

func scanSubmission(row pgx.Row, v *SkillSubmission) error {
	var findings []byte
	if err := row.Scan(&v.ID, &v.SkillID, &v.Team, &v.SubmittedBy, &v.Status, &v.Version, &v.Name, &v.ContentHash, &v.FilesSHA256, &v.Scan.Passed, &v.Scan.Scanner, &findings, &v.Scan.Truncated, &v.ScannedAt, &v.ReviewedBy, &v.ReviewedAt, &v.Reason, &v.PublishedRevision, &v.CreatedAt); err != nil {
		return err
	}
	v.Scan.Findings = []config.SkillScanFinding{}
	return json.Unmarshal(findings, &v.Scan.Findings)
}

// readSubmission loads one row; with content it decodes and re-verifies the
// stored definition against its recorded hashes.
func readSubmission(ctx context.Context, tx pgx.Tx, id string, content bool) (SkillSubmission, error) {
	v := SkillSubmission{}
	query := `SELECT ` + submissionColumns + `,body FROM gateway_skill_submissions WHERE id=$1`
	var body string
	row := tx.QueryRow(ctx, query, id)
	var findings []byte
	err := row.Scan(&v.ID, &v.SkillID, &v.Team, &v.SubmittedBy, &v.Status, &v.Version, &v.Name, &v.ContentHash, &v.FilesSHA256, &v.Scan.Passed, &v.Scan.Scanner, &findings, &v.Scan.Truncated, &v.ScannedAt, &v.ReviewedBy, &v.ReviewedAt, &v.Reason, &v.PublishedRevision, &v.CreatedAt, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrSkillSubmissionNotFound
	}
	if err != nil {
		return v, err
	}
	v.Scan.Findings = []config.SkillScanFinding{}
	if err = json.Unmarshal(findings, &v.Scan.Findings); err != nil {
		return v, err
	}
	if content {
		def, err := config.DecodeSkillJSON([]byte(body))
		if err != nil {
			return v, ErrSkillIntegrity
		}
		hash, err := config.SkillFingerprint(def)
		if err != nil || hash != v.ContentHash || def.ID != v.SkillID || def.Team != v.Team || config.SkillFilesHash(def.Files) != v.FilesSHA256 {
			return v, ErrSkillIntegrity
		}
		v.Skill = &def
	}
	return v, nil
}

// visibleSubmission applies the read rule: global admins and viewers see
// every submission; a member sees only its own.
func visibleSubmission(v SkillSubmission, actor, role string) bool {
	return role == "admin" || role == "viewer" || v.SubmittedBy == actor
}

func (s *Store) SkillSubmissions(ctx context.Context, status string, limit, offset int) (SkillSubmissionPage, error) {
	out := SkillSubmissionPage{Items: []SkillSubmission{}, Limit: limit, Offset: offset}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	actor, role, _, err := submissionActor(ctx, tx, " FOR SHARE")
	if err != nil {
		return out, err
	}
	if role != "admin" && role != "viewer" && role != "user" && role != "team_admin" && role != "team_viewer" {
		return out, ErrTeamForbidden
	}
	reviewer := role == "admin" || role == "viewer"
	out.Reviewer = role == "admin"
	filter := `($1::text='' OR status=$1) AND ($2::boolean OR submitted_by=$3)`
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_skill_submissions WHERE `+filter, status, reviewer, actor).Scan(&out.Total); err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `SELECT `+submissionColumns+` FROM gateway_skill_submissions WHERE `+filter+` ORDER BY created_at DESC, id LIMIT $4 OFFSET $5`, status, reviewer, actor, limit, offset)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var v SkillSubmission
		if err = scanSubmission(rows, &v); err != nil {
			rows.Close()
			return out, err
		}
		v.Own = v.SubmittedBy == actor
		out.Items = append(out.Items, v)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	out.Truncated = offset+len(out.Items) < out.Total
	return out, tx.Commit(ctx)
}

func (s *Store) SkillSubmission(ctx context.Context, id string) (SkillSubmission, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return SkillSubmission{}, err
	}
	defer tx.Rollback(ctx)
	actor, role, _, err := submissionActor(ctx, tx, " FOR SHARE")
	if err != nil {
		return SkillSubmission{}, err
	}
	head, err := readSubmission(ctx, tx, id, false)
	if err != nil {
		return head, err
	}
	// Existence is not revealed to a member who cannot see the row.
	if !visibleSubmission(head, actor, role) {
		return SkillSubmission{}, ErrSkillSubmissionNotFound
	}
	v, err := readSubmission(ctx, tx, id, true)
	if err != nil {
		return SkillSubmission{}, err
	}
	v.Own = v.SubmittedBy == actor
	return v, tx.Commit(ctx)
}

// ApproveSkillSubmission appends the submitted definition as a new registry
// revision and publishes it, in the registry's write transaction. gate sees
// the exact definition and re-runs the publication checks (scan, signature);
// its error aborts everything. Only a pending submission at the expected
// version, reviewed by another admin than its submitter, is approved.
func (s *Store) ApproveSkillSubmission(ctx context.Context, bases []config.SkillDefinition, id string, version int64, request string, gate func(config.SkillDefinition) error) (SkillSubmission, error) {
	tx, _, err := s.skillTx(ctx, true, nil, nil)
	if err != nil {
		return SkillSubmission{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT 1 FROM gateway_skill_submissions WHERE id=$1 FOR UPDATE`, id); err != nil {
		return SkillSubmission{}, err
	}
	v, err := readSubmission(ctx, tx, id, true)
	if err != nil {
		return v, err
	}
	if v.Version != version {
		return v, ErrConflict
	}
	if v.Status != "pending" || !v.Scan.Passed {
		return v, ErrSkillSubmissionState
	}
	if v.SubmittedBy == auditActor(ctx) {
		return v, ErrSkillSelfReview
	}
	p := *v.Skill
	if gate != nil {
		if err = gate(p); err != nil {
			return v, err
		}
	}
	_, meta, err := skillBases(bases)
	if err != nil {
		return v, err
	}
	fingerprint := meta[p.ID].Fingerprint
	records, err := skillCatalog(ctx, tx, bases, nil)
	if err != nil {
		return v, err
	}
	r, exists := records[p.ID]
	if exists && r.State.Team != p.Team {
		return v, ErrConflict
	}
	// A disabled or removed skill stays so: approval never undoes a
	// revocation (DELETE disable and revert both leave disabled tombstones).
	if exists && (r.State.Disabled || r.State.Deleted) {
		return v, ErrSkillUnavailable
	}
	if !exists && len(records) >= config.MaxSkillEntries {
		return v, ErrSkillCapacity
	}
	if err = lockSkillReferences(ctx, tx, p); err != nil {
		return v, err
	}
	state := r.State
	if !exists || r.YAML != nil {
		state = SkillState{ID: p.ID, Team: p.Team}
	}
	if state.BaseFingerprint != fingerprint {
		state.PublishedRevision = nil
	}
	state, err = appendSkillRevision(ctx, tx, p, state, fingerprint, "console", request)
	if err != nil {
		return v, err
	}
	if err = auditSkill(ctx, tx, state, "skill.set", request); err != nil {
		return v, err
	}
	state.Version++
	revision := state.CurrentRevision
	if _, err = tx.Exec(ctx, `UPDATE gateway_skill_states SET published_revision=$2,version=$3,updated_at=clock_timestamp() WHERE id=$1`, p.ID, revision, state.Version); err != nil {
		return v, err
	}
	state.PublishedRevision = &revision
	if err = auditSkill(ctx, tx, state, "skill.publish", request); err != nil {
		return v, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_skill_submissions SET status='approved',version=version+1,reviewed_by=$2,reviewed_at=clock_timestamp(),published_revision=$3 WHERE id=$1`, id, auditActor(ctx), revision); err != nil {
		return v, err
	}
	if err = auditSubmission(ctx, tx, id, "skill_submission.approve", request, v.Version+1); err != nil {
		return v, err
	}
	out, err := readSubmission(ctx, tx, id, false)
	if err != nil {
		return out, err
	}
	out.SkillState = &state
	return out, tx.Commit(ctx)
}

// RejectSkillSubmission closes a pending or scan-failed submission with a
// reason; the registry is not touched.
func (s *Store) RejectSkillSubmission(ctx context.Context, id string, version int64, reason, request string) (SkillSubmission, error) {
	tx, _, err := s.skillTx(ctx, true, nil, nil)
	if err != nil {
		return SkillSubmission{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT 1 FROM gateway_skill_submissions WHERE id=$1 FOR UPDATE`, id); err != nil {
		return SkillSubmission{}, err
	}
	v, err := readSubmission(ctx, tx, id, false)
	if err != nil {
		return v, err
	}
	if v.Version != version {
		return v, ErrConflict
	}
	if v.Status != "pending" && v.Status != "scan_failed" {
		return v, ErrSkillSubmissionState
	}
	if v.SubmittedBy == auditActor(ctx) {
		return v, ErrSkillSelfReview
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_skill_submissions SET status='rejected',version=version+1,reviewed_by=$2,reviewed_at=clock_timestamp(),reason=$3 WHERE id=$1`, id, auditActor(ctx), reason); err != nil {
		return v, err
	}
	if err = auditSubmission(ctx, tx, id, "skill_submission.reject", request, v.Version+1); err != nil {
		return v, err
	}
	out, err := readSubmission(ctx, tx, id, false)
	if err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}
