package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// FileChunkBytes is the size of one stored chunk of a streamed upload
// (streaming_file_uploads): the most an upload buffers in memory.
const FileChunkBytes = 1 << 20

func migrateFileChunks(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=180)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_files ADD COLUMN chunked BOOLEAN NOT NULL DEFAULT false;
CREATE TABLE gateway_file_chunks(
 file_id TEXT NOT NULL REFERENCES gateway_files(id) ON DELETE CASCADE,
 seq INTEGER NOT NULL CHECK(seq>=0),
 data BYTEA NOT NULL CHECK(octet_length(data) BETWEEN 1 AND 1048576),
 PRIMARY KEY(file_id,seq));
INSERT INTO gateway_schema_migrations(version) VALUES(180)`)
	return e
}

// FileUpload streams one file into chunks inside one transaction: nothing
// is visible until Commit, and Abort (or a failed write) leaves nothing.
// It buffers at most one chunk, so its memory does not grow with the file.
type FileUpload struct {
	ctx  context.Context
	tx   pgx.Tx
	id   string
	seq  int
	size int
	buf  []byte
	err  error
}

var ErrFileUploadClosed = errors.New("file upload closed")

// BeginFileUpload opens the transaction and writes the file's row, hidden
// from readers until Commit names it; its filename and purpose are set at
// Commit, since a multipart form may send them after the file.
func (s *Store) BeginFileUpload(ctx context.Context, f File) (*FileUpload, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_files(id,team_id,key_id,filename,purpose,bytes,content,expires_at,chunked) VALUES($1,$2,$3,'','user_data',0,''::bytea,$4,true)`, f.ID, f.TeamID, f.KeyID, f.ExpiresAt); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return &FileUpload{ctx: ctx, tx: tx, id: f.ID, buf: make([]byte, 0, FileChunkBytes)}, nil
}

// Write buffers p and stores every full chunk.
func (u *FileUpload) Write(p []byte) (int, error) {
	if u.err != nil {
		return 0, u.err
	}
	n := len(p)
	for len(p) > 0 {
		take := FileChunkBytes - len(u.buf)
		if take > len(p) {
			take = len(p)
		}
		u.buf = append(u.buf, p[:take]...)
		p = p[take:]
		if len(u.buf) == FileChunkBytes {
			if err := u.flush(); err != nil {
				return 0, err
			}
		}
	}
	return n, nil
}

func (u *FileUpload) flush() error {
	if len(u.buf) == 0 {
		return nil
	}
	if _, err := u.tx.Exec(u.ctx, `INSERT INTO gateway_file_chunks(file_id,seq,data) VALUES($1,$2,$3)`, u.id, u.seq, u.buf); err != nil {
		u.err = err
		return err
	}
	u.seq++
	u.size += len(u.buf)
	u.buf = u.buf[:0]
	return nil
}

// Err is the storage error that stopped the upload, if any.
func (u *FileUpload) Err() error {
	if u.err == ErrFileUploadClosed {
		return nil
	}
	return u.err
}

// Size is how many bytes were written so far.
func (u *FileUpload) Size() int { return u.size + len(u.buf) }

// Commit stores the last chunk, names the file and makes it visible.
func (u *FileUpload) Commit(filename, purpose string) (File, error) {
	if u.err != nil {
		return File{}, u.err
	}
	if err := u.flush(); err != nil {
		_ = u.tx.Rollback(u.ctx)
		return File{}, err
	}
	u.err = ErrFileUploadClosed
	var f File
	err := u.tx.QueryRow(u.ctx, `UPDATE gateway_files SET filename=$2,purpose=$3,bytes=$4 WHERE id=$1 RETURNING id,team_id,key_id,filename,purpose,bytes,created_at,expires_at`, u.id, filename, purpose, u.size).Scan(&f.ID, &f.TeamID, &f.KeyID, &f.Filename, &f.Purpose, &f.Bytes, &f.CreatedAt, &f.ExpiresAt)
	if err != nil {
		_ = u.tx.Rollback(u.ctx)
		return f, err
	}
	return f, u.tx.Commit(u.ctx)
}

// Abort discards the upload.
func (u *FileUpload) Abort() {
	if u.err == ErrFileUploadClosed {
		return
	}
	u.err = ErrFileUploadClosed
	_ = u.tx.Rollback(context.WithoutCancel(u.ctx))
}
