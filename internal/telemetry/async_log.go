package telemetry

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
)

// Asynchronous log writing (logging.write_mode: async). Encoding a
// JSON record and writing it to stdout used to happen on the goroutine that
// logged it, behind the JSON handler's mutex: one serialization point every
// request crossed for its request line. LogQueue moves that work to one
// worker goroutine:
//
//   - Order: every record goes through one FIFO queue to one worker, so the
//     stream keeps the order in which records were logged (per goroutine,
//     and therefore per request).
//   - Bound and backpressure: the queue holds a fixed number of records.
//     When it is full the caller waits for room; nothing is dropped.
//   - Ownership: a record whose attributes are all immutable scalars
//     (strings, numbers, booleans, durations, times) is queued and the
//     caller goes on. A record with any other value (an error, a map, a
//     struct, a LogValuer, a group) may point at memory the caller changes
//     later, and formatting it may run the caller's code (Error, String,
//     MarshalJSON, LogValue). For such a record, and for every record at
//     Error level or above, the caller queues a barrier, waits until the
//     worker has written everything queued before it, and then encodes and
//     writes the record itself, on its own goroutine, before Handle
//     returns: its values are never read elsewhere, code it runs may log
//     again without deadlock, and an error line is on the stream before the
//     caller goes on.
//   - Shutdown: Close stops intake and waits, within its context, for the
//     worker to write every accepted record. A record logged after Close is
//     written on the caller's goroutine once the worker has finished, so it
//     is neither lost nor written ahead of an earlier one.
//
// Level filtering (Enabled) and the context correlation fields run on the
// caller's goroutine, before the queue, as they did. The queued and the
// direct handlers write to the same stream, which must serialize writes
// (a SyncWriter).

// LogQueueCapacity is the number of records the queue holds.
const LogQueueCapacity = 1024

// logBatchBytes bounds the worker's write buffer.
const logBatchBytes = 32 << 10

// LogQueue is the queue and worker shared by every AsyncHandler made from
// one NewLogQueue (the logger and the loggers derived from it with With or
// WithGroup).
type LogQueue struct {
	jobs chan logJob
	// gate orders Handle against Close: a send happens under the read lock,
	// and Close takes the write lock before it closes the channel. closing
	// is closed first, so a sender waiting for room gives up the lock.
	gate      sync.RWMutex
	closed    bool
	closing   chan struct{}
	closeOnce sync.Once
	done      chan struct{}
	out       *LineBatchWriter
	// waits counts records whose caller found the queue full and waited.
	waits atomic.Uint64
	// pending counts records accepted and not yet written.
	pending atomic.Int64
	// failed counts queued records whose handler panicked (no handler the
	// gateway installs panics on a scalar record).
	failed atomic.Uint64
}

type logJob struct {
	h   slog.Handler
	ctx context.Context
	rec slog.Record
	// barrier, when set, marks no record: the worker flushes and closes it,
	// and the waiting caller writes its own record.
	barrier chan struct{}
}

// NewLogQueue starts the worker. out is the batching writer the queued
// handlers write to; the worker flushes it whenever the queue is empty, so
// a line waits only while more lines are queued behind it.
func NewLogQueue(out *LineBatchWriter) *LogQueue {
	q := &LogQueue{jobs: make(chan logJob, LogQueueCapacity), closing: make(chan struct{}), done: make(chan struct{}), out: out}
	go q.run()
	return q
}

// Handler wraps a pair of handlers built the same way: queued writes to the
// queue's LineBatchWriter and is used only by the worker; direct writes to
// the stream itself and is used by callers that write their own record.
func (q *LogQueue) Handler(queued, direct slog.Handler) slog.Handler {
	return &AsyncHandler{queued: queued, direct: direct, q: q}
}

// Waits is the number of records whose caller waited for room in the queue.
func (q *LogQueue) Waits() uint64 { return q.waits.Load() }

// Failed is the number of queued records whose handler panicked.
func (q *LogQueue) Failed() uint64 { return q.failed.Load() }

func (q *LogQueue) run() {
	for job := range q.jobs {
		if job.barrier != nil {
			q.flush()
			close(job.barrier)
		} else {
			q.write(job)
			if len(q.jobs) == 0 {
				q.flush()
			}
		}
		q.pending.Add(-1)
	}
	q.flush()
	close(q.done)
}

func (q *LogQueue) write(job logJob) {
	defer func() {
		if p := recover(); p != nil {
			q.failed.Add(1)
		}
	}()
	_ = job.h.Handle(job.ctx, job.rec)
}

func (q *LogQueue) flush() {
	if q.out != nil {
		_ = q.out.Flush()
	}
}

// Close stops intake and waits, until ctx ends, for the worker to write
// what it accepted. It returns the number of accepted records not written
// when ctx ended (the worker is stuck in a write); zero otherwise.
func (q *LogQueue) Close(ctx context.Context) int64 {
	q.closeOnce.Do(func() {
		close(q.closing)
		q.gate.Lock()
		q.closed = true
		close(q.jobs)
		q.gate.Unlock()
	})
	select {
	case <-q.done:
		return 0
	case <-ctx.Done():
		return q.pending.Load()
	}
}

// enqueue hands job to the worker; false means the queue closed and the
// caller writes its record itself, after the worker has finished.
func (q *LogQueue) enqueue(job logJob) bool {
	q.gate.RLock()
	defer q.gate.RUnlock()
	if q.closed {
		return false
	}
	q.pending.Add(1)
	select {
	case q.jobs <- job:
		return true
	default:
	}
	q.waits.Add(1)
	select {
	case q.jobs <- job:
		return true
	case <-q.closing:
		q.pending.Add(-1)
		return false
	}
}

func (h *AsyncHandler) handle(ctx context.Context, r slog.Record) error {
	q := h.q
	if r.Level < slog.LevelError && detachedRecord(r) {
		// The record outlives Handle: it must share nothing with the caller's.
		if q.enqueue(logJob{h: h.queued, ctx: ctx, rec: r.Clone()}) {
			return nil
		}
		<-q.done
		return h.direct.Handle(ctx, r)
	}
	barrier := make(chan struct{})
	if q.enqueue(logJob{barrier: barrier}) {
		<-barrier
	} else {
		<-q.done
	}
	return h.direct.Handle(ctx, r)
}

// detachedRecord reports whether every attribute of r is an immutable
// scalar, so the record can be written after Handle returns.
func detachedRecord(r slog.Record) bool {
	ok := true
	r.Attrs(func(a slog.Attr) bool {
		if !scalarValue(a.Value) {
			ok = false
		}
		return ok
	})
	return ok
}

func scalarValue(v slog.Value) bool {
	switch v.Kind() {
	case slog.KindString, slog.KindInt64, slog.KindUint64, slog.KindFloat64, slog.KindBool, slog.KindDuration, slog.KindTime:
		return true
	case slog.KindAny:
		// An empty attribute (slog.Attr{}) carries nothing; handlers drop it.
		return v.Any() == nil
	}
	return false
}

// AsyncHandler hands records to a LogQueue's worker.
type AsyncHandler struct {
	queued, direct slog.Handler
	q              *LogQueue
}

func (h *AsyncHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.direct.Enabled(ctx, level)
}

func (h *AsyncHandler) Handle(ctx context.Context, r slog.Record) error {
	return h.handle(ctx, r)
}

// WithAttrs and WithGroup run on the caller's goroutine, so the bound
// values are encoded before any record is queued.
func (h *AsyncHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &AsyncHandler{queued: h.queued.WithAttrs(attrs), direct: h.direct.WithAttrs(attrs), q: h.q}
}

func (h *AsyncHandler) WithGroup(name string) slog.Handler {
	return &AsyncHandler{queued: h.queued.WithGroup(name), direct: h.direct.WithGroup(name), q: h.q}
}

// LineBatchWriter collects whole lines and writes them in batches. Each
// Write call from a handler is one record ending in a newline; a batch is
// written to the underlying writer only at a record boundary, and a record
// larger than the buffer is written on its own, so no record is ever split
// across two writes (the stream is shared with the direct handler and maybe
// the request events through a SyncWriter). Only the queue's worker writes
// to it; it is not safe for concurrent use.
type LineBatchWriter struct {
	w   io.Writer
	buf []byte
}

func NewLineBatchWriter(w io.Writer) *LineBatchWriter {
	return &LineBatchWriter{w: w, buf: make([]byte, 0, logBatchBytes)}
}

func (b *LineBatchWriter) Write(p []byte) (int, error) {
	if len(b.buf)+len(p) > cap(b.buf) {
		if err := b.Flush(); err != nil {
			return 0, err
		}
		if len(p) > cap(b.buf) {
			return b.w.Write(p)
		}
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

// Flush writes the buffered lines. A failed write loses that batch, as a
// failed direct write lost its line.
func (b *LineBatchWriter) Flush() error {
	if len(b.buf) == 0 {
		return nil
	}
	_, err := b.w.Write(b.buf)
	b.buf = b.buf[:0]
	if err != nil {
		return fmt.Errorf("log write: %w", err)
	}
	return nil
}
