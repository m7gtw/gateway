package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A response under net/http's 2 KiB buffer must reach the client before the
// deferred usage write runs, and that write must still happen. The usage
// table is locked so the write blocks: the client must get the whole answer
// while it is blocked, and the row must appear once the lock is released.
func TestSmallResponseReachesClientBeforeUsageWritePostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["usage_analytics"] = true })
	s.SetStore(db, 0)
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	count := func() int {
		var n int
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	lock, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close(ctx)
	tx, err := lock.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE gateway_usage_events IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest("POST", gateway.URL+"/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
	request.Header.Set("Authorization", "Bearer "+testToken)
	request.Header.Set("Content-Type", "application/json")
	started := time.Now()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	elapsed := time.Since(started)
	if err != nil || response.StatusCode != 200 || !strings.Contains(string(body), `"content":"ok"`) {
		t.Fatalf("response %d %s %v", response.StatusCode, body, err)
	}
	// The usage write waits up to 1.5 s on the lock; the answer must not.
	if elapsed > time.Second {
		t.Fatalf("small answer waited for the deferred database write: %v", elapsed)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for count() == before {
		if time.Now().After(deadline) {
			t.Fatal("usage write lost after the early flush")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestStatusWriterHeldBody(t *testing.T) {
	hold := func() bool { return true }
	// A small body is held, then sent whole with its length.
	rec := httptest.NewRecorder()
	w := &statusWriter{ResponseWriter: rec, holdBody: hold}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(201)
	_, _ = w.Write([]byte(`{"a":`))
	_, _ = w.Write([]byte(`1}`))
	if rec.Body.Len() != 0 || rec.Flushed {
		t.Fatal("held body reached the client before completion")
	}
	w.completeHeld()
	if rec.Code != 201 || rec.Body.String() != `{"a":1}` || rec.Header().Get("Content-Length") != "7" || !rec.Flushed || w.status != 201 {
		t.Fatalf("completed: %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
	w.completeHeld() // idempotent
	if rec.Body.String() != `{"a":1}` {
		t.Fatal("body sent twice")
	}
	// Above the limit the body passes through, without an invented length.
	rec = httptest.NewRecorder()
	w = &statusWriter{ResponseWriter: rec, holdBody: hold}
	big := strings.Repeat("x", heldBodyLimit+1)
	if n, err := w.Write([]byte(big)); n != len(big) || err != nil {
		t.Fatal(n, err)
	}
	w.completeHeld()
	if rec.Body.Len() != len(big) || rec.Header().Get("Content-Length") != "" {
		t.Fatal("large body framing changed")
	}
	// A flush (a stream) ends holding at once.
	rec = httptest.NewRecorder()
	w = &statusWriter{ResponseWriter: rec, holdBody: hold}
	_, _ = w.Write([]byte("data: x\n\n"))
	if err := http.NewResponseController(w).Flush(); err != nil {
		t.Fatal(err)
	}
	if rec.Body.String() != "data: x\n\n" || !rec.Flushed {
		t.Fatal("stream held back")
	}
	_, _ = w.Write([]byte("data: y\n\n"))
	w.completeHeld()
	if rec.Body.String() != "data: x\n\ndata: y\n\n" || rec.Header().Get("Content-Length") != "" {
		t.Fatal("stream framing changed")
	}
	// Bodiless statuses and responses without deferred writes are not held.
	for _, tc := range []struct {
		status int
		hold   func() bool
	}{{204, hold}, {304, hold}, {200, func() bool { return false }}, {200, nil}} {
		rec = httptest.NewRecorder()
		w = &statusWriter{ResponseWriter: rec, holdBody: tc.hold}
		w.WriteHeader(tc.status)
		if w.holding || !rec.Flushed && rec.Code != tc.status {
			t.Fatalf("status %d held", tc.status)
		}
	}
	// A client write failure on completion is recorded.
	w = &statusWriter{ResponseWriter: durableReviewFailureWriter{httptest.NewRecorder()}, holdBody: hold}
	_, _ = w.Write([]byte("x"))
	w.completeHeld()
	if !w.writeFailed {
		t.Fatal("failed completion not recorded")
	}
}

// Requests without deferred database work keep their framing: nothing is
// flushed early, so the server still sets Content-Length.
func TestResponsesWithoutDeferredWritesKeepContentLength(t *testing.T) {
	s := fixture(t)
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	response, err := http.Get(gateway.URL + "/health/live")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.ContentLength < 0 || len(response.TransferEncoding) != 0 {
		t.Fatalf("framing changed: length=%d encoding=%v", response.ContentLength, response.TransferEncoding)
	}
}
