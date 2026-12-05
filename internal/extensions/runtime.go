package extensions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

// Ceilings are the boot limits. A manifest may ask for less, never more.
type Ceilings struct {
	MaxModuleBytes     int
	MaxMemoryPages     int
	MaxTimeout         time.Duration
	MaxOutputBytes     int
	MaxInputBytes      int
	MaxConcurrency     int
	TeamMaxConcurrency int
	MaxHTTPCalls       int
	MaxHTTPBodyBytes   int
}

// Outcome statuses. Only ok carries output.
const (
	StatusOK             = "ok"
	StatusTimeout        = "timeout"
	StatusCanceled       = "canceled"
	StatusTrap           = "trap"
	StatusExit           = "exit_nonzero"
	StatusOutputLimit    = "output_limit"
	StatusInputTooLarge  = "input_too_large"
	StatusRefusedGlobal  = "refused_concurrency"
	StatusRefusedTeam    = "refused_team_concurrency"
	StatusInstantiate    = "instantiate_failed"
	StatusMemoryLimit    = "memory_limit"
	StatusRuntimeClosed  = "unavailable"
	exitOutputLimit      = 0xe0000001
	wasiModule           = wasi_snapshot_preview1.ModuleName
	hostModule           = "m7gtw"
	maxHTTPRequestBytes  = 70 << 10
	maxHTTPHeaderEntries = 16
)

// Engine owns the loaded plugins and the per-replica admission. It is safe
// for concurrent use.
type Engine struct {
	ceilings Ceilings
	global   chan struct{}
	mu       sync.Mutex
	teams    map[string]chan struct{}
	loaded   map[string]*Plugin
	// Refusals and outcomes are counted per process, for the inventory.
	counters sync.Map // status -> *atomic.Int64
}

// NewEngine returns an engine with the given ceilings.
func NewEngine(c Ceilings) *Engine {
	if c.MaxConcurrency < 1 {
		c.MaxConcurrency = 1
	}
	if c.TeamMaxConcurrency < 1 {
		c.TeamMaxConcurrency = 1
	}
	return &Engine{ceilings: c, global: make(chan struct{}, c.MaxConcurrency), teams: map[string]chan struct{}{}, loaded: map[string]*Plugin{}}
}

// Ceilings returns the boot limits.
func (e *Engine) Ceilings() Ceilings { return e.ceilings }

func (e *Engine) count(status string) {
	v, _ := e.counters.LoadOrStore(status, new(atomic.Int64))
	v.(*atomic.Int64).Add(1)
}

// Counters returns the outcome counts of this process.
func (e *Engine) Counters() map[string]int64 {
	out := map[string]int64{}
	e.counters.Range(func(k, v any) bool {
		out[k.(string)] = v.(*atomic.Int64).Load()
		return true
	})
	return out
}

// Plugin is one compiled, verified plugin version.
type Plugin struct {
	Manifest Manifest
	Digest   string
	KeyID    string
	LoadedAt time.Time
	engine   *Engine
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
	// js and source are set for a JavaScript plugin instead of compiled;
	// runtime is then the JavaScript engine's own runtime.
	js     *JSEngine
	source string
	limits Limits
	closed atomic.Bool
	// running is held shared by each call; closing waits for it, so an
	// upgrade or rollback never cuts a call that already started.
	running sync.RWMutex
}

// close stops new calls at once and releases the runtime when the calls
// in flight have finished.
func (p *Plugin) close(ctx context.Context) {
	p.closed.Store(true)
	go func() {
		p.running.Lock()
		defer p.running.Unlock()
		_ = p.runtime.Close(context.WithoutCancel(ctx))
	}()
}

// Limits returns the effective per-call limits (manifest capped by boot).
func (p *Plugin) Limits() Limits { return p.limits }

func loadKey(id, version, digest string) string { return id + "@" + version + "#" + digest }

// ErrRefused is returned by Load for a module that must not run; the message
// is safe to show to an administrator.
type ErrRefused struct{ Reason, Detail string }

func (e ErrRefused) Error() string { return e.Reason + ": " + e.Detail }

// Load verifies and compiles a plugin version, or returns the cached one.
// The signature is checked on every load against the current trusted keys:
// the stored verdict is never trusted, so a tampered row or a revoked key
// is refused here.
func (e *Engine) Load(ctx context.Context, keys []TrustedKey, m Manifest, module []byte, sig *Signature) (*Plugin, error) {
	if err := m.Validate(); err != nil {
		return nil, ErrRefused{"invalid_manifest", err.Error()}
	}
	if len(module) == 0 || len(module) > e.ceilings.MaxModuleBytes {
		return nil, ErrRefused{"module_too_large", fmt.Sprintf("module must be 1-%d bytes", e.ceilings.MaxModuleBytes)}
	}
	javascript := m.Runtime == RuntimeJavaScript
	if javascript {
		if !utf8.Valid(module) || bytes.IndexByte(module, 0) >= 0 {
			return nil, ErrRefused{"invalid_source", "JavaScript source must be UTF-8 text without NUL bytes"}
		}
	} else if err := checkTables(module); errors.Is(err, errMalformed) {
		return nil, ErrRefused{"invalid_module", "the module is not well-formed WebAssembly"}
	} else if err != nil {
		return nil, ErrRefused{"table_limit", err.Error()}
	}
	digest := ModuleDigest(module)
	if verdict := Verify(keys, m, digest, sig); verdict != SignatureVerified {
		return nil, ErrRefused{"signature_" + verdict, "the module and manifest are not signed by a trusted key"}
	}
	key := loadKey(m.ID, m.Version, digest)
	e.mu.Lock()
	if p := e.loaded[key]; p != nil {
		e.mu.Unlock()
		return p, nil
	}
	e.mu.Unlock()
	limits := m.Limits
	limits.MemoryPages = min(limits.MemoryPages, e.ceilings.MaxMemoryPages)
	limits.TimeoutMS = min(limits.TimeoutMS, int(e.ceilings.MaxTimeout/time.Millisecond))
	limits.MaxOutputBytes = min(limits.MaxOutputBytes, e.ceilings.MaxOutputBytes)
	limits.MaxHTTPCalls = min(limits.MaxHTTPCalls, e.ceilings.MaxHTTPCalls)
	if slices.Contains(m.HostFunctions, HostHTTPCall) && limits.MaxHTTPCalls == 0 {
		limits.MaxHTTPCalls = min(1, e.ceilings.MaxHTTPCalls)
	}
	if javascript {
		js, err := e.loadJS(ctx, module, limits)
		if err != nil {
			return nil, err
		}
		p := &Plugin{Manifest: m, Digest: digest, KeyID: sig.KeyID, LoadedAt: time.Now(), engine: e, runtime: js.runtime, js: js, source: string(module), limits: limits}
		return e.keep(ctx, key, p), nil
	}
	// One runtime per plugin version: the memory ceiling is a runtime
	// setting, and the host module links only this version's grants.
	pages := uint32(limits.MemoryPages) // #nosec G115 -- manifest limits pages to 1..65536
	cfg := wazero.NewRuntimeConfig().WithCloseOnContextDone(true).WithMemoryLimitPages(pages).WithCoreFeatures(api.CoreFeaturesV2 &^ api.CoreFeatureReferenceTypes)
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	fail := func(reason, detail string) (*Plugin, error) {
		_ = rt.Close(ctx)
		return nil, ErrRefused{reason, detail}
	}
	compiled, err := rt.CompileModule(ctx, module)
	if err != nil {
		return fail("invalid_module", "the module does not compile as WebAssembly 2.0")
	}
	if err := checkImports(compiled, m.HostFunctions); err != nil {
		return fail("forbidden_import", err.Error())
	}
	if _, ok := compiled.ExportedFunctions()["_start"]; !ok {
		return fail("invalid_module", "the module must export _start")
	}
	for _, mem := range compiled.ExportedMemories() {
		if mem.Min() > pages {
			return fail("memory_limit", "the module's initial memory exceeds its memory limit")
		}
	}
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		return fail("runtime_unavailable", "WASI could not be linked")
	}
	if err := instantiateHost(ctx, rt, m.HostFunctions); err != nil {
		return fail("runtime_unavailable", "host functions could not be linked")
	}
	p := &Plugin{Manifest: m, Digest: digest, KeyID: sig.KeyID, LoadedAt: time.Now(), engine: e, runtime: rt, compiled: compiled, limits: limits}
	return e.keep(ctx, key, p), nil
}

// keep registers a freshly loaded version, or releases it when a
// concurrent load of the same version won.
func (e *Engine) keep(ctx context.Context, key string, p *Plugin) *Plugin {
	e.mu.Lock()
	defer e.mu.Unlock()
	if prior := e.loaded[key]; prior != nil {
		_ = p.runtime.Close(ctx)
		return prior
	}
	e.loaded[key] = p
	return p
}

// Unload releases every loaded version of id except keep (an empty keep
// releases all). In-flight calls finish on their own instance first: closing
// a runtime closes its instances, so a call racing with Unload ends with
// StatusRuntimeClosed rather than running stale code.
func (e *Engine) Unload(ctx context.Context, id, keep string) {
	e.mu.Lock()
	var stale []*Plugin
	for k, p := range e.loaded {
		if p.Manifest.ID == id && p.Manifest.Version != keep {
			stale = append(stale, p)
			delete(e.loaded, k)
		}
	}
	e.mu.Unlock()
	for _, p := range stale {
		p.close(ctx)
	}
}

// Release closes one loaded version (an upload or review that only
// validated it); a later call loads it again.
func (e *Engine) Release(ctx context.Context, id, version string) {
	e.mu.Lock()
	var stale []*Plugin
	for k, p := range e.loaded {
		if p.Manifest.ID == id && p.Manifest.Version == version {
			stale = append(stale, p)
			delete(e.loaded, k)
		}
	}
	e.mu.Unlock()
	for _, p := range stale {
		p.close(ctx)
	}
}

// Loaded lists the loaded plugin versions.
func (e *Engine) Loaded() []*Plugin {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]*Plugin, 0, len(e.loaded))
	for _, p := range e.loaded {
		out = append(out, p)
	}
	return out
}

// Close releases every runtime.
func (e *Engine) Close(ctx context.Context) {
	e.mu.Lock()
	loaded := e.loaded
	e.loaded = map[string]*Plugin{}
	e.mu.Unlock()
	for _, p := range loaded {
		p.close(ctx)
	}
}

// checkImports refuses any import outside WASI preview 1 and the granted
// host functions, and any imported memory, table or global: a module that
// asks for an ungranted capability does not load at all.
func checkImports(compiled wazero.CompiledModule, granted []string) error {
	allowed := map[string]bool{"input_len": true, "input_read": true, "output_write": true, "result_read": true}
	for _, g := range granted {
		allowed[g] = true
	}
	for _, f := range compiled.ImportedFunctions() {
		module, name, _ := f.Import()
		switch {
		case module == wasiModule:
		case module == hostModule && allowed[name]:
		case module == hostModule:
			return fmt.Errorf("the module imports host function %s, which its manifest does not grant", name)
		default:
			return fmt.Errorf("the module imports from %q; only %s and %s are linked", module, hostModule, wasiModule)
		}
	}
	if len(compiled.ImportedMemories()) > 0 {
		return errors.New("the module imports a memory; it must define its own")
	}
	return nil
}

// HTTPHeader is one request header. When Secret is set the host appends the
// calling team's value of that secret to Value; the plugin never sees it.
type HTTPHeader struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Secret string `json:"secret,omitempty"`
}

// HTTPRequest is what a plugin asks http_call to send.
type HTTPRequest struct {
	Method  string       `json:"method"`
	URL     string       `json:"url"`
	Headers []HTTPHeader `json:"headers"`
	Body    string       `json:"body"`
}

// HTTPResponse is what http_call returns to the plugin.
type HTTPResponse struct {
	Status      int    `json:"status"`
	ContentType string `json:"content_type,omitempty"`
	Body        string `json:"body"`
}

// HTTP error codes returned by http_call (negative i32).
const (
	HTTPErrDenied     = -2
	HTTPErrBudget     = -3
	HTTPErrInvalid    = -4
	HTTPErrUpstream   = -5
	HTTPErrTooLarge   = -6
	HTTPErrNotGranted = -7
)

// ErrHTTPDenied marks an egress or secret refusal by the host.
var ErrHTTPDenied = errors.New("destination or secret not allowed for this team")

// ErrHTTPTooLarge marks a response above the body bound.
var ErrHTTPTooLarge = errors.New("response exceeds the bound")

// Invocation is one call. Everything a host function can reach comes from
// here, so it holds only the calling team's request and egress.
type Invocation struct {
	Team  string
	Input []byte
	// HTTP performs an allowed request for this team; nil means no network.
	HTTP func(ctx context.Context, req HTTPRequest) (HTTPResponse, error)
}

// Outcome is the result of one call; it never carries plugin logs.
type Outcome struct {
	Status      string
	Output      []byte
	Duration    time.Duration
	HTTPCalls   int
	HTTPDenied  int
	MemoryPages uint32
}

type stateKey struct{}

type callState struct {
	input      []byte
	output     bytes.Buffer
	maxOutput  int
	cut        bool
	result     []byte
	http       func(ctx context.Context, req HTTPRequest) (HTTPResponse, error)
	httpCalls  int
	httpDenied int
	maxHTTP    int
	maxBody    int
}

func stateOf(ctx context.Context) *callState {
	s, _ := ctx.Value(stateKey{}).(*callState)
	return s
}

func (e *Engine) acquire(team string) (func(), string) {
	select {
	case e.global <- struct{}{}:
	default:
		return nil, StatusRefusedGlobal
	}
	e.mu.Lock()
	ch := e.teams[team]
	if ch == nil {
		ch = make(chan struct{}, e.ceilings.TeamMaxConcurrency)
		e.teams[team] = ch
	}
	e.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
		<-e.global
		return nil, StatusRefusedTeam
	}
	return func() { <-ch; <-e.global }, ""
}

// Invoke runs the plugin once in a fresh instance. A trap, a timeout or a
// panic inside a host function never escapes: it becomes an outcome.
func (p *Plugin) Invoke(ctx context.Context, inv Invocation) (out Outcome) {
	started := time.Now()
	defer func() {
		if v := recover(); v != nil {
			out = Outcome{Status: StatusTrap}
		}
		out.Duration = time.Since(started)
		p.engine.count(out.Status)
	}()
	p.running.RLock()
	defer p.running.RUnlock()
	if p.closed.Load() {
		return Outcome{Status: StatusRuntimeClosed}
	}
	if len(inv.Input) > p.engine.ceilings.MaxInputBytes {
		return Outcome{Status: StatusInputTooLarge}
	}
	release, refused := p.engine.acquire(inv.Team)
	if refused != "" {
		return Outcome{Status: refused}
	}
	defer release()
	state := &callState{input: inv.Input, maxOutput: p.limits.MaxOutputBytes, http: inv.HTTP, maxHTTP: p.limits.MaxHTTPCalls, maxBody: p.engine.ceilings.MaxHTTPBodyBytes}
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, stateKey{}, state), time.Duration(p.limits.TimeoutMS)*time.Millisecond)
	defer cancel()
	if p.js != nil {
		return p.invokeJS(ctx, state)
	}
	// No file system, environment, arguments or real clock: the defaults
	// of a wazero module config are a sandbox (fake clocks, deterministic
	// randomness, discarded stdio), and nothing here widens them.
	cfg := wazero.NewModuleConfig().WithName("").WithStartFunctions()
	mod, err := p.runtime.InstantiateModule(ctx, p.compiled, cfg)
	if err != nil {
		if p.closed.Load() {
			return Outcome{Status: StatusRuntimeClosed}
		}
		return Outcome{Status: classify(ctx, err, StatusInstantiate)}
	}
	defer mod.Close(context.Background())
	_, err = mod.ExportedFunction("_start").Call(ctx)
	out = Outcome{HTTPCalls: state.httpCalls, HTTPDenied: state.httpDenied}
	if m := mod.Memory(); m != nil {
		out.MemoryPages = m.Size() / 65536
	}
	switch {
	case state.cut:
		out.Status = StatusOutputLimit
	case err == nil:
		out.Status, out.Output = StatusOK, bytes.Clone(state.output.Bytes())
	default:
		var exit *sys.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 0 && ctx.Err() == nil {
			out.Status, out.Output = StatusOK, bytes.Clone(state.output.Bytes())
		} else {
			out.Status = classify(ctx, err, StatusTrap)
			// A failure right at the ceiling is the allocator refusing
			// to grow: report it as the memory limit it is.
			if out.Status == StatusTrap || out.Status == StatusExit {
				if out.MemoryPages+64 >= uint32(p.limits.MemoryPages) { // #nosec G115 -- manifest limits pages to 1..65536
					out.Status = StatusMemoryLimit
				}
			}
		}
	}
	return out
}

func classify(ctx context.Context, err error, fallback string) string {
	var exit *sys.ExitError
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case sys.ExitCodeDeadlineExceeded:
			return StatusTimeout
		case sys.ExitCodeContextCanceled:
			return StatusCanceled
		case exitOutputLimit:
			return StatusOutputLimit
		}
		return StatusExit
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return StatusTimeout
	case ctx.Err() != nil:
		return StatusCanceled
	}
	return fallback
}
