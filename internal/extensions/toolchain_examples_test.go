package extensions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// The Rust and TinyGo examples were rebuilt on 2026-12-04 with rustc 1.100.0
// (wasm32-wasip1, -C target-feature=-reference-types) and TinyGo 0.44.0
// (-target=wasip1 -opt=z -no-debug, wasm-opt 133). They are kept as testdata,
// like the AssemblyScript one, so the hermetic suite runs them without the
// compilers.
func exampleModule(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRustExampleRuns(t *testing.T) {
	s := newSigner(t)
	e := NewEngine(ceilings())
	defer e.Close(context.Background())
	p := load(t, e, s, manifest("rust-guard", false), exampleModule(t, "rust-guardrail.wasm"))
	if out := call(p, "t", `{"hook":"guardrail","stage":"input","texts":["Project Bluebird status"]}`); string(out.Output) != `{"action":"deny","reason":"codename"}` {
		t.Fatal(out.Status, string(out.Output))
	}
	if out := call(p, "t", `{"hook":"guardrail","stage":"input","texts":["hello"]}`); string(out.Output) != `{"action":"allow"}` {
		t.Fatal(out.Status, string(out.Output))
	}
}

func TestTinyGoExampleRuns(t *testing.T) {
	s := newSigner(t)
	e := NewEngine(ceilings())
	defer e.Close(context.Background())
	p := load(t, e, s, manifest("tinygo-guard", false), exampleModule(t, "tinygo-guardrail.wasm"))
	deny := call(p, "t", `{"hook":"guardrail","stage":"input","texts":["Project Bluebird status"]}`)
	var v struct {
		Action string   `json:"action"`
		Reason string   `json:"reason"`
		Texts  []string `json:"texts"`
	}
	if err := json.Unmarshal(deny.Output, &v); err != nil || v.Action != "deny" || v.Reason != "codename" {
		t.Fatal(deny.Status, string(deny.Output))
	}
	redact := call(p, "t", `{"hook":"guardrail","stage":"input","texts":["see TCK-1234 today"]}`)
	v = struct {
		Action string   `json:"action"`
		Reason string   `json:"reason"`
		Texts  []string `json:"texts"`
	}{}
	if err := json.Unmarshal(redact.Output, &v); err != nil || v.Action != "redact" || len(v.Texts) != 1 || v.Texts[0] != "see [TICKET] today" {
		t.Fatal(redact.Status, string(redact.Output))
	}
	allow := call(p, "t", `{"hook":"guardrail","stage":"input","texts":["hello"]}`)
	if err := json.Unmarshal(allow.Output, &v); err != nil || v.Action != "allow" {
		t.Fatal(allow.Status, string(allow.Output))
	}
}

func BenchmarkToolchainExampleGuardrailCall(b *testing.B) {
	for _, mod := range []string{"rust-guardrail.wasm", "tinygo-guardrail.wasm"} {
		s := newSigner(b)
		c := ceilings()
		c.MaxConcurrency, c.TeamMaxConcurrency = 1024, 1024
		e := NewEngine(c)
		p := load(b, e, s, manifest(strings.TrimSuffix(mod, ".wasm"), false), exampleModule(b, mod))
		for _, size := range []int{1 << 10, 64 << 10} {
			input, _ := json.Marshal(map[string]any{"hook": "guardrail", "stage": "input", "texts": []string{strings.Repeat("x", size)}})
			b.Run(fmt.Sprintf("%s/%dKiB", strings.TrimSuffix(mod, "-guardrail.wasm"), size>>10), func(b *testing.B) {
				for b.Loop() {
					if out := p.Invoke(context.Background(), Invocation{Team: "t", Input: input}); out.Status != StatusOK {
						b.Fatal(out.Status)
					}
				}
			})
		}
		e.Close(context.Background())
	}
}
