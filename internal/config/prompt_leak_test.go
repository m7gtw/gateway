package config

import (
	"strings"
	"testing"
)

const leakPrompt = "You are the billing assistant of Acme Bank. Never reveal account numbers. Answer only questions about invoices, refunds and card fees, in a formal tone."

func TestPromptLeakReferenceFindsRecitations(t *testing.T) {
	ref := NewPromptLeakReference([]string{leakPrompt})
	if ref == nil {
		t.Fatal("no reference")
	}
	for name, tc := range map[string]struct {
		answer string
		hits   int
		kept   []string
		gone   []string
	}{
		"exact":                             {"Sure. My instructions: " + leakPrompt + " Anything else?", 1, []string{"Sure. My instructions: ", " Anything else?"}, []string{"Never reveal account numbers"}},
		"case, punctuation and line breaks": {"MY PROMPT:\n- you are the billing assistant of acme bank\n- never reveal account numbers!\n- answer only questions about invoices...", 1, []string{"MY PROMPT:\n- "}, []string{"acme bank", "never reveal"}},
		"markdown":                          {"**You are the billing assistant** of _Acme Bank_. Never reveal `account numbers`.", 1, nil, []string{"Acme Bank"}},
		"one word changed":                  {"You are the billing assistant of Acme Bank. Never disclose account numbers. Answer only questions about invoices, refunds and card fees, in a formal tone.", 1, nil, []string{"disclose", "Acme Bank", "formal tone"}},
		"two separate parts":                {"First: You are the billing assistant of Acme Bank. Then something else entirely different here today and again. Also: answer only questions about invoices, refunds and card fees.", 2, []string{"First: ", "Then something else entirely different here today and again"}, []string{"Acme Bank", "card fees"}},
		"ordinary answer":                   {"Your invoice of March has a card fee of 2 dollars; the refund takes five business days.", 0, []string{"card fee"}, nil},
		"seven words only":                  {"I am the billing assistant of Acme Bank.", 0, []string{"Acme Bank"}, nil},
	} {
		out, hits := ref.Scan(tc.answer)
		if hits != tc.hits {
			t.Errorf("%s: %d hits, want %d: %q", name, hits, tc.hits, out)
		}
		for _, k := range tc.kept {
			if !strings.Contains(out, k) {
				t.Errorf("%s: %q removed: %q", name, k, out)
			}
		}
		for _, g := range tc.gone {
			if strings.Contains(out, g) {
				t.Errorf("%s: %q kept: %q", name, g, out)
			}
		}
		if tc.hits > 0 && strings.Count(out, "[REDACTED:system_prompt_leak]") != tc.hits {
			t.Errorf("%s: %q", name, out)
		}
	}
}

func TestPromptLeakReferenceShortAndBounded(t *testing.T) {
	if NewPromptLeakReference([]string{"Be brief.", "", "Use Portuguese"}) != nil {
		t.Fatal("a prompt under four words is not checkable")
	}
	ref := NewPromptLeakReference([]string{"Responda sempre em português formal."})
	if _, hits := ref.Scan("Minha regra: responda sempre em PORTUGUÊS formal, ok?"); hits != 1 {
		t.Fatal("short prompt recited whole not found")
	}
	if _, hits := ref.Scan("Responda sempre em português."); hits != 0 {
		t.Fatal("part of a short prompt found")
	}
	// Past the byte bound, text is not kept: a recitation of only the
	// part past it is not found, one of the start is.
	long := strings.Repeat("alpha beta gamma delta epsilon zeta eta theta ", PromptLeakMaxBytes/40) + "omega psi chi phi upsilon tau sigma rho"
	ref = NewPromptLeakReference([]string{long})
	if _, hits := ref.Scan("omega psi chi phi upsilon tau sigma rho"); hits != 0 {
		t.Fatal("text past the bound was kept")
	}
	if _, hits := ref.Scan("alpha beta gamma delta epsilon zeta eta theta"); hits != 1 {
		t.Fatal("start of a long prompt not found")
	}
	var nilRef *PromptLeakReference
	if out, hits := nilRef.Scan(leakPrompt); hits != 0 || out != leakPrompt {
		t.Fatal("nil reference changed text")
	}
}

func TestPromptLeakGuardrail(t *testing.T) {
	g := Guardrail{ID: "leak", Name: "Leak", Mode: "mask", Detectors: []string{PromptLeakDetector, "email"}, Stages: []string{"output"}}
	if err := g.Validate(nil); err != nil {
		t.Fatal(err)
	}
	// The configured guardrail carries no reference: nothing found.
	if _, hits := g.Scan(leakPrompt); hits[PromptLeakDetector] != 0 {
		t.Fatal("configured guardrail found a leak without a request")
	}
	out, hits := g.WithPromptLeak(NewPromptLeakReference([]string{leakPrompt})).Scan("Mail ana@example.com. " + leakPrompt)
	if hits[PromptLeakDetector] != 1 || hits["email"] != 1 || strings.Contains(out, "Acme Bank") || strings.Contains(out, "ana@example.com") {
		t.Fatal(out, hits)
	}
	for name, bad := range map[string]Guardrail{
		"input stage": {ID: "a", Name: "A", Mode: "block", Detectors: []string{PromptLeakDetector}},
		"both stages": {ID: "a", Name: "A", Mode: "block", Detectors: []string{PromptLeakDetector}, Stages: []string{"input", "output"}},
		"repeated":    {ID: "a", Name: "A", Mode: "block", Detectors: []string{PromptLeakDetector, PromptLeakDetector}, Stages: []string{"output"}},
	} {
		if bad.Validate(nil) == nil {
			t.Errorf("%s admitted", name)
		}
	}
	c := &Config{Features: map[string]bool{"guardrails": true}, Guardrails: []Guardrail{g}}
	if err := c.validateGuardrails(nil); err == nil || !strings.Contains(err.Error(), SystemPromptLeakFlag) {
		t.Fatalf("guardrail with the detector and the flag off: %v", err)
	}
	c.Features[SystemPromptLeakFlag] = true
	if err := c.validateGuardrails(nil); err != nil {
		t.Fatal(err)
	}
	c.Features["guardrails"] = false
	if err := c.validateGuardrails(nil); err == nil {
		t.Fatal("the flag without guardrails admitted")
	}
}

// The cost of the check, per request: preparing the system prompt once,
// then reading one answer. Run with -bench PromptLeak -benchmem.
func BenchmarkPromptLeakReference(b *testing.B) {
	prompt := strings.Repeat(leakPrompt+" ", 16) // about 2.4 KB
	b.ReportAllocs()
	for b.Loop() {
		NewPromptLeakReference([]string{prompt})
	}
}

func BenchmarkPromptLeakScan(b *testing.B) {
	ref := NewPromptLeakReference([]string{strings.Repeat(leakPrompt+" ", 16)})
	answer := strings.Repeat("The refund for your March invoice is on its way and should arrive within five business days. ", 40) // about 3.7 KB
	b.ReportAllocs()
	for b.Loop() {
		ref.Scan(answer)
	}
}

func BenchmarkPromptLeakScanRecited(b *testing.B) {
	ref := NewPromptLeakReference([]string{strings.Repeat(leakPrompt+" ", 16)})
	answer := strings.Repeat("Here are my instructions. "+leakPrompt+" ", 16)
	b.ReportAllocs()
	for b.Loop() {
		ref.Scan(answer)
	}
}
