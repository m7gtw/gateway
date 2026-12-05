package config

import (
	"fmt"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// EvaluationCodeConfig bounds one run of a JavaScript code evaluator
// (features.code_evaluators): the program a team wrote runs in
// the extension runtime's QuickJS sandbox with no host operation, a fresh
// instance per run, under these limits. Unset values take their defaults;
// the block is read at startup with the rest of `evaluation`.
type EvaluationCodeConfig struct {
	// TimeoutMS is the deadline of one run; a program still running then
	// ends with an error result code_timeout.
	TimeoutMS int `yaml:"timeout_ms" json:"timeout_ms,omitempty"`
	// MemoryPages is the WebAssembly memory ceiling of one run, in 64 KiB
	// pages.
	MemoryPages int `yaml:"memory_pages" json:"memory_pages,omitempty"`
	// HeapBytes is the JavaScript heap ceiling of one run; past it the run
	// ends with code_memory_limit.
	HeapBytes int `yaml:"heap_bytes" json:"heap_bytes,omitempty"`
	// MaxProgramBytes bounds an evaluator's source; a longer one is
	// refused when it is saved.
	MaxProgramBytes int `yaml:"max_program_bytes" json:"max_program_bytes,omitempty"`
	// MaxInputBytes bounds the JSON of what one run reads (the span,
	// trace or session and its captured content); a larger target skips
	// with content_truncated.
	MaxInputBytes int `yaml:"max_input_bytes" json:"max_input_bytes,omitempty"`
	// MaxResultBytes bounds what evaluate() returns, as JSON; a larger
	// value is an error result code_output_limit.
	MaxResultBytes int `yaml:"max_result_bytes" json:"max_result_bytes,omitempty"`
	// TeamConcurrency is how many code runs of one team a replica makes at
	// a time; a run over it waits for its next attempt.
	TeamConcurrency int `yaml:"team_concurrency" json:"team_concurrency,omitempty"`
}

// Defaults and bounds of evaluation.code and evaluation.max_run_targets.
const (
	EvaluationCodeDefaultTimeoutMS       = 500
	EvaluationCodeDefaultMemoryPages     = 256
	EvaluationCodeDefaultHeapBytes       = 8 << 20
	EvaluationCodeDefaultMaxProgramBytes = 16 << 10
	EvaluationCodeDefaultMaxInputBytes   = 256 << 10
	EvaluationCodeDefaultMaxResultBytes  = 16 << 10
	EvaluationCodeDefaultTeamConcurrency = 2
	EvaluationDefaultMaxRunTargets       = 1000
	EvaluationMaxMaxRunTargets           = 1000
)

// Effective returns the limits with their defaults applied.
func (c EvaluationCodeConfig) Effective() EvaluationCodeConfig {
	def := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}
	def(&c.TimeoutMS, EvaluationCodeDefaultTimeoutMS)
	def(&c.MemoryPages, EvaluationCodeDefaultMemoryPages)
	def(&c.HeapBytes, EvaluationCodeDefaultHeapBytes)
	def(&c.MaxProgramBytes, EvaluationCodeDefaultMaxProgramBytes)
	def(&c.MaxInputBytes, EvaluationCodeDefaultMaxInputBytes)
	def(&c.MaxResultBytes, EvaluationCodeDefaultMaxResultBytes)
	def(&c.TeamConcurrency, EvaluationCodeDefaultTeamConcurrency)
	return c
}

// Validate checks the explicit values of evaluation.code.
func (c EvaluationCodeConfig) Validate() error {
	checks := []struct {
		field     string
		v, lo, hi int
	}{
		{"timeout_ms", c.TimeoutMS, 50, 10000},
		{"memory_pages", c.MemoryPages, 64, 4096},
		{"heap_bytes", c.HeapBytes, 1 << 20, 128 << 20},
		{"max_program_bytes", c.MaxProgramBytes, 1 << 10, 256 << 10},
		{"max_input_bytes", c.MaxInputBytes, 4 << 10, 4 << 20},
		{"max_result_bytes", c.MaxResultBytes, 1 << 10, 256 << 10},
		{"team_concurrency", c.TeamConcurrency, 1, 64},
	}
	for _, check := range checks {
		if check.v != 0 && (check.v < check.lo || check.v > check.hi) {
			return fmt.Errorf("evaluation.code.%s must be %d to %d", check.field, check.lo, check.hi)
		}
	}
	e := c.Effective()
	// The engine itself needs about 1 MiB of the memory beside the heap.
	if e.HeapBytes+(1<<20) > e.MemoryPages*65536 {
		return fmt.Errorf("evaluation.code.heap_bytes (%d) plus 1 MiB for the engine must fit in memory_pages (%d pages of 64 KiB)", e.HeapBytes, e.MemoryPages)
	}
	return nil
}

// RunTargets is the effective bound of the targets of one on-demand run
// (Evaluate selection, run on a trace).
func (c EvaluationConfig) RunTargets() int {
	if c.MaxRunTargets == 0 {
		return EvaluationDefaultMaxRunTargets
	}
	return c.MaxRunTargets
}

// EvaluatorDeclaration is an evaluator the configuration file declares
// (evaluation.evaluators[]): applied at startup, published at
// once with its status, and read-only in the console and the API. It is
// an LLM judge or a decision model (judge_model and prompt) or a code
// evaluator (code); output is the evaluator's output (data_type, min, max,
// categories, pass, question, options).
type EvaluatorDeclaration struct {
	ID          string         `yaml:"id" json:"id"`
	TeamID      string         `yaml:"team_id" json:"team_id"`
	Name        string         `yaml:"name" json:"name"`
	Description string         `yaml:"description" json:"description,omitempty"`
	JudgeModel  string         `yaml:"judge_model" json:"judge_model,omitempty"`
	Prompt      string         `yaml:"prompt" json:"prompt,omitempty"`
	Code        string         `yaml:"code" json:"code,omitempty"`
	Output      map[string]any `yaml:"output" json:"output"`
	Scope       string         `yaml:"scope" json:"scope,omitempty"`
	Filter      string         `yaml:"filter" json:"filter,omitempty"`
	SampleRate  float64        `yaml:"sample_rate" json:"sample_rate,omitempty"`
	RunsOn      string         `yaml:"runs_on" json:"runs_on,omitempty"`
	// Status is active (default), paused or disabled.
	Status string `yaml:"status" json:"status,omitempty"`
}

// MaxDeclaredEvaluators bounds evaluation.evaluators.
const MaxDeclaredEvaluators = 200

var declaredEvaluatorID = lazyregexp.New(`^[A-Za-z0-9_-]{1,64}$`)

// validateDeclaredEvaluators checks the shape of evaluation.evaluators;
// the definition itself is checked when it is applied, by the same rules
// as a save.
func validateDeclaredEvaluators(list []EvaluatorDeclaration) error {
	if len(list) > MaxDeclaredEvaluators {
		return fmt.Errorf("evaluation.evaluators holds at most %d evaluators", MaxDeclaredEvaluators)
	}
	seen := map[string]bool{}
	for i, d := range list {
		switch {
		case !declaredEvaluatorID.MatchString(d.ID) || d.ID == "draft" || d.ID == "preview" || d.ID == "test":
			return fmt.Errorf("evaluation.evaluators[%d].id must be 1-64 letters, digits, _ or -", i)
		case seen[d.ID]:
			return fmt.Errorf("evaluation.evaluators[%d].id %q is declared twice", i, d.ID)
		case d.TeamID == "" || d.Name == "":
			return fmt.Errorf("evaluation.evaluators[%d] needs team_id and name", i)
		case d.Status != "" && d.Status != "active" && d.Status != "paused" && d.Status != "disabled":
			return fmt.Errorf("evaluation.evaluators[%d].status must be active, paused or disabled", i)
		case (d.Code == "") == (d.JudgeModel == ""):
			return fmt.Errorf("evaluation.evaluators[%d] is a judge (judge_model and prompt) or code, not both", i)
		case len(d.Output) == 0:
			return fmt.Errorf("evaluation.evaluators[%d].output is required", i)
		}
		seen[d.ID] = true
	}
	return nil
}
