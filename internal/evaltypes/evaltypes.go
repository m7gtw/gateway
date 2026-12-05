// Package evaltypes holds the data shapes of the evaluation family that the
// rest of the gateway reads too: the scope of an evals session, the views
// the trace and session explorers show, an evaluator's output definition,
// and the facts a request span carries about an experiment item or a judge
// check. It has no behaviour of its own beyond what a value answers about
// itself, so the gateway core and the evaluation code may both import it.
package evaltypes

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Scope is the teams an evals session reads or writes: every team, or the
// listed ones. Store is where a write checks that its team exists.
type Scope struct {
	All   bool
	Teams []string
	Store *store.Store
}

// EvaluationView is a result as the API shows it: reasoning only for
// content readers of its team, and whether it was edited.
type EvaluationView struct {
	store.EvalScore
	Reasoning      string `json:"reasoning,omitempty"`
	ReasoningState string `json:"reasoning_state,omitempty"`
	Edited         bool   `json:"edited"`
}

// JudgeOfView says what a judge request or a judge trace judged: the
// evaluator and the evaluated span, trace or session, and the result.
type JudgeOfView struct {
	EvaluationID     string `json:"evaluation_id,omitempty"`
	EvaluatorID      string `json:"evaluator_id,omitempty"`
	EvaluatorName    string `json:"evaluator_name,omitempty"`
	EvaluatorVersion *int64 `json:"evaluator_version,omitempty"`
	Scope            string `json:"scope,omitempty"`
	TraceID          string `json:"trace_id,omitempty"`
	SpanID           string `json:"span_id,omitempty"`
	RequestID        string `json:"request_id,omitempty"`
	SessionID        string `json:"session_id,omitempty"`
	RunID            string `json:"run_id,omitempty"`
	Status           string `json:"status,omitempty"`
}

// EvaluatorOutput is an evaluator's output definition.
type EvaluatorOutput struct {
	DataType   string   `json:"data_type"`
	Min        *float64 `json:"min,omitempty"`
	Max        *float64 `json:"max,omitempty"`
	Categories []string `json:"categories,omitempty"`
	// Pass is the evaluator's pass criteria: a result's
	// assessment is pass or fail by it, none without it.
	Pass *PassCriteria `json:"pass,omitempty"`
	// Question and Options are a decision model's question:
	// what it asks, and what each category covers. Empty, the gateway asks
	// its own.
	Question string            `json:"question,omitempty"`
	Options  map[string]string `json:"options,omitempty"`
}

// PassCriteria is an evaluator's pass rule (output.pass): a numeric or
// boolean value compared with Value by Op, or a categorical label in
// Labels. A result of an evaluator without one has assessment none.
type PassCriteria struct {
	Op     string   `json:"op,omitempty"`
	Value  *float64 `json:"value,omitempty"`
	Labels []string `json:"labels,omitempty"`
}

// Assess applies the pass criteria to a value: pass, fail, or none when
// there are no criteria or no value.
func (o EvaluatorOutput) Assess(value *float64, label string) string {
	p := o.Pass
	if p == nil {
		return "none"
	}
	if len(p.Labels) > 0 {
		if label == "" {
			return "none"
		}
		for _, l := range p.Labels {
			if l == label {
				return "pass"
			}
		}
		return "fail"
	}
	if value == nil || p.Value == nil {
		return "none"
	}
	v, t := *value, *p.Value
	ok := false
	switch p.Op {
	case "gte":
		ok = v >= t
	case "gt":
		ok = v > t
	case "lte":
		ok = v <= t
	case "lt":
		ok = v < t
	case "eq":
		ok = v == t
	}
	if ok {
		return "pass"
	}
	return "fail"
}

// EvaluatorView is an evaluator as the API answers it.
type EvaluatorView struct {
	store.EvalEvaluator
	// DraftAhead: the latest version is newer than the published one.
	DraftAhead bool `json:"draft_ahead"`
	// EffectiveIdleSeconds is the wait of a trace or session evaluator.
	EffectiveIdleSeconds int `json:"effective_idle_seconds,omitempty"`
}

// ExperimentItemMark rides on the context of one experiment item's model
// call (only that call: the internal call moves it from the "next" key), so
// the call's request span carries the join key to its run item.
type ExperimentItemMark struct {
	Run, Dataset, Item, DatasetAsOf, ItemVersion, Suite string
	// CITraceparent is the traceparent of the CI request that started a
	// suite run: recorded on the item's span, never its parent, so each
	// item stays its own trace.
	CITraceparent string
}

// JudgeGuardFact is what a judge check leaves for its guardrail span.
type JudgeGuardFact struct {
	Guardrail, Stage string
	SpanID           string
	Evaluator        string
	JudgeRequest     string
	Assessment       string
}

// CaptureFacts are the caller-declared attributes of a captured request a
// rule may filter on. They are read on the request path and
// copied, since the capture is saved after the response.
type CaptureFacts struct {
	KeyID, EndUser, Session string
	Tags                    map[string]string
	// Topics are the unit's topic assignments by facet, set
	// only when a rule is read at assignment time; nil at capture.
	Topics map[string]querylang.UnitTopics
}

// CaptureContent is an opened capture: what was sent and what the model
// answered, as a judge or a reviewer reads it.
type CaptureContent struct {
	Input  json.RawMessage `json:"input"`
	Output string          `json:"output"`
	// Tools are the request's tools field as sent ({{tools}}).
	Tools json.RawMessage `json:"tools,omitempty"`
	// Reasoning is the model's reasoning, kept apart from the answer, and
	// Media the record's attachments; each is shown only to a
	// reader whose permissions include it. Level names what was shown.
	Reasoning string            `json:"reasoning,omitempty"`
	Media     []ContentMediaRef `json:"media,omitempty"`
	Level     string            `json:"level,omitempty"`
}

// ContentMediaRef is what a record's document says of one attachment. An
// attachment over a bound is named (size and hash) and not stored.
type ContentMediaRef struct {
	ID          string `json:"id"`
	Source      string `json:"source"`
	Kind        string `json:"kind"`
	ContentType string `json:"content_type"`
	Bytes       int    `json:"bytes"`
	// SHA256 is of the decoded bytes; empty for an attachment over the
	// item bound, which is not decoded.
	SHA256 string `json:"sha256,omitempty"`
	Stored bool   `json:"stored"`
	// Reason says why it was not stored: item_too_large, record_limit,
	// team_limit or store_failed.
	Reason string `json:"reason,omitempty"`
}

var (
	// ErrCaptureNotForEvaluation: the record keeps no sent view or no
	// answer a judge can read.
	ErrCaptureNotForEvaluation = errors.New("the capture holds no sent view and answer for evaluation")
	// ErrCaptureTruncated: the sent view or the answer was cut at the
	// policy's max_bytes, so a judge would read half a conversation.
	ErrCaptureTruncated = errors.New("the capture was truncated at the policy's max_bytes")
	// ErrContentForbidden: the ladder gives the reader no content of the
	// capture's team.
	ErrContentForbidden = errors.New("the session's permissions do not include this team's captured content")
	// ErrReadNotAudited refuses a read whose audit row could not be written.
	ErrReadNotAudited = errors.New("the read could not be recorded in the audit log")
)

// EvaluatorHealth is an evaluator's state over its health and cost windows.
type EvaluatorHealth struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// The health window: results by status and the error rate over the
	// judged ones (ok and error; a skipped target was not judged).
	WindowHours  int        `json:"window_hours"`
	Results      int64      `json:"results"`
	Errors       int64      `json:"errors"`
	Skipped      int64      `json:"skipped"`
	ErrorRate    *float64   `json:"error_rate,omitempty"`
	LastResultAt *time.Time `json:"last_result_at,omitempty"`
	// The cost window: results and, for a reader who may see costs, the
	// ledger cost of the evaluator's judge requests.
	CostWindowDays   int               `json:"cost_window_days"`
	Results7d        int64             `json:"results_7d"`
	Errors7d         int64             `json:"errors_7d"`
	Skipped7d        int64             `json:"skipped_7d"`
	Cost7d           *store.LedgerCost `json:"cost_7d,omitempty"`
	InputTokens7d    *int64            `json:"input_tokens_7d,omitempty"`
	OutputTokens7d   *int64            `json:"output_tokens_7d,omitempty"`
	CostPerResultUSD string            `json:"cost_per_result_usd,omitempty"`
}
