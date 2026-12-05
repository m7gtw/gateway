package evals

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Prompt variables in evaluators (prompt_tracking). A judged
// request that recorded its prompt revision lets an evaluator read
// {{prompt.id}}, {{prompt.revision}}, {{prompt.source}}, any variable as
// {{prompt.variables.<name>}}, and the variables marked as the question
// and the retrieved text as {{prompt.query}} and {{prompt.context}}. The
// values are read back from the request's captured content through the
// revision's template (config.ExtractPromptVariables): nothing new is
// stored, and the capture policy decides as it does for {{input}}.

// targetPrompt is the judged request's prompt revision and, when read,
// its variables.
type targetPrompt struct {
	id, source string
	revision   int
	def        *config.PromptDefinition
	values     map[string]string
	// missing says why the variables could not be read; empty when they
	// were.
	missing string
}

// promptPathVariable reports whether a path reads the prompt revision.
func promptPathVariable(expr string) bool { return strings.HasPrefix(expr, "prompt.") }

// promptPathReadsContent: the variables come from the captured request.
func promptPathReadsContent(expr string) bool {
	return expr == "prompt.query" || expr == "prompt.context" || strings.HasPrefix(expr, "prompt.variables.")
}

// validatePromptPath checks one {{prompt.…}} path.
func validatePromptPath(scope, expr string) error {
	if scope == store.EvaluatorScopeSession {
		return errors.New("variable {{" + expr + "}}: a session evaluator has no prompt revision; use a span or trace evaluator")
	}
	switch expr {
	case "prompt.id", "prompt.revision", "prompt.source", "prompt.query", "prompt.context":
		return nil
	}
	if name, ok := strings.CutPrefix(expr, "prompt.variables."); ok && pathName.MatchString(name) && !strings.Contains(name, ".") {
		return nil
	}
	return errors.New("variable {{" + expr + "}}: prompt fields are id, revision, source, query, context and variables.<name>")
}

// promptAttrs reads the prompt revision a request span recorded.
func promptAttrs(row *store.SpanRow) (id string, revision int, source string) {
	if row == nil || len(row.Attributes) == 0 {
		return "", 0, ""
	}
	var attrs struct {
		ID       string          `json:"prompt_id"`
		Revision json.RawMessage `json:"prompt_revision"`
		Source   string          `json:"prompt_source"`
	}
	if json.Unmarshal(row.Attributes, &attrs) != nil {
		return "", 0, ""
	}
	if n, err := strconv.Atoi(string(attrs.Revision)); err == nil {
		revision = n
	}
	return attrs.ID, revision, attrs.Source
}

// promptSpan is the request span whose prompt a target reads: the judged
// span, or a trace's first request.
func (t *evaluationTarget) promptSpan() *store.SpanRow {
	if t.Scope == store.EvaluatorScopeTrace {
		for i := range t.Spans {
			if t.Spans[i].Kind == store.SpanKindRequest && t.Spans[i].RequestID == t.RequestID {
				return &t.Spans[i]
			}
		}
	}
	return t.Span
}

// loadPromptFacts reads the judged request's prompt revision, and its
// variables when the text reads them. The revision is read only when its
// prompt belongs to the target's team.
func (s *module) loadPromptFacts(ctx context.Context, t *evaluationTarget, text string) {
	reads, content := false, false
	for _, expr := range pathVariables(text) {
		reads = reads || promptPathVariable(expr)
		content = content || promptPathReadsContent(expr)
	}
	if !reads || t.Prompt != nil {
		return
	}
	p := &targetPrompt{}
	t.Prompt = p
	if !evaltypes.PromptTrackingOn(s.Running()) {
		p.missing = "prompt_tracking is off"
		return
	}
	p.id, p.revision, p.source = promptAttrs(t.promptSpan())
	switch {
	case !content:
		return
	case p.id == "":
		p.missing = "the request recorded no prompt revision"
		return
	case p.revision == 0:
		p.missing = "the request named its prompt without a revision"
		return
	case t.ContentReason != "" || len(t.Input) == 0:
		p.missing = "the request's content was not captured for evaluation"
		return
	case s.Store() == nil:
		p.missing = "prompt storage unavailable"
		return
	}
	version, err := s.Store().PromptRevisionForTeam(ctx, p.id, t.TeamID, p.revision)
	if err != nil {
		p.missing = "the prompt revision is not one of the team's"
		return
	}
	def := version.Prompt
	p.def = &def
	values, found := config.ExtractPromptVariables(def, evaltypes.SentTextMessages(t.Input))
	if !found {
		p.missing = "the request's messages do not follow the revision's template"
		return
	}
	p.values = values
}

// resolvePromptPath reads one {{prompt.…}} path.
func (t *evaluationTarget) resolvePromptPath(expr string) string {
	p := t.Prompt
	if p == nil {
		return ""
	}
	switch expr {
	case "prompt.id":
		return p.id
	case "prompt.revision":
		if p.revision > 0 {
			return strconv.Itoa(p.revision)
		}
		return ""
	case "prompt.source":
		return p.source
	}
	if p.def == nil {
		return ""
	}
	name := ""
	switch expr {
	case "prompt.query":
		name = config.PromptRoleVariable(*p.def, config.PromptRoleQuery)
	case "prompt.context":
		name = config.PromptRoleVariable(*p.def, config.PromptRoleContext)
	default:
		name, _ = strings.CutPrefix(expr, "prompt.variables.")
	}
	return p.values[name]
}

// promptMissing explains why a text that reads the prompt's variables
// cannot be judged: no revision, no captured content, a template the
// request does not follow, or a role or variable the revision does not
// have. Empty when every one resolves.
func (t *evaluationTarget) promptMissing(text string) string {
	for _, expr := range pathVariables(text) {
		if !promptPathReadsContent(expr) {
			continue
		}
		if t.Prompt == nil {
			return "the prompt revision was not read"
		}
		if t.Prompt.missing != "" {
			return t.Prompt.missing
		}
		name := ""
		switch expr {
		case "prompt.query":
			if name = config.PromptRoleVariable(*t.Prompt.def, config.PromptRoleQuery); name == "" {
				return "the prompt marks no variable as the query (variable_roles)"
			}
		case "prompt.context":
			if name = config.PromptRoleVariable(*t.Prompt.def, config.PromptRoleContext); name == "" {
				return "the prompt marks no variable as the context (variable_roles)"
			}
		default:
			name, _ = strings.CutPrefix(expr, "prompt.variables.")
		}
		if _, ok := t.Prompt.values[name]; !ok {
			return "variable " + name + " could not be read from the request"
		}
	}
	return ""
}

// checkPromptPaths refuses {{prompt.…}} in a definition being saved or
// published while prompt_tracking is off. It is checked on those writes
// only: an evaluator saved with the flag on keeps running after the flag
// is turned off, and its prompt variables then skip its runs with
// prompt_variables_unavailable instead of pausing it.
func checkPromptPaths(c *config.Config, e store.EvalEvaluator) error {
	if evaltypes.PromptTrackingOn(c) {
		return nil
	}
	messages, _ := decodeJudgeMessages(e.Messages)
	for _, expr := range pathVariables(judgeText(e.Prompt, messages)) {
		if promptPathVariable(expr) {
			return errors.New("variable {{" + expr + "}} reads the prompt revision a request recorded, which needs the prompt_tracking feature")
		}
	}
	return nil
}
