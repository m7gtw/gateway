package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

var (
	// ErrVectorStoreDeclared refuses API changes to a store owned by YAML.
	ErrVectorStoreDeclared = errors.New("vector store is declared in configuration")
	// ErrVectorDimension refuses vectors from a different embedding space.
	ErrVectorDimension = errors.New("embedding dimensions differ from the store")
	// ErrVectorUnknownTeam refuses sharing with a team that is not active.
	ErrVectorUnknownTeam = errors.New("vector store shared with an unknown team")
)

// VectorLimitError names the limit an ingest or create would exceed.
type VectorLimitError struct{ Limit string }

func (e VectorLimitError) Error() string { return "vector store limit exceeded: " + e.Limit }

// VectorScope is the single authorization input: a key passes its
// team, a scoped console session its teams, a global administrator All.
// Reads see owned and shared stores; writes only owned ones.
type VectorScope struct {
	All   bool
	Teams []string
	// SameOrganization confines sharing to teams of the store's own
	// organization: a team-scoped administrator in multi-tenant mode
	// (organization_admins) never shares into another organization.
	SameOrganization bool
}

type VectorStore struct {
	ID             string    `json:"id"`
	TeamID         string    `json:"team"`
	Name           string    `json:"name"`
	EmbeddingModel string    `json:"embedding_model"`
	Dimensions     *int      `json:"dimensions,omitempty"`
	SharedTeamIDs  []string  `json:"shared_with"`
	Source         string    `json:"source"`
	CreatedBy      string    `json:"created_by"`
	Documents      int       `json:"document_count"`
	Bytes          int64     `json:"bytes"`
	Chunks         int       `json:"chunk_count"`
	Version        int64     `json:"version"`
	CreatedAt      time.Time `json:"created_at"`
}

type VectorDocument struct {
	ID         string         `json:"id"`
	StoreID    string         `json:"vector_store_id"`
	Title      string         `json:"title"`
	Bytes      int            `json:"bytes"`
	Chunks     int            `json:"chunk_count"`
	Attributes map[string]any `json:"attributes"`
	CreatedBy  string         `json:"created_by"`
	CreatedAt  time.Time      `json:"created_at"`
	// FileID is set when the document came from an uploaded file (v60); the
	// OpenAI vector store file API addresses it by this ID.
	FileID string `json:"file_id,omitempty"`
	// ChunkChars and ChunkOverlap record how the text was split (v60).
	ChunkChars   int `json:"-"`
	ChunkOverlap int `json:"-"`
}

type VectorChunk struct {
	Content   string
	Embedding []float32
}

type VectorHit struct {
	FileID     string
	DocumentID string
	Title      string
	Attributes map[string]any
	Content    string
	Score      float64
}

// v56: stores owned by one team, documents and chunks with unit-length
// vectors. Similarity is an inner product computed in the database, so no
// extension is needed and a search never ships vectors to the gateway.
func migrateVectorStores(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=56)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_vector_stores(id TEXT PRIMARY KEY CHECK(id ~ '^vs(_[0-9a-f]{32}|-[a-z0-9-]{1,60})$'),team_id TEXT NOT NULL,name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 80),embedding_model TEXT NOT NULL,dimensions INT CHECK(dimensions BETWEEN 1 AND 8192),shared_team_ids TEXT[] NOT NULL DEFAULT '{}',source TEXT NOT NULL CHECK(source IN('api','console','config')),created_by TEXT NOT NULL,document_count INT NOT NULL DEFAULT 0,bytes BIGINT NOT NULL DEFAULT 0,chunk_count INT NOT NULL DEFAULT 0,version BIGINT NOT NULL DEFAULT 0,created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE INDEX gateway_vector_stores_team_idx ON gateway_vector_stores(team_id);
CREATE TABLE gateway_vector_documents(id TEXT PRIMARY KEY,store_id TEXT NOT NULL REFERENCES gateway_vector_stores(id) ON DELETE CASCADE,title TEXT NOT NULL,bytes INT NOT NULL,chunk_count INT NOT NULL,attributes JSONB NOT NULL DEFAULT '{}',created_by TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE INDEX gateway_vector_documents_store_idx ON gateway_vector_documents(store_id,created_at DESC);
CREATE TABLE gateway_vector_chunks(document_id TEXT NOT NULL REFERENCES gateway_vector_documents(id) ON DELETE CASCADE,store_id TEXT NOT NULL,ordinal INT NOT NULL,content TEXT NOT NULL,embedding REAL[] NOT NULL,PRIMARY KEY(document_id,ordinal));
CREATE INDEX gateway_vector_chunks_store_idx ON gateway_vector_chunks(store_id);
INSERT INTO gateway_schema_migrations(version) VALUES(56)`)
	return e
}

const vectorColumns = `id,team_id,name,embedding_model,dimensions,shared_team_ids,source,created_by,document_count,bytes,chunk_count,version,created_at`

// The visibility predicate is the whole access model; every query that
// touches a store or its chunks repeats it instead of trusting a prior read.
const vectorReadable = `($2 OR team_id = ANY($3) OR shared_team_ids && $3)`
const vectorWritable = `($2 OR team_id = ANY($3))`

func scanVectorStore(row pgx.Row) (VectorStore, error) {
	var v VectorStore
	err := row.Scan(&v.ID, &v.TeamID, &v.Name, &v.EmbeddingModel, &v.Dimensions, &v.SharedTeamIDs, &v.Source, &v.CreatedBy, &v.Documents, &v.Bytes, &v.Chunks, &v.Version, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrIdentityNotFound
	}
	return v, err
}

func scopeTeams(scope VectorScope) []string {
	if scope.Teams == nil {
		return []string{}
	}
	return scope.Teams
}

func vectorAudit(ctx context.Context, tx pgx.Tx, action, id, actor, requestID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ($1,$2,$3,$4)`, "vector_store."+action, id, actor, requestID)
	return err
}

func (s *Store) CreateVectorStore(ctx context.Context, v VectorStore, maxPerTeam int, requestID string) (VectorStore, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return v, err
	}
	defer tx.Rollback(ctx)
	// Serializes creates of one team so two requests cannot both pass the count.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('vector_store:' || $1))`, v.TeamID); err != nil {
		return v, err
	}
	var active bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL)`, v.TeamID).Scan(&active); err != nil {
		return v, err
	}
	if !active {
		return v, ErrVectorUnknownTeam
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_vector_stores WHERE team_id=$1`, v.TeamID).Scan(&count); err != nil {
		return v, err
	}
	if count >= maxPerTeam {
		return v, VectorLimitError{Limit: fmt.Sprintf("max_stores_per_team (%d)", maxPerTeam)}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_vector_stores(id,team_id,name,embedding_model,source,created_by) VALUES($1,$2,$3,$4,$5,$6)`, v.ID, v.TeamID, v.Name, v.EmbeddingModel, v.Source, v.CreatedBy); err != nil {
		return v, duplicate(err)
	}
	if err = vectorAudit(ctx, tx, "create", v.ID, v.CreatedBy, requestID); err != nil {
		return v, err
	}
	if err = tx.Commit(ctx); err != nil {
		return v, err
	}
	return s.GetVectorStore(ctx, v.ID, VectorScope{All: true})
}

func (s *Store) ListVectorStores(ctx context.Context, scope VectorScope) ([]VectorStore, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+vectorColumns+` FROM gateway_vector_stores WHERE ($1 OR team_id = ANY($2) OR shared_team_ids && $2) ORDER BY created_at DESC, id LIMIT 1000`, scope.All, scopeTeams(scope))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VectorStore{}
	for rows.Next() {
		v, err := scanVectorStore(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetVectorStore answers ErrIdentityNotFound both for a missing store and for
// one the scope cannot read, so IDs of other teams are not discoverable.
func (s *Store) GetVectorStore(ctx context.Context, id string, scope VectorScope) (VectorStore, error) {
	return scanVectorStore(s.pool.QueryRow(ctx, `SELECT `+vectorColumns+` FROM gateway_vector_stores WHERE id=$1 AND `+vectorReadable, id, scope.All, scopeTeams(scope)))
}

func (s *Store) SetVectorStoreSharing(ctx context.Context, id string, scope VectorScope, shared []string, version int64, actor, requestID string) (VectorStore, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return VectorStore{}, err
	}
	defer tx.Rollback(ctx)
	cur, err := scanVectorStore(tx.QueryRow(ctx, `SELECT `+vectorColumns+` FROM gateway_vector_stores WHERE id=$1 AND `+vectorWritable+` FOR UPDATE`, id, scope.All, scopeTeams(scope)))
	if err != nil {
		return cur, err
	}
	if cur.Source == "config" {
		return cur, ErrVectorStoreDeclared
	}
	if cur.Version != version {
		return cur, ErrConflict
	}
	for _, t := range shared {
		if t == cur.TeamID {
			return cur, ErrVectorUnknownTeam
		}
	}
	// A team added by a confined session must be in the store's
	// organization; another organization's team answers like an unknown
	// one, so the reply does not reveal its existence. Teams already in the
	// list (a global administrator may share across organizations) may
	// stay. Every team belongs to an organization (org_default at least),
	// so a store whose team has no row matches no added team.
	var active int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_teams t WHERE t.id=ANY($1) AND t.deleted_at IS NULL
AND (NOT $2 OR t.id=ANY($4) OR t.organization_id=(SELECT o.organization_id FROM gateway_teams o WHERE o.id=$3))`, shared, scope.SameOrganization, cur.TeamID, cur.SharedTeamIDs).Scan(&active); err != nil {
		return cur, err
	}
	if active != len(shared) {
		return cur, ErrVectorUnknownTeam
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_vector_stores SET shared_team_ids=$2,version=version+1 WHERE id=$1`, id, shared); err != nil {
		return cur, err
	}
	if err = vectorAudit(ctx, tx, "share", id, actor, requestID); err != nil {
		return cur, err
	}
	if err = tx.Commit(ctx); err != nil {
		return cur, err
	}
	return s.GetVectorStore(ctx, id, VectorScope{All: true})
}

// DeleteVectorStore removes the store, its documents and chunks. A nil
// version skips the optimistic check for the OpenAI-shaped key API.
func (s *Store) DeleteVectorStore(ctx context.Context, id string, scope VectorScope, version *int64, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	cur, err := scanVectorStore(tx.QueryRow(ctx, `SELECT `+vectorColumns+` FROM gateway_vector_stores WHERE id=$1 AND `+vectorWritable+` FOR UPDATE`, id, scope.All, scopeTeams(scope)))
	if err != nil {
		return err
	}
	if cur.Source == "config" {
		return ErrVectorStoreDeclared
	}
	if version != nil && cur.Version != *version {
		return ErrConflict
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_vector_stores WHERE id=$1`, id); err != nil {
		return err
	}
	if err = vectorAudit(ctx, tx, "delete", id, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AddVectorDocument stores a document and its chunks after re-checking, under
// the store row lock, ownership, the embedding dimensions and every limit.
func (s *Store) AddVectorDocument(ctx context.Context, storeID string, scope VectorScope, doc VectorDocument, chunks []VectorChunk, limits config.VectorStoresConfig, requestID string) (VectorDocument, error) {
	if len(chunks) == 0 {
		return doc, errors.New("document has no chunks")
	}
	dims := len(chunks[0].Embedding)
	for _, c := range chunks {
		if len(c.Embedding) != dims {
			return doc, ErrVectorDimension
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return doc, err
	}
	defer tx.Rollback(ctx)
	cur, err := scanVectorStore(tx.QueryRow(ctx, `SELECT `+vectorColumns+` FROM gateway_vector_stores WHERE id=$1 AND `+vectorWritable+` FOR UPDATE`, storeID, scope.All, scopeTeams(scope)))
	if err != nil {
		return doc, err
	}
	if cur.Dimensions != nil && *cur.Dimensions != dims {
		return doc, ErrVectorDimension
	}
	switch {
	case cur.Documents+1 > limits.MaxDocuments:
		return doc, VectorLimitError{Limit: fmt.Sprintf("max_documents (%d)", limits.MaxDocuments)}
	case cur.Bytes+int64(doc.Bytes) > limits.MaxBytes:
		return doc, VectorLimitError{Limit: fmt.Sprintf("max_bytes (%d)", limits.MaxBytes)}
	case cur.Chunks+len(chunks) > limits.MaxChunks:
		return doc, VectorLimitError{Limit: fmt.Sprintf("max_chunks (%d)", limits.MaxChunks)}
	}
	attributes, err := json.Marshal(doc.Attributes)
	if err != nil {
		return doc, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_vector_documents(id,store_id,title,bytes,chunk_count,attributes,created_by,file_id,chunk_chars,chunk_overlap) VALUES($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),$9,$10)`, doc.ID, storeID, doc.Title, doc.Bytes, len(chunks), attributes, doc.CreatedBy, doc.FileID, doc.ChunkChars, doc.ChunkOverlap); err != nil {
		return doc, duplicate(err)
	}
	rows := make([][]any, len(chunks))
	for i, c := range chunks {
		rows[i] = []any{doc.ID, storeID, i, c.Content, c.Embedding}
	}
	if _, err = tx.CopyFrom(ctx, pgx.Identifier{"gateway_vector_chunks"}, []string{"document_id", "store_id", "ordinal", "content", "embedding"}, pgx.CopyFromRows(rows)); err != nil {
		return doc, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_vector_stores SET dimensions=COALESCE(dimensions,$2),document_count=document_count+1,bytes=bytes+$3,chunk_count=chunk_count+$4 WHERE id=$1`, storeID, dims, doc.Bytes, len(chunks)); err != nil {
		return doc, err
	}
	if err = vectorAudit(ctx, tx, "document_add", storeID, doc.CreatedBy, requestID); err != nil {
		return doc, err
	}
	if err = tx.Commit(ctx); err != nil {
		return doc, err
	}
	doc.StoreID, doc.Chunks = storeID, len(chunks)
	return doc, nil
}

func (s *Store) ListVectorDocuments(ctx context.Context, storeID string, scope VectorScope) ([]VectorDocument, error) {
	if _, err := s.GetVectorStore(ctx, storeID, scope); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT d.id,d.store_id,d.title,d.bytes,d.chunk_count,d.attributes,d.created_by,d.created_at,COALESCE(d.file_id,''),d.chunk_chars,d.chunk_overlap FROM gateway_vector_documents d JOIN gateway_vector_stores v ON v.id=d.store_id WHERE d.store_id=$1 AND `+vectorReadableAs("v")+` ORDER BY d.created_at DESC, d.id LIMIT 1000`, storeID, scope.All, scopeTeams(scope))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VectorDocument{}
	for rows.Next() {
		var d VectorDocument
		var attributes []byte
		if err := rows.Scan(&d.ID, &d.StoreID, &d.Title, &d.Bytes, &d.Chunks, &attributes, &d.CreatedBy, &d.CreatedAt, &d.FileID, &d.ChunkChars, &d.ChunkOverlap); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(attributes, &d.Attributes)
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) DeleteVectorDocument(ctx context.Context, storeID, docID string, scope VectorScope, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = scanVectorStore(tx.QueryRow(ctx, `SELECT `+vectorColumns+` FROM gateway_vector_stores WHERE id=$1 AND `+vectorWritable+` FOR UPDATE`, storeID, scope.All, scopeTeams(scope))); err != nil {
		return err
	}
	var bytes, chunks int
	if err = tx.QueryRow(ctx, `DELETE FROM gateway_vector_documents WHERE id=$1 AND store_id=$2 RETURNING bytes,chunk_count`, docID, storeID).Scan(&bytes, &chunks); errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	} else if err != nil {
		return err
	}
	// The last document leaves the store empty, so a new embedding model
	// generation (after an alias retarget) may start a new dimension.
	if _, err = tx.Exec(ctx, `UPDATE gateway_vector_stores SET document_count=document_count-1,bytes=bytes-$2,chunk_count=chunk_count-$3,dimensions=CASE WHEN document_count=1 THEN NULL ELSE dimensions END WHERE id=$1`, storeID, bytes, chunks); err != nil {
		return err
	}
	if err = vectorAudit(ctx, tx, "document_delete", storeID, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SearchVectorStore ranks chunks by inner product with a unit query vector.
// Products are taken in float8: real*real raises "underflow" in PostgreSQL
// when a result falls below float4 range, and real models (all-MiniLM) emit
// components small enough for that.
// The readable predicate is part of the same statement, so a hit can never
// come from a store the scope cannot read.
func (s *Store) SearchVectorStore(ctx context.Context, storeID string, scope VectorScope, query []float32, limit int, threshold float64) ([]VectorHit, error) {
	rows, err := s.pool.Query(ctx, `SELECT COALESCE(d.file_id,''),d.id,d.title,d.attributes,c.content,c.score FROM (
  SELECT c.document_id,c.content,(SELECT sum(a::float8*b::float8) FROM unnest(c.embedding,$4::real[]) AS t(a,b)) AS score
  FROM gateway_vector_chunks c JOIN gateway_vector_stores v ON v.id=c.store_id
  WHERE c.store_id=$1 AND `+vectorReadableAs("v")+` AND v.dimensions=cardinality($4::real[])
) c JOIN gateway_vector_documents d ON d.id=c.document_id
WHERE c.score >= $5 ORDER BY c.score DESC, d.id LIMIT $6`, storeID, scope.All, scopeTeams(scope), query, threshold, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VectorHit{}
	for rows.Next() {
		var h VectorHit
		var attributes []byte
		if err := rows.Scan(&h.FileID, &h.DocumentID, &h.Title, &attributes, &h.Content, &h.Score); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(attributes, &h.Attributes)
		out = append(out, h)
	}
	return out, rows.Err()
}

// VectorDocumentByFile finds the document a file became in one store.
func (s *Store) VectorDocumentByFile(ctx context.Context, storeID, fileID string, scope VectorScope) (VectorDocument, error) {
	var d VectorDocument
	var attributes []byte
	err := s.pool.QueryRow(ctx, `SELECT d.id,d.store_id,d.title,d.bytes,d.chunk_count,d.attributes,d.created_by,d.created_at,d.file_id,d.chunk_chars,d.chunk_overlap FROM gateway_vector_documents d JOIN gateway_vector_stores v ON v.id=d.store_id WHERE d.store_id=$1 AND d.file_id=$4 AND `+vectorReadableAs("v"), storeID, scope.All, scopeTeams(scope), fileID).Scan(&d.ID, &d.StoreID, &d.Title, &d.Bytes, &d.Chunks, &attributes, &d.CreatedBy, &d.CreatedAt, &d.FileID, &d.ChunkChars, &d.ChunkOverlap)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrIdentityNotFound
	}
	_ = json.Unmarshal(attributes, &d.Attributes)
	return d, err
}

// v60: a document may come from an uploaded file, once per store, and files
// accept the assistants purpose the OpenAI SDK uses for vector stores.
func migrateVectorStoreFiles(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=60)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_vector_documents ADD COLUMN file_id TEXT, ADD COLUMN chunk_chars INT NOT NULL DEFAULT 0, ADD COLUMN chunk_overlap INT NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX gateway_vector_documents_file_idx ON gateway_vector_documents(store_id,file_id) WHERE file_id IS NOT NULL;
ALTER TABLE gateway_files DROP CONSTRAINT gateway_files_purpose_check;
ALTER TABLE gateway_files ADD CONSTRAINT gateway_files_purpose_check CHECK(purpose IN('batch','batch_output','evals','user_data','assistants'));
INSERT INTO gateway_schema_migrations(version) VALUES(60)`)
	return e
}

// VectorFileBatch records one file_batches call; its files are ordinary
// vector store files, so the batch only keeps the outcome per file.
type VectorFileBatch struct {
	ID        string            `json:"id"`
	StoreID   string            `json:"vector_store_id"`
	TeamID    string            `json:"team_id"`
	FileIDs   []string          `json:"file_ids"`
	Failed    map[string]string `json:"failed"`
	CreatedAt time.Time         `json:"created_at"`
}

func (s *Store) CreateVectorFileBatch(ctx context.Context, b VectorFileBatch) (VectorFileBatch, error) {
	failed, _ := json.Marshal(b.Failed)
	err := s.pool.QueryRow(ctx, `INSERT INTO gateway_vector_file_batches(id,store_id,team_id,file_ids,failed) VALUES($1,$2,$3,$4,$5) RETURNING created_at`, b.ID, b.StoreID, b.TeamID, b.FileIDs, failed).Scan(&b.CreatedAt)
	return b, err
}

func (s *Store) GetVectorFileBatch(ctx context.Context, storeID, id string, scope VectorScope) (VectorFileBatch, error) {
	var b VectorFileBatch
	var failed []byte
	err := s.pool.QueryRow(ctx, `SELECT b.id,b.store_id,b.team_id,b.file_ids,b.failed,b.created_at FROM gateway_vector_file_batches b JOIN gateway_vector_stores v ON v.id=b.store_id WHERE b.store_id=$1 AND b.id=$4 AND `+vectorReadableAs("v"), storeID, scope.All, scopeTeams(scope), id).Scan(&b.ID, &b.StoreID, &b.TeamID, &b.FileIDs, &failed, &b.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrIdentityNotFound
	}
	_ = json.Unmarshal(failed, &b.Failed)
	return b, err
}

// v61: file batches of vector stores, removed with their store.
func migrateVectorFileBatches(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=61)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_vector_file_batches(id TEXT PRIMARY KEY,store_id TEXT NOT NULL REFERENCES gateway_vector_stores(id) ON DELETE CASCADE,team_id TEXT NOT NULL,file_ids TEXT[] NOT NULL,failed JSONB NOT NULL DEFAULT '{}',created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE INDEX gateway_vector_file_batches_store_idx ON gateway_vector_file_batches(store_id);
INSERT INTO gateway_schema_migrations(version) VALUES(61)`)
	return e
}

func vectorReadableAs(alias string) string {
	return `($2 OR ` + alias + `.team_id = ANY($3) OR ` + alias + `.shared_team_ids && $3)`
}

// EnsureDeclaredVectorStores applies YAML stores at boot. The embedding model
// of a store that already holds vectors cannot change: mixing spaces would
// make every search silently wrong.
func (s *Store) EnsureDeclaredVectorStores(ctx context.Context, stores []config.DeclaredVectorStore) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = lockDeclaredSeeding(ctx, tx); err != nil {
		return err
	}
	declared := make([]string, 0, len(stores))
	for _, d := range stores {
		declared = append(declared, d.ID)
	}
	// A store removed from YAML keeps its documents and becomes console-owned.
	if _, err = tx.Exec(ctx, `UPDATE gateway_vector_stores SET source='console',version=version+1 WHERE source='config' AND NOT (id = ANY($1))`, declared); err != nil {
		return err
	}
	// One read of every declared store and one pipelined batch of writes, so
	// the round trips do not grow with the number of stores.
	type current struct {
		model  string
		chunks int
	}
	existing := map[string]current{}
	rows, err := tx.Query(ctx, `SELECT id,embedding_model,chunk_count FROM gateway_vector_stores WHERE id=ANY($1) ORDER BY id FOR UPDATE`, declared)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var c current
		if err = rows.Scan(&id, &c.model, &c.chunks); err != nil {
			rows.Close()
			return err
		}
		existing[id] = c
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	b := &pgx.Batch{}
	for _, d := range stores {
		shared := d.SharedWith
		if shared == nil {
			shared = []string{}
		}
		c, found := existing[d.ID]
		if !found {
			// Replicas that boot together may both find it missing: the
			// second insert yields, and the update below makes the row
			// this declaration (a new store holds no vectors yet).
			b.Queue(`INSERT INTO gateway_vector_stores(id,team_id,name,embedding_model,shared_team_ids,source,created_by) VALUES($1,$2,$3,$4,$5,'config','config') ON CONFLICT (id) DO NOTHING`, d.ID, d.Team, d.Name, d.EmbeddingModel, shared)
		} else if c.model != d.EmbeddingModel && c.chunks > 0 {
			return fmt.Errorf("vector store %q holds vectors of %q; empty it before changing embedding_model", d.ID, c.model)
		}
		// An unchanged declaration writes nothing (its version stays).
		b.Queue(`UPDATE gateway_vector_stores SET team_id=$2,name=$3,embedding_model=$4,shared_team_ids=$5,source='config',version=version+1 WHERE id=$1 AND (team_id,name,embedding_model,shared_team_ids,source) IS DISTINCT FROM ($2,$3,$4,$5::text[],'config')`, d.ID, d.Team, d.Name, d.EmbeddingModel, shared)
	}
	if err = sendBatch(ctx, tx, b, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
