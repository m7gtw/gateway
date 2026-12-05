package evals

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Judge variable mapping: each {{name}} in the prompt reads a
// source of the evaluated object — input, output, expected or metadata —
// whole or through a JSON path. The names {{input}}, {{output}} and
// {{expected}} keep working without a mapping.

// judgeVariable is where one prompt variable reads its value.
type judgeVariable struct {
	From string `json:"from"`
	Path string `json:"path,omitempty"`
}

var (
	promptVariable   = lazyregexp.New(`\{\{\s*([A-Za-z_][A-Za-z0-9_]{0,63})\s*\}\}`)
	builtinVariables = map[string]string{"input": "input", "output": "output", "expected": "expected", "tools": "tools"}
	variableSources  = map[string]bool{"input": true, "output": true, "expected": true, "metadata": true}
	pathSegment      = lazyregexp.New(`^(?:\.([A-Za-z_][A-Za-z0-9_-]*)|\[(-?[0-9]{1,6})\]|\['([^'\]]{1,128})'\])`)
)

// decodeJudgeVariables reads the stored mapping; absent means none.
func decodeJudgeVariables(raw json.RawMessage) (map[string]judgeVariable, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var vars map[string]judgeVariable
	if err := json.Unmarshal(raw, &vars); err != nil {
		return nil, errors.New("variables must map names to {from, path}")
	}
	return vars, nil
}

// promptReadsOutput reports whether the judge sees the answer it grades,
// through {{output}} or a variable mapped from output.
func promptReadsOutput(prompt string, vars map[string]judgeVariable) bool {
	for _, name := range promptVariables(prompt) {
		from := builtinVariables[name]
		if v, ok := vars[name]; ok {
			from = v.From
		}
		if from == "output" {
			return true
		}
	}
	return false
}

// promptVariables lists the distinct variables a prompt uses, sorted.
func promptVariables(prompt string) []string {
	seen := map[string]bool{}
	for _, m := range promptVariable.FindAllStringSubmatch(prompt, -1) {
		seen[m[1]] = true
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// validateJudgeVariables checks the mapping against the prompt: every
// variable the prompt uses has a source, every mapped name is used, and every
// path parses. A judge that silently filled a variable with nothing would
// grade blind.
func validateJudgeVariables(prompt string, vars map[string]judgeVariable) error {
	if len(vars) > 20 {
		return errors.New("at most 20 mapped variables")
	}
	used := map[string]bool{}
	for _, name := range promptVariables(prompt) {
		used[name] = true
		if _, mapped := vars[name]; !mapped && builtinVariables[name] == "" {
			return fmt.Errorf("variable {{%s}} has no source; map it to input, output, expected or metadata", name)
		}
	}
	for name, v := range vars {
		if !used[name] {
			return fmt.Errorf("mapped variable %s does not appear in the prompt", name)
		}
		if !variableSources[v.From] {
			return fmt.Errorf("variable %s: from must be input, output, expected or metadata", name)
		}
		if v.Path != "" {
			if _, err := parseJSONPath(v.Path); err != nil {
				return fmt.Errorf("variable %s: %w", name, err)
			}
		}
	}
	return nil
}

type pathStep struct {
	key   string
	index int
	isKey bool
}

// parseJSONPath accepts the subset the judge needs: $ followed by .key,
// ['key'] and [index] steps, where a negative index counts from the end
// ($.messages[-1].content is the last message).
func parseJSONPath(path string) ([]pathStep, error) {
	if len(path) > 256 || !strings.HasPrefix(path, "$") {
		return nil, errors.New("path must start with $ and have at most 256 characters")
	}
	rest := path[1:]
	var steps []pathStep
	for rest != "" {
		m := pathSegment.FindStringSubmatch(rest)
		if m == nil {
			return nil, fmt.Errorf("path %q: use .key, ['key'] or [index] steps", path)
		}
		switch {
		case m[1] != "":
			steps = append(steps, pathStep{key: m[1], isKey: true})
		case m[3] != "":
			steps = append(steps, pathStep{key: m[3], isKey: true})
		default:
			n, _ := strconv.Atoi(m[2])
			steps = append(steps, pathStep{index: n})
		}
		rest = rest[len(m[0]):]
		if len(steps) > 16 {
			return nil, errors.New("path has more than 16 steps")
		}
	}
	return steps, nil
}

// resolveJSONPath walks a JSON document. A missing step yields ok=false: the
// caller decides how an absent value reads in the prompt.
func resolveJSONPath(doc json.RawMessage, path string) (json.RawMessage, bool) {
	steps, err := parseJSONPath(path)
	if err != nil || len(doc) == 0 {
		return nil, false
	}
	current := doc
	for _, step := range steps {
		if step.isKey {
			var obj map[string]json.RawMessage
			if json.Unmarshal(current, &obj) != nil {
				return nil, false
			}
			next, ok := obj[step.key]
			if !ok {
				return nil, false
			}
			current = next
			continue
		}
		var list []json.RawMessage
		if json.Unmarshal(current, &list) != nil {
			return nil, false
		}
		i := step.index
		if i < 0 {
			i += len(list)
		}
		if i < 0 || i >= len(list) {
			return nil, false
		}
		current = list[i]
	}
	return current, true
}

// judgeSources are the values an evaluation can read. Output is the answer
// text; the others are JSON as stored.
type judgeSources struct {
	Input    json.RawMessage
	Output   string
	Expected json.RawMessage
	Metadata json.RawMessage
	// Tools are the tools the judged request offered the model (its tools
	// field, as sent), for {{tools}}; empty without any.
	Tools json.RawMessage
	// Reasoning is the judged model's reasoning, set only for an evaluator
	// with include_reasoning.
	Reasoning string
	// Paths are the values of the path variables of the prompt
	// ({{span.model}}, {{session.transcript}}), by path. Nil for
	// a judgement with no span, trace or session behind it: such a prompt
	// is left as it is.
	Paths map[string]string
	// Overrides replace the value of a variable by name or path: what a
	// manual test of the evaluator editor typed in.
	Overrides map[string]string
	// Target is the span, trace or session judged, for a code evaluator;
	// nil for a dataset item or a hand-typed sample.
	Target *evaluationTarget
}

// judgeReplacements builds the prompt substitutions: the built-ins, then each
// mapped variable. A path that finds nothing renders empty, as an absent
// expected output already does.
func judgeReplacements(prompt string, vars map[string]judgeVariable, src judgeSources) []string {
	outputJSON, _ := json.Marshal(src.Output)
	doc := func(from string) json.RawMessage {
		switch from {
		case "input":
			return src.Input
		case "output":
			return outputJSON
		case "expected":
			return src.Expected
		default:
			return src.Metadata
		}
	}
	values := map[string]string{"input": asText(src.Input), "output": src.Output, "expected": asText(src.Expected), "tools": asText(src.Tools)}
	for name, v := range vars {
		value := doc(v.From)
		if v.Path != "" {
			var ok bool
			if value, ok = resolveJSONPath(value, v.Path); !ok {
				values[name] = ""
				continue
			}
		}
		if v.From == "output" && v.Path == "" {
			values[name] = src.Output
			continue
		}
		values[name] = asText(value)
	}
	for name, value := range src.Overrides {
		if _, ok := values[name]; ok {
			values[name] = value
		}
	}
	var pairs []string
	for _, m := range promptVariable.FindAllStringSubmatch(prompt, -1) {
		if value, ok := values[m[1]]; ok {
			pairs = append(pairs, m[0], value)
		}
	}
	if src.Paths != nil {
		for _, m := range pathVariable.FindAllStringSubmatch(prompt, -1) {
			value := src.Paths[m[1]]
			if typed, ok := src.Overrides[m[1]]; ok {
				value = typed
			}
			pairs = append(pairs, m[0], value)
		}
	}
	return pairs
}

// judgeMessage is a system prompt or a few-shot turn of a judge.
type judgeMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// decodeJudgeMessages reads an evaluator's messages: at most one system
// prompt, first, then up to 20 user and assistant turns that end with the
// assistant, since the prompt itself is the last user turn.
func decodeJudgeMessages(raw json.RawMessage) ([]judgeMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var ms []judgeMessage
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ms); err != nil {
		return nil, errors.New("messages must be a list of {role, content}")
	}
	if len(ms) > 21 {
		return nil, errors.New("at most a system prompt and 20 few-shot turns")
	}
	total := 0
	for i, m := range ms {
		switch {
		case m.Role == "system" && i != 0:
			return nil, errors.New("the system prompt is the first message")
		case m.Role != "system" && m.Role != "user" && m.Role != "assistant":
			return nil, errors.New("message roles are system, user or assistant")
		case strings.TrimSpace(m.Content) == "":
			return nil, errors.New("messages need content")
		}
		total += utf8.RuneCountInString(m.Content)
	}
	if total > 40000 {
		return nil, errors.New("messages are limited to 40000 characters")
	}
	if n := len(ms); n > 0 && ms[n-1].Role == "user" {
		return nil, errors.New("few-shot turns end with the assistant; the prompt is the last user turn")
	}
	return ms, nil
}

// judgeText is every text of a judge where variables may appear.
func judgeText(prompt string, ms []judgeMessage) string {
	var b strings.Builder
	b.WriteString(prompt)
	for _, m := range ms {
		b.WriteString("\n")
		b.WriteString(m.Content)
	}
	return b.String()
}

// maxJudgeImages bounds the images a multimodal judge receives.
const maxJudgeImages = 5

// inputImages finds the images of an input, in the OpenAI content-part
// shapes ({"type":"image_url","image_url":{"url"}} or "image_url":"..."),
// at any depth: a dataset item, or the messages of a captured request.
// Only https and data:image URLs are sent; at most five, in order.
func inputImages(raw json.RawMessage) []string {
	var doc any
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	out := []string{}
	var walk func(any)
	walk = func(v any) {
		if len(out) == maxJudgeImages {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			if x["type"] == "image_url" || x["type"] == "input_image" {
				url, _ := x["image_url"].(string)
				if nested, ok := x["image_url"].(map[string]any); ok {
					url, _ = nested["url"].(string)
				}
				if strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "data:image/") {
					out = append(out, url)
				}
				return
			}
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				walk(x[k])
			}
		case []any:
			for _, item := range x {
				walk(item)
			}
		}
	}
	walk(doc)
	return out
}
