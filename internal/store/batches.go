package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Files and batches: OpenAI-compatible files stored in PostgreSQL
// and batches the gateway executes itself through its own pipeline.

type File struct {
	ID        string    `json:"id"`
	TeamID    string    `json:"team_id"`
	KeyID     string    `json:"key_id"`
	Filename  string    `json:"filename"`
	Purpose   string    `json:"purpose"`
	Bytes     int       `json:"bytes"`
	Content   []byte    `json:"-"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Batch struct {
	ID           string          `json:"id"`
	TeamID       string          `json:"team_id"`
	KeyID        string          `json:"key_id"`
	InputFileID  string          `json:"input_file_id"`
	Endpoint     string          `json:"endpoint"`
	Models       []string        `json:"models"`
	Status       string          `json:"status"`
	Total        int             `json:"total"`
	Completed    int             `json:"completed"`
	Failed       int             `json:"failed"`
	OutputFileID string          `json:"output_file_id,omitempty"`
	ErrorFileID  string          `json:"error_file_id,omitempty"`
	Metadata     json.RawMessage `json:"metadata,omitempty"`
	Error        string          `json:"error,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
	StartedAt    *time.Time      `json:"in_progress_at,omitempty"`
	FinishedAt   *time.Time      `json:"completed_at,omitempty"`
	ExpiresAt    time.Time       `json:"expires_at"`
	// The customer every line is charged to, resolved from a
	// trusted key's headers at creation; empty when none.
	CustomerOrg    string `json:"customer_org,omitempty"`
	CustomerTeam   string `json:"customer_team,omitempty"`
	CustomerMember string `json:"customer_member,omitempty"`
	// Provider-native batches: mode "provider" sends the file to
	// ProviderID's batch API; the rest is the job's progress.
	Mode               string          `json:"mode"`
	ProviderID         string          `json:"provider_id,omitempty"`
	ProviderConnection string          `json:"-"`
	Phase              string          `json:"phase,omitempty"`
	ProviderBatchID    string          `json:"provider_batch_id,omitempty"`
	ProviderState      string          `json:"provider_state,omitempty"`
	ProviderMeta       json.RawMessage `json:"-"`
	CancelSent         bool            `json:"-"`
	SubmittedAt        *time.Time      `json:"submitted_at,omitempty"`
	Polls              int             `json:"polls,omitempty"`
	// LinesCancelled and LinesExpired are the failed lines the provider
	// never ran, filled by the Message Batches view.
	LinesCancelled, LinesExpired int `json:"-"`
}

type BatchItem struct {
	BatchID  string          `json:"batch_id"`
	Line     int             `json:"line"`
	CustomID string          `json:"custom_id"`
	Body     json.RawMessage `json:"body"`
	Status   string          `json:"status"`
	Code     int             `json:"status_code"`
	Response json.RawMessage `json:"response,omitempty"`
	Request  string          `json:"request_id,omitempty"`
	Error    string          `json:"error,omitempty"`
}

func migrateBatches(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=59)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_files(id TEXT PRIMARY KEY,team_id TEXT NOT NULL,key_id TEXT NOT NULL,filename TEXT NOT NULL,purpose TEXT NOT NULL CHECK(purpose IN('batch','batch_output','evals','user_data')),bytes INT NOT NULL,content BYTEA NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),expires_at TIMESTAMPTZ NOT NULL,deleted_at TIMESTAMPTZ);
CREATE INDEX gateway_files_team_idx ON gateway_files(team_id,created_at DESC);
CREATE TABLE gateway_batches(id TEXT PRIMARY KEY,team_id TEXT NOT NULL,key_id TEXT NOT NULL,input_file_id TEXT NOT NULL REFERENCES gateway_files(id),endpoint TEXT NOT NULL,models TEXT[] NOT NULL,status TEXT NOT NULL CHECK(status IN('validating','in_progress','finalizing','completed','failed','cancelling','cancelled','expired')),total INT NOT NULL DEFAULT 0,completed INT NOT NULL DEFAULT 0,failed INT NOT NULL DEFAULT 0,output_file_id TEXT,error_file_id TEXT,metadata JSONB,error TEXT,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),started_at TIMESTAMPTZ,finished_at TIMESTAMPTZ,expires_at TIMESTAMPTZ NOT NULL);
CREATE INDEX gateway_batches_team_idx ON gateway_batches(team_id,created_at DESC);
CREATE TABLE gateway_batch_items(batch_id TEXT NOT NULL REFERENCES gateway_batches(id) ON DELETE CASCADE,line INT NOT NULL,custom_id TEXT NOT NULL,body JSONB NOT NULL,status TEXT NOT NULL CHECK(status IN('pending','completed','failed')),status_code INT NOT NULL DEFAULT 0,response JSONB,request_id TEXT,error TEXT,PRIMARY KEY(batch_id,line));
CREATE UNIQUE INDEX gateway_batch_items_custom_idx ON gateway_batch_items(batch_id,custom_id);
INSERT INTO gateway_schema_migrations(version) VALUES(59)`)
	return e
}

func (s *Store) CreateFile(ctx context.Context, f File) (File, error) {
	err := s.pool.QueryRow(ctx, `INSERT INTO gateway_files(id,team_id,key_id,filename,purpose,bytes,content,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING created_at`, f.ID, f.TeamID, f.KeyID, f.Filename, f.Purpose, len(f.Content), f.Content, f.ExpiresAt).Scan(&f.CreatedAt)
	f.Bytes = len(f.Content)
	return f, err
}

// teamFile is the visibility predicate: a file belongs to a team.
const teamFile = `team_id=$2 AND deleted_at IS NULL AND expires_at>now()`

func (s *Store) GetFile(ctx context.Context, id, team string, withContent bool) (File, error) {
	var f File
	content := `''::bytea`
	if withContent {
		// A streamed upload keeps its content in ordered chunks.
		content = `CASE WHEN chunked THEN coalesce((SELECT string_agg(c.data,''::bytea ORDER BY c.seq) FROM gateway_file_chunks c WHERE c.file_id=gateway_files.id),''::bytea) ELSE content END`
	}
	err := s.pool.QueryRow(ctx, `SELECT id,team_id,key_id,filename,purpose,bytes,`+content+`,created_at,expires_at FROM gateway_files WHERE id=$1 AND `+teamFile, id, team).Scan(&f.ID, &f.TeamID, &f.KeyID, &f.Filename, &f.Purpose, &f.Bytes, &f.Content, &f.CreatedAt, &f.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrIdentityNotFound
	}
	return f, err
}

func (s *Store) ListFiles(ctx context.Context, team, purpose string, limit int) ([]File, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT id,team_id,key_id,filename,purpose,bytes,created_at,expires_at FROM gateway_files WHERE $1::text IS NOT NULL AND `+teamFile+` AND ($3='' OR purpose=$3) ORDER BY created_at DESC LIMIT $4`, "", team, purpose, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []File{}
	for rows.Next() {
		var f File
		if err := rows.Scan(&f.ID, &f.TeamID, &f.KeyID, &f.Filename, &f.Purpose, &f.Bytes, &f.CreatedAt, &f.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) DeleteFile(ctx context.Context, id, team string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_files SET deleted_at=now(),content=''::bytea WHERE id=$1 AND `+teamFile, id, team)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_file_chunks WHERE file_id=$1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) CreateBatch(ctx context.Context, b Batch, items []BatchItem) (Batch, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return b, err
	}
	defer tx.Rollback(ctx)
	if b.Mode == "" {
		b.Mode = "gateway"
	}
	if b.Mode == "provider" {
		b.Phase = "staging"
	}
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_batches(id,team_id,key_id,input_file_id,endpoint,models,status,total,metadata,expires_at,customer_org,customer_team,customer_member,mode,provider_id,provider_connection,phase) VALUES($1,$2,$3,$4,$5,$6,'validating',$7,$8,$9,NULLIF($10,''),NULLIF($11,''),NULLIF($12,''),$13,NULLIF($14,''),NULLIF($15,''),NULLIF($16,'')) RETURNING created_at`, b.ID, b.TeamID, b.KeyID, b.InputFileID, b.Endpoint, b.Models, len(items), nullJSON(b.Metadata), b.ExpiresAt, b.CustomerOrg, b.CustomerTeam, b.CustomerMember, b.Mode, b.ProviderID, b.ProviderConnection, b.Phase).Scan(&b.CreatedAt); err != nil {
		return b, err
	}
	rows := make([][]any, len(items))
	for i, it := range items {
		rows[i] = []any{b.ID, it.Line, it.CustomID, []byte(it.Body), "pending"}
	}
	if _, err = tx.CopyFrom(ctx, pgx.Identifier{"gateway_batch_items"}, []string{"batch_id", "line", "custom_id", "body", "status"}, pgx.CopyFromRows(rows)); err != nil {
		return b, err
	}
	b.Status, b.Total = "validating", len(items)
	return b, tx.Commit(ctx)
}

const batchColumns = `id,team_id,key_id,input_file_id,endpoint,models,status,total,completed,failed,COALESCE(output_file_id,''),COALESCE(error_file_id,''),metadata,COALESCE(error,''),created_at,started_at,finished_at,expires_at,COALESCE(customer_org,''),COALESCE(customer_team,''),COALESCE(customer_member,''),mode,COALESCE(provider_id,''),COALESCE(provider_connection,''),COALESCE(phase,''),COALESCE(provider_batch_id,''),COALESCE(provider_state,''),provider_meta,cancel_sent,submitted_at,polls`

func scanBatch(row pgx.Row) (Batch, error) {
	var b Batch
	var meta, providerMeta []byte
	err := row.Scan(&b.ID, &b.TeamID, &b.KeyID, &b.InputFileID, &b.Endpoint, &b.Models, &b.Status, &b.Total, &b.Completed, &b.Failed, &b.OutputFileID, &b.ErrorFileID, &meta, &b.Error, &b.CreatedAt, &b.StartedAt, &b.FinishedAt, &b.ExpiresAt, &b.CustomerOrg, &b.CustomerTeam, &b.CustomerMember, &b.Mode, &b.ProviderID, &b.ProviderConnection, &b.Phase, &b.ProviderBatchID, &b.ProviderState, &providerMeta, &b.CancelSent, &b.SubmittedAt, &b.Polls)
	b.ProviderMeta = providerMeta
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrIdentityNotFound
	}
	b.Metadata = meta
	return b, err
}

// GetBatch reads a batch of a team; an empty team reads any (workers, admins).
func (s *Store) GetBatch(ctx context.Context, id, team string) (Batch, error) {
	return scanBatch(s.pool.QueryRow(ctx, `SELECT `+batchColumns+` FROM gateway_batches WHERE id=$1 AND ($2='' OR team_id=$2)`, id, team))
}

func (s *Store) ListBatches(ctx context.Context, all bool, teams []string, limit int) ([]Batch, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT `+batchColumns+` FROM gateway_batches WHERE $1::bool IS NOT NULL AND `+evalTeams+` ORDER BY created_at DESC LIMIT $4`, true, all, teamsArg(teams), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Batch{}
	for rows.Next() {
		b, err := scanBatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) SetBatchStatus(ctx context.Context, id, status, errText string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_batches SET status=$2,error=NULLIF($3,''),started_at=CASE WHEN $2='in_progress' AND started_at IS NULL THEN now() ELSE started_at END,finished_at=CASE WHEN $2 IN('completed','failed','cancelled','expired') THEN now() ELSE finished_at END WHERE id=$1 AND status NOT IN('completed','failed','cancelled','expired')`, id, status, errText)
	return err
}

func (s *Store) PendingBatchItems(ctx context.Context, id string) ([]BatchItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT batch_id,line,custom_id,body FROM gateway_batch_items WHERE batch_id=$1 AND status='pending' ORDER BY line`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BatchItem{}
	for rows.Next() {
		var it BatchItem
		var body []byte
		if err := rows.Scan(&it.BatchID, &it.Line, &it.CustomID, &body); err != nil {
			return nil, err
		}
		it.Body = body
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) FinishBatchItem(ctx context.Context, it BatchItem) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_batch_items SET status=$3,status_code=$4,response=$5,request_id=NULLIF($6,''),error=NULLIF($7,'') WHERE batch_id=$1 AND line=$2 AND status='pending'`, it.BatchID, it.Line, it.Status, it.Code, nullJSON(it.Response), it.Request, it.Error)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		column := "completed"
		if it.Status == "failed" {
			column = "failed"
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_batches SET `+column+`=`+column+`+1 WHERE id=$1`, it.BatchID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) BatchResults(ctx context.Context, id string) ([]BatchItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT batch_id,line,custom_id,status,status_code,response,COALESCE(request_id,''),COALESCE(error,'') FROM gateway_batch_items WHERE batch_id=$1 ORDER BY line`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BatchItem{}
	for rows.Next() {
		var it BatchItem
		var resp []byte
		if err := rows.Scan(&it.BatchID, &it.Line, &it.CustomID, &it.Status, &it.Code, &resp, &it.Request, &it.Error); err != nil {
			return nil, err
		}
		it.Response = resp
		out = append(out, it)
	}
	return out, rows.Err()
}

// CompleteBatch stores the output and error files and closes the batch in
// one transaction, so a reader never sees "completed" without its files.
func (s *Store) CompleteBatch(ctx context.Context, b Batch, output, errors *File) error {
	return s.CloseBatchWithFiles(ctx, b, output, errors, "completed")
}

// CloseBatchWithFiles is CompleteBatch ending in status: completed, or for a
// provider batch the cancelled, expired or failed end of a batch
// whose lines that ran still have their results.
func (s *Store) CloseBatchWithFiles(ctx context.Context, b Batch, output, errors *File, status string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	outputID, errorID := "", ""
	for _, f := range []*File{output, errors} {
		if f == nil {
			continue
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_files(id,team_id,key_id,filename,purpose,bytes,content,expires_at) VALUES($1,$2,$3,$4,'batch_output',$5,$6,$7)`, f.ID, f.TeamID, f.KeyID, f.Filename, len(f.Content), f.Content, f.ExpiresAt); err != nil {
			return err
		}
	}
	if output != nil {
		outputID = output.ID
	}
	if errors != nil {
		errorID = errors.ID
	}
	from := `status IN('in_progress','finalizing')`
	if status != "completed" {
		from = `mode='provider' AND status IN('in_progress','finalizing','cancelling')`
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_batches SET status=$4,error=CASE WHEN $4='completed' THEN error ELSE NULLIF($5,'') END,finished_at=now(),output_file_id=NULLIF($2,''),error_file_id=NULLIF($3,''),lease_owner=NULL,lease_until=NULL WHERE id=$1 AND `+from, b.ID, outputID, errorID, status, b.Error)
	if err != nil {
		return err
	}
	// A batch cancelled or closed meanwhile keeps its state; the rollback
	// drops the files, which nothing would ever reference.
	if tag.RowsAffected() == 0 {
		return ErrBatchClosed
	}
	return tx.Commit(ctx)
}

// PurgeFiles removes expired file content.
func (s *Store) PurgeFiles(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_files SET deleted_at=COALESCE(deleted_at,now()),content=''::bytea WHERE expires_at<=now() AND octet_length(content)>0`)
	if err != nil {
		return 0, err
	}
	// Streamed uploads keep their content in chunks.
	chunked, err := s.pool.Exec(ctx, `WITH expired AS (UPDATE gateway_files SET deleted_at=COALESCE(deleted_at,now()) WHERE chunked AND expires_at<=now() AND EXISTS(SELECT 1 FROM gateway_file_chunks c WHERE c.file_id=gateway_files.id) RETURNING id) DELETE FROM gateway_file_chunks WHERE file_id IN (SELECT id FROM expired)`)
	if err != nil {
		return tag.RowsAffected(), err
	}
	return tag.RowsAffected() + chunked.RowsAffected(), nil
}

// ManagedKeyActive reports whether a managed key can still authenticate:
// not revoked or deleted, its team alive, its human owner not disabled.
// Background work started by a key stops when this turns false.
func (s *Store) ManagedKeyActive(ctx context.Context, keyID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_managed_keys k JOIN gateway_teams t ON t.id=k.team_id WHERE k.id=$1 AND k.revoked_at IS NULL AND k.deleted_at IS NULL AND t.deleted_at IS NULL AND NOT EXISTS (SELECT 1 FROM gateway_console_users ou WHERE k.owner_kind='user' AND ou.id=k.owner_id AND ou.disabled_at IS NOT NULL) AND EXISTS (SELECT 1 FROM gateway_key_credentials c WHERE c.key_id=k.id AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at>now())))`, keyID).Scan(&ok)
	return ok, err
}
