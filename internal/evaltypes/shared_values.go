package evaltypes

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// The flags, permissions, bounds and pure helpers of evaluation that the
// core and the evaluation module (ee/evals) both use. Each is declared
// here once.

// AgentEvaluationsFlag enables agent evaluations (ee/agentevals); what a
// trial's trace shows of its experiment is read here.
const AgentEvaluationsFlag = "agent_evaluations"

// AliasEvaluatorUsageFlag shows, on a model alias, the evaluators that use it.
const AliasEvaluatorUsageFlag = "alias_evaluator_usage"

// BucketLabel is the layout of a time bucket in an answer.
const BucketLabel = "2006-01-02T15:04-07:00"

// CaptureFailTTL is how long a failed read of the capture policies is remembered.
const CaptureFailTTL = 5 * time.Second

// CaptureMaxBytes is the default bound of a captured request or answer.
const CaptureMaxBytes = 512 << 10

// CapturePolicyTimeout bounds a read of the capture policies on the request path.
const CapturePolicyTimeout = 2 * time.Second

// CaptureStateEvaluation and CaptureStateNone are capture states of a request: captured for evaluation, and not captured.
const CaptureStateEvaluation = "evaluation"

const CaptureStateNone = "not_captured"

// EvaluationMetricsFlag enables the evaluation metrics.
const EvaluationMetricsFlag = "evaluation_metrics"

// EvaluationMonitorsFlag enables monitors over evaluation results.
const EvaluationMonitorsFlag = "evaluation_monitors"

// EvaluationResultsFlag enables stored evaluation results.
const EvaluationResultsFlag = "evaluation_results"

// EvaluationTracingFlag enables tracing of evaluation traffic.
const EvaluationTracingFlag = "evaluation_tracing"

// EvaluatorDegradedRate: an evaluator is degraded when, in the last 24
// hours, at least this share of its judged results ended as an error.
const EvaluatorDegradedRate = 0.05

// EvaluatorsFlag enables evaluators.
const EvaluatorsFlag = "evaluators"

// ExperimentTracesFlag: what the flag does is described in experiment_traces.go.
const ExperimentTracesFlag = "experiment_traces"

// HelperGuardrail is the helper kind of a guardrail model call.
const HelperGuardrail = "guardrail"

// ErrGuardrailCheckCutShort is the cause a guardrail check's context is
// cancelled with when another check of the same stage refused the request
// first (guardrail_concurrent_checks): the check gave no verdict, and it
// did not fail.
var ErrGuardrailCheckCutShort = errors.New("another guardrail check refused the request first")

// JudgeGuardrailsFlag enables guardrails judged by a model.
const JudgeGuardrailsFlag = "judge_guardrails"

// MaxAliasEvaluators bounds a list of what uses an alias; truncated says
// there are more.
const MaxAliasEvaluators = 200

// MaxResultLabelRunes bounds a categorical result label.
const MaxResultLabelRunes = 128

// PermReviewAnnotate and the three below are the permissions of human review.
const PermReviewAnnotate = "reviews:annotate"

const PermReviewAssign = "reviews:assign"

const PermReviewCalibrate = "reviews:calibrate"

const PermReviewQueuesManage = "review_queues:manage"

// ReviewAutomationsFlag enables review automations.
const ReviewAutomationsFlag = "review_automations"

// ReviewMultiFlag enables more than one annotator per review item.
const ReviewMultiFlag = "review_multi_annotator"

// DatasetItemIDPattern is the form of a dataset item ID.
var DatasetItemIDPattern = lazyregexp.New(`^[A-Za-z0-9_.-]{1,64}$`)

// EvaluatorIDPattern is the form of an evaluator ID.
var EvaluatorIDPattern = lazyregexp.New(`^[A-Za-z0-9_-]{1,64}$`)

// AgentEvaluationsOn is the gateway-wide switch of agent evaluations.
func AgentEvaluationsOn(c *config.Config) bool {
	return ExperimentTracesOn(c) && c.Features[AgentEvaluationsFlag] && c.Features["evals_public_api"]
}

// BucketStart is the start of the calendar bucket that holds t in loc, as
// PostgreSQL's date_trunc gives it in that zone: the two 01:30 hours of a
// fall-back are two buckets.
func BucketStart(t time.Time, bucket string, loc *time.Location) time.Time {
	l := t.In(loc)
	switch bucket {
	case "minute", "hour":
		step := int64(60)
		if bucket == "hour" {
			step = 3600
		}
		_, offset := l.Zone()
		local := l.Unix() + int64(offset)
		return time.Unix(local-((local%step)+step)%step-int64(offset), 0).In(loc)
	case "week":
		d := time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, loc)
		return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
	case "month":
		return time.Date(l.Year(), l.Month(), 1, 0, 0, 0, 0, loc)
	}
	return time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, loc)
}

// ChatContent extracts the assistant text and token usage of a chat reply.
func ChatContent(body []byte) (string, int64, int64) {
	var resp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			Prompt     int64 `json:"prompt_tokens"`
			Completion int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(body, &resp) != nil || len(resp.Choices) == 0 {
		return "", 0, 0
	}
	return resp.Choices[0].Message.Content, resp.Usage.Prompt, resp.Usage.Completion
}

// EvalID is a new evaluation identifier with a prefix.
func EvalID(prefix string) string { return prefix + "_" + corekit.RandomHex(12) }

// EvaluationMetricsOn is the gateway-wide switch of the evaluation metrics.
func EvaluationMetricsOn(c *config.Config) bool {
	return c != nil && c.Features[EvaluationMetricsFlag] && ResultsOn(c)
}

// EvaluatorsOn is the gateway-wide switch.
func EvaluatorsOn(c *config.Config) bool {
	return c != nil && c.Features[EvaluatorsFlag] && c.Features["eval_capture"] && c.Features[corekit.TraceQueryFlag] && c.Features["span_store"] && TracingOn(c)
}

// ExperimentTracesOn is the gateway-wide switch of experiment traces.
func ExperimentTracesOn(c *config.Config) bool {
	return c != nil && c.Features[ExperimentTracesFlag] && TracingOn(c)
}

// IsCopyReadError reports a failed read of the analytics store copy.
func IsCopyReadError(err error) bool {
	var c *CopyReadError
	return errors.As(err, &c)
}

// JobBackoff spaces the attempts of a job: 30 s, 2 min, 4.5 min.
func JobBackoff(attempts int) time.Duration {
	return time.Duration(attempts*attempts) * 30 * time.Second
}

// JudgeSpanID is the ID of a judge trace's root span.
func JudgeSpanID(traceID string) string {
	if len(traceID) != 32 {
		return ""
	}
	return traceID[:16]
}

// MayHoldReasoning is a cheap test that spares a conversation without any
// reasoning the projection.
func MayHoldReasoning(input []byte) bool {
	for _, mark := range []string{"reasoning", "thinking", "thought", "encrypted_content"} {
		if bytes.Contains(input, []byte(mark)) {
			return true
		}
	}
	return false
}

// MonitorsOn is the gateway-wide switch of evaluation monitors.
func MonitorsOn(c *config.Config) bool {
	return c != nil && c.Features[EvaluationMonitorsFlag] && ResultsOn(c)
}

// NextBucket is the start of the bucket after the one starting at t.
func NextBucket(t time.Time, bucket string, loc *time.Location) time.Time {
	switch bucket {
	case "minute":
		return t.Add(time.Minute)
	case "hour":
		return BucketStart(t.Add(time.Hour), bucket, loc)
	case "week":
		return t.AddDate(0, 0, 7)
	case "month":
		return t.AddDate(0, 1, 0)
	}
	return t.AddDate(0, 0, 1)
}

// ProblemCode reads error.code from a problem body, or says the upstream failed.
func ProblemCode(body []byte) string {
	var p struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &p) == nil && p.Error.Code != "" {
		return p.Error.Code
	}
	return "upstream error"
}

// PromptTrackingOn reports whether the flag records prompt revisions.
func PromptTrackingOn(c *config.Config) bool {
	return c != nil && c.Features[config.PromptTrackingFlag] && c.Features["prompt_registry"]
}

// ResultAttributes is the bounded attribute set of one result.
func ResultAttributes(r store.EvalScore) map[string]any {
	a := map[string]any{
		"gen_ai.evaluation.name":         r.Name,
		"gateway.evaluation.id":          r.ID,
		"gateway.evaluation.assessment":  r.Assessment,
		"gateway.evaluation.status":      r.Status,
		"gateway.evaluation.source":      r.Source,
		"gateway.evaluation.scope":       r.Scope,
		"gateway.evaluation.metric_type": r.MetricType,
		"gateway.evaluation.revision":    r.Revision,
	}
	switch r.MetricType {
	case "score", "boolean":
		if r.Value != nil {
			a["gen_ai.evaluation.score.value"] = *r.Value
		}
	case "categorical":
		label := r.StringVal
		if utf8.RuneCountInString(label) > MaxResultLabelRunes {
			label = string([]rune(label)[:MaxResultLabelRunes])
		}
		if label != "" {
			a["gen_ai.evaluation.score.label"] = label
		}
		if r.Value != nil {
			a["gen_ai.evaluation.score.value"] = *r.Value
		}
	}
	if r.StatusReason != "" {
		a["gateway.evaluation.status_reason"] = r.StatusReason
	}
	if r.EvaluatorID != "" {
		a["gateway.evaluation.evaluator.id"] = r.EvaluatorID
	}
	if r.EvaluatorVersion != nil {
		a["gateway.evaluation.evaluator.version"] = *r.EvaluatorVersion
	}
	if !r.Valid {
		a["gateway.evaluation.valid"] = false
	}
	return a
}

// ResultsOn is the gateway-wide switch; per-team plan rights are checked
// where a team acts or reads (keyTeamFeature, requireFeatureRight).
func ResultsOn(c *config.Config) bool {
	return c != nil && c.Features[EvaluationResultsFlag] && c.Features["evals"]
}

// Sampled is deterministic: the same request and salt always decide the
// same way, so replicas agree and a replay is not sampled twice.
func Sampled(requestID, salt string, rate float64) bool {
	if rate >= 1 {
		return true
	}
	sum := sha256.Sum256([]byte(salt + "\x00" + requestID))
	return float64(binary.BigEndian.Uint64(sum[:8]))/float64(math.MaxUint64) < rate
}

// SentTextMessages reads a captured request's messages as text: a string
// content as it is, the text parts of a list joined by a space.
func SentTextMessages(input json.RawMessage) []config.PromptTextMessage {
	var list []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(input, &list) != nil {
		var body struct {
			Messages json.RawMessage `json:"messages"`
		}
		if json.Unmarshal(input, &body) != nil || json.Unmarshal(body.Messages, &list) != nil {
			return nil
		}
	}
	out := make([]config.PromptTextMessage, 0, len(list))
	for _, m := range list {
		var text string
		if json.Unmarshal(m.Content, &text) != nil {
			var parts []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(m.Content, &parts) == nil {
				texts := []string{}
				for _, part := range parts {
					if part.Text != "" {
						texts = append(texts, part.Text)
					}
				}
				text = strings.Join(texts, " ")
			}
		}
		out = append(out, config.PromptTextMessage{Role: m.Role, Text: text})
	}
	return out
}

// TracingOn is the gateway-wide switch; per-team plan rights are checked
// where a team's judge runs or a session reads.
func TracingOn(c *config.Config) bool {
	return c != nil && c.Features[EvaluationTracingFlag] && ResultsOn(c)
}
