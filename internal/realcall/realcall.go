// Package realcall is the one way a test reaches a paid provider API.
//
// A test declares its plan (the most one call can cost, whether its calls are
// kept as a recording) and gets an HTTP client and the provider keys from a
// Session. By default nothing leaves the machine: a recorded test is answered
// from its recording under testdata/recordings, and a test without one runs
// its own stand-in or skips. With GATEWAY_TEST_REAL_CALLS=1 the calls go to the
// provider, and each one that sends work (any method but GET, HEAD, DELETE
// and OPTIONS) is first charged at the plan's per-call bound to the spend
// ledger of the task named by GATEWAY_TEST_REAL_CALL_TASK: a call that would
// take the task past its ceiling (GATEWAY_TEST_REAL_CALL_CEILING_USD, default
// US$0.50) is refused before it is sent and the test fails. A recorded test
// that passes live rewrites its recording.
//
// Loopback addresses are never charged, recorded or replayed: they are the
// test's own stand-ins.
package realcall

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Environment variables that select and bound a live run.
const (
	// ModeEnv set to 1 sends the calls to the provider.
	ModeEnv = "GATEWAY_TEST_REAL_CALLS"
	// TaskEnv names the task whose ledger the calls are charged to.
	TaskEnv = "GATEWAY_TEST_REAL_CALL_TASK"
	// CeilingEnv is the task's ceiling in US dollars.
	CeilingEnv = "GATEWAY_TEST_REAL_CALL_CEILING_USD"
	// LedgerDirEnv replaces the ledger directory (test-results/real-calls).
	LedgerDirEnv = "GATEWAY_TEST_REAL_CALL_LEDGER_DIR"
	// KeysFileEnv names a dotenv file the keys are read from, as data,
	// when they are not in the environment.
	KeysFileEnv = "GATEWAY_TEST_REAL_KEYS_FILE"
)

// DefaultCeilingUSD is the standing per-task ceiling of paid test calls.
const DefaultCeilingUSD = "0.50"

// maxCeilingUSD bounds a ceiling set by mistake (an extra digit).
const maxCeilingUSD = "20"

var taskLabel = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Plan is what a test declares about its paid calls.
type Plan struct {
	// PerCallUSD is the most one call can cost, in US dollars; every live
	// call is charged at it. Required in every mode.
	PerCallUSD string
	// Record keeps the calls as the test's recording and replays them when
	// the run is not live. A test that does not record runs its own
	// stand-in (or skips) when the run is not live.
	Record bool
	// Covers names the provider presets the recording exercises; the
	// registry coverage test checks each claim against the recorded URLs.
	Covers []string
}

// Session is one test's access to paid provider calls.
type Session struct {
	t       testing.TB
	plan    Plan
	perCall *big.Rat
	live    bool
	ledger  *ledger

	mu      sync.Mutex
	secrets []string
	book    *recordBook
	tape    *cassette
	used    []bool
}

// Live reports whether calls go to the provider.
func (s *Session) Live() bool { return s.live }

// Replaying reports whether the calls are answered from the recording.
func (s *Session) Replaying() bool { return !s.live && s.plan.Record }

// LiveOnly skips the test when the run is not live: a test that keeps no
// recording has nothing to answer its calls with.
func (s *Session) LiveOnly() {
	s.t.Helper()
	if !s.live {
		s.t.Skipf("realcall: live only, with %s=1 and %s naming the task", ModeEnv, TaskEnv)
	}
}

// Start opens the session of t. It fails t when the plan is invalid, when a
// live run lacks its task or has an unusable ceiling, when the task's ledger
// is already at its ceiling, or when a recorded test has no recording.
func Start(t testing.TB, plan Plan) *Session {
	t.Helper()
	perCall, ok := positiveUSD(plan.PerCallUSD)
	if !ok {
		t.Fatalf("realcall: the plan needs PerCallUSD, the most one call can cost, as a positive decimal (got %q)", plan.PerCallUSD)
	}
	s := &Session{t: t, plan: plan, perCall: perCall}
	switch mode := os.Getenv(ModeEnv); mode {
	case "":
	case "1":
		s.live = true
	default:
		t.Fatalf("realcall: %s must be empty or 1, got %q", ModeEnv, mode)
	}
	if s.live {
		l, err := openLedger(t.Name())
		if err != nil {
			t.Fatalf("realcall: %v", err)
		}
		if err := l.check(perCall); err != nil {
			t.Fatalf("realcall: stopping before the first call: %v", err)
		}
		s.ledger = l
		if plan.Record {
			s.book = &recordBook{}
			t.Cleanup(s.saveRecording)
		}
		return s
	}
	if plan.Record {
		c, err := readCassette(recordingPath(t.Name()))
		if err != nil {
			t.Fatalf("realcall: %v; record it with GATEWAY_TEST_REAL_CALLS=1 (see scripts/record-provider-calls.py)", err)
		}
		s.tape, s.used = c, make([]bool, len(c.Interactions))
		t.Cleanup(s.checkUnused)
	}
	return s
}

// Key returns the provider key name. Live, it comes from the environment or,
// with GATEWAY_TEST_REAL_KEYS_FILE, from that file read as data, and a missing key
// fails the test; it is never logged and is scrubbed from the recording.
// Replaying, it is a stand-in built at run time.
func (s *Session) Key(name string) string {
	s.t.Helper()
	if !s.live {
		return "replayed-" + strings.ToLower(name)
	}
	value, err := lookupKey(name)
	if err != nil || value == "" {
		s.t.Fatalf("realcall: %s is not available for the live run", name)
	}
	s.mu.Lock()
	s.secrets = append(s.secrets, value)
	s.mu.Unlock()
	return value
}

// SetKeyEnv sets the environment variable name to Key(name) for the test, so
// a gateway configured with api_key_env: name sends it.
func (s *Session) SetKeyEnv(name string) {
	s.t.Helper()
	s.t.Setenv(name, s.Key(name))
}

// Redact removes every key the session handed out from text that may be
// printed.
func (s *Session) Redact(text string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, secret := range s.secrets {
		text = strings.ReplaceAll(text, secret, "[credential]")
	}
	return text
}

// Client returns a client whose every call goes through the session.
func (s *Session) Client() *http.Client { return &http.Client{Transport: s} }

// liveTransport sends the calls of a live run; a slow image or a stream may
// take minutes, so only the response headers are bounded.
var liveTransport = func() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = 3 * time.Minute
	return t
}()

// RoundTrip sends, records or replays one call.
func (s *Session) RoundTrip(req *http.Request) (*http.Response, error) {
	if loopback(req.URL.Hostname()) {
		return http.DefaultTransport.RoundTrip(req)
	}
	if !s.live {
		if s.tape == nil {
			s.t.Errorf("realcall: %s %s was not sent: the run is not live and the test keeps no recording", req.Method, scrubURL(req.URL))
			return nil, errNotLive
		}
		return s.replay(req)
	}
	if charged(req.Method) {
		if err := s.ledger.charge(s.t.Name(), req, s.perCall); err != nil {
			s.t.Errorf("realcall: %s %s was not sent: %v", req.Method, scrubURL(req.URL), err)
			return nil, err
		}
	}
	return s.send(req)
}

// charged tells a call that may be billed from a read: providers bill the
// requests that send work (POST, PUT, PATCH); listing, polling, fetching a
// result and deleting are free.
func charged(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodDelete, http.MethodOptions:
		return false
	}
	return true
}

// send makes a live call and keeps it for the recording.
func (s *Session) send(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = readAll(req.Body); err != nil {
			return nil, err
		}
		req = req.Clone(req.Context())
		req.Body = newBody(body)
	}
	resp, err := liveTransport.RoundTrip(req)
	if err != nil || s.book == nil {
		return resp, err
	}
	// The answer is kept as the caller reads it, so a stream keeps its pace.
	tee := &teeBody{src: resp.Body}
	resp.Body = tee
	s.book.add(req, body, resp, tee)
	return resp, nil
}

// teeBody keeps what the caller reads of an answer: the recording holds the
// answer as far as the caller read it, all of it once read to the end.
type teeBody struct {
	src io.ReadCloser
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *teeBody) Read(p []byte) (int, error) {
	n, err := b.src.Read(p)
	b.mu.Lock()
	b.buf.Write(p[:n])
	b.mu.Unlock()
	return n, err
}

func (b *teeBody) Close() error { return b.src.Close() }

func (b *teeBody) bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

var (
	errNotLive  = errors.New("realcall: not a live run")
	errCeiling  = errors.New("realcall: the task's spend ceiling would be passed")
	errNotFound = errors.New("realcall: the request is not in the recording")
)

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

var decimal = lazyregexp.New(`^[0-9]+(\.[0-9]+)?$`)

func positiveUSD(value string) (*big.Rat, bool) {
	if !decimal.MatchString(value) {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(value)
	return r, ok && r.Sign() > 0
}

// lookupKey reads name from the environment or from the keys file.
func lookupKey(name string) (string, error) {
	if v := os.Getenv(name); v != "" {
		return v, nil
	}
	path := os.Getenv(KeysFileEnv)
	if path == "" {
		return "", nil
	}
	file, err := os.Open(path) // #nosec G304 G703 -- the developer names the keys file in the test environment, never a request input
	if err != nil {
		return "", errors.New("keys file unreadable")
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimPrefix(strings.TrimSpace(scanner.Text()), "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) != name {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		return value, nil
	}
	return "", scanner.Err()
}

// ledger is a task's spend record, shared by every test process of the task.
type ledger struct {
	path    string
	task    string
	ceiling *big.Rat
}

type ledgerFile struct {
	Task       string       `json:"task"`
	CeilingUSD string       `json:"ceiling_usd"`
	ChargedUSD string       `json:"charged_usd"`
	Calls      []ledgerCall `json:"calls"`
}

type ledgerCall struct {
	At         string `json:"at"`
	Test       string `json:"test"`
	Request    string `json:"request"`
	ChargedUSD string `json:"charged_usd"`
}

func openLedger(test string) (*ledger, error) {
	task := os.Getenv(TaskEnv)
	if !taskLabel.MatchString(task) {
		return nil, fmt.Errorf("a live run needs %s, the task the calls are charged to (letters, digits, dot, dash or underscore)", TaskEnv)
	}
	text := os.Getenv(CeilingEnv)
	if text == "" {
		text = DefaultCeilingUSD
	}
	ceiling, ok := positiveUSD(text)
	limit, _ := new(big.Rat).SetString(maxCeilingUSD)
	if !ok || ceiling.Cmp(limit) > 0 {
		return nil, fmt.Errorf("%s must be a positive decimal of at most %s US dollars, got %q", CeilingEnv, maxCeilingUSD, text)
	}
	dir := os.Getenv(LedgerDirEnv)
	if dir == "" {
		root, err := repositoryRoot()
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(root, "test-results", "real-calls")
	}
	// The ledger records real spend per task: private to the developer.
	if err := os.MkdirAll(dir, 0o700); err != nil { // #nosec G703 -- the repository's test-results or a directory the developer sets in the test environment
		return nil, fmt.Errorf("ledger directory: %v", err)
	}
	return &ledger{path: filepath.Join(dir, task+".json"), task: task, ceiling: ceiling}, nil
}

// check fails when one more call at perCall would pass the ceiling.
func (l *ledger) check(perCall *big.Rat) error {
	return l.update(func(f *ledgerFile, charged *big.Rat) (bool, error) {
		return false, l.room(charged, perCall)
	})
}

func (l *ledger) room(charged, perCall *big.Rat) error {
	if next := new(big.Rat).Add(charged, perCall); next.Cmp(l.ceiling) > 0 {
		return fmt.Errorf("%w: task %s has US$%s charged, and one more call at US$%s would pass its ceiling of US$%s", errCeiling, l.task, usd(charged), usd(perCall), usd(l.ceiling))
	}
	return nil
}

// charge records one call at perCall, or refuses it at the ceiling.
func (l *ledger) charge(test string, req *http.Request, perCall *big.Rat) error {
	return l.update(func(f *ledgerFile, charged *big.Rat) (bool, error) {
		if err := l.room(charged, perCall); err != nil {
			return false, err
		}
		charged.Add(charged, perCall)
		f.ChargedUSD = usd(charged)
		f.Calls = append(f.Calls, ledgerCall{At: time.Now().UTC().Format(time.RFC3339), Test: test, Request: req.Method + " " + scrubURL(req.URL), ChargedUSD: usd(perCall)})
		return true, nil
	})
}

// update reads, changes and writes the ledger under its lock.
func (l *ledger) update(change func(*ledgerFile, *big.Rat) (bool, error)) error {
	unlock, err := lockPath(l.path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	f := ledgerFile{Task: l.task}
	raw, err := os.ReadFile(l.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return fmt.Errorf("ledger unreadable: %v", err)
	default:
		if err := json.Unmarshal(raw, &f); err != nil || f.Task != l.task {
			return fmt.Errorf("ledger %s is not the ledger of task %s", l.path, l.task)
		}
	}
	charged := new(big.Rat)
	if f.ChargedUSD != "" {
		var ok bool
		if charged, ok = new(big.Rat).SetString(f.ChargedUSD); !ok || charged.Sign() < 0 {
			return fmt.Errorf("ledger %s has an unreadable total", l.path)
		}
	}
	f.CeilingUSD = usd(l.ceiling)
	write, err := change(&f, charged)
	if err != nil || !write {
		return err
	}
	out, _ := json.MarshalIndent(f, "", "  ")
	tmp := l.path + ".tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), 0o600); err != nil {
		return fmt.Errorf("ledger not written: %v", err)
	}
	if err := os.Rename(tmp, l.path); err != nil {
		return fmt.Errorf("ledger not written: %v", err)
	}
	return nil
}

// lockPath takes a lock directory, polling for at most 30 seconds: the lock
// is held only for one read and write of the ledger.
func lockPath(path string) (func(), error) {
	deadline := time.Now().Add(30 * time.Second)
	for {
		err := os.Mkdir(path, 0o700)
		if err == nil {
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) || time.Now().After(deadline) {
			return nil, fmt.Errorf("ledger lock %s not taken (remove it if no run is live): %v", path, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func usd(r *big.Rat) string {
	return strings.TrimSuffix(strings.TrimRight(r.FloatString(8), "0"), ".")
}

// repositoryRoot is the nearest parent directory with a go.mod.
func repositoryRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod above the test's directory")
		}
		dir = parent
	}
}
