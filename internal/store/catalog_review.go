package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// Catalog review (catalog_review): imported catalog data is a draft
// until an administrator approves it. Approved rows go to an append-only
// archive; a trigger refuses UPDATE and DELETE on it, so a price is never
// edited in place and a superseded price keeps its effective window.

var (
	ErrCatalogDraftNotFound = errors.New("catalog draft not found")
	ErrCatalogDraftClosed   = errors.New("catalog draft is closed")
	ErrCatalogEntryDecided  = errors.New("catalog draft entry already decided")
	ErrCatalogEntryNotFound = errors.New("catalog draft entry not found")
	ErrCatalogEntryStale    = errors.New("catalog draft entry is stale")
	ErrCatalogEffectiveDate = errors.New("catalog effective date is invalid")
)

// CatalogDraftLimit bounds the entries of one draft.
const CatalogDraftLimit = 5000

func migrateCatalogReview(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=183)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_catalog_drafts(
 id TEXT PRIMARY KEY CHECK(length(id) BETWEEN 4 AND 64),
 source TEXT NOT NULL CHECK(length(source) BETWEEN 1 AND 160),
 source_url TEXT NOT NULL CHECK(length(source_url)<=2048),
 fetched_at TIMESTAMPTZ,
 status TEXT NOT NULL CHECK(status IN('open','closed','superseded')),
 entries INTEGER NOT NULL CHECK(entries BETWEEN 0 AND 5000),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 created_by TEXT NOT NULL,
 request_id TEXT NOT NULL,
 closed_at TIMESTAMPTZ);
CREATE INDEX gateway_catalog_drafts_recent ON gateway_catalog_drafts(created_at DESC,id DESC);
CREATE TABLE gateway_catalog_draft_entries(
 draft_id TEXT NOT NULL REFERENCES gateway_catalog_drafts(id),
 entry INTEGER NOT NULL CHECK(entry BETWEEN 1 AND 5000),
 kind TEXT NOT NULL CHECK(kind IN('price','model')),
 change TEXT NOT NULL CHECK(change IN('new','changed','removed')),
 provider_id TEXT NOT NULL CHECK(length(provider_id) BETWEEN 1 AND 128),
 model_id TEXT NOT NULL CHECK(length(model_id) BETWEEN 1 AND 512),
 input_per_million TEXT,
 output_per_million TEXT,
 previous_input TEXT,
 previous_output TEXT,
 previous_id BIGINT NOT NULL DEFAULT 0,
 decision TEXT NOT NULL DEFAULT 'pending' CHECK(decision IN('pending','approved','rejected','superseded')),
 decided_at TIMESTAMPTZ,
 decided_by TEXT,
 decision_request_id TEXT,
 archive_id BIGINT,
 PRIMARY KEY(draft_id,entry));
CREATE TABLE gateway_catalog_archive(
 id BIGSERIAL PRIMARY KEY,
 kind TEXT NOT NULL CHECK(kind IN('price','price_retired','model','model_retired')),
 family TEXT GENERATED ALWAYS AS (CASE WHEN kind IN('model','model_retired') THEN 'model' ELSE 'price' END) STORED,
 provider_id TEXT NOT NULL,
 model_id TEXT NOT NULL,
 input_per_million TEXT,
 output_per_million TEXT,
 effective_from TIMESTAMPTZ NOT NULL,
 source TEXT NOT NULL,
 source_url TEXT NOT NULL,
 draft_id TEXT NOT NULL REFERENCES gateway_catalog_drafts(id),
 entry INTEGER NOT NULL,
 approved_by TEXT NOT NULL,
 approved_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 request_id TEXT NOT NULL,
 CHECK((kind='price')=(input_per_million IS NOT NULL AND output_per_million IS NOT NULL)));
CREATE INDEX gateway_catalog_archive_key ON gateway_catalog_archive(family,provider_id,model_id,effective_from DESC,id DESC);
CREATE FUNCTION gateway_catalog_archive_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 RAISE EXCEPTION 'gateway_catalog_archive is append-only';
END $$;
CREATE TRIGGER gateway_catalog_archive_append_only BEFORE UPDATE OR DELETE ON gateway_catalog_archive FOR EACH ROW EXECUTE FUNCTION gateway_catalog_archive_append_only();
INSERT INTO gateway_schema_migrations(version) VALUES(183)`)
	return e
}

// catalogArchiveColumns reads one archive row as a config.CatalogApproval.
const catalogArchiveColumns = `id,kind,provider_id,model_id,COALESCE(input_per_million,''),COALESCE(output_per_million,''),effective_from,source,source_url,draft_id`

func scanCatalogApproval(row pgx.Row) (config.CatalogApproval, error) {
	var a config.CatalogApproval
	err := row.Scan(&a.ID, &a.Kind, &a.ProviderID, &a.ModelID, &a.InputPerMillion, &a.OutputPerMillion, &a.EffectiveFrom, &a.Source, &a.SourceURL, &a.DraftID)
	a.EffectiveFrom = a.EffectiveFrom.UTC()
	return a, err
}

// catalogArchiveSnapshot is what the control snapshot carries: the row in
// effect for every key and family, and every scheduled row.
func catalogArchiveSnapshot(ctx context.Context, tx pgx.Tx) ([]config.CatalogApproval, error) {
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('gateway_catalog_archive') IS NOT NULL`).Scan(&present); err != nil || !present {
		return nil, err
	}
	// One database instant read after the transaction's snapshot exists:
	// every visible row committed before it, so an immediate approval
	// (stamped with clock_timestamp() before its commit) is never after it.
	// now() would be the transaction's start, before the snapshot.
	var dbNow time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT `+catalogArchiveColumns+` FROM gateway_catalog_archive a
WHERE a.effective_from>$1 OR NOT EXISTS(SELECT 1 FROM gateway_catalog_archive b WHERE b.family=a.family AND b.provider_id=a.provider_id AND b.model_id=a.model_id AND b.effective_from<=$1 AND (b.effective_from>a.effective_from OR b.effective_from=a.effective_from AND b.id>a.id))
ORDER BY provider_id,model_id,effective_from,id LIMIT 200000`, dbNow)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []config.CatalogApproval{}
	for rows.Next() {
		a, err := scanCatalogApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].InEffect = !out[i].EffectiveFrom.After(dbNow)
	}
	return out, nil
}

// CatalogDraft is one imported, reviewed draft.
type CatalogDraft struct {
	ID        string              `json:"id"`
	Source    string              `json:"source"`
	SourceURL string              `json:"source_url"`
	FetchedAt *time.Time          `json:"fetched_at,omitempty"`
	Status    string              `json:"status"`
	Entries   int                 `json:"entries"`
	Pending   int                 `json:"pending"`
	CreatedAt time.Time           `json:"created_at"`
	CreatedBy string              `json:"created_by"`
	ClosedAt  *time.Time          `json:"closed_at,omitempty"`
	Items     []CatalogDraftEntry `json:"items,omitempty"`
}

// CatalogDraftEntry is one change of a draft against the archive. A price
// entry carries text rates in USD per million tokens; a model entry makes
// an exact model servable through a wildcard alias. Previous* is the latest
// archive row of the same key the diff was computed against.
type CatalogDraftEntry struct {
	Entry            int        `json:"entry"`
	Kind             string     `json:"kind"`
	Change           string     `json:"change"`
	ProviderID       string     `json:"provider_id"`
	ModelID          string     `json:"model_id"`
	InputPerMillion  string     `json:"input_per_million,omitempty"`
	OutputPerMillion string     `json:"output_per_million,omitempty"`
	PreviousInput    string     `json:"previous_input_per_million,omitempty"`
	PreviousOutput   string     `json:"previous_output_per_million,omitempty"`
	PreviousID       int64      `json:"previous_archive_id,omitempty"`
	Decision         string     `json:"decision"`
	DecidedAt        *time.Time `json:"decided_at,omitempty"`
	DecidedBy        string     `json:"decided_by,omitempty"`
	ArchiveID        int64      `json:"archive_id,omitempty"`
}

// LatestCatalogApprovals is the latest archive row of every key and family,
// scheduled or in effect: the base a new draft is compared against.
func (s *Store) LatestCatalogApprovals(ctx context.Context) ([]config.CatalogApproval, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON(family,provider_id,model_id) `+catalogArchiveColumns+` FROM gateway_catalog_archive ORDER BY family,provider_id,model_id,effective_from DESC,id DESC LIMIT 200000`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []config.CatalogApproval{}
	for rows.Next() {
		a, err := scanCatalogApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CreateCatalogDraft stores a draft and its entries. An open draft of the
// same source is superseded: its pending entries can no longer be
// approved, so an older diff never applies over a newer import.
func (s *Store) CreateCatalogDraft(ctx context.Context, draft CatalogDraft, entries []CatalogDraftEntry, requestID string) (CatalogDraft, error) {
	if len(entries) > CatalogDraftLimit {
		return CatalogDraft{}, fmt.Errorf("catalog draft has %d entries, more than %d", len(entries), CatalogDraftLimit)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CatalogDraft{}, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return CatalogDraft{}, err
	}
	rows, err := tx.Query(ctx, `UPDATE gateway_catalog_drafts SET status='superseded',closed_at=clock_timestamp() WHERE source=$1 AND status='open' RETURNING id`, draft.Source)
	if err != nil {
		return CatalogDraft{}, err
	}
	superseded := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return CatalogDraft{}, err
		}
		superseded = append(superseded, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return CatalogDraft{}, err
	}
	if len(superseded) > 0 {
		if _, err = tx.Exec(ctx, `UPDATE gateway_catalog_draft_entries SET decision='superseded',decided_at=clock_timestamp(),decided_by=$2,decision_request_id=$3 WHERE draft_id=ANY($1) AND decision='pending'`, superseded, auditActor(ctx), requestID); err != nil {
			return CatalogDraft{}, err
		}
	}
	status := "open"
	if len(entries) == 0 {
		status = "closed"
	}
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_catalog_drafts(id,source,source_url,fetched_at,status,entries,created_by,request_id,closed_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,CASE WHEN $5='closed' THEN clock_timestamp() END) RETURNING created_at,closed_at`,
		draft.ID, draft.Source, draft.SourceURL, draft.FetchedAt, status, len(entries), auditActor(ctx), requestID).Scan(&draft.CreatedAt, &draft.ClosedAt); err != nil {
		return CatalogDraft{}, err
	}
	batch := &pgx.Batch{}
	for i := range entries {
		e := &entries[i]
		e.Entry, e.Decision = i+1, "pending"
		batch.Queue(`INSERT INTO gateway_catalog_draft_entries(draft_id,entry,kind,change,provider_id,model_id,input_per_million,output_per_million,previous_input,previous_output,previous_id) VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8,''),NULLIF($9,''),NULLIF($10,''),$11)`,
			draft.ID, e.Entry, e.Kind, e.Change, e.ProviderID, e.ModelID, e.InputPerMillion, e.OutputPerMillion, e.PreviousInput, e.PreviousOutput, e.PreviousID)
	}
	if batch.Len() > 0 {
		results := tx.SendBatch(ctx, batch)
		for range entries {
			if _, err = results.Exec(); err != nil {
				results.Close()
				return CatalogDraft{}, err
			}
		}
		if err = results.Close(); err != nil {
			return CatalogDraft{}, err
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('catalog_draft.create',$1,$2,$3,$4)`, draft.ID, auditActor(ctx), requestID, version); err != nil {
		return CatalogDraft{}, err
	}
	for _, id := range superseded {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('catalog_draft.supersede',$1,$2,$3,$4)`, id, auditActor(ctx), requestID, version); err != nil {
			return CatalogDraft{}, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return CatalogDraft{}, err
	}
	draft.Status, draft.Entries, draft.Pending, draft.CreatedBy, draft.Items = status, len(entries), len(entries), auditActor(ctx), entries
	return draft, nil
}

const catalogDraftColumns = `d.id,d.source,d.source_url,d.fetched_at,d.status,d.entries,(SELECT count(*) FROM gateway_catalog_draft_entries e WHERE e.draft_id=d.id AND e.decision='pending'),d.created_at,d.created_by,d.closed_at`

func scanCatalogDraft(row pgx.Row) (CatalogDraft, error) {
	var d CatalogDraft
	err := row.Scan(&d.ID, &d.Source, &d.SourceURL, &d.FetchedAt, &d.Status, &d.Entries, &d.Pending, &d.CreatedAt, &d.CreatedBy, &d.ClosedAt)
	return d, err
}

// ListCatalogDrafts pages drafts newest first; before is a draft ID.
func (s *Store) ListCatalogDrafts(ctx context.Context, before string, limit int) ([]CatalogDraft, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+catalogDraftColumns+` FROM gateway_catalog_drafts d WHERE $1='' OR (d.created_at,d.id)<(SELECT created_at,id FROM gateway_catalog_drafts WHERE id=$1) ORDER BY d.created_at DESC,d.id DESC LIMIT $2`, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CatalogDraft{}
	for rows.Next() {
		d, err := scanCatalogDraft(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// GetCatalogDraft reads a draft with all its entries.
func (s *Store) GetCatalogDraft(ctx context.Context, id string) (CatalogDraft, error) {
	d, err := scanCatalogDraft(s.pool.QueryRow(ctx, `SELECT `+catalogDraftColumns+` FROM gateway_catalog_drafts d WHERE d.id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrCatalogDraftNotFound
	} else if err != nil {
		return d, err
	}
	rows, err := s.pool.Query(ctx, `SELECT entry,kind,change,provider_id,model_id,COALESCE(input_per_million,''),COALESCE(output_per_million,''),COALESCE(previous_input,''),COALESCE(previous_output,''),previous_id,decision,decided_at,COALESCE(decided_by,''),COALESCE(archive_id,0) FROM gateway_catalog_draft_entries WHERE draft_id=$1 ORDER BY entry`, id)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	d.Items = []CatalogDraftEntry{}
	for rows.Next() {
		var e CatalogDraftEntry
		if err := rows.Scan(&e.Entry, &e.Kind, &e.Change, &e.ProviderID, &e.ModelID, &e.InputPerMillion, &e.OutputPerMillion, &e.PreviousInput, &e.PreviousOutput, &e.PreviousID, &e.Decision, &e.DecidedAt, &e.DecidedBy, &e.ArchiveID); err != nil {
			return d, err
		}
		d.Items = append(d.Items, e)
	}
	return d, rows.Err()
}

// CatalogDecision approves or rejects entries of one draft. EffectiveFrom
// is when approved rows take effect; zero means the database clock now.
type CatalogDecision struct {
	Approve       []int
	Reject        []int
	EffectiveFrom time.Time
}

// CatalogEntryError names the entry a decision failed on.
type CatalogEntryError struct {
	Entry int
	Err   error
}

func (e *CatalogEntryError) Error() string { return fmt.Sprintf("entry %d: %v", e.Entry, e.Err) }
func (e *CatalogEntryError) Unwrap() error { return e.Err }

// DecideCatalogDraft applies one decision atomically: every named entry
// must be pending; an approved entry must still be compared against the
// latest archive row of its key (else it is stale and nothing applies);
// approved rows are appended to the archive and the control version moves
// so every replica reloads. Each decision is audited.
func (s *Store) DecideCatalogDraft(ctx context.Context, id string, decision CatalogDecision, requestID string) (CatalogDraft, int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CatalogDraft{}, 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return CatalogDraft{}, 0, err
	}
	var status, source, sourceURL string
	if err = tx.QueryRow(ctx, `SELECT status,source,source_url FROM gateway_catalog_drafts WHERE id=$1 FOR UPDATE`, id).Scan(&status, &source, &sourceURL); errors.Is(err, pgx.ErrNoRows) {
		return CatalogDraft{}, 0, ErrCatalogDraftNotFound
	} else if err != nil {
		return CatalogDraft{}, 0, err
	}
	if status != "open" {
		return CatalogDraft{}, 0, ErrCatalogDraftClosed
	}
	var dbNow time.Time
	if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
		return CatalogDraft{}, 0, err
	}
	effective := decision.EffectiveFrom
	if effective.IsZero() {
		effective = dbNow
	} else if effective.Before(dbNow.Add(-time.Minute)) {
		// No backdating: a past event keeps the rate it was valued at.
		return CatalogDraft{}, 0, ErrCatalogEffectiveDate
	}
	if len(decision.Approve) > 0 {
		version++
	}
	seen := map[int]bool{}
	for _, entry := range append(append([]int{}, decision.Approve...), decision.Reject...) {
		if seen[entry] {
			return CatalogDraft{}, 0, &CatalogEntryError{entry, ErrCatalogEntryDecided}
		}
		seen[entry] = true
	}
	for _, entry := range decision.Approve {
		var e CatalogDraftEntry
		err := tx.QueryRow(ctx, `SELECT kind,change,provider_id,model_id,COALESCE(input_per_million,''),COALESCE(output_per_million,''),previous_id,decision FROM gateway_catalog_draft_entries WHERE draft_id=$1 AND entry=$2 FOR UPDATE`, id, entry).Scan(&e.Kind, &e.Change, &e.ProviderID, &e.ModelID, &e.InputPerMillion, &e.OutputPerMillion, &e.PreviousID, &e.Decision)
		if errors.Is(err, pgx.ErrNoRows) {
			return CatalogDraft{}, 0, &CatalogEntryError{entry, ErrCatalogEntryNotFound}
		} else if err != nil {
			return CatalogDraft{}, 0, err
		}
		if e.Decision != "pending" {
			return CatalogDraft{}, 0, &CatalogEntryError{entry, ErrCatalogEntryDecided}
		}
		family := "price"
		if e.Kind == "model" {
			family = "model"
		}
		// Serialize approvals of the same key across drafts.
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,183))`, family+"|"+e.ProviderID+"|"+e.ModelID); err != nil {
			return CatalogDraft{}, 0, err
		}
		var latestID int64
		var latestFrom time.Time
		err = tx.QueryRow(ctx, `SELECT id,effective_from FROM gateway_catalog_archive WHERE family=$1 AND provider_id=$2 AND model_id=$3 ORDER BY effective_from DESC,id DESC LIMIT 1`, family, e.ProviderID, e.ModelID).Scan(&latestID, &latestFrom)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return CatalogDraft{}, 0, err
		}
		if latestID != e.PreviousID {
			return CatalogDraft{}, 0, &CatalogEntryError{entry, ErrCatalogEntryStale}
		}
		if latestID != 0 && effective.Before(latestFrom) {
			// Append-only in time as well: a row never lands before a
			// scheduled one of the same key.
			return CatalogDraft{}, 0, &CatalogEntryError{entry, ErrCatalogEffectiveDate}
		}
		kind := e.Kind
		if e.Change == "removed" {
			kind += "_retired"
		}
		input, output := e.InputPerMillion, e.OutputPerMillion
		if kind != "price" {
			input, output = "", ""
		}
		var archiveID int64
		if err = tx.QueryRow(ctx, `INSERT INTO gateway_catalog_archive(kind,provider_id,model_id,input_per_million,output_per_million,effective_from,source,source_url,draft_id,entry,approved_by,request_id) VALUES($1,$2,$3,NULLIF($4,''),NULLIF($5,''),$6,$7,$8,$9,$10,$11,$12) RETURNING id`,
			kind, e.ProviderID, e.ModelID, input, output, effective, source, sourceURL, id, entry, auditActor(ctx), requestID).Scan(&archiveID); err != nil {
			return CatalogDraft{}, 0, err
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_catalog_draft_entries SET decision='approved',decided_at=clock_timestamp(),decided_by=$3,decision_request_id=$4,archive_id=$5 WHERE draft_id=$1 AND entry=$2`, id, entry, auditActor(ctx), requestID, archiveID); err != nil {
			return CatalogDraft{}, 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('catalog_draft.approve',$1,$2,$3,$4)`, fmt.Sprintf("%s#%d", id, entry), auditActor(ctx), requestID, version); err != nil {
			return CatalogDraft{}, 0, err
		}
	}
	for _, entry := range decision.Reject {
		tag, err := tx.Exec(ctx, `UPDATE gateway_catalog_draft_entries SET decision='rejected',decided_at=clock_timestamp(),decided_by=$3,decision_request_id=$4 WHERE draft_id=$1 AND entry=$2 AND decision='pending'`, id, entry, auditActor(ctx), requestID)
		if err != nil {
			return CatalogDraft{}, 0, err
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_catalog_draft_entries WHERE draft_id=$1 AND entry=$2)`, id, entry).Scan(&exists); err != nil {
				return CatalogDraft{}, 0, err
			}
			if !exists {
				return CatalogDraft{}, 0, &CatalogEntryError{entry, ErrCatalogEntryNotFound}
			}
			return CatalogDraft{}, 0, &CatalogEntryError{entry, ErrCatalogEntryDecided}
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('catalog_draft.reject',$1,$2,$3,$4)`, fmt.Sprintf("%s#%d", id, entry), auditActor(ctx), requestID, version); err != nil {
			return CatalogDraft{}, 0, err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_catalog_drafts SET status='closed',closed_at=clock_timestamp() WHERE id=$1 AND NOT EXISTS(SELECT 1 FROM gateway_catalog_draft_entries WHERE draft_id=$1 AND decision='pending')`, id); err != nil {
		return CatalogDraft{}, 0, err
	}
	if len(decision.Approve) > 0 {
		if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
			return CatalogDraft{}, 0, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return CatalogDraft{}, 0, err
	}
	d, err := s.GetCatalogDraft(ctx, id)
	return d, version, err
}

// CatalogArchiveRow is one archive row with its effective window, derived
// from the next row of the same key and family.
type CatalogArchiveRow struct {
	config.CatalogApproval
	EffectiveTo *time.Time `json:"effective_to,omitempty"`
	State       string     `json:"state"`
	ApprovedBy  string     `json:"approved_by"`
	ApprovedAt  time.Time  `json:"approved_at"`
	Entry       int        `json:"entry"`
}

// CatalogArchiveHistory pages the archive newest first, optionally for one
// exact connection and model; before is an archive row ID.
func (s *Store) CatalogArchiveHistory(ctx context.Context, providerID, modelID string, before int64, limit int) ([]CatalogArchiveRow, error) {
	rows, err := s.pool.Query(ctx, `WITH w AS (
 SELECT a.*, lead(effective_from) OVER (PARTITION BY family,provider_id,model_id ORDER BY effective_from,id) AS effective_to FROM gateway_catalog_archive a
 WHERE ($1='' OR provider_id=$1) AND ($2='' OR model_id=$2))
SELECT `+catalogArchiveColumns+`,effective_to,CASE WHEN effective_from>now() THEN 'scheduled' WHEN effective_to IS NOT NULL AND effective_to<=now() THEN 'archived' ELSE 'current' END,approved_by,approved_at,entry
FROM w WHERE ($3::bigint=0 OR id<$3) ORDER BY id DESC LIMIT $4`, providerID, modelID, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CatalogArchiveRow{}
	for rows.Next() {
		var r CatalogArchiveRow
		a := &r.CatalogApproval
		if err := rows.Scan(&a.ID, &a.Kind, &a.ProviderID, &a.ModelID, &a.InputPerMillion, &a.OutputPerMillion, &a.EffectiveFrom, &a.Source, &a.SourceURL, &a.DraftID, &r.EffectiveTo, &r.State, &r.ApprovedBy, &r.ApprovedAt, &r.Entry); err != nil {
			return nil, err
		}
		a.EffectiveFrom = a.EffectiveFrom.UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}
