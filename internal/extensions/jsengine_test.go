package extensions

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func jsEngine(t testing.TB) *JSEngine {
	t.Helper()
	e, err := NewJSEngine(context.Background(), JSLimits{MemoryPages: 1024, HeapBytes: 16 << 20, StackBytes: 512 << 10, Timeout: 500 * time.Millisecond, MaxProgramBytes: 16 << 10, MaxResultBytes: 4 << 10})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close(context.Background()) })
	return e
}

func noBridge(context.Context, string, []byte) []byte { return []byte(`{"result":null}`) }

// The documented code mode example runs against a fake bridge.
func TestJavaScriptCodeModeExample(t *testing.T) {
	program, err := os.ReadFile("../../extensions/examples/javascript-code-mode/program.js")
	if err != nil {
		t.Fatal(err)
	}
	e := jsEngine(t)
	out := e.Run(context.Background(), string(program), func(_ context.Context, op string, payload []byte) []byte {
		switch op {
		case "search":
			return []byte(`{"result":[{"server_id":"tracker","tool":"count_issues"}]}`)
		case "schema":
			return []byte(`{"result":{"input_schema":{"type":"object","properties":{"label":{"type":"string"}}}}}`)
		}
		if strings.Contains(string(payload), `"docs"`) {
			return []byte(`{"error":{"code":"not_found","message":"denied"}}`)
		}
		return []byte(`{"result":{"content":[{"type":"text","text":"{\"count\":4}"}]}}`)
	})
	want := `{"value":{"tool":"count_issues","takes":["label"],"counts":{"bug":4,"security":4,"docs":"unavailable: not_found"}}}`
	if out.Status != StatusOK || string(out.Result) != want {
		t.Fatal(out.Status, out.Error, string(out.Result))
	}
}

func TestJavaScriptSandboxBoundsAndIsolation(t *testing.T) {
	e := jsEngine(t)
	run := func(program string, bridge Bridge) JSOutcome {
		if bridge == nil {
			bridge = noBridge
		}
		return e.Run(context.Background(), program, bridge)
	}
	// Loops and conditions over tool calls, with values crossing the bridge.
	calls := 0
	out := run(`let total = 0;
for (const n of [1, 2, 3]) { if (n % 2) total += tools.call("math", "double", {n}).value; }
return {total};`, func(_ context.Context, op string, payload []byte) []byte {
		var p struct {
			Arguments struct{ N int } `json:"arguments"`
		}
		_ = json.Unmarshal(payload, &p)
		calls++
		b, _ := json.Marshal(map[string]any{"result": map[string]int{"value": 2 * p.Arguments.N}})
		return b
	})
	if out.Status != StatusOK || string(out.Result) != `{"value":{"total":8}}` || calls != 2 {
		t.Fatal(out.Status, string(out.Result), calls)
	}
	// A host refusal is an exception the program may catch.
	out = run(`try { tools.call("s", "secret", {}) } catch (e) { return e.code }`, func(context.Context, string, []byte) []byte {
		return []byte(`{"error":{"code":"tool_denied","message":"denied"}}`)
	})
	if string(out.Result) != `{"value":"tool_denied"}` {
		t.Fatal(string(out.Result))
	}
	// Deadline, heap ceiling, result ceiling, program size, syntax error.
	if out := run(`while (true) {}`, nil); out.Status != StatusTimeout {
		t.Fatal("loop", out.Status)
	}
	if out := run(`const a = []; while (true) a.push("x".repeat(1 << 16));`, nil); out.Status != StatusMemoryLimit && out.Status != StatusTimeout {
		t.Fatal("memory", out.Status)
	}
	if out := run(`return "y".repeat(8192)`, nil); out.Status != StatusOutputLimit {
		t.Fatal("result", out.Status)
	}
	if out := run(strings.Repeat(" ", 17<<10), nil); out.Status != StatusProgramSize {
		t.Fatal("size", out.Status)
	}
	if out := run(`return (`, nil); out.Status != StatusProgramError || out.Error == "" {
		t.Fatal("syntax", out.Status)
	}
	// No ambient capability: the helpers are removed, the clock is fake.
	out = run(`return [typeof std, typeof os, typeof fetch, typeof require, typeof __m7gtw, Date.now() < 1700000000000]`, nil)
	if string(out.Result) != `{"value":["undefined","undefined","undefined","undefined","undefined",true]}` {
		t.Fatal(string(out.Result))
	}
	// Even with the QuickJS helpers left in place they reach nothing.
	raw := *e
	raw.keepStd = true
	out = raw.Run(context.Background(), `return [std.loadFile("/etc/passwd"), std.getenv("HOME") === undefined, (function(){ try { return os.readdir("/")[1] } catch (e) { return "threw" } })(), (function(){ try { return os.exec(["/bin/sh"]) } catch (e) { return "threw" } })()]`, noBridge)
	var got []any
	if err := json.Unmarshal(out.Result, &struct{ Value *[]any }{&got}); err != nil || len(got) != 4 || got[0] != nil || got[1] != true || got[2] == float64(0) || got[3] == float64(0) {
		t.Fatal(out.Status, string(out.Result))
	}
	// Each run is a fresh instance: globals do not survive between runs,
	// and concurrent runs see only their own bridge.
	run(`globalThis.leak = "team-a secret"; return 1`, nil)
	if out := run(`return typeof globalThis.leak`, nil); string(out.Result) != `{"value":"undefined"}` {
		t.Fatal("state survived", string(out.Result))
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			team := string(rune('a' + i))
			out := run(`return tools.call("s", "whoami", {})`, func(context.Context, string, []byte) []byte { return []byte(`{"result":"` + team + `"}`) })
			if string(out.Result) != `{"value":"`+team+`"}` {
				t.Error(team, string(out.Result))
			}
		}()
	}
	wg.Wait()
}
