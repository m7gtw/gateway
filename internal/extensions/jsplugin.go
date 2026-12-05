package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// JavaScript guardrail plugins (extension_javascript). The payload
// of a manifest with runtime "javascript" is JavaScript source, signed like a
// module (the signature covers the canonical manifest and the SHA-256 of the
// source bytes). It runs on the pinned QuickJS engine, in a fresh instance
// per call, under the plugin's own memory ceiling, deadline and output limit
// and the engine's per-replica and per-team admission, exactly like a
// WebAssembly plugin.
//
// Contract: the source defines a function guardrail(request) that returns a
// verdict object synchronously. request is the hook input the WebAssembly
// plugins read with input_read ({"hook", "stage", "texts", "model",
// "team_id"}); the verdict is serialized with JSON.stringify and the gateway
// validates it strictly. The only host object is the frozen global host,
// which has http_call(request) when, and only when, the manifest grants it.

const (
	// jsMinMemoryPages is the least memory a JavaScript plugin may ask for:
	// QuickJS, its stack and the bridge buffers need about 1 MiB besides the
	// script heap.
	jsMinMemoryPages = 32
	// jsReserveBytes is kept outside the QuickJS heap limit, so an
	// exhausted heap is a JavaScript "out of memory" (memory_limit) and not
	// a failed allocation in the engine itself.
	jsReserveBytes = 1 << 20
	jsStackBytes   = 256 << 10
)

// jsPluginPrelude installs the frozen host object and the hidden verdict
// runner. The bridge function is removed from the global object before the
// plugin source runs, so the plugin reaches the host only through host.
func jsPluginPrelude(http, keepStd bool) string {
	var b strings.Builder
	b.WriteString(`"use strict";` + "\n")
	if !keepStd {
		b.WriteString(jsDropStd)
	}
	b.WriteString(`const [host, __m7gtwGuardrail] = (() => {
  const call = globalThis.__m7gtw;
  delete globalThis.__m7gtw;
  const parse = JSON.parse, stringify = JSON.stringify, isArray = Array.isArray;
  const op = (name, payload) => {
    const answer = parse(call(name, stringify(payload === undefined ? null : payload)));
    if (answer && answer.error) { const e = new Error(String(answer.error.message)); e.code = String(answer.error.code); throw e; }
    return answer ? answer.result : null;
  };
  const granted = {};
`)
	if http {
		b.WriteString("  granted.http_call = (request) => op(\"http_call\", request);\n")
	}
	b.WriteString(`  const run = (fn) => {
    if (typeof fn !== "function") throw new TypeError("the plugin must define function guardrail(request)");
    const verdict = fn(op("input"));
    if (verdict === null || typeof verdict !== "object" || isArray(verdict)) throw new TypeError("guardrail(request) must return a verdict object");
    if (typeof verdict.then === "function") throw new TypeError("guardrail(request) must return its verdict synchronously");
    const text = stringify(verdict);
    if (typeof text !== "string") throw new TypeError("the verdict is not JSON");
    return text;
  };
  return [Object.freeze(granted), run];
})();
`)
	return b.String()
}

const jsPluginEpilogue = `__m7gtwGuardrail(__m7gtwEntry);`

// jsPluginSource wraps the plugin source as the body of a function, opened
// on its first line so error positions match the signed file. Its top-level
// declarations are then local: a plugin that declares host or a prelude
// name shadows it instead of failing every call with a redeclaration that a
// compile-only check cannot see.
func jsPluginSource(source string) string {
	return "const __m7gtwEntry = (function () { " + source + "\n;return typeof guardrail === \"function\" ? guardrail : undefined;\n})();"
}

// runPlugin runs a plugin source: the prelude, the wrapped source as its own
// script and the verdict runner.
func (e *JSEngine) runPlugin(ctx context.Context, source string, http bool, bridge Bridge) JSOutcome {
	out := e.exec(ctx, bridge, jsScript{source: jsPluginPrelude(http, e.keepStd), file: "prelude.js"}, jsScript{source: jsPluginSource(source), file: "plugin.js"},
		jsScript{source: jsPluginEpilogue, file: "verdict.js"})
	// Resource ceilings are reported as the memory limit, which a guardrail
	// never lets through:
	//   - QuickJS-ng built for WASI does not check its stack, so deep
	//     recursion runs off the shadow stack and ends as an out-of-bounds
	//     trap inside this call's own instance;
	//   - an engine "stack overflow";
	//   - a heap exhausted by small allocations, where QuickJS cannot even
	//     allocate its out-of-memory error and throws null. A plugin that
	//     throws null or an empty message itself then fails closed too.
	if out.Status == StatusTrap || out.Status == StatusProgramError && (strings.Contains(out.Error, "stack overflow") || out.Error == "null" || out.Error == "") {
		out.Status = StatusMemoryLimit
	}
	return out
}

// checkSyntax compiles the wrapped source without running any of it.
func (e *JSEngine) checkSyntax(ctx context.Context, source string) JSOutcome {
	return e.exec(ctx, func(context.Context, string, []byte) []byte {
		return []byte(`{"error":{"code":"invalid_call","message":"compile only"}}`)
	},
		jsScript{source: jsPluginSource(source), file: "plugin.js", compileOnly: true})
}

// loadJS builds the per-version JavaScript engine of a verified source.
func (e *Engine) loadJS(ctx context.Context, source []byte, limits Limits) (*JSEngine, error) {
	if limits.MemoryPages < jsMinMemoryPages {
		return nil, ErrRefused{"memory_limit", "a JavaScript plugin needs limits.memory_pages of at least 32 (2 MiB)"}
	}
	js, err := NewJSEngine(ctx, JSLimits{MemoryPages: limits.MemoryPages, HeapBytes: limits.MemoryPages*65536 - jsReserveBytes, StackBytes: jsStackBytes,
		Timeout: time.Duration(limits.TimeoutMS) * time.Millisecond, MaxProgramBytes: len(source), MaxResultBytes: limits.MaxOutputBytes})
	if errors.Is(err, errJSMemory) {
		return nil, ErrRefused{"memory_limit", err.Error()}
	}
	if err != nil {
		return nil, ErrRefused{"runtime_unavailable", "the JavaScript engine could not start"}
	}
	switch out := js.checkSyntax(ctx, string(source)); out.Status {
	case StatusOK:
		return js, nil
	case StatusProgramError:
		js.Close(ctx)
		return nil, ErrRefused{"invalid_source", "the JavaScript source does not compile: " + out.Error}
	default:
		js.Close(ctx)
		return nil, ErrRefused{"invalid_source", "the JavaScript source could not be compiled within the plugin's limits (" + out.Status + ")"}
	}
}

// httpErrCodes names the http_call refusals for the JavaScript bridge.
var httpErrCodes = map[int32]string{HTTPErrDenied: "denied", HTTPErrBudget: "budget", HTTPErrInvalid: "invalid_request", HTTPErrUpstream: "upstream",
	HTTPErrTooLarge: "too_large", HTTPErrNotGranted: "not_granted"}

func jsBridgeError(code, message string) []byte {
	b, _ := json.Marshal(map[string]map[string]string{"error": {"code": code, "message": message}})
	return b
}

func jsBridgeResult(raw []byte) []byte {
	out := make([]byte, 0, len(raw)+11)
	return append(append(append(out, `{"result":`...), raw...), '}')
}

// invokeJS runs one call of a JavaScript plugin; Invoke has already admitted
// it and bounded its context.
func (p *Plugin) invokeJS(ctx context.Context, state *callState) Outcome {
	res := p.js.runPlugin(ctx, p.source, slices.Contains(p.Manifest.HostFunctions, HostHTTPCall), p.jsBridge(state))
	out := Outcome{Status: res.Status, HTTPCalls: state.httpCalls, HTTPDenied: state.httpDenied}
	if res.Status == StatusOK {
		out.Output = res.Result
	}
	return out
}

// jsBridge answers the host operations of one call from that call's state
// only: its input and its team's http_call.
func (p *Plugin) jsBridge(state *callState) Bridge {
	http := slices.Contains(p.Manifest.HostFunctions, HostHTTPCall)
	return func(ctx context.Context, op string, payload []byte) []byte {
		switch op {
		case "input":
			if !json.Valid(state.input) {
				return jsBridgeError("invalid_input", "the call input is not JSON")
			}
			return jsBridgeResult(state.input)
		case HostHTTPCall:
			// host.http_call exists only with the grant; refuse here too,
			// so the bridge, not the prelude, is the boundary.
			if !http {
				state.httpDenied++
				return jsBridgeError("not_granted", "http_call is not granted by the manifest")
			}
			if code := state.sendHTTP(ctx, payload); code < 0 {
				return jsBridgeError(httpErrCodes[code], "http_call was refused: "+httpErrCodes[code])
			}
			return jsBridgeResult(state.result)
		}
		return jsBridgeError("invalid_call", "unknown host operation")
	}
}
