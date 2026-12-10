package extensions

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test plugins are built from source with the standard Go toolchain
// (GOOS=wasip1 GOARCH=wasm), so the adversarial cases run real compiled Go.
var (
	buildOnce sync.Once
	buildErr  error
	modules   = map[string][]byte{}
)

func module(t testing.TB, name string) []byte {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "m7gtw-ext-")
		if err != nil {
			buildErr = err
			return
		}
		defer os.RemoveAll(dir)
		for name, pkg := range map[string]string{"adversary": "./testdata/adversary", "guardrail": "../../extensions/examples/go-guardrail"} {
			out := filepath.Join(dir, name+".wasm")
			cmd := exec.Command("go", "build", "-o", out, pkg)
			cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
			if b, err := cmd.CombinedOutput(); err != nil {
				buildErr = fmt.Errorf("build %s: %v\n%s", name, err, b)
				return
			}
			modules[name], buildErr = os.ReadFile(out)
			if buildErr != nil {
				return
			}
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return modules[name]
}

type signer struct {
	keys    []TrustedKey
	private ed25519.PrivateKey
}

func newSigner(t testing.TB) signer {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return signer{keys: []TrustedKey{{ID: "test-key", PublicKey: base64.StdEncoding.EncodeToString(pub)}}, private: priv}
}

func (s signer) sign(m Manifest, mod []byte) *Signature {
	sig := Sign(m, mod, "test-key", s.private)
	return &sig
}

func manifest(id string, http bool) Manifest {
	m := Manifest{ID: id, Version: "1.0.0", Name: id, Kind: KindGuardrail, ABI: ABI, HostFunctions: []string{}, Egress: []string{}, Secrets: []string{},
		Limits: Limits{MemoryPages: 1024, TimeoutMS: 500, MaxOutputBytes: 64 << 10}}
	if http {
		m.HostFunctions = []string{HostHTTPCall}
		m.Egress = []string{"https://allowed.example"}
		m.Secrets = []string{"API_TOKEN"}
		m.Limits.MaxHTTPCalls = 2
	}
	return m
}

func ceilings() Ceilings {
	return Ceilings{MaxModuleBytes: 32 << 20, MaxMemoryPages: 2048, MaxTimeout: 2 * time.Second, MaxOutputBytes: 1 << 20, MaxInputBytes: 1 << 20,
		MaxConcurrency: 16, TeamMaxConcurrency: 2, MaxHTTPCalls: 4, MaxHTTPBodyBytes: 64 << 10}
}

func load(t testing.TB, e *Engine, s signer, m Manifest, mod []byte) *Plugin {
	t.Helper()
	p, err := e.Load(context.Background(), s.keys, m, mod, s.sign(m, mod))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func call(p *Plugin, team, input string) Outcome {
	return p.Invoke(context.Background(), Invocation{Team: team, Input: []byte(input)})
}

func TestSandboxDeniesHostAccessAndBoundsResources(t *testing.T) {
	adv := module(t, "adversary")
	s := newSigner(t)
	e := NewEngine(ceilings())
	defer e.Close(context.Background())
	p := load(t, e, s, manifest("adversary", true), adv)

	// Env, files, directory listing, writes and sockets all fail inside.
	out := call(p, "team-a", `{"mode":"escape"}`)
	if out.Status != StatusOK {
		t.Fatal(out.Status)
	}
	var seen map[string]string
	if err := json.Unmarshal(out.Output, &seen); err != nil {
		t.Fatal(err, string(out.Output))
	}
	for k, v := range map[string]string{"file": "denied", "dir": "denied", "env": "empty", "socket": "denied", "write": "denied"} {
		if seen[k] != v {
			t.Errorf("%s: %q", k, seen[k])
		}
	}

	// An infinite loop is killed at the deadline.
	started := time.Now()
	if out := call(p, "team-a", `{"mode":"loop"}`); out.Status != StatusTimeout || time.Since(started) > 2*time.Second {
		t.Fatal("loop", out.Status, time.Since(started))
	}
	// A memory bomb is refused at the page ceiling, not by the host OOM.
	if out := call(p, "team-a", `{"mode":"memory"}`); out.Status == StatusOK || out.MemoryPages > 1024 {
		t.Fatal("memory bomb", out.Status, out.MemoryPages)
	}
	// Output past the limit is cut and nothing is returned.
	if out := call(p, "team-a", `{"mode":"flood"}`); out.Status != StatusOutputLimit || len(out.Output) != 0 {
		t.Fatal("flood", out.Status, len(out.Output))
	}
	// A panic and a non-zero exit become outcomes; the host keeps running.
	for _, mode := range []string{"panic", "exit"} {
		if out := call(p, "team-a", `{"mode":"`+mode+`"}`); out.Status != StatusExit {
			t.Fatal(mode, out.Status)
		}
	}
	if out := call(p, "team-a", `{"mode":"echo","echo":"still alive"}`); out.Status != StatusOK || string(out.Output) != "still alive" {
		t.Fatal("after crashes", out.Status, string(out.Output))
	}
	// Input above the ceiling never reaches the plugin.
	big := strings.Repeat("x", (1<<20)+1)
	if out := call(p, "team-a", big); out.Status != StatusInputTooLarge {
		t.Fatal(out.Status)
	}
	counters := e.Counters()
	if counters[StatusTimeout] == 0 || counters[StatusOutputLimit] == 0 {
		t.Fatal(counters)
	}
}

// isolationLimits takes the per-call time limit out of a test about
// isolation. The limit counts on the wall clock from the start of Invoke,
// instance creation included: under the race detector, on a runner busy
// with other packages, one call outran the usual 500 ms and came back empty
// (StatusTimeout), and an assertion about which team saw what failed for a
// reason that has nothing to do with isolation. The time limit has its own
// test (TestSandboxDeniesHostAccessAndBoundsResources); here it is the
// longest a manifest may declare, a minute, so only a call hung for that long
// reaches it, and every call's status is asserted: a call cut by any limit
// fails naming its status instead of passing unseen or failing as a leak.
func isolationLimits() (Ceilings, Manifest) {
	c := ceilings()
	c.MaxTimeout = time.Minute
	m := manifest("adversary", true)
	m.Limits.TimeoutMS = int(c.MaxTimeout / time.Millisecond)
	return c, m
}

func TestFreshInstancePerCallIsolatesTenants(t *testing.T) {
	adv := module(t, "adversary")
	s := newSigner(t)
	limits, m := isolationLimits()
	e := NewEngine(limits)
	defer e.Close(context.Background())
	p := load(t, e, s, m, adv)
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			team := fmt.Sprintf("team-%d", i%8)
			want := fmt.Sprintf("payload of call %d for %s", i, team)
			// A call either runs and sees only its own input, or is refused
			// by the concurrency ceilings before it starts.
			switch out := call(p, team, `{"mode":"echo","echo":"`+want+`"}`); out.Status {
			case StatusOK:
				if string(out.Output) != want {
					errs <- fmt.Errorf("%s saw %q", team, out.Output)
				}
			case StatusRefusedTeam, StatusRefusedGlobal:
			default:
				errs <- fmt.Errorf("%s: call ended %s", team, out.Status)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	// Host functions answer only from the calling team's invocation: the
	// secret resolver is the caller's closure.
	resolve := func(team string) func(context.Context, HTTPRequest) (HTTPResponse, error) {
		return func(_ context.Context, req HTTPRequest) (HTTPResponse, error) {
			for _, h := range req.Headers {
				if h.Secret == "API_TOKEN" && team == "team-b" {
					return HTTPResponse{}, ErrHTTPDenied
				}
			}
			return HTTPResponse{Status: 200, Body: "for " + team}, nil
		}
	}
	a := p.Invoke(context.Background(), Invocation{Team: "team-a", Input: []byte(`{"mode":"http","url":"https://allowed.example/x","secret":"API_TOKEN"}`), HTTP: resolve("team-a")})
	b := p.Invoke(context.Background(), Invocation{Team: "team-b", Input: []byte(`{"mode":"http","url":"https://allowed.example/x","secret":"API_TOKEN"}`), HTTP: resolve("team-b")})
	if a.Status != StatusOK || b.Status != StatusOK || !strings.Contains(string(a.Output), "for team-a") ||
		!strings.Contains(string(b.Output), "not allowed") || b.HTTPDenied != 1 {
		t.Fatal(a.Status, string(a.Output), b.Status, string(b.Output), b.HTTPDenied)
	}
	// No network at all when the invocation carries no egress.
	none := call(p, "team-a", `{"mode":"http","url":"https://allowed.example/x"}`)
	if none.Status != StatusOK || !strings.Contains(string(none.Output), "not granted") {
		t.Fatal(none.Status, string(none.Output))
	}
}

func TestUngrantedHostFunctionUnsignedAndTamperedModulesAreRefused(t *testing.T) {
	adv := module(t, "adversary")
	guard := module(t, "guardrail")
	s := newSigner(t)
	e := NewEngine(ceilings())
	defer e.Close(context.Background())
	refused := func(err error, reason string) {
		t.Helper()
		var r ErrRefused
		if !errors.As(err, &r) || r.Reason != reason {
			t.Fatalf("want %s, got %v", reason, err)
		}
	}
	// The adversary imports http_call: without the grant it never loads.
	m := manifest("adversary", false)
	_, err := e.Load(context.Background(), s.keys, m, adv, s.sign(m, adv))
	refused(err, "forbidden_import")
	// The example guardrail does not import it and loads without network.
	g := manifest("guardrail", false)
	if _, err := e.Load(context.Background(), s.keys, g, guard, s.sign(g, guard)); err != nil {
		t.Fatal(err)
	}
	// Unsigned, signed by an unknown key, tampered module, tampered manifest.
	_, err = e.Load(context.Background(), s.keys, g, guard, nil)
	refused(err, "signature_unsigned")
	other := newSigner(t)
	_, err = e.Load(context.Background(), s.keys, g, guard, other.sign(g, guard))
	refused(err, "signature_invalid")
	_, err = e.Load(context.Background(), nil, g, guard, s.sign(g, guard))
	refused(err, "signature_untrusted_key")
	tampered := append([]byte{}, guard...)
	tampered[len(tampered)-10] ^= 0xff
	_, err = e.Load(context.Background(), s.keys, g, tampered, s.sign(g, guard))
	refused(err, "signature_invalid")
	wider := g
	wider.Limits.TimeoutMS = 60000
	_, err = e.Load(context.Background(), s.keys, wider, guard, s.sign(g, guard))
	refused(err, "signature_invalid")
	// Not WebAssembly at all.
	junk := []byte("\x00asm\x01\x00\x00\x00garbage")
	_, err = e.Load(context.Background(), s.keys, g, junk, s.sign(g, junk))
	refused(err, "invalid_module")
}

func TestTeamConcurrencyIsBoundedAndRefusalsCounted(t *testing.T) {
	adv := module(t, "adversary")
	s := newSigner(t)
	e := NewEngine(ceilings())
	defer e.Close(context.Background())
	m := manifest("adversary", true)
	m.Limits.TimeoutMS = 400
	p := load(t, e, s, m, adv)
	var wg sync.WaitGroup
	statuses := make(chan string, 3)
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses <- call(p, "busy-team", `{"mode":"loop"}`).Status
		}()
	}
	time.Sleep(100 * time.Millisecond)
	// Another team is unaffected by busy-team's slots.
	if out := call(p, "quiet-team", `{"mode":"echo","echo":"ok"}`); out.Status != StatusOK {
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
	if e.Counters()[StatusRefusedTeam] != 1 {
		t.Fatal(e.Counters())
	}
}

func TestUnloadAndRollbackSwitchVersionsWithoutRestart(t *testing.T) {
	guard := module(t, "guardrail")
	adv := module(t, "adversary")
	s := newSigner(t)
	e := NewEngine(ceilings())
	defer e.Close(context.Background())
	v1 := manifest("switch", false)
	p1 := load(t, e, s, v1, guard)
	v2 := manifest("switch", true)
	v2.Version = "2.0.0"
	p2 := load(t, e, s, v2, adv)
	if out := call(p2, "t", `{"mode":"echo","echo":"v2"}`); string(out.Output) != "v2" {
		t.Fatal(out.Status)
	}
	// Roll back to 1.0.0: 2.0.0 is released and a stale handle refuses.
	e.Unload(context.Background(), "switch", "1.0.0")
	if out := call(p2, "t", `{"mode":"echo","echo":"v2"}`); out.Status != StatusRuntimeClosed {
		t.Fatal("stale version ran", out.Status)
	}
	out := call(p1, "t", `{"hook":"guardrail","stage":"input","texts":["see TCK-1234"]}`)
	if out.Status != StatusOK || !strings.Contains(string(out.Output), `"redact"`) || !strings.Contains(string(out.Output), "[TICKET]") {
		t.Fatal(out.Status, string(out.Output))
	}
	if len(e.Loaded()) != 1 {
		t.Fatal(len(e.Loaded()))
	}
}

func TestManifestCanonicalShape(t *testing.T) {
	m := manifest("shape", true)
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*Manifest){
		"unsorted egress":   func(m *Manifest) { m.Egress = []string{"https://b.example", "https://a.example"} },
		"egress with path":  func(m *Manifest) { m.Egress = []string{"https://a.example/path"} },
		"egress uppercase":  func(m *Manifest) { m.Egress = []string{"https://A.example"} },
		"unknown function":  func(m *Manifest) { m.HostFunctions = []string{"spawn"} },
		"egress without fn": func(m *Manifest) { m.HostFunctions = []string{} },
		"bad version":       func(m *Manifest) { m.Version = "1.0" },
		"zero memory":       func(m *Manifest) { m.Limits.MemoryPages = 0 },
	} {
		bad := m
		edit(&bad)
		if bad.Validate() == nil {
			t.Error(name, "accepted")
		}
	}
	if _, err := DecodeManifest([]byte(`{"id":"x1","extra":true}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
}

// BenchmarkGuardrailCall measures instantiate plus call of the example Go
// guardrail, the per-request cost of the hook, for a 1 KiB and a 64 KiB body.
func BenchmarkGuardrailCall(b *testing.B) {
	guard := module(b, "guardrail")
	s := newSigner(b)
	c := ceilings()
	c.MaxConcurrency, c.TeamMaxConcurrency = 1024, 1024
	e := NewEngine(c)
	defer e.Close(context.Background())
	m := manifest("bench", false)
	m.Limits.MaxOutputBytes = 256 << 10
	p := load(b, e, s, m, guard)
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

// A table is Go heap the page ceiling does not see: a module with a huge
// table is refused before it compiles, and table.grow needs the
// reference-types feature, which plugins do not get.
func TestTableBombIsRefused(t *testing.T) {
	s := newSigner(t)
	e := NewEngine(ceilings())
	defer e.Close(context.Background())
	header := []byte("\x00asm\x01\x00\x00\x00")
	for name, section := range map[string][]byte{
		// one funcref table, min 2^27, no maximum
		"huge minimum": {0x04, 0x07, 0x01, 0x70, 0x00, 0x80, 0x80, 0x80, 0x40},
		// min 1, max 2^27
		"huge maximum": {0x04, 0x08, 0x01, 0x70, 0x01, 0x01, 0x80, 0x80, 0x80, 0x40},
	} {
		mod := append(append([]byte{}, header...), section...)
		m := manifest("tables", false)
		_, err := e.Load(context.Background(), s.keys, m, mod, s.sign(m, mod))
		var r ErrRefused
		if !errors.As(err, &r) || r.Reason != "table_limit" {
			t.Fatal(name, err)
		}
	}
	// (module (table 1 funcref) (func (export "_start") (drop (table.grow 0 (ref.null func) (i32.const 1000000)))))
	grow := []byte("\x00asm\x01\x00\x00\x00" +
		"\x01\x04\x01\x60\x00\x00" + // type: () -> ()
		"\x03\x02\x01\x00" + // func 0: type 0
		"\x04\x04\x01\x70\x00\x01" + // table: funcref min 1
		"\x07\x0a\x01\x06_start\x00\x00" + // export _start
		"\x0a\x0e\x01\x0c\x00\xd0\x70\x41\xc0\x84\x3d\xfc\x0f\x00\x1a\x0b") // ref.null func; i32.const 1e6; table.grow 0; drop; end
	m := manifest("grow", false)
	_, err := e.Load(context.Background(), s.keys, m, grow, s.sign(m, grow))
	var r ErrRefused
	if !errors.As(err, &r) || r.Reason != "invalid_module" {
		t.Fatal("table.grow compiled", err)
	}
}

// The AssemblyScript example was built here with asc 0.28.21 (see
// extensions/examples/assemblyscript-guardrail; 0.28.20 builds the same
// bytes) and is kept as testdata so the hermetic suite runs it without the
// compiler.
func assemblyScriptModule(t testing.TB) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/assemblyscript-guardrail.wasm")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAssemblyScriptExampleRunsWithoutWASI(t *testing.T) {
	mod := assemblyScriptModule(t)
	s := newSigner(t)
	e := NewEngine(ceilings())
	defer e.Close(context.Background())
	p := load(t, e, s, manifest("as-guard", false), mod)
	if out := call(p, "t", `{"hook":"guardrail","stage":"input","texts":["Project Bluebird status"]}`); string(out.Output) != `{"action":"deny","reason":"codename"}` {
		t.Fatal(out.Status, string(out.Output))
	}
	if out := call(p, "t", `{"hook":"guardrail","stage":"input","texts":["hello"]}`); string(out.Output) != `{"action":"allow"}` {
		t.Fatal(out.Status, string(out.Output))
	}
}

func BenchmarkAssemblyScriptGuardrailCall(b *testing.B) {
	mod := assemblyScriptModule(b)
	s := newSigner(b)
	c := ceilings()
	c.MaxConcurrency, c.TeamMaxConcurrency = 1024, 1024
	e := NewEngine(c)
	defer e.Close(context.Background())
	p := load(b, e, s, manifest("as-bench", false), mod)
	for _, size := range []int{1 << 10, 64 << 10} {
		input, _ := json.Marshal(map[string]any{"hook": "guardrail", "stage": "input", "texts": []string{strings.Repeat("x", size)}})
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			for b.Loop() {
				if out := p.Invoke(context.Background(), Invocation{Team: "t", Input: input}); out.Status != StatusOK {
					b.Fatal(out.Status)
				}
			}
		})
	}
}

func BenchmarkJavaScriptProgram(b *testing.B) {
	e := jsEngine(b)
	bridge := func(context.Context, string, []byte) []byte { return []byte(`{"result":{"n":1}}`) }
	for b.Loop() {
		if out := e.Run(context.Background(), `let s = 0; for (let i = 0; i < 3; i++) s += tools.call("m", "t", {i}).n; return s`, bridge); out.Status != StatusOK {
			b.Fatal(out.Status)
		}
	}
}
