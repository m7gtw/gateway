package extensions

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// Code evaluators (features.code_evaluators). A team writes
// function evaluate(data) in JavaScript; the gateway runs it on a span, a
// trace or a session given as plain JSON. It is the same pinned QuickJS
// engine as code mode and JavaScript plugins, on the same wazero sandbox
// (no file system, environment, sockets, real clock or randomness), but
// with no bridge at all: the program gets no host object and no operation
// leaves the instance. Each run is a fresh instance; nothing survives it.
//
// What a program has beside the language: console.log (bounded, kept only
// for the run's answer), and three pure built-ins written in JavaScript
// below, similarity, jsonPath and countTokensApprox. They are not host
// calls.

// EvaluatorLogLines and EvaluatorLogBytes bound what console.log keeps of
// one run; EvaluatorSimilarityCalls and EvaluatorSimilarityChars bound the
// similarity built-in.
const (
	EvaluatorLogLines        = 20
	EvaluatorLogLineChars    = 200
	EvaluatorLogBytes        = 4096
	EvaluatorSimilarityCalls = 50
	EvaluatorSimilarityChars = 32768
)

// jsEvaluatorPrelude removes the QuickJS helpers and the bridge function
// (installed by exec for every run; an evaluator gets none), then defines
// console and the built-ins as frozen, non-writable globals.
const jsEvaluatorPrelude = `"use strict";
delete globalThis.std; delete globalThis.os; delete globalThis.scriptArgs; delete globalThis.__m7gtw;
const __evaluatorLogs = (function () {
  const logs = []; let bytes = 0;
  const text = (v) => { if (typeof v === "string") return v; try { const s = JSON.stringify(v); return s === undefined ? String(v) : s; } catch (e) { return String(v); } };
  const log = (...args) => {
    if (logs.length >= 20) return;
    let line = args.map(text).join(" ");
    if (line.length > 200) line = line.slice(0, 200) + "...";
    if (bytes + line.length > 4096) return;
    bytes += line.length; logs.push(line);
  };
  const fixed = (name, value) => Object.defineProperty(globalThis, name, {value: value, writable: false, configurable: false, enumerable: false});
  fixed("console", Object.freeze({log: log, info: log, warn: log, error: log, debug: log}));
  let calls = 0;
  const limit = (message) => { const e = new Error(message); e.code = "builtin_limit"; return e; };
  const tokens = (s) => s.toLowerCase().match(/[\p{L}\p{N}]+/gu) || [];
  fixed("similarity", Object.freeze(function similarity(a, b) {
    if (++calls > 50) throw limit("similarity() is called at most 50 times per run");
    a = a === undefined || a === null ? "" : String(a); b = b === undefined || b === null ? "" : String(b);
    if (a.length > 32768 || b.length > 32768) throw limit("similarity() takes strings of up to 32768 characters");
    const x = tokens(a), y = tokens(b);
    if (x.length === 0 && y.length === 0) return 1;
    if (x.length === 0 || y.length === 0) return 0;
    if (x.length > 500 || y.length > 500) {
      const sx = new Set(x), sy = new Set(y); let both = 0;
      for (const t of sx) if (sy.has(t)) both++;
      return both / (sx.size + sy.size - both);
    }
    let prev = []; for (let j = 0; j <= y.length; j++) prev.push(j);
    for (let i = 1; i <= x.length; i++) {
      const cur = [i];
      for (let j = 1; j <= y.length; j++) cur.push(Math.min(prev[j] + 1, cur[j - 1] + 1, prev[j - 1] + (x[i - 1] === y[j - 1] ? 0 : 1)));
      prev = cur;
    }
    return 1 - prev[y.length] / Math.max(x.length, y.length);
  }));
  fixed("jsonPath", Object.freeze(function jsonPath(value, path) {
    if (typeof value === "string") { try { value = JSON.parse(value); } catch (e) { return undefined; } }
    const parts = String(path).replace(/^\$\.?/, "").match(/[^.[\]]+|\[\d+\]/g) || [];
    for (const p of parts) {
      if (value === undefined || value === null) return undefined;
      value = p[0] === "[" ? value[Number(p.slice(1, -1))] : value[p];
    }
    return value;
  }));
  fixed("countTokensApprox", Object.freeze(function countTokensApprox(text) {
    if (text === undefined || text === null) return 0;
    return Math.ceil((typeof text === "string" ? text : JSON.stringify(text)).length / 4);
  }));
  return logs;
})();
`

// jsEvaluatorSource wraps the team's source in its own function scope, so
// that its top-level names never meet the prelude's, and takes evaluate.
func jsEvaluatorSource(source string) string {
	return "const __evaluatorEntry = (function () { " + source + "\n;return typeof evaluate === \"function\" ? evaluate : undefined;\n})();"
}

// jsEvaluatorEpilogue calls evaluate with the data (a JSON string literal
// spliced in) and answers {"value": ..., "logs": [...]}.
func jsEvaluatorEpilogue(literal string) string {
	return `(function () {
  if (typeof __evaluatorEntry !== "function") throw new Error("the evaluator must define function evaluate(data)");
  const result = __evaluatorEntry(JSON.parse(` + literal + `));
  if (result !== null && typeof result === "object" && typeof result.then === "function") throw new Error("evaluate(data) must return a value, not a promise");
  return JSON.stringify({value: result === undefined ? null : result, logs: __evaluatorLogs});
})();`
}

// EvaluatorOutcome is one code evaluator run: Value is the JSON of what
// evaluate returned (null for undefined), Logs what console.log kept.
type EvaluatorOutcome struct {
	JSOutcome
	Value json.RawMessage
	Logs  []string
}

// RunEvaluator runs source's evaluate(data) in a fresh instance. data must
// be a JSON document.
func (e *JSEngine) RunEvaluator(ctx context.Context, source string, data []byte) EvaluatorOutcome {
	if len(source) > e.limits.MaxProgramBytes || !utf8.ValidString(source) || strings.ContainsRune(source, 0) {
		return EvaluatorOutcome{JSOutcome: JSOutcome{Status: StatusProgramSize}}
	}
	if !json.Valid(data) {
		return EvaluatorOutcome{JSOutcome: JSOutcome{Status: StatusInputTooLarge, Error: "the data is not JSON"}}
	}
	literal, _ := json.Marshal(string(data))
	out := e.exec(ctx, noEvaluatorBridge,
		jsScript{source: jsEvaluatorPrelude, file: "prelude.js"},
		jsScript{source: jsEvaluatorSource(source), file: "evaluator.js"},
		jsScript{source: jsEvaluatorEpilogue(string(literal)), file: "run.js"})
	// As for a plugin: a stack run off its end traps, and a heap exhausted
	// by small allocations throws null. A deep recursion can also leave the
	// engine in a broken state of its own instance, which it reports as an
	// InternalError (an invalid opcode): the run's resources ran out.
	if out.Status == StatusTrap || out.Status == StatusProgramError && (strings.Contains(out.Error, "stack overflow") || strings.HasPrefix(out.Error, "InternalError") || out.Error == "null" || out.Error == "") {
		out.Status, out.Error = StatusMemoryLimit, "out of memory"
	}
	res := EvaluatorOutcome{JSOutcome: out}
	if out.Status != StatusOK {
		return res
	}
	var body struct {
		Value json.RawMessage `json:"value"`
		Logs  []string        `json:"logs"`
	}
	if json.Unmarshal(out.Result, &body) != nil {
		res.Status, res.Error = StatusProgramError, "evaluate(data) returned a value that is not JSON"
		return res
	}
	res.Value, res.Logs = body.Value, body.Logs
	if len(res.Value) == 0 {
		res.Value = json.RawMessage("null")
	}
	return res
}

// CheckEvaluator compiles source without running any of it.
func (e *JSEngine) CheckEvaluator(ctx context.Context, source string) JSOutcome {
	if len(source) > e.limits.MaxProgramBytes || !utf8.ValidString(source) || strings.ContainsRune(source, 0) {
		return JSOutcome{Status: StatusProgramSize}
	}
	return e.exec(ctx, noEvaluatorBridge, jsScript{source: jsEvaluatorSource(source), file: "evaluator.js", compileOnly: true})
}

// noEvaluatorBridge answers nothing: the prelude deletes the only function
// that could reach it before the program runs.
func noEvaluatorBridge(context.Context, string, []byte) []byte {
	return []byte(`{"error":{"code":"not_available","message":"code evaluators have no host operations"}}`)
}
