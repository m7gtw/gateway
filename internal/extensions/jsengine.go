package extensions

import (
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// The JavaScript runtime is QuickJS-ng compiled to WebAssembly (WASI
// preview 1), taken from github.com/fastschema/qjs v0.0.6 (MIT; QuickJS-ng
// is MIT) and pinned by digest. It runs on the same wazero engine and the
// same sandbox rules as a plugin: no file system, environment, arguments,
// sockets or real clock. The library's own Go loader mounts the working
// directory and the host clock, so it is not used; this file drives the
// module's exported C API directly.
//
//go:embed quickjs.wasm
var quickJSWasm []byte

// QuickJSSHA256 is the digest of the embedded quickjs.wasm. The engine
// refuses to start if the embedded bytes do not match it.
const QuickJSSHA256 = "88fcbeead33cca3ec8394feb0fb3eec8047ec9ac5062aba7a63799cee11989b7"

// QuickJSSource names the pinned origin of the module.
const QuickJSSource = "github.com/fastschema/qjs v0.0.6 qjs.wasm (QuickJS-ng)"

// jsCompilation keeps the machine code of quickjs.wasm in memory, so each
// JavaScript plugin version gets its own runtime (with its own memory
// ceiling) without compiling the 1 MB module again. Only compiled code is
// shared; every instance and every memory is still per call.
var jsCompilation = wazero.NewCompilationCache()

// errJSMemory is returned by NewJSEngine when the memory ceiling is below
// what the QuickJS module needs to start.
var errJSMemory = errors.New("the memory limit is below the JavaScript engine's initial memory")

// JSLimits bound one program run.
type JSLimits struct {
	MemoryPages     int
	HeapBytes       int
	StackBytes      int
	Timeout         time.Duration
	MaxProgramBytes int
	MaxResultBytes  int
}

// JSEngine compiles the QuickJS module once and runs each program in a fresh
// instance.
type JSEngine struct {
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
	limits   JSLimits
	// keepStd leaves std and os in place, for the test that proves they
	// reach nothing even when present.
	keepStd bool
}

// Bridge answers one host operation of a program with a JSON document
// {"result": ...} or {"error": {"code": ..., "message": ...}}.
type Bridge func(ctx context.Context, op string, payload []byte) []byte

type jsStateKey struct{}

type jsState struct {
	bridge Bridge
	ctx    context.Context
}

// NewJSEngine verifies the embedded module and compiles it.
func NewJSEngine(ctx context.Context, l JSLimits) (*JSEngine, error) {
	if ModuleDigest(quickJSWasm) != QuickJSSHA256 {
		return nil, errors.New("embedded quickjs.wasm does not match its pinned digest")
	}
	pages := uint32(l.MemoryPages) // #nosec G115 -- every caller passes validated pages: code mode 16..16384, a JS plugin manifest 1..65536 under the ceiling
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithCloseOnContextDone(true).WithMemoryLimitPages(pages).WithCompilationCache(jsCompilation))
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		_ = rt.Close(ctx)
		return nil, err
	}
	i32, i64 := api.ValueTypeI32, api.ValueTypeI64
	_, err := rt.NewHostModuleBuilder("env").NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(jsProxy), []api.ValueType{i32, i64, i32, i32}, []api.ValueType{i64}).
		Export("jsFunctionProxy").Instantiate(ctx)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, err
	}
	compiled, err := rt.CompileModule(ctx, quickJSWasm)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, err
	}
	for _, f := range compiled.ImportedFunctions() {
		if module, name, _ := f.Import(); module != wasiModule && !(module == "env" && name == "jsFunctionProxy") {
			_ = rt.Close(ctx)
			return nil, fmt.Errorf("quickjs.wasm imports %s.%s", module, name)
		}
	}
	for _, mem := range compiled.ExportedMemories() {
		if mem.Min() > pages {
			_ = rt.Close(ctx)
			return nil, errJSMemory
		}
	}
	return &JSEngine{runtime: rt, compiled: compiled, limits: l}, nil
}

// Limits returns the engine limits.
func (e *JSEngine) Limits() JSLimits { return e.limits }

// Close releases the engine.
func (e *JSEngine) Close(ctx context.Context) { _ = e.runtime.Close(ctx) }

// JSOutcome is the result of one program. Result is the JSON encoding of
// the program's return value; Error is a short, bounded message.
type JSOutcome struct {
	Status   string
	Result   []byte
	Error    string
	Duration time.Duration
}

// Program statuses beyond the shared ones.
const (
	StatusProgramError = "program_error"
	StatusProgramSize  = "program_too_large"
)

// jsPrelude exposes the bridge as a frozen tools object. A program is the
// body of a function: it uses return for its result.
const jsPrelude = `"use strict";
const __host = globalThis.__m7gtw;
delete globalThis.__m7gtw;
function __op(op, payload) {
  const answer = JSON.parse(__host(op, JSON.stringify(payload === undefined ? null : payload)));
  if (answer && answer.error) { const e = new Error(String(answer.error.message)); e.code = String(answer.error.code); throw e; }
  return answer ? answer.result : null;
}
const tools = Object.freeze({
  search: (query, limit) => __op("search", {query: String(query), limit: limit === undefined ? 0 : Number(limit)}),
  schema: (server, tool) => __op("schema", {server: String(server), tool: String(tool)}),
  call: (server, tool, args) => __op("call", {server: String(server), tool: String(tool), arguments: args === undefined ? {} : args}),
});
`

// jsDropStd removes the QuickJS std and os helper objects. Inside the
// sandbox they already reach nothing (no file system, environment or
// process), but a program has no use for them.
const jsDropStd = "delete globalThis.std; delete globalThis.os; delete globalThis.scriptArgs;\n"

// Run executes program in a fresh QuickJS instance.
func (e *JSEngine) Run(ctx context.Context, program string, bridge Bridge) JSOutcome {
	if len(program) > e.limits.MaxProgramBytes || !utf8.ValidString(program) || strings.ContainsRune(program, 0) {
		return JSOutcome{Status: StatusProgramSize}
	}
	prelude := jsDropStd + jsPrelude
	if e.keepStd {
		prelude = jsPrelude
	}
	source := prelude + "const __value = (function (tools) {\n" + program + "\n})(tools);\nJSON.stringify({value: __value === undefined ? null : __value});"
	return e.exec(ctx, bridge, jsScript{source: source, file: "program.js"})
}

// jsScript is one global script evaluated in the run's QuickJS context.
// compileOnly parses it without running it (a syntax check).
type jsScript struct {
	source, file string
	compileOnly  bool
}

// exec evaluates scripts in order, as strict global scripts of one fresh
// instance, and returns the string value of the last one.
func (e *JSEngine) exec(ctx context.Context, bridge Bridge, scripts ...jsScript) (out JSOutcome) {
	started := time.Now()
	defer func() {
		if v := recover(); v != nil {
			out = JSOutcome{Status: StatusTrap}
		}
		out.Duration = time.Since(started)
	}()
	ctx, cancel := context.WithTimeout(ctx, e.limits.Timeout)
	defer cancel()
	state := &jsState{bridge: bridge}
	ctx = context.WithValue(ctx, jsStateKey{}, state)
	state.ctx = ctx
	mod, err := e.runtime.InstantiateModule(ctx, e.compiled, wazero.NewModuleConfig().WithName("").WithStartFunctions())
	if err != nil {
		return JSOutcome{Status: classify(ctx, err, StatusInstantiate)}
	}
	defer mod.Close(context.Background())
	q := qjsCalls{ctx: ctx, mod: mod}
	handle := q.call("New_QJS", uint64(e.limits.HeapBytes), uint64(e.limits.StackBytes), 0, 0) // #nosec G115 -- positive limits validated by the extensions configuration
	jsCtx := q.call("QJS_GetContext", handle)
	proxy := q.call("QJS_CreateFunctionProxy", jsCtx, 1, 1, 0)
	global := q.call("JS_GetGlobalObject", jsCtx)
	q.call("JS_SetPropertyStr", jsCtx, global, q.cstring("__m7gtw"), proxy)
	var value uint64
	for _, script := range scripts {
		// 8 is JS_EVAL_TYPE_GLOBAL | JS_EVAL_FLAG_STRICT; 32 adds
		// JS_EVAL_FLAG_COMPILE_ONLY.
		flags := uint64(8)
		if script.compileOnly {
			flags |= 32
		}
		opt := q.call("QJS_CreateEvalOption", q.cstring(script.source), 0, 0, q.cstring(script.file), flags)
		value = q.call("QJS_Eval", jsCtx, opt)
		if q.err != nil {
			return JSOutcome{Status: classify(ctx, q.err, StatusTrap)}
		}
		if q.call("JS_HasException", jsCtx) != 0 {
			msg := q.text(jsCtx, q.call("JS_GetException", jsCtx), 512)
			if q.err != nil {
				return JSOutcome{Status: classify(ctx, q.err, StatusTrap)}
			}
			if strings.Contains(msg, "out of memory") {
				return JSOutcome{Status: StatusMemoryLimit, Error: "out of memory"}
			}
			return JSOutcome{Status: StatusProgramError, Error: boundMessage(msg)}
		}
	}
	if len(scripts) > 0 && scripts[len(scripts)-1].compileOnly {
		return JSOutcome{Status: StatusOK}
	}
	result := q.text(jsCtx, value, e.limits.MaxResultBytes+1)
	if q.err != nil {
		return JSOutcome{Status: classify(ctx, q.err, StatusTrap)}
	}
	if len(result) > e.limits.MaxResultBytes {
		return JSOutcome{Status: StatusOutputLimit}
	}
	return JSOutcome{Status: StatusOK, Result: []byte(result)}
}

func boundMessage(msg string) string {
	msg = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, msg)
	if len(msg) > 200 {
		cut := 200
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut]
	}
	return strings.TrimSpace(msg)
}

// qjsCalls calls exports and remembers the first failure.
type qjsCalls struct {
	ctx context.Context
	mod api.Module
	err error
}

func (q *qjsCalls) call(name string, args ...uint64) uint64 {
	if q.err != nil {
		return 0
	}
	res, err := q.mod.ExportedFunction(name).Call(q.ctx, args...)
	if err != nil {
		q.err = err
		return 0
	}
	if len(res) == 0 {
		return 0
	}
	return res[0]
}

func (q *qjsCalls) cstring(s string) uint64 {
	ptr := q.call("malloc", uint64(len(s)+1))
	if q.err != nil {
		return 0
	}
	if ptr == 0 || !q.mod.Memory().Write(api.DecodeU32(ptr), append([]byte(s), 0)) {
		q.err = errors.New("quickjs allocation failed")
		return 0
	}
	return ptr
}

// text converts a JS value to a Go string through QJS_ToCString, which
// returns a pointer to a packed (address<<32 | length) word.
func (q *qjsCalls) text(jsCtx, value uint64, limit int) string {
	packedPtr := q.call("QJS_ToCString", jsCtx, value)
	if q.err != nil || packedPtr == 0 {
		return ""
	}
	raw, ok := q.mod.Memory().Read(api.DecodeU32(packedPtr), 8)
	if !ok {
		q.err = errors.New("quickjs string out of bounds")
		return ""
	}
	packed := binary.LittleEndian.Uint64(raw)
	addr, size := uint32(packed>>32), uint32(packed) // #nosec G115 -- splits the packed (address<<32 | length) word
	if int(size) > limit {
		size = uint32(limit) // #nosec G115 -- 0 <= limit < size <= MaxUint32 here
	}
	b, ok := q.mod.Memory().Read(addr, size)
	if !ok {
		q.err = errors.New("quickjs string out of bounds")
		return ""
	}
	return string(b)
}

// jsProxy is env.jsFunctionProxy: argv holds the function ID, context ID,
// async flag and promise slot, then the call's arguments. The only function
// installed is __m7gtw(op, payload).
func jsProxy(ctx context.Context, m api.Module, stack []uint64) {
	jsCtx := uint64(api.DecodeU32(stack[0]))
	argc, argv := api.DecodeU32(stack[2]), api.DecodeU32(stack[3])
	q := qjsCalls{ctx: ctx, mod: m}
	answer := []byte(`{"error":{"code":"invalid_call","message":"expected an operation and a payload"}}`)
	state, _ := ctx.Value(jsStateKey{}).(*jsState)
	if state != nil && argc >= 6 {
		raw, ok := m.Memory().Read(argv, argc*8)
		if ok {
			op := q.text(jsCtx, binary.LittleEndian.Uint64(raw[32:40]), 64)
			payload := q.text(jsCtx, binary.LittleEndian.Uint64(raw[40:48]), 1<<20)
			if q.err == nil {
				answer = state.bridge(ctx, op, []byte(payload))
			}
		}
	}
	ptr := q.cstring(string(answer))
	value := q.call("QJS_NewString", jsCtx, ptr)
	if q.err != nil || value == 0 {
		// Out of guest memory: end the run as a trap rather than hand the
		// program a value that looks like an answer.
		panic("quickjs allocation failed")
	}
	q.call("free", ptr)
	stack[0] = value
}
