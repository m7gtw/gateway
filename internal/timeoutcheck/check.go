// Package timeoutcheck refuses fixed timeouts and deadlines in the gateway,
// the store and the Enterprise modules. AGENTS.md: "Every database step has
// a named, configurable bound (admission, console/admin, background,
// startup) with a default, never a literal duration." A bound written in
// the source can be neither raised for a far database nor reviewed in one
// place, so each one goes through a named helper (Helpers) or carries a
// reviewed annotation saying why it is fixed (Classes).
//
// The scanned packages are type-checked from source with go/types, their
// imports read from the compiler's export data (go list -export): every
// name resolves to the object it denotes and a constant carries its value,
// so an import alias, a constant of another package or a shadowed name
// cannot hide a bound. It refuses:
//
//   - context.WithTimeout (and WithTimeoutCause) with a constant duration;
//   - context.WithDeadline (and WithDeadlineCause) at time.Now().Add of a
//     constant;
//   - time.After of a constant racing another channel in a select (a bound;
//     a pause that only waits for cancellation is not), and the same for
//     t := time.NewTimer(c) with <-t.C racing another channel;
//   - time.AfterFunc of a constant whose callback cancels (a
//     context.CancelFunc, or a function literal calling one);
//   - SetDeadline, SetReadDeadline or SetWriteDeadline at time.Now().Add of
//     a constant (a net.Conn, an http.ResponseController);
//   - a field whose name ends in timeout or deadline (any case) set to a
//     constant duration or a fixed deadline (an http.Client, http.Transport
//     or net.Dialer timeout, a store query's Timeout, timeout: in a struct
//     of the package);
//   - an SQL statement_timeout, lock_timeout or
//     idle_in_transaction_session_timeout set to a literal value (SET,
//     set_config, a session parameter);
//   - a constant duration passed to a function that turns that parameter
//     into a bound unchanged (a wrapper), unless the function is a helper.
//
// A variable is followed through every value that can reach its use (its
// initializer and each assignment, less those a later assignment on every
// path replaces): it is fixed when any of them is, so
// d := 3 * time.Second; if big { d = 5 * time.Second } is two fixed bounds,
// and a constant fallback (if d <= 0 { d = 5 * time.Second }) is one.
//
// Findings recorded in the baseline (Baseline) are today's debt: the check
// fails on a finding the baseline does not hold and on a baseline entry no
// longer found, so the debt only shrinks.
package timeoutcheck

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/printer"
	"go/token"
	"go/types"
	"sort"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Roots are the trees the check covers: the request path and the admin API,
// the store, and the Enterprise modules. A root that does not exist (a tree
// without ee/) is skipped.
var Roots = []string{"internal/gateway", "internal/store", "ee"}

// Helpers are the named helpers a bound goes through, by the object they
// are: types.Func.FullName with the module path left out, so a function or
// method of another type or package that only shares a helper's name is
// checked like any other. A constant passed to one is a budget the helper
// raises to its configured bound, never a fixed timeout; findings inside a
// helper's own body are its implementation. An Enterprise module calls the
// eehooks host interfaces' methods, which the gateway's serverHost
// implements. Add a helper here when it is born, with what it bounds.
var Helpers = map[string]string{
	"(*internal/gateway.Server).admissionContext":          "one database step of an inference request's admission, storage.database.admission_timeout",
	"(*internal/gateway.Server).admissionBound":            "storage.database.admission_timeout itself",
	"(*internal/gateway.Server).adminStoreContext":         "one console or admin API database step: its own budget or the configured admin bound, the larger",
	"(*internal/gateway.Server).backgroundStoreContext":    "one database step of a background worker: its own budget or storage.database.background_timeout, the larger",
	"(*internal/gateway.Server).StartupStoreContext":       "one database step of the startup, storage.database.startup_timeout",
	"(*internal/gateway.Server).admissionStepContext":      "one step before the provider call: its own budget or admission_timeout, the larger",
	"(*internal/gateway.Server).watchStep":                 "wraps a step's cancel to log a slow step; the bound comes from the helper that made the context",
	"(internal/gateway.serverHost).AdminStoreContext":      "adminStoreContext for the Enterprise modules",
	"(internal/gateway.serverHost).BackgroundStoreContext": "backgroundStoreContext for the Enterprise modules",
	"(internal/gateway.serverHost).AdmissionStepContext":   "admissionStepContext for the Enterprise modules",
	"(internal/eehooks.Host).AdminStoreContext":            "the Enterprise modules' adminStoreContext",
	"(internal/eehooks.Host).BackgroundStoreContext":       "the Enterprise modules' backgroundStoreContext",
	"(internal/eehooks.Host).AdmissionStepContext":         "the Enterprise modules' admissionStepContext",
	"(internal/eehooks.EvalsHost).AdminStoreContext":       "the evaluation modules' adminStoreContext",
	"(internal/eehooks.EvalsHost).BackgroundStoreContext":  "the evaluation modules' backgroundStoreContext",
	"(internal/eehooks.EvalsHost).AdmissionStepContext":    "the evaluation modules' admissionStepContext",
}

// helperKey is fn's key in Helpers.
func (l *loader) helperKey(fn *types.Func) string {
	return strings.ReplaceAll(fn.FullName(), l.module+"/", "")
}

func (l *loader) isHelper(fn *types.Func) bool {
	_, ok := Helpers[l.helperKey(fn)]
	return ok
}

// AnnotationPrefix starts a reviewed exception, on the line before the
// bound or at the end of its line:
//
//	// timeout-policy:outbound the provider's own deadline applies first
//
// The class is one of Classes and at least two words of reason follow it.
const AnnotationPrefix = "timeout-policy:"

// Classes are the reasons a bound may stay fixed.
var Classes = map[string]string{
	"outbound": "the bound covers a call to a service other than the gateway's database (a provider, an MCP server, a webhook, an identity provider, the analytics store)",
	"local":    "an in-process wait with no I/O (a channel, a lock, a goroutine hand-off)",
	"fixed":    "a deliberate fixed bound on a database step, such as a latency cap on the relay path; the reason says why no configured bound applies",
}

// Rules of a finding, as the baseline records them.
const (
	RuleWithTimeout  = "with-timeout"
	RuleWithDeadline = "with-deadline"
	RuleTimeAfter    = "time-after"
	RuleAfterFunc    = "after-func"
	RuleConnDeadline = "conn-deadline"
	RuleField        = "timeout-field"
	RuleSQL          = "sql-timeout"
	RuleWrapper      = "wrapper-call"
	RuleBoundReturn  = "bound-return"
	RuleAnnotation   = "annotation"
)

var ruleHelp = map[string]string{
	RuleWithTimeout:  "a constant timeout: use a named helper (adminStoreContext, backgroundStoreContext, StartupStoreContext, admissionContext, admissionStepContext) or annotate the reviewed exception",
	RuleWithDeadline: "a constant deadline: use a named helper or annotate the reviewed exception",
	RuleTimeAfter:    "time.After or time.NewTimer with a constant bounds a wait: derive it from configuration or annotate the reviewed exception",
	RuleAfterFunc:    "time.AfterFunc with a constant cancels work after a fixed time: derive it from configuration or annotate the reviewed exception",
	RuleConnDeadline: "a connection deadline at a constant from now: derive it from configuration or annotate the reviewed exception",
	RuleField:        "a constant timeout or deadline field: derive it from configuration or annotate the reviewed exception",
	RuleSQL:          "a literal SQL timeout: derive it from the configured bound or annotate the reviewed exception",
	RuleWrapper:      "a constant passed to a function that turns it into a bound: use a named helper or annotate the reviewed exception",
	RuleBoundReturn:  "a fixed duration returned by a function whose result is used as a bound: derive it from configuration or annotate the reviewed exception",
	RuleAnnotation:   "a timeout-policy annotation must name a known class and a reason of at least two words, next to a bound it covers",
}

// Finding is one fixed bound. Its key (Key) leaves the line out, so the
// baseline survives unrelated edits of the file.
type Finding struct {
	File, Function, Rule, Expr string
	Line                       int
	// Note explains an adjacent annotation that does not count.
	Note string
}

// Key identifies a finding across edits: file, function, rule and the
// normalized expression.
func (f Finding) Key() string {
	return f.File + "\t" + f.Function + "\t" + f.Rule + "\t" + f.Expr
}

func (f Finding) String() string {
	s := fmt.Sprintf("%s:%d: %s: %s: %s (%s)", f.File, f.Line, f.Function, f.Expr, f.Rule, ruleHelp[f.Rule])
	if f.Note != "" {
		s += "; " + f.Note
	}
	return s
}

// Tree checks every production Go file under the roots of the source tree.
func Tree(root string) ([]Finding, error) {
	l, err := load(root, Roots)
	if err != nil {
		return nil, err
	}
	var findings []Finding
	for _, p := range l.pkgs {
		for _, f := range p.files {
			findings = append(findings, l.checkFile(f)...)
		}
	}
	sort.Slice(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Expr < b.Expr
	})
	return findings, nil
}

type site struct {
	node       ast.Node // what the finding prints
	line, end  int      // the bound's first and last line
	stmtLine   int      // the enclosing statement's first line
	rule, expr string
}

func (l *loader) checkFile(f *file) []Finding {
	var sites []site
	add := func(n ast.Node, stmt ast.Node, rule string) {
		s := site{node: n, rule: rule, line: l.fset.Position(n.Pos()).Line, end: l.fset.Position(n.End()).Line, expr: l.print(n)}
		s.stmtLine = s.line
		if stmt != nil {
			s.stmtLine = l.fset.Position(stmt.Pos()).Line
		}
		sites = append(sites, s)
	}
	var findings []Finding
	used := map[int]bool{}
	for _, d := range f.ast.Decls {
		name := ""
		var body ast.Node = d
		switch v := d.(type) {
		case *ast.FuncDecl:
			if v.Body == nil {
				continue
			}
			if fn, ok := f.pkg.info.Defs[v.Name].(*types.Func); ok && l.isHelper(fn) {
				continue
			}
			name, body = funcName(v), v.Body
			sites = sites[:0]
			l.boundReturns(f, v, add)
		case *ast.GenDecl:
			if v.Tok != token.VAR {
				continue
			}
			name = "var"
		default:
			continue
		}
		if _, ok := d.(*ast.FuncDecl); !ok {
			sites = sites[:0]
		}
		l.walk(f, body, add)
		for _, s := range sites {
			finding := Finding{File: f.name, Function: name, Rule: s.rule, Expr: s.expr, Line: s.line}
			lines := []int{s.line - 1, s.end}
			if s.stmtLine != s.line {
				lines = append(lines, s.stmtLine-1)
			}
			covered := false
			for _, line := range lines {
				text, ok := f.annotations[line]
				if !ok {
					continue
				}
				used[line] = true
				if problem := annotationProblem(text); problem != "" {
					finding.Note = "the annotation does not count: " + problem
					continue
				}
				covered = true
			}
			if !covered {
				findings = append(findings, finding)
			}
		}
	}
	for line, text := range f.annotations {
		if used[line] {
			continue
		}
		findings = append(findings, Finding{File: f.name, Function: enclosing(l.fset, f.ast, line), Rule: RuleAnnotation, Expr: text, Line: line, Note: "it is next to no fixed bound; remove it"})
	}
	return findings
}

func enclosing(fset *token.FileSet, f *ast.File, line int) string {
	for _, d := range f.Decls {
		if fset.Position(d.Pos()).Line <= line && line <= fset.Position(d.End()).Line {
			if fn, ok := d.(*ast.FuncDecl); ok {
				return funcName(fn)
			}
			return "var"
		}
	}
	return "file"
}

func annotationProblem(text string) string {
	parts := strings.Fields(strings.TrimPrefix(text, AnnotationPrefix))
	if len(parts) == 0 {
		return "it names no class"
	}
	if _, ok := Classes[parts[0]]; !ok {
		return fmt.Sprintf("%q is not a class (%s)", parts[0], strings.Join(classNames(), ", "))
	}
	if len(parts) < 3 {
		return "a class alone is not a reason"
	}
	return ""
}

func classNames() []string {
	names := make([]string, 0, len(Classes))
	for name := range Classes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// sqlTimeout matches a literal session timeout in SQL (SET ... = or TO,
// set_config('...', '...')); 0 (no limit) and DEFAULT are not fixed bounds.
var sqlTimeout = lazyregexp.New(`(?i)\b(statement_timeout|lock_timeout|idle_in_transaction_session_timeout)(\s*(=|\bto\b)\s*'?|'\s*,\s*')\s*[1-9]`)

var timeoutParams = map[string]bool{"statement_timeout": true, "lock_timeout": true, "idle_in_transaction_session_timeout": true}

var nonZeroSetting = lazyregexp.New(`^\s*[1-9][0-9]*\s*(us|ms|s|min|h|d)?\s*$`)

// walk reports every fixed bound under n. stmt is the statement holding the
// current node, for annotations above a multi-line statement.
func (l *loader) walk(f *file, n ast.Node, add func(n, stmt ast.Node, rule string)) {
	var stmts []ast.Node
	var selects []*ast.SelectStmt
	timers := map[*ast.CallExpr]bool{}
	var visit func(ast.Node) bool
	visit = func(n ast.Node) bool {
		if n == nil {
			return false
		}
		if _, ok := n.(ast.Stmt); ok {
			stmts = append(stmts, n)
			defer func() { stmts = stmts[:len(stmts)-1] }()
		}
		if sel, ok := n.(*ast.SelectStmt); ok {
			selects = append(selects, sel)
			defer func() { selects = selects[:len(selects)-1] }()
		}
		var stmt ast.Node
		if len(stmts) > 0 {
			stmt = stmts[len(stmts)-1]
		}
		switch v := n.(type) {
		case *ast.SelectStmt:
			l.checkTimers(f, v, timers, add)
		case *ast.CallExpr:
			l.checkCall(f, v, stmt, selects, add)
		case *ast.KeyValueExpr:
			if key, ok := v.Key.(*ast.Ident); ok && boundField(key.Name) && isField(f.pkg.info.Uses[key]) && l.fixedBoundValue(f, v.Value) {
				add(v, stmt, RuleField)
			}
		case *ast.AssignStmt:
			if len(v.Lhs) == len(v.Rhs) && v.Tok == token.ASSIGN {
				for i, lhs := range v.Lhs {
					switch target := lhs.(type) {
					case *ast.SelectorExpr:
						if sel := f.pkg.info.Selections[target]; boundField(target.Sel.Name) && sel != nil && sel.Kind() == types.FieldVal && l.fixedBoundValue(f, v.Rhs[i]) {
							add(v, v, RuleField)
						}
					case *ast.IndexExpr:
						if l.sessionTimeout(l.eval(f, target.Index), l.eval(f, v.Rhs[i])) {
							add(v, v, RuleSQL)
						}
					}
				}
			}
		}
		ast.Inspect(n, func(child ast.Node) bool {
			if child == n {
				return true
			}
			visit(child)
			return false
		})
		return false
	}
	visit(n)
}

// boundReturns reports each fixed duration a bound source returns (its
// own returns, not those of a function literal inside it).
func (l *loader) boundReturns(f *file, fn *ast.FuncDecl, add func(n, stmt ast.Node, rule string)) {
	obj, ok := f.pkg.info.Defs[fn.Name].(*types.Func)
	if !ok || !l.boundSources[obj.FullName()] {
		return
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			for _, result := range v.Results {
				if x := l.eval(f, result); x.constant && x.duration {
					add(v, v, RuleBoundReturn)
					break
				}
			}
		}
		return true
	})
}

// boundField: a field whose name ends in timeout or deadline, in any case
// (Timeout, ReadHeaderTimeout, timeout, dialDeadline).
func boundField(name string) bool {
	name = strings.ToLower(name)
	return strings.HasSuffix(name, "timeout") || strings.HasSuffix(name, "deadline")
}

// fixedBoundValue: a constant duration, or a deadline at a constant from
// now.
func (l *loader) fixedBoundValue(f *file, e ast.Expr) bool {
	if x := l.eval(f, e); x.constant && x.duration {
		return true
	}
	return isNamed(f.pkg.info.TypeOf(e), "time", "Time") && l.fixedDeadline(f, e)
}

// sessionTimeout: a session parameter named like a database timeout set to
// a nonzero literal.
func (l *loader) sessionTimeout(key, value value) bool {
	for _, k := range key.texts {
		if !timeoutParams[strings.ToLower(k)] {
			continue
		}
		for _, v := range value.texts {
			if nonZeroSetting.MatchString(v) {
				return true
			}
		}
	}
	return false
}

func isField(obj types.Object) bool {
	v, ok := obj.(*types.Var)
	return ok && v.IsField()
}

func (l *loader) checkCall(f *file, call *ast.CallExpr, stmt ast.Node, selects []*ast.SelectStmt, add func(n, stmt ast.Node, rule string)) {
	info := f.pkg.info
	switch {
	case isFunc(info, call, "context", "WithTimeout", "WithTimeoutCause"):
		if len(call.Args) >= 2 && l.eval(f, call.Args[1]).constant {
			add(call, stmt, RuleWithTimeout)
		}
		return
	case isFunc(info, call, "context", "WithDeadline", "WithDeadlineCause"):
		if len(call.Args) >= 2 && l.fixedDeadline(f, call.Args[1]) {
			add(call, stmt, RuleWithDeadline)
		}
		return
	case isFunc(info, call, "time", "After"):
		if len(call.Args) == 1 && l.eval(f, call.Args[0]).constant && racesAnotherChannel(call, selects) {
			add(call, stmt, RuleTimeAfter)
		}
		return
	case isFunc(info, call, "time", "AfterFunc"):
		if len(call.Args) == 2 && cancels(info, call.Args[1]) && l.eval(f, call.Args[0]).constant {
			add(call, stmt, RuleAfterFunc)
		}
		return
	case isConnDeadline(info, call):
		if l.fixedDeadline(f, call.Args[0]) {
			add(call, stmt, RuleConnDeadline)
		}
		return
	}
	for _, arg := range call.Args {
		for _, text := range l.eval(f, arg).texts {
			if sqlTimeout.MatchString(text) {
				add(arg, stmt, RuleSQL)
				break
			}
		}
	}
	if fn, index, ok := l.wrapperAt(f, call); ok && index < len(call.Args) && !l.isHelper(fn) && l.eval(f, call.Args[index]).constant {
		add(call, stmt, RuleWrapper)
	}
}

// checkTimers reports t := time.NewTimer(d) with d fixed when <-t.C races
// another channel in sel: the timer is a bound, as time.After would be.
// Each timer is reported once, however many selects wait on it.
func (l *loader) checkTimers(f *file, sel *ast.SelectStmt, seen map[*ast.CallExpr]bool, add func(n, stmt ast.Node, rule string)) {
	for _, clause := range sel.Body.List {
		cc, ok := clause.(*ast.CommClause)
		if !ok || cc.Comm == nil {
			continue
		}
		var recv ast.Expr
		switch c := cc.Comm.(type) {
		case *ast.ExprStmt:
			recv = c.X
		case *ast.AssignStmt:
			if len(c.Rhs) == 1 {
				recv = c.Rhs[0]
			}
		}
		u, ok := recv.(*ast.UnaryExpr)
		if !ok || u.Op != token.ARROW {
			continue
		}
		field, ok := ast.Unparen(u.X).(*ast.SelectorExpr)
		if !ok || field.Sel.Name != "C" {
			continue
		}
		if !racesAnotherChannel(u, []*ast.SelectStmt{sel}) {
			continue
		}
		for _, d := range l.identDefs(f, field.X) {
			timer, ok := ast.Unparen(d.e).(*ast.CallExpr)
			if !ok || d.f != f || seen[timer] || !isFunc(d.f.pkg.info, timer, "time", "NewTimer") || len(timer.Args) != 1 || !l.eval(d.f, timer.Args[0]).constant {
				continue
			}
			seen[timer] = true
			add(timer, timer, RuleTimeAfter)
		}
	}
}

// racesAnotherChannel: time.After is a bound when the select it is a case
// of also waits for a result. A select that waits only for time.After and
// cancellation (ctx.Done()) is a pause, which the sleep budget governs.
func racesAnotherChannel(call ast.Expr, selects []*ast.SelectStmt) bool {
	if len(selects) == 0 {
		return false
	}
	sel := selects[len(selects)-1]
	for _, clause := range sel.Body.List {
		cc, ok := clause.(*ast.CommClause)
		if !ok || cc.Comm == nil {
			continue
		}
		var recv ast.Expr
		switch c := cc.Comm.(type) {
		case *ast.ExprStmt:
			recv = c.X
		case *ast.AssignStmt:
			if len(c.Rhs) == 1 {
				recv = c.Rhs[0]
			}
		case *ast.SendStmt:
			return true
		}
		u, ok := recv.(*ast.UnaryExpr)
		if !ok || u.Op != token.ARROW {
			continue
		}
		if u.X == call || u == call {
			continue
		}
		if done, ok := u.X.(*ast.CallExpr); ok {
			if s, ok := done.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Done" && len(done.Args) == 0 {
				continue
			}
		}
		return true
	}
	return false
}

func (l *loader) print(n ast.Node) string {
	var b bytes.Buffer
	if err := printer.Fprint(&b, l.fset, n); err != nil {
		return fmt.Sprintf("%T", n)
	}
	s := strings.Join(strings.Fields(b.String()), " ")
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}
