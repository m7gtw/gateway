package querylang

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The grammar:
//
//	query   = [ or ]
//	or      = and { "OR" and }
//	and     = unary { [ "AND" ] unary }          juxtaposition is AND
//	unary   = [ "-" | "NOT" ] primary
//	primary = "(" or ")" | term
//	term    = field ":" match | field cmp number | text
//	match   = value | "(" value { "OR" value } ")" | "*" | "[" bound "TO" bound "]"
//	cmp     = ">" | ">=" | "<" | "<="
//	value   = word [ "*" ] | quoted [ "*" ]       a trailing * is the only wildcard
//	text    = quoted | word                       full text, content readers only
//
// Keywords are case-insensitive. Time is never in the query: every read
// takes its own from and to.

// Bounds of a query.
const (
	MaxBytes      = 4096
	MaxTerms      = 64
	MaxDepth      = 8
	MaxListValues = 32
	MaxValueBytes = 256
	MaxTextBytes  = 128
	MinTextBytes  = 2
)

// Error is a refusal the writer of a query can fix; its text is safe to
// show and never echoes a statement.
type Error struct{ msg string }

func (e *Error) Error() string { return e.msg }

func errorf(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

// Errorf is a refusal made outside the parser (a bound only the caller
// knows), shown to the writer of the query like the parser's own.
func Errorf(format string, args ...any) error { return errorf(format, args...) }

// MaxTextTerms bounds the distinct words and phrases of one query: each
// is searched in the captured content.
const MaxTextTerms = 8

// Visibility is what the reader may filter on.
type Visibility struct {
	Tags, Session, EndUser, Cost bool
	// Results: evaluation and feedback terms.
	Results bool
	// Text: full-text terms over captured content.
	Text bool
	// Topics: topic terms (topics:read, with the topics feature on).
	Topics bool
	// Spans: the span store can answer a span field for a request log row.
	Spans bool
	// Hidden names fields the reader's rows do not show (a column behind
	// a feature that is off): a filter never answers what a column would
	// not.
	Hidden map[string]bool
}

// Sees reports whether the reader may use the field.
func (v Visibility) Sees(f Field) bool { return v.Allows(f.Needs) && !v.Hidden[f.Name] }

// Everything is the visibility of a reader with no restriction.
var Everything = Visibility{Tags: true, Session: true, EndUser: true, Cost: true, Results: true, Text: true, Spans: true, Topics: true}

// Allows reports whether the reader may use a field with the given need.
func (v Visibility) Allows(need string) bool {
	switch need {
	case "tags":
		return v.Tags
	case "session":
		return v.Session
	case "end_user":
		return v.EndUser
	case "cost":
		return v.Cost
	}
	return true
}

// Options say how a query is read.
type Options struct {
	Scope string
	Vis   Visibility
	// Basic keeps the first subset of the language (terms joined by AND,
	// a leading - on a term): what the trace explorer reads while the
	// trace_query feature is off.
	Basic bool
	// MaxTerms and MaxListValues raise the two bounds for a query the
	// gateway itself writes and matches in memory (an evaluator's filter
	// folded from a rule, which lists up to 50 models, keys and end
	// users); 0 keeps MaxTerms and MaxListValues.
	MaxTerms, MaxListValues int
}

func (o Options) maxTerms() int {
	if o.MaxTerms > 0 {
		return o.MaxTerms
	}
	return MaxTerms
}

func (o Options) maxListValues() int {
	if o.MaxListValues > 0 {
		return o.MaxListValues
	}
	return MaxListValues
}

type parser struct {
	s     string
	i     int
	o     Options
	terms int
	depth int
}

// Parse reads a query. Unknown fields, values of the wrong type and fields
// the reader may not filter on are errors that name what is allowed. An
// empty query is a nil expression.
func Parse(q string, o Options) (*Expr, error) {
	if len(q) > MaxBytes {
		return nil, errorf("the query is longer than %d bytes", MaxBytes)
	}
	for _, c := range q {
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' || c == 0x7f {
			return nil, errorf("the query holds a control character")
		}
	}
	p := &parser{s: q, o: o}
	p.space()
	if p.i == len(p.s) {
		return nil, nil
	}
	e, err := p.or()
	if err != nil {
		return nil, err
	}
	p.space()
	if p.i < len(p.s) {
		if p.s[p.i] == ')' {
			return nil, errorf("a ) has no matching (")
		}
		return nil, errorf("the query could not be read past %q", clip(p.s[p.i:]))
	}
	return e, nil
}

// clip shortens what an error quotes, on a character boundary.
func clip(s string) string {
	if len(s) <= 24 {
		return s
	}
	n := 24
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}

func (p *parser) space() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t' || p.s[p.i] == '\n' || p.s[p.i] == '\r') {
		p.i++
	}
}

// keyword reports whether the next word is the keyword, and consumes it.
func (p *parser) keyword(word string) bool {
	p.space()
	n := len(word)
	if p.i+n > len(p.s) || !strings.EqualFold(p.s[p.i:p.i+n], word) {
		return false
	}
	if p.i+n < len(p.s) {
		if c := p.s[p.i+n]; c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != '(' && c != ')' {
			return false
		}
	}
	p.i += n
	return true
}

func (p *parser) or() (*Expr, error) {
	first, err := p.and()
	if err != nil {
		return nil, err
	}
	args := []*Expr{first}
	for p.keyword("OR") {
		if p.o.Basic {
			return nil, errorf("OR needs the trace_query feature, which is off: terms are joined by AND, and a leading - negates a term")
		}
		next, err := p.and()
		if err != nil {
			return nil, err
		}
		args = append(args, next)
	}
	return Or(args...), nil
}

func (p *parser) and() (*Expr, error) {
	var args []*Expr
	for {
		p.space()
		if p.i == len(p.s) || p.s[p.i] == ')' {
			break
		}
		save := p.i
		if p.keyword("OR") {
			p.i = save
			break
		}
		if p.keyword("AND") {
			if len(args) == 0 {
				return nil, errorf("AND has nothing before it")
			}
			p.space()
			if p.i == len(p.s) || p.s[p.i] == ')' {
				return nil, errorf("AND has nothing after it")
			}
			continue
		}
		u, err := p.unary()
		if err != nil {
			return nil, err
		}
		args = append(args, u)
	}
	if len(args) == 0 {
		return nil, errorf("a term is missing: write field:value")
	}
	return And(mergeChildren(args)...), nil
}

// mergeChildren folds the child. terms of one AND into one related
// expression, so that child.span.kind:tool child.span.status:error asks
// for one child span that is both, as the words read.
func mergeChildren(args []*Expr) []*Expr {
	var first *Expr
	out := make([]*Expr, 0, len(args))
	for _, a := range args {
		if a.Kind != KindRelated || a.Implicit || a.Rel == RelRequest {
			out = append(out, a)
			continue
		}
		if first != nil && first.Rel == a.Rel {
			first.Sub = And(first.Sub, a.Sub)
			continue
		}
		if first == nil {
			c := *a
			first = &c
			out = append(out, first)
			continue
		}
		out = append(out, a)
	}
	return out
}

func (p *parser) unary() (*Expr, error) {
	p.space()
	negate := false
	switch {
	case p.i < len(p.s) && p.s[p.i] == '-':
		negate = true
		p.i++
	case p.keyword("NOT"):
		if p.o.Basic {
			return nil, errorf("NOT needs the trace_query feature, which is off: a leading - negates a term")
		}
		negate = true
		p.space()
	}
	if negate {
		if p.depth++; p.depth > MaxDepth {
			return nil, errorf("the query nests deeper than %d levels", MaxDepth)
		}
		defer func() { p.depth-- }()
		if p.i == len(p.s) {
			return nil, errorf("a negation has nothing after it")
		}
		inner, err := p.unary()
		if err != nil {
			return nil, err
		}
		return Not(inner), nil
	}
	if p.i < len(p.s) && p.s[p.i] == '(' {
		if p.o.Basic {
			return nil, errorf("parentheses need the trace_query feature, which is off: terms are joined by AND")
		}
		if p.depth++; p.depth > MaxDepth {
			return nil, errorf("the query nests deeper than %d levels", MaxDepth)
		}
		defer func() { p.depth-- }()
		p.i++
		inner, err := p.or()
		if err != nil {
			return nil, err
		}
		p.space()
		if p.i == len(p.s) || p.s[p.i] != ')' {
			return nil, errorf("a ( is not closed")
		}
		p.i++
		return inner, nil
	}
	return p.term()
}

func nameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-'
}

// atom reads one term as written: up to a space or a closing parenthesis,
// with a quoted part, a (list) or a [range] after the colon kept whole.
func (p *parser) atom() (string, error) {
	start := p.i
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '"':
			end := strings.IndexByte(p.s[p.i+1:], '"')
			if end < 0 {
				return "", errorf("a quoted value is not closed")
			}
			p.i += end + 2
			continue
		case c == '(' || c == '[':
			if p.i == start || p.s[p.i-1] != ':' {
				return "", errorf("%q: a ( or [ belongs right after field:", clip(p.s[start:p.i+1]))
			}
			closer := byte(')')
			if c == '[' {
				closer = ']'
			}
			end := -1
			quoted := false
			for j := p.i + 1; j < len(p.s); j++ {
				if p.s[j] == '"' {
					quoted = !quoted
				}
				if !quoted && p.s[j] == closer {
					end = j
					break
				}
			}
			if end < 0 {
				return "", errorf("%q: the %c is not closed", clip(p.s[start:]), c)
			}
			p.i = end + 1
			continue
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ')':
			return p.s[start:p.i], nil
		}
		p.i++
	}
	return p.s[start:p.i], nil
}

var comparisons = []struct{ text, op string }{{">=", TermGTE}, {"<=", TermLTE}, {">", TermGT}, {"<", TermLT}, {":", TermEq}}

func (p *parser) term() (*Expr, error) {
	tok, err := p.atom()
	if err != nil {
		return nil, err
	}
	if tok == "" {
		return nil, errorf("a term is missing: write field:value")
	}
	if p.terms++; p.terms > p.o.maxTerms() {
		return nil, errorf("the query has more than %d terms", p.o.maxTerms())
	}
	i := 0
	for i < len(tok) && nameByte(tok[i]) {
		i++
	}
	name, rest := strings.ToLower(tok[:i]), tok[i:]
	op, value := "", ""
	if name != "" {
		for _, c := range comparisons {
			if strings.HasPrefix(rest, c.text) {
				op, value = c.op, rest[len(c.text):]
				break
			}
		}
	}
	if op == "" {
		return p.text(tok)
	}
	if value == "" {
		return nil, errorf("%s has no value", name)
	}
	return p.field(name, op, value)
}

// text is a bare word or a quoted phrase: full text over captured content.
func (p *parser) text(tok string) (*Expr, error) {
	phrase := tok
	if strings.HasPrefix(tok, `"`) {
		if len(tok) < 2 || !strings.HasSuffix(tok, `"`) || strings.Count(tok, `"`) != 2 {
			return nil, errorf("%q: quote the whole phrase", clip(tok))
		}
		phrase = tok[1 : len(tok)-1]
	} else if strings.ContainsAny(tok, `"[]`) {
		return nil, errorf("%q is not a term: write field:value, or quote a phrase to search the text", clip(tok))
	}
	switch {
	case p.o.Basic:
		return nil, errorf("%q is not a term: write field:value (text search needs the trace_query feature, which is off)", clip(tok))
	case p.o.Scope == ScopeRules:
		return nil, errorf("%q is not a term: a rule filter takes field:value terms only", clip(tok))
	case p.o.Scope == ScopeSessions || p.o.Scope == ScopeUsers:
		return nil, errorf("%q is not a term: the %s scope takes field:value terms only (search the text in the traces scope)", clip(tok), p.o.Scope)
	case !p.o.Vis.Text:
		return nil, errorf("%q is not a term: write field:value (text search reads captured content, which you cannot read here)", clip(tok))
	}
	phrase = strings.TrimSpace(phrase)
	if len(phrase) < MinTextBytes || len(phrase) > MaxTextBytes {
		return nil, errorf("a text search takes %d to %d bytes", MinTextBytes, MaxTextBytes)
	}
	return &Expr{Kind: KindText, Text: phrase}, nil
}

// field reads name op value into a typed expression.
func (p *parser) field(name, op, value string) (*Expr, error) {
	scope, rel, implicit := p.o.Scope, "", false
	for _, prefix := range []string{RelChild, RelParent} {
		if !strings.HasPrefix(name, prefix+".") {
			continue
		}
		switch {
		case p.o.Basic:
			return nil, errorf("%s. terms need the trace_query feature, which is off", prefix)
		case scope != ScopeTraces && scope != ScopeSpans, prefix == RelParent && scope != ScopeSpans:
			return nil, errorf("%s. terms are for the %s scope", prefix, map[string]string{RelChild: "traces and spans", RelParent: "spans"}[prefix])
		}
		name, rel, scope = name[len(prefix)+1:], prefix, ScopeSpans
		// One step only: child.parent.x names no span.
		if strings.HasPrefix(name, RelChild+".") || strings.HasPrefix(name, RelParent+".") {
			return nil, errorf("%s.%s: write one of child. or parent., not both", prefix, name)
		}
		break
	}
	if ev, ok, err := parseEval(name, op, value); err != nil || ok {
		failed := map[string]string{ScopeSessions: "session.failed_evaluations", ScopeUsers: "user.failed_evaluations"}[p.o.Scope]
		if failed == "" {
			failed = "trace.failed_evaluations"
		}
		switch {
		case err != nil:
			return nil, err
		case strings.HasSuffix(name, ".failed_evaluations") && name != failed:
			// Each scope counts its own failed results.
			return nil, errorf("%s is not read in the %s scope; write %s", name, p.o.Scope, failed)
		case rel == RelChild && p.o.Scope == ScopeTraces:
			// A result on any span of a trace already belongs to the
			// trace: child.evaluation.x is the same term.
		case rel != "":
			return nil, errorf("%s.%s: an evaluation term takes no %s. prefix here (a result on any span of a trace matches the trace)", rel, name, rel)
		case p.o.Scope == ScopeRules:
			return nil, errorf("%s: a rule filter cannot read evaluation results (the request is not judged yet)", name)
		case !p.o.Vis.Results:
			return nil, errorf("%s needs evaluation results, which you cannot read here", name)
		}
		return &Expr{Kind: KindEval, Eval: ev}, nil
	}
	if tt, ok, err := parseTopic(name, op, value); err != nil || ok {
		switch {
		case err != nil:
			return nil, err
		case rel != "":
			return nil, errorf("%s.%s: a topic term takes no %s. prefix (a topic belongs to the whole trace, session or run)", rel, name, rel)
		case p.o.Scope == ScopeLogs || p.o.Scope == ScopeSessions || p.o.Scope == ScopeUsers:
			return nil, errorf("%s: topic terms are for traces, spans and rule filters", name)
		case !p.o.Vis.Topics:
			return nil, errorf("%s needs Topics, which you cannot read here", name)
		}
		return &Expr{Kind: KindTopic, Topic: tt}, nil
	}
	f, key, ok := FieldOf(scope, name)
	if ok && !p.o.Vis.Sees(f) {
		ok = false
	}
	if !ok && rel == "" && !p.o.Basic && (scope == ScopeTraces || scope == ScopeLogs && p.o.Vis.Spans) {
		// A span field in the traces scope asks for a trace with such a
		// span; in the logs scope, for a request with such a span.
		if sf, skey, found := FieldOf(ScopeSpans, name); found && p.o.Vis.Sees(sf) {
			f, key, ok, implicit = sf, skey, true, true
			rel = map[string]string{ScopeTraces: RelChild, ScopeLogs: RelRequest}[scope]
		}
	}
	if !ok {
		return nil, errorf("unknown field %q for %s; fields: %s", name, p.o.Scope, strings.Join(FieldNames(p.o.Scope, p.o.Vis, p.o.Basic), ", "))
	}
	e, err := p.match(f, key, name, op, value)
	if err != nil {
		return nil, err
	}
	if rel != "" {
		return &Expr{Kind: KindRelated, Rel: rel, Sub: e, Implicit: implicit}, nil
	}
	return e, nil
}

// match reads the value side: one value, a (list), a [range] or *.
func (p *parser) match(f Field, key, name, op, value string) (*Expr, error) {
	switch {
	case strings.HasPrefix(value, "("):
		if p.o.Basic {
			return nil, errorf("%s: a value list needs the trace_query feature, which is off", name)
		}
		if op != TermEq || !strings.HasSuffix(value, ")") {
			return nil, errorf("%s: write %s:(a OR b)", name, name)
		}
		values, err := splitList(value[1 : len(value)-1])
		if err != nil || len(values) == 0 {
			return nil, errorf("%s: write %s:(a OR b)", name, name)
		}
		if len(values) > p.o.maxListValues() {
			return nil, errorf("%s: a list takes at most %d values", name, p.o.maxListValues())
		}
		// The list counts as its values against the term bound.
		if p.terms += len(values) - 1; p.terms > p.o.maxTerms() {
			return nil, errorf("the query has more than %d terms", p.o.maxTerms())
		}
		args := make([]*Expr, len(values))
		for i, v := range values {
			if v == "*" {
				return nil, errorf("%s: * is not a list value; write %s:*", name, name)
			}
			t, err := typedTerm(f, key, name, TermEq, v)
			if err != nil {
				return nil, err
			}
			args[i] = TermExpr(t)
		}
		return Or(args...), nil
	case strings.HasPrefix(value, "["):
		if p.o.Basic {
			return nil, errorf("%s: a range needs the trace_query feature, which is off", name)
		}
		if f.Type != FieldNumber && f.Type != FieldDuration && f.Type != FieldMoney {
			return nil, errorf("%s is not a number: a [low TO high] range is for numbers, durations and costs", name)
		}
		parts := strings.Fields(strings.TrimSuffix(value[1:], "]"))
		if op != TermEq || !strings.HasSuffix(value, "]") || len(parts) != 3 || !strings.EqualFold(parts[1], "TO") {
			return nil, errorf("%s: write %s:[low TO high]; * leaves a side open", name, name)
		}
		var args []*Expr
		for i, bound := range []string{parts[0], parts[2]} {
			if bound == "*" {
				continue
			}
			n, err := parseNumber(f.Type, bound)
			if err != nil {
				return nil, errorf("%s: %s", name, err.Error())
			}
			args = append(args, TermExpr(Term{Field: f.Name, Key: key, Op: []string{TermGTE, TermLTE}[i], Number: n}))
		}
		if len(args) == 0 {
			return TermExpr(Term{Field: f.Name, Key: key, Op: TermExists}), nil
		}
		if len(args) == 2 && args[0].Term.Number > args[1].Term.Number {
			return nil, errorf("%s: the range's low bound is above its high bound", name)
		}
		p.terms += len(args) - 1
		return And(args...), nil
	}
	t, err := typedTerm(f, key, name, op, value)
	if err != nil {
		return nil, err
	}
	return TermExpr(t), nil
}

// splitList cuts the inside of a (list) at OR, keeping quoted values whole.
func splitList(inner string) ([]string, error) {
	var out []string
	expectValue := true
	for i := 0; i < len(inner); {
		c := inner[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		start := i
		if c == '"' {
			end := strings.IndexByte(inner[i+1:], '"')
			if end < 0 {
				return nil, errorf("unclosed quote")
			}
			i += end + 2
			// "a b"* is a quoted prefix: the star belongs to the value.
			if i < len(inner) && inner[i] == '*' {
				i++
			}
		} else {
			for i < len(inner) && inner[i] != ' ' && inner[i] != '\t' && inner[i] != '\n' && inner[i] != '\r' {
				i++
			}
		}
		word := inner[start:i]
		if strings.EqualFold(word, "OR") {
			if expectValue {
				return nil, errorf("OR without a value")
			}
			expectValue = true
			continue
		}
		if !expectValue {
			return nil, errorf("values are joined by OR")
		}
		out, expectValue = append(out, word), false
	}
	if expectValue {
		return nil, errorf("a value is missing")
	}
	return out, nil
}

func fieldValues(f Field) []string {
	if f.Type == FieldBool {
		return []string{"true", "false"}
	}
	return f.Values
}

// typedTerm types one value by its field.
func typedTerm(f Field, key, name, op, value string) (Term, error) {
	term := Term{Field: f.Name, Key: key, Op: op}
	// "POST /v1/chat"* is the one way to ask for a prefix that holds a space:
	// the star stays outside the quotes, where it cannot be part of the value.
	quotedPrefix := len(value) >= 3 && strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"*`)
	if quotedPrefix {
		value = strings.TrimSuffix(value, "*")
	}
	quoted := len(value) >= 2 && strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"`)
	if quoted {
		value = value[1 : len(value)-1]
	}
	if quotedPrefix && (op != TermEq || (f.Type != FieldText && f.Type != FieldTag)) {
		return term, errorf("%s: a * after the quotes asks for a prefix, which only a text field takes", name)
	}
	if strings.Contains(value, `"`) {
		return term, errorf("%s: quote the whole value", name)
	}
	if value == "" && !quoted {
		return term, errorf("%s has no value", name)
	}
	switch {
	case op == TermEq && value == "*" && !quoted:
		if f.Type == FieldEnum || f.Type == FieldBool {
			return term, errorf("%s always has a value; write %s:<value> (%s)", name, name, strings.Join(fieldValues(f), ", "))
		}
		term.Op = TermExists
	case f.Type == FieldEnum || f.Type == FieldBool:
		if op != TermEq {
			return term, errorf("%s takes %s:<value>", name, name)
		}
		value = strings.ToLower(value)
		if !contains(fieldValues(f), value) {
			return term, errorf("%s takes one of: %s", name, strings.Join(fieldValues(f), ", "))
		}
		term.Value = value
	case f.Type == FieldText || f.Type == FieldTag:
		if op != TermEq {
			return term, errorf("%s is text: write %s:<value>", name, name)
		}
		if !quoted && strings.HasSuffix(value, "*") {
			term.Prefix, value = true, strings.TrimSuffix(value, "*")
		}
		if !quoted && strings.Contains(value, "*") {
			return term, errorf("%s: only a trailing * is a wildcard", name)
		}
		if len(value) > MaxValueBytes {
			return term, errorf("%s: the value is longer than %d bytes", name, MaxValueBytes)
		}
		if value == "" {
			return term, errorf("%s has no value; write %s:* for any value", name, name)
		}
		term.Value = value
		term.Prefix = term.Prefix || quotedPrefix
	default:
		n, err := parseNumber(f.Type, value)
		if err != nil {
			return term, errorf("%s: %s", name, err.Error())
		}
		term.Number = n
	}
	return term, nil
}

// FieldNames lists the fields a reader may write in a scope, for an error
// message.
func FieldNames(scope string, vis Visibility, basic bool) []string {
	out := []string{}
	seen := map[string]bool{}
	add := func(list []Field) {
		for _, f := range list {
			if !vis.Sees(f) || seen[f.Name] {
				continue
			}
			seen[f.Name] = true
			if f.Pattern != "" {
				out = append(out, f.Pattern)
				continue
			}
			out = append(out, f.Name)
		}
	}
	add(Fields(scope))
	if !basic && (scope == ScopeTraces || scope == ScopeLogs && vis.Spans) {
		add(Fields(ScopeSpans))
	}
	if vis.Topics && scope != ScopeLogs && scope != ScopeSessions && scope != ScopeUsers {
		out = append(out, "topic.<facet>", "topic.id")
	}
	if vis.Results && scope != ScopeRules {
		failed := map[string]string{ScopeSessions: "session.failed_evaluations", ScopeUsers: "user.failed_evaluations"}[scope]
		if failed == "" {
			failed = "trace.failed_evaluations"
		}
		out = append(out, "evaluation.<name>.assessment", "evaluation.any.assessment", "feedback.<name>.value", failed)
	}
	return out
}

// parseNumber reads a number, a duration (to microseconds) or a cost.
func parseNumber(kind, value string) (float64, error) {
	mult := 1.0
	if kind == FieldDuration {
		mult = 1000 // a bare number is milliseconds
		for _, unit := range []struct {
			suffix string
			micros float64
		}{{"µs", 1}, {"us", 1}, {"ms", 1000}, {"s", 1e6}, {"m", 6e7}, {"h", 3.6e9}} {
			if strings.HasSuffix(value, unit.suffix) {
				value, mult = strings.TrimSuffix(value, unit.suffix), unit.micros
				break
			}
		}
	}
	if kind == FieldMoney {
		value = strings.TrimPrefix(value, "$")
	}
	n, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 1e15 {
		switch kind {
		case FieldDuration:
			return 0, fmt.Errorf("write a duration such as 250ms, 2s or 1m")
		case FieldMoney:
			return 0, fmt.Errorf("write an amount in US dollars such as 0.05")
		}
		return 0, fmt.Errorf("write a number")
	}
	return n * mult, nil
}

// MaxTopicFacetBytes bounds a facet key in a topic term.
const MaxTopicFacetBytes = 64

// parseTopic recognises the topic terms: topic.<facet>:"<name>" (a topic
// by name; a trailing * after the quotes matches the start of a name),
// topic.<facet>:outlier, topic.<facet>:none, topic.<facet>:* and
// topic.id:<id>. A name that is one of the two keywords is written in
// quotes.
func parseTopic(name, op, value string) (TopicTerm, bool, error) {
	var t TopicTerm
	if !strings.HasPrefix(name, "topic.") {
		return t, false, nil
	}
	facet := name[len("topic."):]
	if facet == "" || len(facet) > MaxTopicFacetBytes || strings.ContainsAny(facet, " \t\"()[]*") {
		return t, true, errorf("%s: name the facet, as in topic.intent:\"Export Data\"", name)
	}
	if op != TermEq {
		return t, true, errorf("%s takes a name, outlier, none or *, as in topic.intent:\"Export Data\"", name)
	}
	if strings.HasPrefix(value, "(") || strings.HasPrefix(value, "[") {
		return t, true, errorf("%s: write one topic per term, joined by OR", name)
	}
	quoted := false
	if strings.HasSuffix(value, "*") && len(value) > 1 && strings.HasSuffix(value[:len(value)-1], `"`) {
		t.Prefix, value = true, value[:len(value)-1]
	}
	if len(value) >= 2 && strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"`) {
		quoted, value = true, value[1:len(value)-1]
	}
	if value == "" || len(value) > MaxValueBytes || strings.Contains(value, `"`) {
		return t, true, errorf("%s: a topic name takes 1 to %d bytes", name, MaxValueBytes)
	}
	if facet == "id" {
		if t.Prefix || value == "*" {
			return t, true, errorf("topic.id takes one topic ID")
		}
		t.Mode, t.Value = TopicID, value
		return t, true, nil
	}
	t.Facet = facet
	switch {
	case !quoted && value == "*":
		t.Mode = TopicAny
	case !quoted && (value == TopicOutlier || value == TopicNone):
		t.Mode = value
	default:
		t.Mode, t.Value = TopicName, value
	}
	return t, true, nil
}

// parseEval recognises the evaluation and feedback terms:
// evaluation.<name>.assessment:pass|fail|none, evaluation.any.assessment,
// evaluation.<name>:* and feedback.<name>:* (a result exists),
// evaluation.<name>.value and feedback.<name>.value compared with a number
// or equal to a label, and trace.failed_evaluations compared with a count.
func parseEval(name, op, value string) (EvalTerm, bool, error) {
	t := EvalTerm{Op: op}
	// session.failed_evaluations and user.failed_evaluations
	// are the same count, of the session's or the end user's results.
	if name == "trace.failed_evaluations" || name == "session.failed_evaluations" || name == "user.failed_evaluations" {
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || n < 0 || n != math.Trunc(n) || n > 1e6 {
			return t, true, errorf("%s takes a whole number, as in %s>=1", name, name)
		}
		t.Kind, t.Number = "failed_count", n
		if name != "trace.failed_evaluations" {
			t.Counted = name
		}
		return t, true, nil
	}
	rest, feedback := "", false
	switch {
	case strings.HasPrefix(name, "evaluation."):
		rest = name[len("evaluation."):]
	case strings.HasPrefix(name, "feedback."):
		rest, feedback = name[len("feedback."):], true
	default:
		return t, false, nil
	}
	t.Feedback = feedback
	suffix := ""
	for _, s := range []string{".assessment", ".value", ".source", ".version", ".submitter"} {
		if strings.HasSuffix(rest, s) {
			rest, suffix = strings.TrimSuffix(rest, s), s
			break
		}
	}
	if rest == "" || len(rest) > 200 {
		return t, true, errorf("%s: name the evaluator or label, as in evaluation.helpfulness.assessment:fail", name)
	}
	t.Name = rest
	if rest == "any" {
		t.Name = ""
	}
	quoted := len(value) >= 2 && strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"`)
	switch suffix {
	case ".assessment":
		value = strings.ToLower(value)
		if op != TermEq || value != "pass" && value != "fail" && value != "none" {
			return t, true, errorf("%s takes pass, fail or none", name)
		}
		t.Kind, t.Assessment = "assessment", value
	case ".value":
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			// A categorical result: equal to its label.
			label := value
			if quoted {
				label = value[1 : len(value)-1]
			}
			if op != TermEq || label == "" || label == "*" || len(label) > MaxValueBytes || strings.ContainsAny(label, `"()[]`) {
				return t, true, errorf("%s takes a number, as in %s>=0.5, or a label, as in %s:good", name, name, name)
			}
			t.Kind, t.Label = "label", label
			return t, true, nil
		}
		t.Kind, t.Number = "value", n
	case ".source", ".submitter":
		// Who made the result: its source (llm, code, human, feedback,
		// api) or, for feedback, who submitted it.
		text := value
		if quoted {
			text = value[1 : len(value)-1]
		}
		if op != TermEq || text == "" || text == "*" || len(text) > MaxValueBytes || strings.ContainsAny(text, `"()[]`) {
			return t, true, errorf("%s takes one value, as in %s:human", name, name)
		}
		t.Kind, t.Label = suffix[1:], text
	case ".version":
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || op != TermEq || n < 1 || n != math.Trunc(n) || n > 1e9 {
			return t, true, errorf("%s takes an evaluator version, as in %s:2", name, name)
		}
		t.Kind, t.Number = "version", n
	default:
		if op != TermEq || value != "*" {
			return t, true, errorf("%s: write %s:* (a result exists), %s.assessment:fail or %s.value>=0.5", name, name, name, name)
		}
		t.Kind = "exists"
	}
	return t, true, nil
}
