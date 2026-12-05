package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Streamed /v1/files uploads (streaming_file_uploads). Files are held
// by the gateway, in PostgreSQL, for batches, evaluations, fine-tuning and
// vector stores; they are not passed to a provider here. Without the flag
// the upload is read whole into memory (up to 50 MiB) before it is checked
// and stored. With it, the file part streams into 1 MiB chunks of one
// transaction while every check runs on the stream, so the memory an upload
// holds is bounded by a chunk and a line, not by the file. The size limit is
// enforced as the bytes arrive; a refused upload leaves nothing stored.

// streamedUploadSlots bounds concurrent streamed uploads per replica.
var streamedUploadSlots = make(chan struct{}, maxStreamedUploads)

// maxStreamedUploads is the per-replica cap of uploads in progress.
const maxStreamedUploads = 4

// utf8Stream checks that a byte stream is valid UTF-8 across write
// boundaries, holding at most one incomplete rune.
type utf8Stream struct {
	carry   [utf8.UTFMax]byte
	pending int
	invalid bool
}

func (u *utf8Stream) Write(p []byte) (int, error) {
	n := len(p)
	if u.invalid {
		return n, nil
	}
	for u.pending > 0 && len(p) > 0 {
		u.carry[u.pending] = p[0]
		u.pending++
		p = p[1:]
		if utf8.FullRune(u.carry[:u.pending]) {
			if r, size := utf8.DecodeRune(u.carry[:u.pending]); r == utf8.RuneError && size <= 1 || size != u.pending {
				u.invalid = true
				return n, nil
			}
			u.pending = 0
		} else if u.pending == utf8.UTFMax {
			u.invalid = true
			return n, nil
		}
	}
	if u.pending > 0 {
		// p ended inside the carried rune.
		return n, nil
	}
	cut := len(p)
	for j := len(p) - 1; j >= 0 && j >= len(p)-utf8.UTFMax+1; j-- {
		if utf8.RuneStart(p[j]) {
			if !utf8.FullRune(p[j:]) {
				cut = j
			}
			break
		}
	}
	if !utf8.Valid(p[:cut]) {
		u.invalid = true
		return n, nil
	}
	u.pending = copy(u.carry[:], p[cut:])
	return n, nil
}

func (u *utf8Stream) valid() bool { return !u.invalid && u.pending == 0 }

// lineStream splits a stream into lines for the line checks, holding at
// most one line of up to batchMaxLineBytes.
type lineStream struct {
	buf     []byte
	tooLong bool
	each    func([]byte)
}

func (l *lineStream) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		chunk := p
		if i >= 0 {
			chunk = p[:i]
		}
		if !l.tooLong {
			if len(l.buf)+len(chunk) > batchMaxLineBytes {
				l.tooLong, l.buf = true, nil
			} else {
				l.buf = append(l.buf, chunk...)
			}
		}
		if i < 0 {
			break
		}
		if !l.tooLong {
			l.each(bytes.TrimSuffix(l.buf, []byte("\r")))
		}
		l.buf = l.buf[:0]
		p = p[i+1:]
	}
	return n, nil
}

func (l *lineStream) close() {
	if !l.tooLong && len(l.buf) > 0 {
		l.each(l.buf)
	}
	l.buf = nil
}

// fineTuneStream is checkFineTuneFile on a stream.
type fineTuneStream struct {
	line, examples int
	err            error
}

func (f *fineTuneStream) check(line []byte) {
	f.line++
	if f.err != nil {
		return
	}
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return
	}
	var example map[string]json.RawMessage
	if json.Unmarshal(line, &example) != nil {
		f.err = errors.New("line " + strconv.Itoa(f.line) + " is not a JSON object")
		return
	}
	f.examples++
}

// uploadFileStreaming is uploadFile with the file part streamed to storage.
// It answers the same statuses and errors for the same inputs, except that a
// fine-tune file with a line longer than 4 MiB is refused, since a line is
// the one thing it holds whole.
func (s *Server) uploadFileStreaming(w http.ResponseWriter, r *http.Request, k *config.Key, reader *multipart.Reader) {
	// Each streamed upload holds one database connection and transaction
	// while the client sends; a small per-replica cap keeps slow clients
	// from taking the pool the request path needs.
	select {
	case streamedUploadSlots <- struct{}{}:
		defer func() { <-streamedUploadSlots }()
	default:
		w.Header().Set("Retry-After", "5")
		// gateway:problem-policy bounded local upload admission intentionally refuses work
		problem(w, 503, "uploads_busy", "Too many file uploads in progress on this replica; retry shortly")
		return
	}
	upload, err := s.store.BeginFileUpload(r.Context(), store.File{ID: "file-" + corekit.RandomHex(12), TeamID: k.Team, KeyID: k.ID, ExpiresAt: time.Now().Add(fileRetention)})
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	defer upload.Abort()
	var purpose, filename string
	var text utf8Stream
	var tune fineTuneStream
	batch := newBatchFileParser(s.current(r), k, "", false)
	var batchErr error
	lines := &lineStream{each: func(line []byte) {
		tune.check(line)
		if batchErr == nil {
			batchErr = batch.line(line)
		}
	}}
	seenFile := false
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			problem(w, 413, "request_too_large", "Files are limited to 50 MiB")
			return
		}
		switch part.FormName() {
		case "purpose":
			b, _ := io.ReadAll(io.LimitReader(part, 64))
			purpose = strings.TrimSpace(string(b))
		case "file":
			if seenFile {
				// The buffered path kept the last file part; a streamed one
				// cannot unwrite the first.
				problem(w, 400, "invalid_request", "a single file part is required")
				return
			}
			seenFile = true
			filename = part.FileName()
			written, err := io.Copy(io.MultiWriter(upload, &text, lines), io.LimitReader(part, fileMaxBytes+1))
			if err != nil {
				if storeErr := upload.Err(); storeErr != nil {
					s.evalProblem(w, r, storeErr)
					return
				}
				// A body read failure, the request limit included, answers
				// as the buffered path does.
				problem(w, 413, "request_too_large", "Files are limited to 50 MiB")
				return
			}
			if written > fileMaxBytes {
				problem(w, 413, "request_too_large", "Files are limited to 50 MiB")
				return
			}
		}
	}
	lines.close()
	fineTune := purpose == "fine-tune" && config.InferenceEnabled(s.current(r).Features, "fine_tuning")
	if purpose != "batch" && purpose != "evals" && purpose != "user_data" && purpose != "assistants" && !fineTune {
		problem(w, 400, "invalid_request", "purpose must be batch, evals, user_data, assistants or, with fine_tuning, fine-tune")
		return
	}
	binaryOK := (purpose == "assistants" || purpose == "user_data") && ocrMediaType(filename) != ""
	if upload.Size() == 0 || (!binaryOK && !text.valid()) || filename == "" || len(filename) > 255 {
		problem(w, 400, "invalid_request", "a non-empty file with a name is required; only PDF and images may be binary")
		return
	}
	if purpose == "batch" {
		if batchErr == nil && lines.tooLong {
			batchErr = errBatchLineTooLong
		}
		if batchErr == nil {
			_, _, batchErr = batch.finish()
		}
		if batchErr != nil {
			problem(w, 400, "invalid_batch_file", batchErr.Error())
			return
		}
	}
	if fineTune {
		err := tune.err
		if err == nil && lines.tooLong {
			err = errors.New("file has a line longer than 4 MiB")
		}
		if err == nil && tune.examples == 0 {
			err = errors.New("file has no examples")
		}
		if err != nil {
			problem(w, 400, "invalid_fine_tune_file", err.Error())
			return
		}
	}
	f, err := upload.Commit(filename, purpose)
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, fileObject(f))
}
