package telemetry

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockedBuffer is a stream that records each Write call.
type lockedBuffer struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	writes [][]byte
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.writes = append(b.writes, append([]byte(nil), p...))
	return b.buf.Write(p)
}

func (b *lockedBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []map[string]any
	scanner := bufio.NewScanner(bytes.NewReader(b.buf.Bytes()))
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var line map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("not one JSON record per line: %q", scanner.Text())
		}
		out = append(out, line)
	}
	return out
}

// gatedWriter blocks every Write until release is closed.
type gatedWriter struct {
	release chan struct{}
	entered chan struct{}
	once    sync.Once
	out     *lockedBuffer
}

func (g *gatedWriter) Write(p []byte) (int, error) {
	g.once.Do(func() { close(g.entered) })
	<-g.release
	return g.out.Write(p)
}

// asyncLogger is the main wiring: the queued handler writes to the batch,
// the direct one to the stream itself.
func asyncLogger(stream io.Writer, w *LineBatchWriter, q *LogQueue) *slog.Logger {
	return slog.New(NewContextHandler(q.Handler(slog.NewJSONHandler(w, nil), slog.NewJSONHandler(stream, nil))))
}

// Every record is written, once, in the order each goroutine logged it, and
// whole: each underlying write is a sequence of complete lines.
func TestAsyncLogKeepsOrderAndWritesWholeLines(t *testing.T) {
	out := &lockedBuffer{}
	batch := NewLineBatchWriter(out)
	q := NewLogQueue(batch)
	log := asyncLogger(out, batch, q)
	const goroutines, each = 8, 2000
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				log.LogAttrs(context.Background(), slog.LevelInfo, "request", slog.Int("g", g), slog.Int("i", i), slog.String("pad", strings.Repeat("x", i%300)))
			}
		}()
	}
	wg.Wait()
	if pending := q.Close(context.Background()); pending != 0 {
		t.Fatal("pending after close", pending)
	}
	next := map[int]int{}
	lines := out.lines(t)
	if len(lines) != goroutines*each {
		t.Fatalf("wrote %d of %d records", len(lines), goroutines*each)
	}
	for _, line := range lines {
		g, i := int(line["g"].(float64)), int(line["i"].(float64))
		if i != next[g] {
			t.Fatalf("goroutine %d: record %d after %d", g, i, next[g]-1)
		}
		next[g]++
	}
	for _, w := range out.writes {
		if len(w) == 0 || w[len(w)-1] != '\n' || len(w) > logBatchBytes && bytes.Count(w, []byte{'\n'}) != 1 {
			t.Fatalf("write is not whole lines: %d bytes", len(w))
		}
	}
	if len(out.writes) >= len(lines) {
		t.Fatalf("no batching: %d writes for %d records", len(out.writes), len(lines))
	}
}

// A full queue makes the caller wait; nothing is dropped, and the caller
// is released as soon as the stream takes records again.
func TestAsyncLogBackpressureNeverDrops(t *testing.T) {
	out := &lockedBuffer{}
	gate := &gatedWriter{release: make(chan struct{}), entered: make(chan struct{}), out: out}
	batch := NewLineBatchWriter(gate)
	q := NewLogQueue(batch)
	log := asyncLogger(gate, batch, q)
	log.Info("first")
	<-gate.entered // the worker is stuck writing the first record
	total := LogQueueCapacity + 50
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range total {
			log.Info("queued", "i", i)
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for q.Waits() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	select {
	case <-done:
		t.Fatal("the producer did not wait on a full queue")
	default:
	}
	if q.Waits() == 0 {
		t.Fatal("no wait counted")
	}
	close(gate.release)
	<-done
	if pending := q.Close(context.Background()); pending != 0 {
		t.Fatal("pending after close", pending)
	}
	lines := out.lines(t)
	if len(lines) != total+1 {
		t.Fatalf("wrote %d of %d records", len(lines), total+1)
	}
	for i, line := range lines[1:] {
		if int(line["i"].(float64)) != i {
			t.Fatalf("record %d out of order", i)
		}
	}
}

// A record with a value the caller may change (a map, a struct pointer, an
// error) is written before Handle returns: the output has the value at log
// time, and the race detector sees no concurrent read.
func TestAsyncLogWaitsForRecordsWithMutableValues(t *testing.T) {
	out := &lockedBuffer{}
	batch := NewLineBatchWriter(out)
	q := NewLogQueue(batch)
	log := asyncLogger(out, batch, q)
	settings := map[string]int{"limit": 1}
	log.Info("scalar before", "n", 1)
	log.Info("settings", "settings", settings, "error", errors.New("boom"))
	// Written already, with everything queued before it.
	got := out.lines(t)
	if len(got) != 2 || got[0]["msg"] != "scalar before" || got[1]["msg"] != "settings" {
		t.Fatalf("not written in order before return: %v", got)
	}
	settings["limit"] = 2
	if v := got[1]["settings"].(map[string]any)["limit"]; v != float64(1) {
		t.Fatal("value read after Handle returned", v)
	}
	q.Close(context.Background())
}

func TestAsyncLogDetachedRecords(t *testing.T) {
	for _, tc := range []struct {
		attrs    []slog.Attr
		detached bool
	}{
		{[]slog.Attr{slog.String("a", "b"), slog.Int("n", 1), slog.Int64("m", 2), slog.Uint64("u", 3), slog.Float64("f", 1.5), slog.Bool("ok", true), slog.Duration("d", time.Second), slog.Time("t", time.Now())}, true},
		{[]slog.Attr{slog.String("a", "b"), {}}, true}, // an empty optional attribute
		{[]slog.Attr{slog.Any("err", errors.New("x"))}, false},
		{[]slog.Attr{slog.Any("m", map[string]int{})}, false},
		{[]slog.Attr{slog.Group("g", slog.String("a", "b"))}, false},
		{[]slog.Attr{slog.Any("v", slog.StringValue("x"))}, true}, // Any normalizes known kinds
		{[]slog.Attr{slog.Any("p", &struct{}{})}, false},
	} {
		r := slog.NewRecord(time.Now(), slog.LevelInfo, "m", 0)
		r.AddAttrs(tc.attrs...)
		if got := detachedRecord(r); got != tc.detached {
			t.Fatalf("%v: detached=%v", tc.attrs, got)
		}
	}
}

// Close writes every accepted record; a record logged after Close is
// written directly, after them, and nothing is lost.
func TestAsyncLogCloseFlushesThenWritesDirectly(t *testing.T) {
	out := &lockedBuffer{}
	batch := NewLineBatchWriter(out)
	q := NewLogQueue(batch)
	log := asyncLogger(out, batch, q)
	for i := range 100 {
		log.Info("before", "i", i)
	}
	if pending := q.Close(context.Background()); pending != 0 {
		t.Fatal("pending", pending)
	}
	if n := len(out.lines(t)); n != 100 {
		t.Fatalf("close flushed %d of 100", n)
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			log.Info("after", "i", i)
		}()
	}
	wg.Wait()
	if n := len(out.lines(t)); n != 104 {
		t.Fatalf("after close: %d of 104", n)
	}
	if q.Close(context.Background()) != 0 {
		t.Fatal("second close")
	}
}

// Close is bounded: with the stream stuck, it returns when its context ends
// and reports what is still queued.
func TestAsyncLogCloseIsBounded(t *testing.T) {
	out := &lockedBuffer{}
	gate := &gatedWriter{release: make(chan struct{}), entered: make(chan struct{}), out: out}
	batch := NewLineBatchWriter(gate)
	q := NewLogQueue(batch)
	log := asyncLogger(gate, batch, q)
	for i := range 10 {
		log.Info("stuck", "i", i)
	}
	<-gate.entered
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if pending := q.Close(ctx); pending < 1 {
		t.Fatal("stuck stream reported no pending records", pending)
	}
	close(gate.release)
	<-q.done
	if n := len(out.lines(t)); n != 10 {
		t.Fatalf("released stream got %d of 10", n)
	}
}

// Level filtering and the context correlation fields happen before the
// queue, with the caller's level and span.
func TestAsyncLogKeepsLevelAndContextFields(t *testing.T) {
	out := &lockedBuffer{}
	batch := NewLineBatchWriter(out)
	q := NewLogQueue(batch)
	level := new(slog.LevelVar)
	level.Set(slog.LevelWarn)
	log := slog.New(NewContextHandler(q.Handler(slog.NewJSONHandler(batch, &slog.HandlerOptions{Level: level}), slog.NewJSONHandler(out, &slog.HandlerOptions{Level: level}))))
	span := NewRoot("")
	span.RequestID = "req-1"
	ctx := ContextWithSpan(context.Background(), span)
	log.InfoContext(ctx, "filtered")
	log.With("component", "c").WarnContext(ctx, "kept", "n", 1)
	q.Close(context.Background())
	lines := out.lines(t)
	if len(lines) != 1 || lines[0]["msg"] != "kept" || lines[0]["request_id"] != "req-1" || lines[0]["trace_id"] != span.TraceID || lines[0]["component"] != "c" {
		t.Fatalf("lines = %v", lines)
	}
}

// A record the caller writes itself panics on the caller's goroutine, as it
// did when the handler ran there; a queued one is counted.
func TestAsyncLogPanics(t *testing.T) {
	batch := NewLineBatchWriter(&lockedBuffer{})
	q := NewLogQueue(batch)
	log := slog.New(q.Handler(panicHandler{}, panicHandler{}))
	log.Info("queued", "n", 1)
	deadline := time.Now().Add(5 * time.Second)
	for q.Failed() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if q.Failed() != 1 {
		t.Fatal("queued handler failure not counted")
	}
	defer q.Close(context.Background())
	defer func() {
		if p := recover(); fmt.Sprint(p) != "handler panic" {
			t.Fatal("panic not propagated", p)
		}
	}()
	log.Info("m", "err", errors.New("x"))
}

type panicHandler struct{}

func (panicHandler) Enabled(context.Context, slog.Level) bool  { return true }
func (panicHandler) Handle(context.Context, slog.Record) error { panic("handler panic") }
func (h panicHandler) WithAttrs([]slog.Attr) slog.Handler      { return h }
func (h panicHandler) WithGroup(string) slog.Handler           { return h }

func TestLineBatchWriterNeverSplitsARecord(t *testing.T) {
	out := &lockedBuffer{}
	b := NewLineBatchWriter(out)
	small := []byte(strings.Repeat("a", 100) + "\n")
	big := []byte(strings.Repeat("b", logBatchBytes+10) + "\n")
	for range 400 {
		if _, err := b.Write(small); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.Write(big); err != nil {
		t.Fatal(err)
	}
	if err := b.Flush(); err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, w := range out.writes {
		if len(w) == 0 || w[len(w)-1] != '\n' {
			t.Fatal("partial record written")
		}
		if len(w) > logBatchBytes && !bytes.Equal(w, big) {
			t.Fatal("batch larger than the buffer")
		}
		total += len(w)
	}
	if total != 400*len(small)+len(big) {
		t.Fatal("bytes lost", total)
	}
}

// Close stays bounded with the stream stuck and a producer waiting on the
// full queue: the producer gives up its place, Close returns at its
// deadline, and the producer's record is written once the stream moves.
func TestAsyncLogCloseIsBoundedWithAFullQueue(t *testing.T) {
	out := &lockedBuffer{}
	gate := &gatedWriter{release: make(chan struct{}), entered: make(chan struct{}), out: out}
	batch := NewLineBatchWriter(gate)
	q := NewLogQueue(batch)
	log := asyncLogger(gate, batch, q)
	log.Info("first")
	<-gate.entered
	total := LogQueueCapacity + 20
	produced := make(chan struct{})
	go func() {
		defer close(produced)
		for i := range total {
			log.Info("queued", "i", i)
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for q.Waits() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if pending := q.Close(ctx); pending < 1 {
		t.Fatal("no pending records reported", pending)
	}
	if time.Since(started) > 2*time.Second {
		t.Fatal("Close did not honour its context")
	}
	close(gate.release)
	<-produced
	if n := len(out.lines(t)); n != total+1 {
		t.Fatalf("wrote %d of %d records", n, total+1)
	}
}

// Code that runs while a record is formatted (an error's Error method
// here) may log again, as in sync mode: no deadlock, and both lines land.
func TestAsyncLogReentrantLogging(t *testing.T) {
	out := &lockedBuffer{}
	batch := NewLineBatchWriter(out)
	q := NewLogQueue(batch)
	log := asyncLogger(out, batch, q)
	inner := reentrantError{log: log}
	done := make(chan struct{})
	go func() {
		defer close(done)
		log.Info("outer", "error", inner)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("re-entrant logging deadlocked")
	}
	q.Close(context.Background())
	msgs := map[string]int{}
	for _, line := range out.lines(t) {
		msgs[line["msg"].(string)]++
	}
	if msgs["outer"] != 1 || msgs["inner scalar"] != 1 || msgs["inner map"] != 1 {
		t.Fatalf("lines %v", msgs)
	}
}

type reentrantError struct{ log *slog.Logger }

func (e reentrantError) Error() string {
	e.log.Info("inner scalar", "n", 1)
	e.log.Info("inner map", "m", map[string]int{"a": 1})
	return "reentrant"
}

// An Error record is on the stream before Handle returns, whatever its
// attributes, after everything logged before it.
func TestAsyncLogErrorRecordsAreWrittenBeforeReturn(t *testing.T) {
	out := &lockedBuffer{}
	batch := NewLineBatchWriter(out)
	q := NewLogQueue(batch)
	log := asyncLogger(out, batch, q)
	for i := range 50 {
		log.Info("before", "i", i)
	}
	log.Error("failed", "stage", "x")
	lines := out.lines(t)
	if len(lines) != 51 || lines[50]["msg"] != "failed" {
		t.Fatalf("error line not written in order before return: %d lines", len(lines))
	}
	q.Close(context.Background())
}
