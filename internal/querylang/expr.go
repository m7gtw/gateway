package querylang

import (
	"sort"
	"strconv"
	"strings"
)

// Term is one typed comparison of a field.
type Term struct {
	Field string
	// Key is the name a keyed field carries (the tag of tag.<name>, the
	// guardrail of guardrail.<id>.outcome).
	Key    string
	Op     string
	Value  string
	Number float64
	// Prefix: Value matches as a prefix (a trailing * in the query).
	Prefix bool
	Negate bool
}

// Name is the field as a query writes it.
func (t Term) Name() string {
	switch {
	case t.Field == "tag" && t.Key != "":
		return "tag." + t.Key
	case t.Field == "guardrail.outcome" && t.Key != "":
		return "guardrail." + t.Key + ".outcome"
	}
	return t.Field
}

// EvalTerm is a term over evaluation results or feedback. Results live
// where their team's telemetry does, so the gateway resolves the term to a
// set of traces before a storage engine sees the expression.
type EvalTerm struct {
	// Kind is assessment, exists, value, label, source, version, submitter
	// or failed_count.
	Kind       string
	Name       string
	Feedback   bool
	Assessment string
	// Label is a categorical value (Kind label), a source (Kind source)
	// or a submitter (Kind submitter).
	Label  string
	Op     string
	Number float64
	// Counted names the field a failed_count term was written with:
	// trace.failed_evaluations, or session. or user. in those scopes;
	// empty is the first.
	Counted string
}

// TopicTerm is a term over Topics: the topic a unit (a trace, a
// session or an agent run) was assigned in a facet. Topics live in the
// database whatever engine holds the spans, so the gateway resolves the
// term to a set of topics first and each engine writes it as a semi-join
// on the assignments.
type TopicTerm struct {
	// Facet is the facet key (intent, sentiment, ...); empty with Mode id.
	Facet string
	// Mode is name (a topic of that name), id (one topic by its ID),
	// outlier (assigned to no topic), none (not assigned at all) or any
	// (assigned to some topic).
	Mode string
	// Value is the topic's name or ID; Prefix matches a name's start.
	Value  string
	Prefix bool
}

// Topic term modes.
const (
	TopicName    = "name"
	TopicID      = "id"
	TopicOutlier = "outlier"
	TopicNone    = "none"
	TopicAny     = "any"
)

// UnitSet is a resolved topic term: the rows whose unit is assigned as
// Mode says. An engine reads it against the assignments, never against a
// list of units: a topic may hold more units than any list bound.
type UnitSet struct {
	// Mode is any (assigned to one of TopicIDs), outlier, or none.
	Mode string
	// TopicIDs are the topics of Mode any.
	TopicIDs []string
	// MapIDs and Facet bound Mode outlier and none: the maps whose
	// assignments are read, and the facet.
	MapIDs []string
	Facet  string
	// ByTrace and BySession say which units the set may hold: traces, and
	// sessions or agent runs (matched on the row's session).
	ByTrace, BySession bool
}

// Expression kinds.
const (
	KindAnd  = "and"
	KindOr   = "or"
	KindNot  = "not"
	KindTerm = "term"
	// KindEval is an evaluation or feedback term, before it is resolved.
	KindEval = "eval"
	// KindText is a full-text term, before it is resolved.
	KindText = "text"
	// KindRelated matches a row through other spans: a child or parent
	// span, any span of the trace, or any span of the request.
	KindRelated = "related"
	// KindTopic is a topic term, before it is resolved.
	KindTopic = "topic"
	// KindUnits keeps the rows whose unit is in a resolved topic term.
	KindUnits = "units"
	// KindTraces keeps the rows of the given traces (a resolved term).
	KindTraces = "traces"
	// KindRequests keeps the rows of the given requests, by team.
	KindRequests = "requests"
	// KindOrganization keeps the rows of an organization (a resolved
	// organization term): those recorded in it, and those recording none
	// whose team is one of Teams.
	KindOrganization = "organization"
	// KindTrue and KindFalse are constants a resolved term may become.
	KindTrue  = "true"
	KindFalse = "false"
)

// Relations of a related expression.
const (
	// RelChild: in the traces scope, some span of the trace matches; in
	// the spans scope, a direct child span does.
	RelChild = "child"
	// RelParent: the span's parent matches (spans scope).
	RelParent = "parent"
	// RelRequest: some span of the request matches (logs scope).
	RelRequest = "request"
)

// Expr is a parsed query: a tree of AND, OR and NOT over terms.
type Expr struct {
	Kind string
	Args []*Expr
	Term Term
	Eval EvalTerm
	// Topic is the term of KindTopic, Units the set of KindUnits.
	Topic TopicTerm
	Units UnitSet
	// Organization and Teams are the set of KindOrganization: the
	// organization, and the teams that are in it now.
	Organization string
	Teams        []string
	// Text is the phrase of a text term.
	Text string
	// Rel and Sub describe a related expression: Sub is over the spans
	// scope.
	Rel string
	Sub *Expr
	// Implicit marks a related expression the parser made from a span
	// field written without child. (traces scope) or in the logs scope.
	Implicit bool
	// IDs are the traces of KindTraces.
	IDs []string
	// ByTeam are the request IDs of KindRequests, by team.
	ByTeam map[string][]string
}

// And joins expressions, dropping nils; nil when none is left.
func And(args ...*Expr) *Expr { return join(KindAnd, args) }

// Or joins alternatives, dropping nils.
func Or(args ...*Expr) *Expr { return join(KindOr, args) }

func join(kind string, args []*Expr) *Expr {
	kept := make([]*Expr, 0, len(args))
	for _, a := range args {
		switch {
		case a == nil:
		case a.Kind == kind:
			// (a AND b) AND c is one AND of three.
			kept = append(kept, a.Args...)
		default:
			kept = append(kept, a)
		}
	}
	switch len(kept) {
	case 0:
		return nil
	case 1:
		return kept[0]
	}
	return &Expr{Kind: kind, Args: kept}
}

// Not negates an expression; a single term keeps its own flag, so the
// statement of a simple query stays what it was before the language grew.
func Not(e *Expr) *Expr {
	if e == nil {
		return nil
	}
	if e.Kind == KindTerm {
		c := *e
		c.Term.Negate = !c.Term.Negate
		return &c
	}
	if e.Kind == KindNot {
		return e.Args[0]
	}
	return &Expr{Kind: KindNot, Args: []*Expr{e}}
}

// TermExpr wraps a term.
func TermExpr(t Term) *Expr { return &Expr{Kind: KindTerm, Term: t} }

// Walk calls fn for every node, parents first, related sub-expressions
// included.
func (e *Expr) Walk(fn func(*Expr)) {
	if e == nil {
		return
	}
	fn(e)
	for _, a := range e.Args {
		a.Walk(fn)
	}
	e.Sub.Walk(fn)
}

// Map rebuilds the tree, replacing each node by fn's answer (children
// first). It never changes the receiver.
func (e *Expr) Map(fn func(*Expr) (*Expr, error)) (*Expr, error) {
	if e == nil {
		return nil, nil
	}
	c := *e
	if len(e.Args) > 0 {
		c.Args = make([]*Expr, len(e.Args))
		for i, a := range e.Args {
			m, err := a.Map(fn)
			if err != nil {
				return nil, err
			}
			c.Args[i] = m
		}
	}
	if e.Sub != nil {
		m, err := e.Sub.Map(fn)
		if err != nil {
			return nil, err
		}
		c.Sub = m
	}
	return fn(&c)
}

// TopTerms lists the terms every match must satisfy: the positive terms
// joined by AND at the top of the expression. An engine uses them to pick
// a cheaper plan (a row named by its ID); they never widen a result.
func (e *Expr) TopTerms() []Term {
	switch {
	case e == nil:
		return nil
	case e.Kind == KindTerm:
		if e.Term.Negate {
			return nil
		}
		return []Term{e.Term}
	case e.Kind == KindAnd:
		var out []Term
		for _, a := range e.Args {
			if a.Kind == KindTerm && !a.Term.Negate {
				out = append(out, a.Term)
			}
		}
		return out
	}
	return nil
}

// Has reports whether the expression holds a node of the kind.
func (e *Expr) Has(kind string) bool {
	found := false
	e.Walk(func(n *Expr) { found = found || n.Kind == kind })
	return found
}

func quoteValue(v string) string {
	if v == "" || strings.ContainsAny(v, " \t()[]*\"") || strings.EqualFold(v, "or") || strings.EqualFold(v, "and") || strings.EqualFold(v, "to") {
		return `"` + strings.ReplaceAll(v, `"`, "") + `"`
	}
	return v
}

func formatNumber(f Field, n float64) string {
	if f.Type == FieldDuration {
		// Stored in microseconds; a bare number is milliseconds.
		switch {
		case n >= 1e6 && n == float64(int64(n/1e6))*1e6:
			return strconv.FormatFloat(n/1e6, 'f', -1, 64) + "s"
		case n == float64(int64(n/1000))*1000:
			return strconv.FormatFloat(n/1000, 'f', -1, 64) + "ms"
		}
		return strconv.FormatFloat(n, 'f', -1, 64) + "us"
	}
	return strconv.FormatFloat(n, 'f', -1, 64)
}

func (t Term) text(prefix string) string {
	name := prefix + t.Name()
	neg := ""
	if t.Negate {
		neg = "-"
	}
	f := Field{}
	for _, c := range fields {
		if c.Name == t.Field {
			f = c
		}
	}
	switch t.Op {
	case TermExists:
		return neg + name + ":*"
	case TermEq:
		if f.Type == FieldNumber || f.Type == FieldDuration || f.Type == FieldMoney {
			return neg + name + ":" + formatNumber(f, t.Number)
		}
		if t.Prefix {
			return neg + name + ":" + quoteValue(t.Value) + "*"
		}
		return neg + name + ":" + quoteValue(t.Value)
	}
	op := map[string]string{TermGT: ">", TermGTE: ">=", TermLT: "<", TermLTE: "<="}[t.Op]
	return neg + name + op + formatNumber(f, t.Number)
}

func (t EvalTerm) text() string {
	if t.Kind == "failed_count" {
		op := map[string]string{TermEq: ":", TermGT: ">", TermGTE: ">=", TermLT: "<", TermLTE: "<="}[t.Op]
		name := t.Counted
		if name == "" {
			name = "trace.failed_evaluations"
		}
		return name + op + strconv.FormatFloat(t.Number, 'f', -1, 64)
	}
	name := "evaluation."
	if t.Feedback {
		name = "feedback."
	}
	if t.Name == "" {
		name += "any"
	} else {
		name += t.Name
	}
	switch t.Kind {
	case "assessment":
		return name + ".assessment:" + t.Assessment
	case "label":
		return name + ".value:" + quoteValue(t.Label)
	case "source", "submitter":
		return name + "." + t.Kind + ":" + quoteValue(t.Label)
	case "version":
		return name + ".version:" + strconv.FormatFloat(t.Number, 'f', -1, 64)
	case "value":
		op := map[string]string{TermEq: ":", TermGT: ">", TermGTE: ">=", TermLT: "<", TermLTE: "<="}[t.Op]
		return name + ".value" + op + strconv.FormatFloat(t.Number, 'f', -1, 64)
	}
	return name + ":*"
}

func (t TopicTerm) text() string {
	switch t.Mode {
	case TopicID:
		return "topic.id:" + quoteValue(t.Value)
	case TopicOutlier, TopicNone:
		return "topic." + t.Facet + ":" + t.Mode
	case TopicAny:
		return "topic." + t.Facet + ":*"
	}
	// A name is always quoted, so that a topic called "none" or "outlier"
	// is never read back as the keyword.
	out := "topic." + t.Facet + `:"` + strings.ReplaceAll(t.Value, `"`, "") + `"`
	if t.Prefix {
		out += "*"
	}
	return out
}

// String writes the expression back as a query: the canonical form a
// saved view stores and a translated request log filter becomes.
func (e *Expr) String() string { return e.format("", false) }

func (e *Expr) format(prefix string, nested bool) string {
	if e == nil {
		return ""
	}
	switch e.Kind {
	case KindTerm:
		return e.Term.text(prefix)
	case KindEval:
		return e.Eval.text()
	case KindText:
		return `"` + strings.ReplaceAll(e.Text, `"`, "") + `"`
	case KindTopic:
		return e.Topic.text()
	case KindRelated:
		// A span field written without a prefix (in the traces or logs
		// scope) is written back the same way.
		if e.Implicit {
			return e.Sub.format("", nested)
		}
		return e.Sub.format(e.Rel+".", nested)
	case KindNot:
		inner := e.Args[0].format(prefix, true)
		if e.Args[0].Kind == KindAnd && !strings.HasPrefix(inner, "(") {
			inner = "(" + inner + ")"
		}
		return "NOT " + inner
	case KindAnd, KindOr:
		if list := e.valueList(prefix); list != "" {
			return list
		}
		sep := " "
		if e.Kind == KindOr {
			sep = " OR "
		}
		parts := make([]string, len(e.Args))
		for i, a := range e.Args {
			parts[i] = a.format(prefix, true)
			if e.Kind == KindAnd && a.Kind == KindOr && a.valueList(prefix) == "" && !strings.HasPrefix(parts[i], "(") {
				parts[i] = "(" + parts[i] + ")"
			}
		}
		out := strings.Join(parts, sep)
		if nested && e.Kind == KindOr {
			return "(" + out + ")"
		}
		return out
	case KindTrue:
		return "*"
	}
	return ""
}

// FieldsUsed lists the field names the expression reads, sorted.
func (e *Expr) FieldsUsed() []string {
	seen := map[string]bool{}
	e.Walk(func(n *Expr) {
		switch n.Kind {
		case KindTerm:
			seen[n.Term.Name()] = true
		case KindEval:
			if n.Eval.Feedback {
				seen["feedback"] = true
			} else {
				seen["evaluation"] = true
			}
		case KindText:
			seen["text"] = true
		case KindTopic, KindUnits:
			seen["topic"] = true
		}
	})
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// valueList writes an OR of plain values of one field as field:(a OR b),
// the way a list is written; "" when the expression is not one.
func (e *Expr) valueList(prefix string) string {
	if e.Kind != KindOr || len(e.Args) < 2 {
		return ""
	}
	first := e.Args[0]
	values := make([]string, len(e.Args))
	for i, a := range e.Args {
		t := a.Term
		if a.Kind != KindTerm || t.Negate || t.Op != TermEq || t.Name() != first.Term.Name() {
			return ""
		}
		text := t.text("")
		values[i] = text[len(t.Name())+1:]
	}
	return prefix + first.Term.Name() + ":(" + strings.Join(values, " OR ") + ")"
}
