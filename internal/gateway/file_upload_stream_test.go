package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/store"
)

func TestUTF8StreamAcrossWriteBoundaries(t *testing.T) {
	samples := [][]byte{[]byte("plain ascii"), []byte("acentuação e 日本語 e 🎉 emoji"), {0xff, 'a'}, []byte("bad \xc3"), []byte("trunc \xe6\x97"), {0xed, 0xa0, 0x80}}
	for _, sample := range samples {
		for size := 1; size <= len(sample); size++ {
			var u utf8Stream
			for i := 0; i < len(sample); i += size {
				end := i + size
				if end > len(sample) {
					end = len(sample)
				}
				_, _ = u.Write(sample[i:end])
			}
			if u.valid() != utf8.Valid(sample) {
				t.Fatalf("%q split by %d: stream %v, whole %v", sample, size, u.valid(), utf8.Valid(sample))
			}
		}
	}
}

func TestLineStreamSplitsLikeTheScanner(t *testing.T) {
	var got []string
	l := &lineStream{each: func(b []byte) { got = append(got, string(b)) }}
	for _, part := range []string{"a\r", "\nbc", "", "\n\nd"} {
		_, _ = l.Write([]byte(part))
	}
	l.close()
	if strings.Join(got, "|") != "a|bc||d" {
		t.Fatalf("lines %q", got)
	}
	long := &lineStream{each: func([]byte) {}}
	_, _ = long.Write(bytes.Repeat([]byte("x"), batchMaxLineBytes+1))
	if !long.tooLong || cap(long.buf) > batchMaxLineBytes+1 {
		t.Fatal("over-long line kept")
	}
}

func TestStreamedFileUploadsPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := fakeModelAndJudge(t, &calls)
	s, db, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	conn := reviewQuotaConnection(t, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	editLiveConfig(s, func(cfg *liveConfig) {
		cfg.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		cfg.Features["batches"] = true
	})
	var team store.Team
	_ = json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Files"}`).Body.Bytes(), &team)
	var k struct {
		Secret string
	}
	_ = json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"files","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["batches:write"]}`).Body.Bytes(), &k)
	if k.Secret == "" {
		t.Fatal("no key")
	}
	form := func(purpose string, content io.Reader, purposeFirst bool) (io.Reader, string) {
		pr, pw := io.Pipe()
		mw := multipart.NewWriter(pw)
		go func() {
			if purposeFirst {
				_ = mw.WriteField("purpose", purpose)
			}
			fw, _ := mw.CreateFormFile("file", "data.jsonl")
			_, _ = io.Copy(fw, content)
			if !purposeFirst {
				_ = mw.WriteField("purpose", purpose)
			}
			_ = pw.CloseWithError(mw.Close())
		}()
		return pr, mw.FormDataContentType()
	}
	upload := func(body io.Reader, contentType string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/files", body)
		r.Header.Set("Authorization", "Bearer "+k.Secret)
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	files := func() int {
		var n int
		if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_files WHERE team_id=$1`, team.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	_ = db

	// The peak heap of a 48 MiB upload, buffered and streamed, measured in
	// a process of its own: the heap is the whole process's, and in
	// the suite's process earlier tests' gateways keep working and keep
	// their memory, which raises the collector's goal and lets their
	// garbage and the upload's pile up in a sample (20.2 and more under a
	// parallel load). Alone the process holds only this upload's gateway.
	if os.Getenv(uploadHeapChild) == "1" {
		measureUploadHeap(t, s, form, upload)
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(ctx, executable, "-test.run=^TestStreamedFileUploadsPostgres$", "-test.count=1", "-test.v")
	child.Env = append(os.Environ(), uploadHeapChild+"=1")
	output, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("the isolated peak-heap measurement failed: %v\n%s", err, output)
	}
	measured := false
	for _, line := range strings.Split(string(output), "\n") {
		if strings.Contains(line, "peak heap growth") {
			measured = true
			t.Log(strings.TrimSpace(line))
		}
	}
	if !measured {
		// A child that ran nothing exits 0 too: no measurement is a failure.
		t.Fatalf("the isolated peak-heap measurement did not run:\n%s", output)
	}
	line := []byte(strings.Repeat("y", 1023) + "\n")

	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["streaming_file_uploads"] = true })

	// The content reads back whole, in order.
	before := files()
	var f struct {
		ID    string `json:"id"`
		Bytes int    `json:"bytes"`
	}
	text := "line one\nline two ção\n"
	body, contentType := form("user_data", strings.NewReader(text), false)
	got := upload(body, contentType)
	if json.Unmarshal(got.Body.Bytes(), &f) != nil || got.Code != 200 || f.Bytes != len(text) {
		t.Fatalf("small upload: %d %s", got.Code, got.Body.String())
	}
	r := httptest.NewRequest("GET", "/v1/files/"+f.ID+"/content", nil)
	r.Header.Set("Authorization", "Bearer "+k.Secret)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || w.Body.String() != text {
		t.Fatalf("content: %d %q", w.Code, w.Body.String())
	}

	// Over the limit: 413 while streaming, and nothing is stored.
	before = files()
	body, contentType = form("user_data", io.LimitReader(&repeatReader{line: line}, fileMaxBytes+1), true)
	if got := upload(body, contentType); got.Code != 413 {
		t.Fatalf("over the limit: %d", got.Code)
	}
	// Invalid UTF-8 and a bad batch line are refused, and nothing is stored.
	body, contentType = form("evals", strings.NewReader("ok\n\xff\n"), true)
	if got := upload(body, contentType); got.Code != 400 {
		t.Fatalf("binary evals file: %d", got.Code)
	}
	body, contentType = form("batch", strings.NewReader(`{"custom_id":"a"}`), false)
	if got := upload(body, contentType); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_batch_file") {
		t.Fatalf("bad batch file: %d %s", got.Code, got.Body.String())
	}
	if after := files(); after != before {
		t.Fatalf("refused uploads stored files: %d then %d", before, after)
	}
	var orphans int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_file_chunks c LEFT JOIN gateway_files f ON f.id=c.file_id WHERE f.id IS NULL OR f.bytes=0`).Scan(&orphans); err != nil || orphans != 0 {
		t.Fatalf("orphan chunks: %d %v", orphans, err)
	}

	// Delete removes the chunks.
	r = httptest.NewRequest("DELETE", "/v1/files/"+f.ID, nil)
	r.Header.Set("Authorization", "Bearer "+k.Secret)
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var left int
	_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_file_chunks WHERE file_id=$1`, f.ID).Scan(&left)
	if w.Code != 200 || left != 0 {
		t.Fatalf("delete: %d, %d chunks left", w.Code, left)
	}
}

// uploadHeapChild makes TestStreamedFileUploadsPostgres measure only the
// peak heap of its uploads: set for the process it starts for that.
const uploadHeapChild = "GATEWAY_TEST_UPLOAD_HEAP_CHILD"

// measureUploadHeap compares the peak heap growth of a 48 MiB upload
// buffered and streamed: buffered holds the whole file, streamed a few
// buffers whatever the size, so it stays under half the upload (alone
// about 14 MiB).
func measureUploadHeap(t *testing.T, s *Server, form func(string, io.Reader, bool) (io.Reader, string), upload func(io.Reader, string) *httptest.ResponseRecorder) {
	t.Helper()
	const size = 48 << 20
	line := []byte(strings.Repeat("y", 1023) + "\n")
	peak := func(streaming bool) (int64, int) {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["streaming_file_uploads"] = streaming })
		content := io.LimitReader(&repeatReader{line: line}, size)
		body, contentType := form("user_data", content, false)
		runtime.GC()
		var base runtime.MemStats
		runtime.ReadMemStats(&base)
		var max atomic.Int64
		stop := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			var m runtime.MemStats
			for {
				select {
				case <-stop:
					return
				default:
				}
				runtime.ReadMemStats(&m)
				if d := int64(m.HeapAlloc) - int64(base.HeapAlloc); d > max.Load() {
					max.Store(d)
				}
				time.Sleep(2 * time.Millisecond)
			}
		}()
		got := upload(body, contentType)
		close(stop)
		wg.Wait()
		return max.Load(), got.Code
	}
	old := debug.SetGCPercent(20)
	defer debug.SetGCPercent(old)
	buffered, code := peak(false)
	if code != 200 {
		t.Fatalf("buffered upload: %d", code)
	}
	streamed, code := peak(true)
	if code != 200 {
		t.Fatalf("streamed upload: %d", code)
	}
	t.Logf("peak heap growth for a %d MiB upload: buffered %.1f MiB, streamed %.1f MiB", size>>20, float64(buffered)/(1<<20), float64(streamed)/(1<<20))
	if buffered < size || streamed > size/2 {
		t.Fatalf("peak heap: buffered %d, streamed %d", buffered, streamed)
	}
}

// repeatReader repeats one line forever.
type repeatReader struct {
	line []byte
	off  int
}

func (r *repeatReader) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		c := copy(p[n:], r.line[r.off:])
		n += c
		r.off = (r.off + c) % len(r.line)
	}
	return n, nil
}
