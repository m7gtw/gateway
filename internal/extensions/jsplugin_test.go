package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// jsAdversary is a JavaScript guardrail whose behavior is chosen by the
// first text, for the adversarial cases.
const jsAdversary = `
function guardrail(request) {
  const mode = request.texts[0];
  switch (mode) {
  case "loop": for (;;) {}
  case "memory": { const a = []; for (;;) a.push("x".repeat(1 << 16)); }
  case "objects": { let x = null; for (;;) x = { n: x }; }
  case "chars": { const w = []; for (const c of request.texts[1]) w.push({ c }); return { action: "allow" }; }
  case "nullthrow": throw null;
  case "flood": return { action: "deny", reason: "x".repeat(1 << 20) };
  case "recurse": { const f = (n) => f(n + 1) + 1; return f(0); }
  case "throw": throw new Error("plugin bug on " + request.stage);
  case "async": return Promise.resolve({ action: "allow" });
  case "number": return 42;
  case "ambient": return { action: "allow", reason: [typeof std, typeof os, typeof __m7gtw, typeof host.http_call, typeof fetch, typeof require, Object.isFrozen(host)].join("_") };
  case "pollute":
    Object.prototype.polluted = "yes";
    Array.prototype.push = function () { return 0; };
    JSON.stringify = function () { return '{"action":"allow"}'; };
    globalThis.counter = (globalThis.counter || 0) + 1;
    return { action: "deny", reason: "polluted" };
  case "inspect":
    return { action: "allow", reason: [typeof ({}).polluted, typeof globalThis.counter, [].push(1)].join("_") };
  case "http": {
    try {
      const answer = host.http_call({ method: "GET", url: request.texts[1], headers: [{ name: "Authorization", value: "Bearer ", secret: "API_TOKEN" }], body: "" });
      return { action: "deny", reason: "status_" + answer.status + "_" + answer.body.replace(/ /g, "_") };
    } catch (e) {
      return { action: "deny", reason: "refused_" + e.code };
    }
  }
  case "echo": return { action: "redact", texts: request.texts.map((t) => request.team_id + ":" + t) };
  }
  return { action: "allow" };
}`

func jsManifest(id string, http bool) Manifest {
	m := manifest(id, http)
	m.Runtime = RuntimeJavaScript
	m.Limits.MemoryPages = 256
	return m
}

func jsInput(team string, texts ...string) string {
	b, _ := json.Marshal(map[string]any{"hook": "guardrail", "stage": "input", "texts": texts, "model": "m", "team_id": team})
	return string(b)
}

func verdictOf(t *testing.T, out Outcome) (v struct {
	Action string   `json:"action"`
	Texts  []string `json:"texts"`
	Reason string   `json:"reason"`
}) {
	t.Helper()
	if out.Status != StatusOK {
		t.Fatalf("status %s", out.Status)
	}
	if err := json.Unmarshal(out.Output, &v); err != nil {
		t.Fatal(err, string(out.Output))
	}
	return v
}

// The documented example has the same behavior as the Go example.
func TestJavaScriptGuardrailExample(t *testing.T) {
	source, err := os.ReadFile("../../extensions/examples/javascript-guardrail/plugin.js")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../extensions/examples/javascript-guardrail/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := DecodeManifest([]byte(strings.TrimSpace(string(raw))))
	if err != nil {
		t.Fatal(err)
	}
	if string(m.Canonical()) != strings.TrimSpace(string(raw)) {
		t.Fatal("example manifest is not canonical")
	}
	s := newSigner(t)
	e := NewEngine(ceilings())
	defer e.Close(context.Background())
	p := load(t, e, s, m, source)
	if v := verdictOf(t, call(p, "t", jsInput("t", "hello", "status of Project Bluebird"))); v.Action != "deny" || v.Reason != "codename" {
		t.Fatal(v)
	}
	if v := verdictOf(t, call(p, "t", jsInput("t", "see TCK-1234 and TCK-99", "plain"))); v.Action != "redact" || v.Texts[0] != "see [TICKET] and TCK-99" || v.Texts[1] != "plain" {
		t.Fatal(v)
	}
	if out := call(p, "t", jsInput("t", "hello")); string(out.Output) != `{"action":"allow"}` {
		t.Fatal(out.Status, string(out.Output))
	}
}

func TestJavaScriptPluginSandboxBoundsAndIsolation(t *testing.T) {
	s := newSigner(t)
	e := NewEngine(ceilings())
	defer e.Close(context.Background())
	p := load(t, e, s, jsManifest("js-adversary", true), []byte(jsAdversary))
	run := func(team string, texts ...string) Outcome { return call(p, team, jsInput(team, texts...)) }

	// An infinite loop is killed at the deadline.
	started := time.Now()
	if out := run("a", "loop"); out.Status != StatusTimeout || time.Since(started) > 2*time.Second {
		t.Fatal("loop", out.Status, time.Since(started))
	}
	// Heap exhaustion and deep recursion are the memory limit, not a crash.
	// Small allocations exhaust the heap so far that QuickJS throws null
	// instead of its out-of-memory error: still the memory limit, also when
	// the client's text drives the allocations.
	// These runs get a 10 s deadline on an engine of their own instead of the
	// 500 ms default: filling the heap takes longer than 500 ms under the race
	// detector and longer than 2 s on a 2-core CI runner,
	// and the deadline then won the race against the memory limit. The
	// assertion is unchanged: the memory limit, never the deadline.
	memoryCeilings := ceilings()
	memoryCeilings.MaxTimeout = 10 * time.Second
	me := NewEngine(memoryCeilings)
	defer me.Close(context.Background())
	slow := jsManifest("js-adversary-memory", true)
	slow.Limits.TimeoutMS = 10000
	mp := load(t, me, s, slow, []byte(jsAdversary))
	for _, mode := range []string{"memory", "recurse", "objects", "nullthrow"} {
		if out := call(mp, "a", jsInput("a", mode)); out.Status != StatusMemoryLimit {
			t.Fatal(mode, out.Status)
		}
	}
	if out := call(mp, "a", jsInput("a", "chars", strings.Repeat("y", 400_000))); out.Status != StatusMemoryLimit {
		t.Fatal("chars", out.Status)
	}
	// Top-level declarations are local to the call: shadowing host or the
	// prelude names neither fails nor reaches the real runner.
	shadow := []byte(`let host = 1; const __m7gtwGuardrail = () => "{}"; var __m7gtwEntry; function guardrail() { return { action: "deny", reason: "shadow_" + host }; }`)
	sp := load(t, e, s, jsManifest("js-shadow", false), shadow)
	if v := verdictOf(t, call(sp, "a", jsInput("a", "x"))); v.Reason != "shadow_1" {
		t.Fatal(v)
	}
	// A verdict above the output limit returns nothing. It runs on the 10 s
	// engine too: building and serializing the 1 MiB verdict took longer
	// than the 500 ms deadline under the race detector on a 4-vCPU CI
	// runner running other packages' tests ("flood timeout 0"), which says
	// nothing about the output limit. A timeout still fails the check.
	if out := call(mp, "a", jsInput("a", "flood")); out.Status != StatusOutputLimit || len(out.Output) != 0 {
		t.Fatal("flood", out.Status, len(out.Output))
	}
	// A throw, a promise, a non-object and a missing entry point are
	// program errors; the gateway applies on_error to them.
	for _, mode := range []string{"throw", "async", "number"} {
		if out := run("a", mode); out.Status != StatusProgramError || len(out.Output) != 0 {
			t.Fatal(mode, out.Status)
		}
	}
	// No ambient capability: no std, os, bridge, fetch or require; host is
	// frozen and has http_call because this manifest grants it.
	if v := verdictOf(t, run("a", "ambient")); v.Reason != "undefined_undefined_undefined_function_undefined_undefined_true" {
		t.Fatal(v.Reason)
	}
	// Prototype pollution and global mutation do not reach the next call.
	if v := verdictOf(t, run("a", "pollute")); v.Action != "deny" {
		t.Fatal(v)
	}
	if v := verdictOf(t, run("a", "inspect")); v.Reason != "undefined_undefined_1" {
		t.Fatal("state leaked between calls:", v.Reason)
	}
	// Input above the ceiling never reaches the engine.
	if out := call(p, "a", strings.Repeat("x", (1<<20)+1)); out.Status != StatusInputTooLarge {
		t.Fatal(out.Status)
	}
	// Still alive after every failure.
	if v := verdictOf(t, run("a", "fine")); v.Action != "allow" {
		t.Fatal(v)
	}

	// http_call answers from the calling team's invocation only: the secret
	// resolver is the caller's closure, and no egress means no network.
	resolve := func(team string) func(context.Context, HTTPRequest) (HTTPResponse, error) {
		return func(_ context.Context, req HTTPRequest) (HTTPResponse, error) {
			if team == "team-b" {
				return HTTPResponse{}, ErrHTTPDenied
			}
			return HTTPResponse{Status: 200, Body: "for " + team}, nil
		}
	}
	a := p.Invoke(context.Background(), Invocation{Team: "team-a", Input: []byte(jsInput("team-a", "http", "https://allowed.example/x")), HTTP: resolve("team-a")})
	b := p.Invoke(context.Background(), Invocation{Team: "team-b", Input: []byte(jsInput("team-b", "http", "https://allowed.example/x")), HTTP: resolve("team-b")})
	if va, vb := verdictOf(t, a), verdictOf(t, b); va.Reason != "status_200_for_team-a" || a.HTTPCalls != 1 || vb.Reason != "refused_denied" || b.HTTPDenied != 1 {
		t.Fatal(va.Reason, vb.Reason, a.HTTPCalls, b.HTTPDenied)
	}
	if v := verdictOf(t, run("team-a", "http", "https://allowed.example/x")); v.Reason != "refused_not_granted" {
		t.Fatal(v.Reason)
	}

	// Tenant isolation under concurrency: every call sees only its own input.
	// These calls also run on the 10 s engine: 16 concurrent fresh contexts
	// under the race detector on a 2-core CI runner passed the 500 ms
	// deadline, which says nothing about isolation. A timeout still
	// fails the check below.
	var wg sync.WaitGroup
	errs := make(chan error, 48)
	for i := range 48 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			team := fmt.Sprintf("team-%d", i%8)
			want := fmt.Sprintf("payload %d", i)
			out := call(mp, team, jsInput(team, "echo", want))
			if out.Status == StatusRefusedTeam || out.Status == StatusRefusedGlobal {
				return
			}
			var v struct{ Texts []string }
			if out.Status != StatusOK || json.Unmarshal(out.Output, &v) != nil || len(v.Texts) != 2 || v.Texts[1] != team+":"+want {
				errs <- fmt.Errorf("%s: %s %s", team, out.Status, out.Output)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	counters := e.Counters()
	if counters[StatusTimeout] == 0 || counters[StatusProgramError] < 3 {
		t.Fatal(counters)
	}
	// The memory-limit and concurrency runs went through their own engine.
	if memory := me.Counters(); memory[StatusMemoryLimit] < 5 {
		t.Fatal(memory)
	}
}

// Without the grant the plugin has no host.http_call at all, and the bridge
// refuses the operation even if the prelude were bypassed.
func TestJavaScriptUngrantedHostCallIsRefused(t *testing.T) {
	s := newSigner(t)
	e := NewEngine(ceilings())
	defer e.Close(context.Background())
	p := load(t, e, s, jsManifest("js-nohttp", false), []byte(jsAdversary))
	if v := verdictOf(t, call(p, "a", jsInput("a", "ambient"))); !strings.Contains(v.Reason, "undefined_undefined_undefined_undefined_") {
		t.Fatal(v.Reason)
	}
	out := p.Invoke(context.Background(), Invocation{Team: "a", Input: []byte(jsInput("a", "http", "https://allowed.example/x")),
		HTTP: func(context.Context, HTTPRequest) (HTTPResponse, error) {
			t.Error("network reached")
			return HTTPResponse{}, nil
		}})
	if v := verdictOf(t, out); v.Reason != "refused_undefined" || out.HTTPCalls != 0 {
		t.Fatal(v.Reason)
	}
	// The bridge itself refuses http_call for an ungranted version, even
	// with a resolver present: the prelude is not the boundary.
	state := &callState{input: []byte(`{}`), maxHTTP: 4, maxBody: 1 << 10,
		http: func(context.Context, HTTPRequest) (HTTPResponse, error) {
			t.Error("network reached")
			return HTTPResponse{}, nil
		}}
	answer := p.jsBridge(state)(context.Background(), HostHTTPCall, []byte(`{"method":"GET","url":"https://allowed.example/x","headers":[],"body":""}`))
	if !strings.Contains(string(answer), `"not_granted"`) || state.httpDenied != 1 || state.httpCalls != 0 {
		t.Fatal(string(answer), state.httpDenied)
	}
	if answer := p.jsBridge(state)(context.Background(), "spawn", nil); !strings.Contains(string(answer), `"invalid_call"`) {
		t.Fatal(string(answer))
	}
}

// The QuickJS std and os modules are removed from the global object; even
// reached again through import() they find no file system, environment or
// process. A const arrow function is a valid entry point.
func TestJavaScriptModulesReachNothing(t *testing.T) {
	s := newSigner(t)
	e := NewEngine(ceilings())
	defer e.Close(context.Background())
	src := `let seen = "pending";
import("qjs:std").then((m) => { seen = "std:" + String(m.loadFile("/etc/passwd")) + ":" + String(m.getenv("HOME")); }, (e) => { seen = "refused"; });
import("qjs:os").then((m) => { try { seen += "|os:" + String(m.exec(["/bin/sh"])); } catch (e) { seen += "|os_threw"; } }, () => { seen += "|os_refused"; });
const guardrail = (request) => ({ action: "redact", texts: [seen] });`
	p := load(t, e, s, jsManifest("js-modules", false), []byte(src))
	if v := verdictOf(t, call(p, "a", jsInput("a", "x"))); len(v.Texts) != 1 || v.Texts[0] != "std:null:undefined|os_threw" {
		t.Fatal(v)
	}
}

func TestJavaScriptTamperedSourceOrManifestIsRefused(t *testing.T) {
	s := newSigner(t)
	e := NewEngine(ceilings())
	defer e.Close(context.Background())
	source := []byte(jsAdversary)
	m := jsManifest("js-tamper", false)
	refused := func(err error, reason string) {
		t.Helper()
		var r ErrRefused
		if !errors.As(err, &r) || r.Reason != reason {
			t.Fatalf("want %s, got %v", reason, err)
		}
	}
	tampered := []byte(strings.Replace(jsAdversary, `"deny", reason: "polluted"`, `"allow", reason: "polluted"`, 1))
	_, err := e.Load(context.Background(), s.keys, m, tampered, s.sign(m, source))
	refused(err, "signature_invalid")
	wider := m
	wider.Limits.TimeoutMS = 2000
	_, err = e.Load(context.Background(), s.keys, wider, source, s.sign(m, source))
	refused(err, "signature_invalid")
	// The runtime is signed: the same bytes cannot be relabeled.
	asWasm := m
	asWasm.Runtime = ""
	_, err = e.Load(context.Background(), s.keys, asWasm, source, s.sign(m, source))
	refused(err, "invalid_module")
	guard := module(t, "guardrail")
	asJS := manifest("js-tamper", false)
	asJS.Runtime = RuntimeJavaScript
	asJS.Limits.MemoryPages = 256
	_, err = e.Load(context.Background(), s.keys, asJS, guard, s.sign(asJS, guard))
	refused(err, "invalid_source")
	_, err = e.Load(context.Background(), s.keys, m, source, nil)
	refused(err, "signature_unsigned")
	// A syntax error never loads; nothing of the source runs to find out.
	broken := []byte("function guardrail( {")
	_, err = e.Load(context.Background(), s.keys, m, broken, s.sign(m, broken))
	refused(err, "invalid_source")
	topLevel := []byte(`for (;;) {}`)
	if _, err := e.Load(context.Background(), s.keys, m, topLevel, s.sign(m, topLevel)); err != nil {
		t.Fatal("compiling ran the source:", err)
	}
	small := m
	small.Limits.MemoryPages = 8
	_, err = e.Load(context.Background(), s.keys, small, source, s.sign(small, source))
	refused(err, "memory_limit")
	if _, err := DecodeManifest([]byte(strings.Replace(string(m.Canonical()), `"runtime":"javascript"`, `"runtime":"wasm"`, 1))); err == nil {
		t.Fatal("non-canonical runtime accepted")
	}
}

func TestJavaScriptTeamConcurrencyIsBounded(t *testing.T) {
	s := newSigner(t)
	e := NewEngine(ceilings())
	defer e.Close(context.Background())
	m := jsManifest("js-busy", false)
	m.Limits.TimeoutMS = 400
	p := load(t, e, s, m, []byte(jsAdversary))
	var wg sync.WaitGroup
	statuses := make(chan string, 3)
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses <- call(p, "busy", jsInput("busy", "loop")).Status
		}()
	}
	time.Sleep(100 * time.Millisecond)
	if out := call(p, "quiet", jsInput("quiet", "fine")); out.Status != StatusOK {
		t.Fatal("other team refused", out.Status)
	}
	wg.Wait()
	close(statuses)
	got := map[string]int{}
	for st := range statuses {
		got[st]++
	}
	if got[StatusTimeout] != 2 || got[StatusRefusedTeam] != 1 {
		t.Fatal(got)
	}
}

// BenchmarkJavaScriptGuardrailCall measures a fresh instance plus call of
// the JavaScript example for a 1 KiB and a 64 KiB text.
func BenchmarkJavaScriptGuardrailCall(b *testing.B) {
	source, err := os.ReadFile("../../extensions/examples/javascript-guardrail/plugin.js")
	if err != nil {
		b.Fatal(err)
	}
	s := newSigner(b)
	c := ceilings()
	c.MaxConcurrency, c.TeamMaxConcurrency = 1024, 1024
	e := NewEngine(c)
	defer e.Close(context.Background())
	m := jsManifest("js-bench", false)
	m.Limits.MaxOutputBytes = 256 << 10
	p := load(b, e, s, m, source)
	for _, size := range []int{1 << 10, 64 << 10} {
		text := strings.Repeat("lorem ipsum TCK-1234 ", size/21+1)[:size]
		input, _ := json.Marshal(map[string]any{"hook": "guardrail", "stage": "input", "texts": []string{text}})
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			for b.Loop() {
				if out := p.Invoke(context.Background(), Invocation{Team: "t", Input: input}); out.Status != StatusOK {
					b.Fatal(out.Status)
				}
			}
		})
	}
}
