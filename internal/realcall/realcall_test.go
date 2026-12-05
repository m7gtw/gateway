package realcall

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// fakeTB runs a test body whose failures are observed instead of failing
// the enclosing test. Setenv and Chdir reach the real test.
type fakeTB struct {
	testing.TB
	name     string
	mu       sync.Mutex
	failed   bool
	skipped  bool
	messages []string
	cleanups []func()
}

func (f *fakeTB) Name() string { return f.name }
func (f *fakeTB) Helper()      {}
func (f *fakeTB) Errorf(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed = true
	f.messages = append(f.messages, fmt.Sprintf(format, args...))
}
func (f *fakeTB) Fatalf(format string, args ...any) {
	f.Errorf(format, args...)
	runtime.Goexit()
}
func (f *fakeTB) Skipf(format string, args ...any) {
	f.Logf(format, args...)
	f.mu.Lock()
	f.skipped = true
	f.mu.Unlock()
	runtime.Goexit()
}
func (f *fakeTB) Logf(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages = append(f.messages, fmt.Sprintf(format, args...))
}
func (f *fakeTB) Failed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failed
}
func (f *fakeTB) Cleanup(fn func()) { f.cleanups = append(f.cleanups, fn) }
func (f *fakeTB) output() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.messages, "\n")
}

// run runs body as test name and then its cleanups, as the testing package
// does, and returns the fake for inspection.
func run(t *testing.T, name string, body func(tb testing.TB)) *fakeTB {
	f := &fakeTB{TB: t, name: name}
	done := make(chan struct{})
	go func() {
		defer close(done)
		body(f)
	}()
	<-done
	for i := len(f.cleanups) - 1; i >= 0; i-- {
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.cleanups[i]()
		}()
		<-done
	}
	return f
}

// provider is a stand-in reached through liveTransport whatever the host,
// so the live path sees a provider host and not a loopback one.
type provider struct {
	server *httptest.Server
	calls  atomic.Int64
}

func newProvider(t *testing.T, handler http.HandlerFunc) *provider {
	p := &provider{}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.calls.Add(1)
		handler(w, r)
	}))
	t.Cleanup(p.server.Close)
	target, _ := url.Parse(p.server.URL)
	previous := liveTransport
	liveTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
		return http.DefaultTransport.RoundTrip(r)
	})
	t.Cleanup(func() { liveTransport = previous })
	return p
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func liveEnv(t *testing.T, task, ceiling string) string {
	dir := t.TempDir()
	t.Setenv(ModeEnv, "1")
	t.Setenv(TaskEnv, task)
	t.Setenv(CeilingEnv, ceiling)
	t.Setenv(LedgerDirEnv, dir)
	return dir
}

func post(tb testing.TB, client *http.Client, target, body string, header map[string]string) (int, string) {
	req, _ := http.NewRequest("POST", target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func TestPlanNeedsAPerCallBound(t *testing.T) {
	for _, bound := range []string{"", "0", "0.0", "-0.1", "abc", "1e-3", ".5"} {
		f := run(t, "TestBound", func(tb testing.TB) { Start(tb, Plan{PerCallUSD: bound}) })
		if !f.Failed() || !strings.Contains(f.output(), "PerCallUSD") {
			t.Errorf("bound %q accepted: %s", bound, f.output())
		}
	}
	if f := run(t, "TestBound", func(tb testing.TB) { Start(tb, Plan{PerCallUSD: "0.001"}) }); f.Failed() {
		t.Fatalf("a valid bound refused: %s", f.output())
	}
}

func TestLiveRunNeedsATaskAndAUsableCeiling(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {})
	cases := []struct{ mode, task, ceiling, want string }{
		{"yes", "T1", "0.5", ModeEnv},
		{"1", "", "0.5", TaskEnv},
		{"1", "../escape", "0.5", TaskEnv},
		{"1", "T1", "zero", CeilingEnv},
		{"1", "T1", "0", CeilingEnv},
		{"1", "T1", "20.01", CeilingEnv},
	}
	for _, c := range cases {
		t.Setenv(ModeEnv, c.mode)
		t.Setenv(TaskEnv, c.task)
		t.Setenv(CeilingEnv, c.ceiling)
		t.Setenv(LedgerDirEnv, t.TempDir())
		f := run(t, "TestLive", func(tb testing.TB) {
			s := Start(tb, Plan{PerCallUSD: "0.001"})
			post(tb, s.Client(), "https://provider.invalid/v1/chat", `{}`, nil)
		})
		if !f.Failed() || !strings.Contains(f.output(), c.want) {
			t.Errorf("%+v: %s", c, f.output())
		}
	}
	if n := p.calls.Load(); n != 0 {
		t.Fatalf("%d calls reached the provider without a usable task and ceiling", n)
	}
}

// The ceiling is enforced before the call: past it nothing is sent and the
// test fails, and the ledger, shared by every session of the task, says so.
func TestCeilingStopsBeforeTheCall(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"ok":true}`) })
	dir := liveEnv(t, "T9.001", "0.003")
	var statuses []int
	f := run(t, "TestSpend", func(tb testing.TB) {
		s := Start(tb, Plan{PerCallUSD: "0.001"})
		for range 5 {
			code, _ := post(tb, s.Client(), "https://provider.invalid/v1/chat", `{"n":1}`, nil)
			statuses = append(statuses, code)
		}
	})
	if got := p.calls.Load(); got != 3 {
		t.Fatalf("%d calls sent, want 3 under a US$0.003 ceiling at US$0.001 a call", got)
	}
	if !f.Failed() || !strings.Contains(f.output(), "was not sent") || !strings.Contains(f.output(), "ceiling of US$0.003") {
		t.Fatalf("refusal not reported: %s", f.output())
	}
	if fmt.Sprint(statuses) != "[200 200 200 0 0]" {
		t.Fatalf("statuses %v", statuses)
	}
	// Reads are free: past the ceiling a poll or a listing still goes.
	f = run(t, "TestSpend", func(tb testing.TB) {
		s := &Session{t: tb, perCall: big.NewRat(1, 1000), live: true, ledger: &ledger{path: filepath.Join(dir, "T9.001.json"), task: "T9.001", ceiling: big.NewRat(3, 1000)}}
		req, _ := http.NewRequest("GET", "https://provider.invalid/v1/batches/b", nil)
		if resp, err := s.Client().Do(req); err != nil || resp.StatusCode != 200 {
			tb.Errorf("free read refused: %v", err)
		}
	})
	if f.Failed() || p.calls.Load() != 4 {
		t.Fatalf("free read at the ceiling: %d calls, %s", p.calls.Load(), f.output())
	}
	var l ledgerFile
	raw, _ := os.ReadFile(filepath.Join(dir, "T9.001.json"))
	if json.Unmarshal(raw, &l) != nil || l.ChargedUSD != "0.003" || len(l.Calls) != 3 || l.Calls[0].Request != "POST https://provider.invalid/v1/chat" || l.CeilingUSD != "0.003" {
		t.Fatalf("ledger %s", raw)
	}
	// A new session of the same task stops before its first call.
	f = run(t, "TestSpendAgain", func(tb testing.TB) { Start(tb, Plan{PerCallUSD: "0.001"}) })
	if !f.Failed() || !strings.Contains(f.output(), "stopping before the first call") {
		t.Fatalf("a full ledger let a session start: %s", f.output())
	}
	// Another task has its own ledger.
	t.Setenv(TaskEnv, "T9.002")
	if f := run(t, "TestOther", func(tb testing.TB) { Start(tb, Plan{PerCallUSD: "0.001"}) }); f.Failed() {
		t.Fatalf("another task refused: %s", f.output())
	}
}

// Sessions charging one task at once never pass its ceiling together.
func TestCeilingHoldsAcrossConcurrentSessions(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {})
	liveEnv(t, "T9.003", "0.005")
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			run(t, fmt.Sprintf("TestConcurrent%d", i), func(tb testing.TB) {
				s := Start(tb, Plan{PerCallUSD: "0.001"})
				for range 5 {
					post(tb, s.Client(), "https://provider.invalid/v1/chat", `{}`, nil)
				}
			})
		}()
	}
	wg.Wait()
	if got := p.calls.Load(); got != 5 {
		t.Fatalf("%d calls sent under a ceiling of five", got)
	}
}

func TestLoopbackIsNeverChargedOrRecorded(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "local") }))
	defer local.Close()
	for _, live := range []bool{false, true} {
		if live {
			liveEnv(t, "T9.004", "0.001")
		}
		f := run(t, "TestLocal", func(tb testing.TB) {
			s := Start(tb, Plan{PerCallUSD: "0.001"})
			for range 3 {
				if code, body := post(tb, s.Client(), local.URL, `{}`, nil); code != 200 || body != "local" {
					tb.Errorf("loopback: %d %s", code, body)
				}
			}
		})
		if f.Failed() {
			t.Fatalf("live %t: %s", live, f.output())
		}
	}
}

func TestLiveOnlySkipsWhenNotLive(t *testing.T) {
	t.Setenv(ModeEnv, "")
	f := run(t, "TestLiveOnly", func(tb testing.TB) {
		Start(tb, Plan{PerCallUSD: "0.001"}).LiveOnly()
		tb.Errorf("ran past LiveOnly")
	})
	if f.Failed() || !f.skipped || !strings.Contains(f.output(), "live only") {
		t.Fatal(f.output())
	}
	liveEnv(t, "T9.008", "0.01")
	if f := run(t, "TestLiveOnly", func(tb testing.TB) { Start(tb, Plan{PerCallUSD: "0.001"}).LiveOnly() }); f.skipped || f.Failed() {
		t.Fatal(f.output())
	}
}

func TestNotLiveWithoutARecordingSendsNothing(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {})
	t.Setenv(ModeEnv, "")
	f := run(t, "TestQuiet", func(tb testing.TB) {
		s := Start(tb, Plan{PerCallUSD: "0.001"})
		if s.Live() || s.Replaying() {
			tb.Errorf("live %t replaying %t", s.Live(), s.Replaying())
		}
		post(tb, s.Client(), "https://provider.invalid/v1/chat", `{}`, nil)
	})
	if p.calls.Load() != 0 || !f.Failed() || !strings.Contains(f.output(), "keeps no recording") {
		t.Fatalf("%d calls: %s", p.calls.Load(), f.output())
	}
}

const (
	minted     = "chatcmpl-Ab3dEf6hIj9kLmN0pQ"
	mintedResp = "c7FRaOyPLp2gz7IPpOqP4Ao"
)

// recordedProvider answers like a provider: a minted ID in the body, request
// and organization headers, and a second call that sends the ID back.
func recordedProvider(t *testing.T, key string) *provider {
	return newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer "+key || r.URL.Query().Get("key") != key {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "req_live_1")
		w.Header().Set("Openai-Organization", "org-private")
		if bytes.Contains(raw, []byte(minted)) {
			io.WriteString(w, `{"object":"follow-up","echo":"ok"}`)
			return
		}
		io.WriteString(w, `{"id":"`+minted+`","responseId":"`+mintedResp+`","model":"gpt-4o-mini-2024-07-18","usage":{"total_tokens":3}}`)
	})
}

func recordedCalls(tb testing.TB, s *Session, key string, reorder bool) []string {
	first := `{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":1}`
	if reorder {
		first = `{"max_tokens":1,"messages":[{"content":"hi","role":"user"}],"model":"m"}`
	}
	header := map[string]string{"Authorization": "Bearer " + key, "X-Request-Id": "volatile-each-run"}
	code, one := post(tb, s.Client(), "https://provider.invalid/v1/chat?alt=json&key="+url.QueryEscape(key), first, header)
	var id struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(one), &id)
	code2, two := post(tb, s.Client(), "https://provider.invalid/v1/chat?key="+url.QueryEscape(key)+"&alt=json", `{"previous":"`+id.ID+`"}`, header)
	return []string{fmt.Sprint(code), one, fmt.Sprint(code2), two}
}

func TestRecordThenReplay(t *testing.T) {
	t.Chdir(t.TempDir())
	keyName := "RECORDING_TEST_KEY"
	key := "k" + strings.Repeat("7", 30) + "z"
	t.Setenv(keyName, key)
	p := recordedProvider(t, key)
	liveEnv(t, "T9.005", "0.01")
	var live []string
	f := run(t, "TestRecorded", func(tb testing.TB) {
		s := Start(tb, Plan{PerCallUSD: "0.001", Record: true, Covers: []string{"openai"}})
		live = recordedCalls(tb, s, s.Key(keyName), false)
	})
	if f.Failed() || p.calls.Load() != 2 || live[0] != "200" || live[2] != "200" {
		t.Fatalf("live run: %d calls %v %s", p.calls.Load(), live, f.output())
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "recordings", "TestRecorded.json"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, gone := range []string{key, "volatile-each-run", "req_live_1", "org-private", minted, mintedResp, "Authorization", "authorization"} {
		if strings.Contains(text, gone) {
			t.Errorf("the recording keeps %q", gone)
		}
	}
	for _, kept := range []string{`\"id\":\"chatcmpl-recorded0001\"`, `\"previous\": \"chatcmpl-recorded0001\"`, `\"responseId\":\"recorded0002\"`, "gpt-4o-mini-2024-07-18", `"covers": [`, "POST https://provider.invalid/v1/chat?alt=json"} {
		if !strings.Contains(text, kept) {
			t.Errorf("the recording lacks %q:\n%s", kept, text)
		}
	}
	// Offline, with the request members in another order: answered from
	// the recording, nothing sent, the scrubbed ID flowing back.
	t.Setenv(ModeEnv, "")
	var replayed []string
	f = run(t, "TestRecorded", func(tb testing.TB) {
		s := Start(tb, Plan{PerCallUSD: "0.001", Record: true})
		if !s.Replaying() {
			tb.Errorf("not replaying")
		}
		replayed = recordedCalls(tb, s, s.Key(keyName), true)
	})
	if f.Failed() || p.calls.Load() != 2 {
		t.Fatalf("replay: %d calls, %s", p.calls.Load(), f.output())
	}
	if replayed[0] != "200" || !strings.Contains(replayed[1], `"id":"chatcmpl-recorded0001"`) || replayed[3] != `{"object":"follow-up","echo":"ok"}` {
		t.Fatalf("replayed %v", replayed)
	}
}

func TestReplayDriftShowsTheClosestRecordingAndADiff(t *testing.T) {
	t.Chdir(t.TempDir())
	writeRecording(t, "TestDrift", `{"model":"m","max_tokens":1}`, `{"model":"other","max_tokens":1,"stream":true}`)
	f := run(t, "TestDrift", func(tb testing.TB) {
		s := Start(tb, Plan{PerCallUSD: "0.001", Record: true})
		post(tb, s.Client(), "https://provider.invalid/v1/chat", `{"model":"m","max_tokens":2}`, nil)
	})
	out := f.output()
	if !f.Failed() || !strings.Contains(out, "drifted from the recording") || !strings.Contains(out, "closest recorded request (#1, unused)") ||
		!strings.Contains(out, `-   "max_tokens": 1,`) || !strings.Contains(out, `+   "max_tokens": 2,`) {
		t.Fatalf("drift report:\n%s", out)
	}
}

func TestUnusedRecordingsFail(t *testing.T) {
	t.Chdir(t.TempDir())
	writeRecording(t, "TestStale", `{"n":1}`, `{"n":2}`)
	f := run(t, "TestStale", func(tb testing.TB) {
		s := Start(tb, Plan{PerCallUSD: "0.001", Record: true})
		if code, body := post(tb, s.Client(), "https://provider.invalid/v1/chat", `{"n":1}`, nil); code != 200 || body != `{"answer":1}` {
			tb.Errorf("%d %s", code, body)
		}
	})
	if !f.Failed() || !strings.Contains(f.output(), "1 recorded calls of testdata/recordings/TestStale.json were not made") {
		t.Fatalf("stale recording accepted: %s", f.output())
	}
	// Every recorded call made: clean.
	f = run(t, "TestStale", func(tb testing.TB) {
		s := Start(tb, Plan{PerCallUSD: "0.001", Record: true})
		post(tb, s.Client(), "https://provider.invalid/v1/chat", `{"n":2}`, nil)
		post(tb, s.Client(), "https://provider.invalid/v1/chat", `{"n":1}`, nil)
	})
	if f.Failed() {
		t.Fatal(f.output())
	}
}

func TestMissingRecordingFails(t *testing.T) {
	t.Chdir(t.TempDir())
	f := run(t, "TestNever", func(tb testing.TB) { Start(tb, Plan{PerCallUSD: "0.001", Record: true}) })
	if !f.Failed() || !strings.Contains(f.output(), "no recording at testdata/recordings/TestNever.json") {
		t.Fatal(f.output())
	}
}

func TestAFailedLiveRunKeepsTheRecording(t *testing.T) {
	t.Chdir(t.TempDir())
	writeRecording(t, "TestKeep", `{"n":1}`)
	before, _ := os.ReadFile(filepath.Join("testdata", "recordings", "TestKeep.json"))
	newProvider(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"new":true}`) })
	liveEnv(t, "T9.006", "0.01")
	f := run(t, "TestKeep", func(tb testing.TB) {
		s := Start(tb, Plan{PerCallUSD: "0.001", Record: true})
		post(tb, s.Client(), "https://provider.invalid/v1/chat", `{"n":9}`, nil)
		tb.Errorf("the assertion after the call failed")
	})
	after, _ := os.ReadFile(filepath.Join("testdata", "recordings", "TestKeep.json"))
	if !f.Failed() || !bytes.Equal(before, after) || !strings.Contains(f.output(), "was not rewritten") {
		t.Fatalf("recording changed by a failed run: %s", f.output())
	}
}

func TestKeysComeFromTheKeysFileAsData(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "keys.env")
	value := "v" + strings.Repeat("3", 24)
	os.WriteFile(file, []byte("# comment\nexport OTHER=x\nFILE_ONLY_KEY=\""+value+"\"\n"), 0o600)
	liveEnv(t, "T9.007", "0.01")
	t.Setenv(KeysFileEnv, file)
	t.Setenv("FILE_ONLY_KEY", "")
	f := run(t, "TestKeys", func(tb testing.TB) {
		s := Start(tb, Plan{PerCallUSD: "0.001"})
		if got := s.Key("FILE_ONLY_KEY"); got != value {
			tb.Errorf("key not read from the file")
		}
		if s.Redact("a "+value+" b") != "a [credential] b" {
			tb.Errorf("not redacted")
		}
		s.Key("ABSENT_KEY")
	})
	if !f.Failed() || !strings.Contains(f.output(), "ABSENT_KEY is not available") || strings.Contains(f.output(), value) {
		t.Fatal(f.output())
	}
	// Replaying, a key is a stand-in and the file is never read.
	t.Setenv(ModeEnv, "")
	t.Setenv(KeysFileEnv, filepath.Join(dir, "missing"))
	f = run(t, "TestKeys", func(tb testing.TB) {
		if got := Start(tb, Plan{PerCallUSD: "0.001"}).Key("FILE_ONLY_KEY"); got != "replayed-file_only_key" {
			tb.Errorf("stand-in %q", got)
		}
	})
	if f.Failed() {
		t.Fatal(f.output())
	}
}

func TestCanonicalRequestIgnoresBoundariesAndCredentials(t *testing.T) {
	form := func(boundary string) ([]byte, string) {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		w.SetBoundary(boundary)
		w.WriteField("model", "m")
		part, _ := w.CreateFormFile("image", "a.png")
		part.Write(bytes.Repeat([]byte{0x89, 0}, 600))
		w.Close()
		return buf.Bytes(), w.FormDataContentType()
	}
	a, ta := form("boundary-one")
	b, tb := form("boundary-two")
	ua, _ := url.Parse("https://p.invalid/v1/edits?key=secret-one&b=2&a=1")
	ub, _ := url.Parse("https://p.invalid/v1/edits?a=1&key=secret-two&b=2")
	la := canonical("POST", scrubURL(ua), http.Header{"Content-Type": {ta}, "Authorization": {"Bearer one"}}, a)
	lb := canonical("POST", scrubURL(ub), http.Header{"Content-Type": {tb}, "X-Api-Key": {"two"}}, b)
	if requestKey(la) != requestKey(lb) || strings.Contains(strings.Join(la, "\n"), "secret") {
		t.Fatalf("%q\n%q", la, lb)
	}
	long := `{"image":"` + strings.Repeat("A", longValue+1) + `"}`
	lines := canonical("POST", "https://p.invalid", http.Header{"Content-Type": {"application/json"}}, []byte(long))
	if strings.Contains(strings.Join(lines, ""), "AAAA") || !strings.Contains(strings.Join(lines, ""), "sha256:") {
		t.Fatalf("long value kept: %q", lines)
	}
	other := canonical("POST", "https://p.invalid", http.Header{"Content-Type": {"application/json"}}, []byte(`{"image":"`+strings.Repeat("B", longValue+1)+`"}`))
	if requestKey(lines) == requestKey(other) {
		t.Fatal("two different long values share a key")
	}
}

// writeRecording writes a recording of one answered call per body, the
// answer numbering the call.
func writeRecording(t *testing.T, test string, bodies ...string) {
	c := cassette{Format: recordingFormat, Test: test}
	for i, body := range bodies {
		lines := canonical("POST", "https://provider.invalid/v1/chat", http.Header{"Content-Type": {"application/json"}}, []byte(body))
		c.Interactions = append(c.Interactions, interaction{Key: requestKey(lines), Request: lines, Response: answer{Status: 200, Header: map[string][]string{"Content-Type": {"application/json"}}, Body: fmt.Sprintf(`{"answer":%d}`, i+1)}})
	}
	out, _ := json.MarshalIndent(c, "", "  ")
	path := recordingPath(test)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}
