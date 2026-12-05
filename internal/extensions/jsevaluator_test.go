package extensions

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func evaluatorEngine(t testing.TB) *JSEngine {
	t.Helper()
	// The evaluation.code defaults: 500 ms, 256 pages, 8 MiB heap, 16 KiB
	// program and result.
	e, err := NewJSEngine(context.Background(), JSLimits{MemoryPages: 256, HeapBytes: 8 << 20, StackBytes: 512 << 10, Timeout: 500 * time.Millisecond, MaxProgramBytes: 16 << 10, MaxResultBytes: 16 << 10})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close(context.Background()) })
	return e
}

func TestCodeEvaluatorRunsEvaluateOnData(t *testing.T) {
	e := evaluatorEngine(t)
	run := func(src, data string) EvaluatorOutcome {
		return e.RunEvaluator(context.Background(), src, []byte(data))
	}
	out := run(`function evaluate(data) { const errors = data.spans.filter(s => s.status === "error").length; console.log("errors", errors, {n: 1}); return {value: errors, assessment: errors ? "fail" : "pass", reasoning: errors + " error spans"} }`,
		`{"spans":[{"status":"ok"},{"status":"error"},{"status":"error"}]}`)
	if out.Status != StatusOK || string(out.Value) != `{"value":2,"assessment":"fail","reasoning":"2 error spans"}` || len(out.Logs) != 1 || out.Logs[0] != `errors 2 {"n":1}` {
		t.Fatal(out.Status, out.Error, string(out.Value), out.Logs)
	}
	// undefined is null; top-level helpers of the source stay private.
	if out := run(`const limit = 3; function evaluate() {}`, `{}`); out.Status != StatusOK || string(out.Value) != "null" {
		t.Fatal(out.Status, string(out.Value))
	}
	// Built-ins: similarity, jsonPath, countTokensApprox.
	out = run(`function evaluate(d) { return [similarity("the cat sat", "the cat sat"), similarity("a b", "c d"), Math.round(similarity("the cat sat on", "the cat sat") * 100), jsonPath(d, "a.b[1].c"), jsonPath('{"x":1}', "$.x"), jsonPath(d, "a.z.q"), countTokensApprox("abcdefgh")] }`,
		`{"a":{"b":[{},{"c":"yes"}]}}`)
	if string(out.Value) != `[1,0,75,"yes",1,null,2]` {
		t.Fatal(out.Status, out.Error, string(out.Value))
	}
	// similarity is capped at 50 calls per run.
	out = run(`function evaluate() { for (let i = 0; i < 51; i++) similarity("a", "a"); return true }`, `{}`)
	if out.Status != StatusProgramError || !strings.Contains(out.Error, "at most 50 times") {
		t.Fatal(out.Status, out.Error)
	}
	// console keeps 20 lines at most.
	out = run(`function evaluate() { for (let i = 0; i < 30; i++) console.log("x".repeat(300)); return 1 }`, `{}`)
	if len(out.Logs) != EvaluatorLogLines || len(out.Logs[0]) != EvaluatorLogLineChars+3 {
		t.Fatal(len(out.Logs))
	}
}

func TestCodeEvaluatorSandboxBoundsAndIsolation(t *testing.T) {
	e := evaluatorEngine(t)
	run := func(src string) EvaluatorOutcome { return e.RunEvaluator(context.Background(), src, []byte(`{}`)) }
	if out := run(`function evaluate() { while (true) {} }`); out.Status != StatusTimeout {
		t.Fatal("loop", out.Status)
	}
	if out := run(`function evaluate() { const a = []; while (true) a.push("x".repeat(1 << 16)); }`); out.Status != StatusMemoryLimit && out.Status != StatusTimeout {
		t.Fatal("memory", out.Status)
	}
	if out := run(`function evaluate() { const f = (n) => f(n + 1); return f(0) }`); out.Status != StatusMemoryLimit {
		t.Fatal("recursion", out.Status, out.Error)
	}
	if out := run(`function evaluate() { return "y".repeat(20000) }`); out.Status != StatusOutputLimit {
		t.Fatal("result", out.Status)
	}
	if out := run(strings.Repeat(" ", 17<<10)); out.Status != StatusProgramSize {
		t.Fatal("size", out.Status)
	}
	if out := run(`function evaluate() { throw new Error("boom") }`); out.Status != StatusProgramError || !strings.Contains(out.Error, "boom") {
		t.Fatal("throw", out.Status, out.Error)
	}
	if out := run(`const x = 1;`); out.Status != StatusProgramError || !strings.Contains(out.Error, "function evaluate(data)") {
		t.Fatal("no evaluate", out.Status, out.Error)
	}
	if out := run(`async function evaluate() { return 1 }`); out.Status != StatusProgramError || !strings.Contains(out.Error, "promise") {
		t.Fatal("async", out.Status, out.Error)
	}
	// No ambient capability: no helpers, no bridge, no network, a fake
	// clock; the built-ins cannot be replaced.
	out := run(`function evaluate() { "use strict"; let replaced = "no"; try { similarity = null; replaced = "yes" } catch (e) {} return [typeof std, typeof os, typeof fetch, typeof require, typeof __m7gtw, typeof tools, typeof XMLHttpRequest, Date.now() < 1700000000000, replaced] }`)
	if string(out.Value) != `["undefined","undefined","undefined","undefined","undefined","undefined","undefined",true,"no"]` {
		t.Fatal(out.Status, out.Error, string(out.Value))
	}
	// Each run is a fresh instance.
	run(`function evaluate() { globalThis.leak = "team-a"; return 1 }`)
	if out := run(`function evaluate() { return typeof globalThis.leak }`); string(out.Value) != `"undefined"` {
		t.Fatal("state survived", string(out.Value))
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			team := string(rune('a' + i))
			out := e.RunEvaluator(context.Background(), `function evaluate(d) { return d.team }`, []byte(`{"team":"`+team+`"}`))
			if string(out.Value) != `"`+team+`"` {
				t.Error(team, string(out.Value))
			}
		}()
	}
	wg.Wait()
	// A syntax check runs nothing.
	if out := e.CheckEvaluator(context.Background(), `function evaluate( {`); out.Status != StatusProgramError {
		t.Fatal(out.Status)
	}
	if out := e.CheckEvaluator(context.Background(), `while (true) {} function evaluate() {}`); out.Status != StatusOK {
		t.Fatal(out.Status)
	}
}
