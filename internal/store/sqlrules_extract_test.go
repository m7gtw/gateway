package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The architecture rules (sqlrules_test.go) read the SQL the stores send
// straight from their Go source: every statement passed to a driver call,
// or to a function of the package that passes it on to one, with the
// constants, local variables, parameters and string-building helpers it is
// made of expanded in place. What the source cannot tell (a value computed
// at run time) stays a marker, {?name}; a call to a function of the package
// leaves a marker naming it, {name()}, before the text it returns, so a
// rule can see which helpers built a statement.

// sqlStatement is one statement as the source spells it.
type sqlStatement struct {
	File string // file name inside the package directory
	Func string // enclosing function or method
	Line int
	Call string // the driver method it ends in, or "literal" for a statement list
	Text string // the expanded text
}

// sqlVerbs open a statement.
var sqlVerbs = []string{"select", "with", "insert", "update", "delete", "create", "alter", "drop"}

// sqlDrivers are the methods of the database drivers that send a
// statement (pgx and the analytics store's driver).
var sqlDrivers = []string{"Query", "QueryRow", "Exec", "PrepareBatch"}

type sqlSource struct {
	fset   *token.FileSet
	consts map[string][]ast.Expr      // package-level constants and variables
	funcs  map[string][]*ast.FuncDecl // functions and methods by name
	files  map[string]*ast.File
	locals map[*ast.FuncDecl]*sqlLocals
	calls  map[string][]sqlCallSite // calls by the called name
}

// sqlLocals are what a function assigns to each local name: plain values,
// and results of multi-value calls (where, args := s.filter(q)).
type sqlLocals struct {
	values  map[string][]ast.Expr
	results map[string][]sqlResult
	// closure parameters: name -> the local closure and the position
	// (add := func(clause string, v any) {...}; add("team_id=?", t)).
	closureParams map[string]sqlClosureParam
	calls         map[string][]*ast.CallExpr // calls inside the function by name
	ranges        map[string]ast.Expr        // loop variables: what they range over
	closures      map[string]*ast.FuncLit    // local closures by name
}

type sqlClosureParam struct {
	closure string
	index   int
}

type sqlResult struct {
	call  *ast.CallExpr
	index int
}

type sqlCallSite struct {
	call   *ast.CallExpr
	caller *ast.FuncDecl
}

// sqlFrame is one function being expanded: the arguments its parameters
// are bound to, when it was reached through a call.
type sqlFrame struct {
	fn      *ast.FuncDecl
	args    map[string]ast.Expr
	caller  *sqlFrame
	reached bool      // through a call: its parameters are the call's arguments
	outer   *sqlFrame // a closure's enclosing function: every other name
}

// sqlExpandDepth bounds the expansion of nested names and calls.
const sqlExpandDepth = 10

// readSQLStatements parses the non-test Go files of dir and returns every
// statement they send, sorted by file and line.
func readSQLStatements(t testing.TB, dir string) []sqlStatement {
	t.Helper()
	src := &sqlSource{fset: token.NewFileSet(), consts: map[string][]ast.Expr{}, funcs: map[string][]*ast.FuncDecl{},
		files: map[string]*ast.File{}, locals: map[*ast.FuncDecl]*sqlLocals{}, calls: map[string][]sqlCallSite{}}
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(src.fset, name, b, 0)
		if err != nil {
			t.Fatal(err)
		}
		src.files[filepath.Base(name)] = f
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, n := range vs.Names {
						if i < len(vs.Values) {
							src.consts[n.Name] = append(src.consts[n.Name], vs.Values[i])
						}
					}
				}
			case *ast.FuncDecl:
				src.funcs[d.Name.Name] = append(src.funcs[d.Name.Name], d)
				if d.Body != nil {
					ast.Inspect(d.Body, func(n ast.Node) bool {
						if call, ok := n.(*ast.CallExpr); ok {
							src.calls[calledName(call)] = append(src.calls[calledName(call)], sqlCallSite{call, d})
						}
						return true
					})
				}
			}
		}
	}
	if len(src.files) == 0 {
		t.Fatalf("no Go files in %s", dir)
	}
	senders := src.senders()
	var out []sqlStatement
	for file, f := range src.files {
		for _, decl := range f.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			ast.Inspect(decl, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.CallExpr:
					sender, ok := senders[calledName(v)]
					if !ok || fn == nil || sender.arg >= len(v.Args) {
						return true
					}
					arg := v.Args[sender.arg]
					// A wrapper passing its own parameter on: its callers'
					// statements are read at their calls.
					if id, ok := arg.(*ast.Ident); ok && paramIndex(fn, id.Name) >= 0 {
						if _, wrapper := senders[fn.Name.Name]; wrapper {
							return true
						}
					}
					// The argument is the statement by the sender's
					// signature; one sent in a loop over a list is read once
					// per element.
					name, elements := src.loopElements(arg, fn)
					if len(elements) == 0 {
						elements = []ast.Expr{nil}
					}
					for _, element := range elements {
						fr := &sqlFrame{fn: fn}
						if element != nil {
							fr.args = map[string]ast.Expr{name: element}
							fr.caller = &sqlFrame{fn: fn}
						}
						text := src.render(arg, fr, 0, map[string]bool{})
						out = append(out, sqlStatement{File: file, Func: fn.Name.Name, Line: src.fset.Position(v.Pos()).Line, Call: sender.kind, Text: text})
					}
				case *ast.CompositeLit:
					// Statement lists ([]string{...}), such as the
					// migrations of the first schema.
					for _, elt := range v.Elts {
						lit, ok := elt.(*ast.BasicLit)
						if !ok || lit.Kind != token.STRING {
							continue
						}
						if text, err := strconv.Unquote(lit.Value); err == nil && startsWithSQL(text) {
							name := ""
							if fn != nil {
								name = fn.Name.Name
							}
							out = append(out, sqlStatement{File: file, Func: name, Line: src.fset.Position(lit.Pos()).Line, Call: "literal", Text: text})
						}
					}
				}
				return true
			})
		}
	}
	// A statement list a loop sends is read at the send, as the loop
	// variable; its literal is kept only when nothing sends it there.
	sent := map[string][]string{}
	for _, st := range out {
		if st.Call != "literal" {
			sent[st.File+":"+st.Func] = append(sent[st.File+":"+st.Func], st.Text)
		}
	}
	kept := out[:0]
	for _, st := range out {
		duplicate := false
		for _, text := range sent[st.File+":"+st.Func] {
			duplicate = duplicate || (st.Call == "literal" && strings.Contains(text, st.Text))
		}
		if !duplicate {
			kept = append(kept, st)
		}
	}
	out = kept
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Line < out[j].Line
	})
	return out
}

// sqlSender is a name that sends a statement: the driver method it ends in
// and the position of the statement among the call's arguments.
type sqlSender struct {
	kind string
	arg  int
}

// senders maps every name that sends a statement: the drivers' methods
// (the statement follows the context, or comes first in a batch's Queue),
// and each function of the package that passes one of its string
// parameters on in a sender's statement position (a query helper that adds
// a timeout), found to a fixed point.
func (s *sqlSource) senders() map[string]sqlSender {
	out := map[string]sqlSender{}
	for _, name := range sqlDrivers {
		out[name] = sqlSender{name, 1}
	}
	out["Queue"] = sqlSender{"Queue", 0}
	for changed := true; changed; {
		changed = false
		for name, decls := range s.funcs {
			if _, ok := out[name]; ok {
				continue
			}
			for _, decl := range decls {
				params := stringParams(decl)
				if decl.Body == nil || len(params) == 0 {
					continue
				}
				ast.Inspect(decl.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					sender, ok := out[calledName(call)]
					if !ok || sender.arg >= len(call.Args) {
						return true
					}
					if id, ok := call.Args[sender.arg].(*ast.Ident); ok && params[id.Name] {
						out[name], changed = sqlSender{sender.kind, paramIndex(decl, id.Name)}, true
						return false
					}
					return true
				})
			}
		}
	}
	return out
}

// loopElements finds a loop variable in a statement expression that
// ranges over a list of string literals, or a field of one that ranges over
// a list of struct literals (for _, q := range []struct{sql string}{...}),
// and returns the name it is read by (table, q.sql) and the elements.
func (s *sqlSource) loopElements(e ast.Expr, fn *ast.FuncDecl) (string, []ast.Expr) {
	locals := s.localsOf(fn)
	list := func(name string) *ast.CompositeLit {
		over, ok := locals.ranges[name]
		if !ok {
			return nil
		}
		if ref, ok := over.(*ast.Ident); ok {
			if values := s.consts[ref.Name]; len(values) == 1 {
				over = values[0]
			} else if values := locals.values[ref.Name]; len(values) == 1 {
				over = values[0]
			}
		}
		lit, _ := over.(*ast.CompositeLit)
		return lit
	}
	var name string
	var elements []ast.Expr
	ast.Inspect(e, func(n ast.Node) bool {
		if elements != nil {
			return false
		}
		switch v := n.(type) {
		case *ast.Ident:
			if lit := list(v.Name); lit != nil {
				for _, elt := range lit.Elts {
					if b, ok := elt.(*ast.BasicLit); ok && b.Kind == token.STRING {
						elements = append(elements, elt)
					}
				}
				if len(elements) > 0 {
					name = v.Name
				}
			}
		case *ast.SelectorExpr:
			id, ok := v.X.(*ast.Ident)
			if !ok {
				return true
			}
			lit := list(id.Name)
			if lit == nil {
				return true
			}
			for _, elt := range lit.Elts {
				if field := structField(lit, elt, v.Sel.Name); field != nil {
					elements = append(elements, field)
				}
			}
			if len(elements) > 0 {
				name = id.Name + "." + v.Sel.Name
			}
			return false
		}
		return true
	})
	return name, elements
}

// structField is the value of a named field in one struct literal of a
// list literal, by key or by its position in the element type.
func structField(list *ast.CompositeLit, elt ast.Expr, field string) ast.Expr {
	item, ok := elt.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	for _, f := range item.Elts {
		if kv, ok := f.(*ast.KeyValueExpr); ok {
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name == field {
				return kv.Value
			}
		}
	}
	array, ok := list.Type.(*ast.ArrayType)
	if !ok {
		return nil
	}
	st, ok := array.Elt.(*ast.StructType)
	if !ok {
		return nil
	}
	i := 0
	for _, f := range st.Fields.List {
		for _, n := range f.Names {
			if n.Name == field && i < len(item.Elts) {
				if _, keyed := item.Elts[i].(*ast.KeyValueExpr); !keyed {
					return item.Elts[i]
				}
			}
			i++
		}
	}
	return nil
}

func stringParams(decl *ast.FuncDecl) map[string]bool {
	params := map[string]bool{}
	for _, field := range decl.Type.Params.List {
		if id, ok := field.Type.(*ast.Ident); ok && id.Name == "string" {
			for _, n := range field.Names {
				params[n.Name] = true
			}
		}
	}
	return params
}

func paramIndex(decl *ast.FuncDecl, name string) int {
	i := 0
	for _, field := range decl.Type.Params.List {
		if len(field.Names) == 0 {
			i++
			continue
		}
		for _, n := range field.Names {
			if n.Name == name {
				return i
			}
			i++
		}
	}
	return -1
}

func calledName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

func startsWithSQL(text string) bool {
	text = strings.ToLower(strings.TrimLeft(text, " \t\n(;"))
	for _, verb := range sqlVerbs {
		if strings.HasPrefix(text, verb+" ") || strings.HasPrefix(text, verb+"\n") || strings.HasPrefix(text, verb+"\t") {
			return true
		}
	}
	return false
}

// render expands an expression into the SQL text it builds. Several
// assignments to one local variable (a WHERE clause grown by +=) are
// joined in source order, so every condition any branch adds is in the
// text. A parameter is the argument of the call that reached the function,
// or, for the function a statement is sent from, the arguments of every
// call to it in the package.
func (s *sqlSource) render(e ast.Expr, fr *sqlFrame, depth int, seen map[string]bool) string {
	if depth > sqlExpandDepth {
		return "{?deep}"
	}
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			if text, err := strconv.Unquote(v.Value); err == nil {
				return text
			}
		}
		return v.Value
	case *ast.BinaryExpr:
		if v.Op == token.ADD {
			return s.render(v.X, fr, depth, seen) + s.render(v.Y, fr, depth, seen)
		}
		return "{?op}"
	case *ast.ParenExpr:
		return s.render(v.X, fr, depth, seen)
	case *ast.Ident:
		return s.renderName(v.Name, fr, depth, seen)
	case *ast.SelectorExpr:
		if id, ok := v.X.(*ast.Ident); ok && fr.fn != nil {
			// A field of a loop variable bound to one element (q.sql).
			if arg, ok := fr.args[id.Name+"."+v.Sel.Name]; ok {
				return s.render(arg, fr.caller, depth+1, seen)
			}
		}
		if values := s.consts[v.Sel.Name]; len(values) > 0 && !seen["const "+v.Sel.Name] {
			seen["const "+v.Sel.Name] = true
			defer delete(seen, "const "+v.Sel.Name)
			return s.render(values[0], &sqlFrame{}, depth+1, seen)
		}
		return "{?" + v.Sel.Name + "}"
	case *ast.CallExpr:
		return s.renderCall(v, fr, depth, seen)
	case *ast.CompositeLit:
		// []string{a, b}: the parts a strings.Join puts together.
		parts := make([]string, 0, len(v.Elts))
		for _, elt := range v.Elts {
			parts = append(parts, s.render(elt, fr, depth+1, seen))
		}
		return strings.Join(parts, " ")
	case *ast.KeyValueExpr:
		return s.render(v.Value, fr, depth, seen)
	case *ast.UnaryExpr:
		return s.render(v.X, fr, depth, seen)
	}
	return "{?}"
}

func (s *sqlSource) renderName(name string, fr *sqlFrame, depth int, seen map[string]bool) string {
	if fr.fn != nil {
		key := fr.fn.Name.Name + "." + name
		if seen[key] {
			return ""
		}
		if arg, ok := fr.args[name]; ok {
			seen[key] = true
			defer delete(seen, key)
			return s.render(arg, fr.caller, depth+1, seen)
		}
		if fr.outer != nil {
			return s.renderName(name, fr.outer, depth, seen)
		}
		locals := s.localsOf(fr.fn)
		if values, results := locals.values[name], locals.results[name]; len(values)+len(results) > 0 {
			seen[key] = true
			defer delete(seen, key)
			var parts []string
			for _, value := range values {
				parts = append(parts, s.render(value, fr, depth+1, seen))
			}
			for _, r := range results {
				parts = append(parts, s.renderResult(r, fr, depth+1, seen))
			}
			return strings.Join(parts, " ")
		}
		if p, ok := locals.closureParams[name]; ok {
			seen[key] = true
			defer delete(seen, key)
			var parts []string
			for _, call := range locals.calls[p.closure] {
				if p.index < len(call.Args) {
					parts = append(parts, s.render(call.Args[p.index], fr, depth+1, seen))
				}
			}
			if len(parts) == 0 {
				return "{?" + name + "}"
			}
			return strings.Join(parts, " ")
		}
		if i := paramIndex(fr.fn, name); i >= 0 && !fr.reached {
			seen[key] = true
			defer delete(seen, key)
			var parts []string
			for _, site := range s.calls[fr.fn.Name.Name] {
				if site.caller == fr.fn || i >= len(site.call.Args) {
					continue
				}
				parts = append(parts, s.render(site.call.Args[i], &sqlFrame{fn: site.caller}, depth+1, seen))
			}
			if len(parts) == 0 {
				return "{?" + name + "}"
			}
			return strings.Join(parts, " ")
		}
	}
	if values := s.consts[name]; len(values) > 0 && !seen["const "+name] {
		seen["const "+name] = true
		defer delete(seen, "const "+name)
		var parts []string
		for _, value := range values {
			parts = append(parts, s.render(value, &sqlFrame{}, depth+1, seen))
		}
		return strings.Join(parts, " ")
	}
	return "{?" + name + "}"
}

func (s *sqlSource) renderCall(call *ast.CallExpr, fr *sqlFrame, depth int, seen map[string]bool) string {
	name := calledName(call)
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && name == "String" && fr.fn != nil {
		// A strings.Builder: b.String() is what b.WriteString added.
		if id, ok := sel.X.(*ast.Ident); ok && len(s.localsOf(fr.fn).values[id.Name]) > 0 {
			return s.render(id, fr, depth+1, seen)
		}
	}
	text := "{" + name + "()}"
	if id, ok := call.Fun.(*ast.Ident); ok && fr.fn != nil {
		// A local closure (scope := func(...) string {...}): what it
		// returns, with its parameters bound to the call's arguments.
		if lit := s.localsOf(fr.fn).closures[id.Name]; lit != nil && !seen["closure "+name] {
			seen["closure "+name] = true
			defer delete(seen, "closure "+name)
			inner := &sqlFrame{fn: fr.fn, args: map[string]ast.Expr{}, caller: fr, reached: true, outer: fr}
			i := 0
			for _, field := range lit.Type.Params.List {
				for _, n := range field.Names {
					if i < len(call.Args) {
						inner.args[n.Name] = call.Args[i]
					}
					i++
				}
			}
			var parts []string
			ast.Inspect(lit.Body, func(n ast.Node) bool {
				if _, ok := n.(*ast.FuncLit); ok {
					return false
				}
				if r, ok := n.(*ast.ReturnStmt); ok && len(r.Results) > 0 {
					parts = append(parts, s.render(r.Results[0], inner, depth+1, seen))
				}
				return true
			})
			return text + strings.Join(parts, " ")
		}
	}
	if decls := s.callees(call, fr.fn); len(decls) > 0 {
		if seen["func "+name] {
			return text
		}
		seen["func "+name] = true
		defer delete(seen, "func "+name)
		for _, decl := range decls {
			text += s.returned(decl, call, fr, 0, depth+1, seen)
		}
		return text
	}
	// A call outside the package (fmt.Sprintf, strings.Join, append):
	// its text is the text of its arguments.
	for _, arg := range call.Args {
		text += " " + s.render(arg, fr, depth+1, seen)
	}
	return text
}

func (s *sqlSource) renderResult(r sqlResult, fr *sqlFrame, depth int, seen map[string]bool) string {
	name := calledName(r.call)
	if seen["func "+name] {
		return ""
	}
	seen["func "+name] = true
	defer delete(seen, "func "+name)
	text := "{" + name + "()}"
	for _, decl := range s.callees(r.call, fr.fn) {
		text += s.returned(decl, r.call, fr, r.index, depth, seen)
	}
	return text
}

// callees are the declarations a call may reach: a method called on the
// enclosing method's own receiver is that receiver type's method; any other
// call reaches every function or method of the package with its name.
func (s *sqlSource) callees(call *ast.CallExpr, fn *ast.FuncDecl) []*ast.FuncDecl {
	decls := s.funcs[calledName(call)]
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || fn == nil || fn.Recv == nil || len(fn.Recv.List) == 0 || len(fn.Recv.List[0].Names) == 0 {
		return decls
	}
	if id, ok := sel.X.(*ast.Ident); !ok || id.Name != fn.Recv.List[0].Names[0].Name {
		return decls
	}
	own := receiverType(fn)
	for _, decl := range decls {
		if receiverType(decl) == own {
			return []*ast.FuncDecl{decl}
		}
	}
	return decls
}

func receiverType(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	t := fn.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// returned is the text a function builds as its result number index: its
// return statements' values, joined, with its parameters bound to the
// call's arguments.
func (s *sqlSource) returned(decl *ast.FuncDecl, call *ast.CallExpr, caller *sqlFrame, index, depth int, seen map[string]bool) string {
	if decl.Body == nil || decl.Type.Results == nil {
		return ""
	}
	fr := &sqlFrame{fn: decl, args: map[string]ast.Expr{}, caller: caller, reached: true}
	i := 0
	for _, field := range decl.Type.Params.List {
		for _, n := range field.Names {
			if i < len(call.Args) {
				fr.args[n.Name] = call.Args[i]
			}
			i++
		}
	}
	var parts []string
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if r, ok := n.(*ast.ReturnStmt); ok && index < len(r.Results) {
			parts = append(parts, s.render(r.Results[index], fr, depth, seen))
		}
		return true
	})
	return strings.Join(parts, " ")
}

// localsOf indexes what a function assigns to each local name.
func (s *sqlSource) localsOf(fn *ast.FuncDecl) *sqlLocals {
	if locals, ok := s.locals[fn]; ok {
		return locals
	}
	locals := &sqlLocals{values: map[string][]ast.Expr{}, results: map[string][]sqlResult{}, closureParams: map[string]sqlClosureParam{}, calls: map[string][]*ast.CallExpr{}, ranges: map[string]ast.Expr{}, closures: map[string]*ast.FuncLit{}}
	if fn.Body != nil {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.AssignStmt:
				if len(v.Lhs) == 1 && len(v.Rhs) == 1 {
					if lit, ok := v.Rhs[0].(*ast.FuncLit); ok {
						if id, ok := v.Lhs[0].(*ast.Ident); ok {
							locals.closures[id.Name] = lit
							i := 0
							for _, field := range lit.Type.Params.List {
								for _, n := range field.Names {
									locals.closureParams[n.Name] = sqlClosureParam{id.Name, i}
									i++
								}
							}
						}
					}
				}
				if len(v.Lhs) == len(v.Rhs) {
					for i, lhs := range v.Lhs {
						if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
							locals.values[id.Name] = append(locals.values[id.Name], v.Rhs[i])
						}
					}
				} else if call, ok := v.Rhs[0].(*ast.CallExpr); ok && len(v.Rhs) == 1 {
					for i, lhs := range v.Lhs {
						if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
							locals.results[id.Name] = append(locals.results[id.Name], sqlResult{call, i})
						}
					}
				}
			case *ast.RangeStmt:
				// for _, table := range tables: table is each element.
				if id, ok := v.Value.(*ast.Ident); ok && id.Name != "_" {
					locals.values[id.Name] = append(locals.values[id.Name], v.X)
					locals.ranges[id.Name] = v.X
				}
			case *ast.ValueSpec:
				for i, id := range v.Names {
					if i < len(v.Values) {
						locals.values[id.Name] = append(locals.values[id.Name], v.Values[i])
					}
				}
			case *ast.CallExpr:
				locals.calls[calledName(v)] = append(locals.calls[calledName(v)], v)
				// b.WriteString(x) adds x to the text b.String() returns.
				if sel, ok := v.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "WriteString" || sel.Sel.Name == "WriteByte") && len(v.Args) == 1 {
					if id, ok := sel.X.(*ast.Ident); ok {
						locals.values[id.Name] = append(locals.values[id.Name], v.Args[0])
					}
				}
			}
			return true
		})
	}
	s.locals[fn] = locals
	return locals
}
