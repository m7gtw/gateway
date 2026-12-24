package store

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// SQL text is built from constants. Every statement the stores send to
// PostgreSQL or to the analytics store (the SQL argument of a Query,
// QueryRow, Exec, PrepareBatch or batch Queue call, and the table and
// columns of a CopyFrom) must be made only of:
//
//   - string literals and constants, joined with + or strings.Join;
//   - numbers (strconv.Itoa, a %d of fmt.Sprintf): a number cannot carry SQL;
//   - what a function of the package returns, when every value it can
//     return is itself built this way (a switch that picks a column name);
//   - a parameter, when every call in the package passes it such a value;
//   - a reviewed fragment listed in sqlBuildAllowList with its reason: a
//     value checked against a fixed set before it is used, or an identifier
//     the operator configures.
//
// Anything else is a value from outside the source reaching SQL text, which
// is how an injection is written. Values belong in the arguments ($1, ?),
// which this check never reads. It is syntactic and conservative: it cannot
// prove a value harmless, only that the source spells every piece.

const sqlBuildAllowList = "testdata/sqlbuild-allow.txt"

// sqlBuildSinks are the driver methods and the position of their SQL text.
var sqlBuildSinks = map[string]int{"Query": 1, "QueryRow": 1, "Exec": 1, "PrepareBatch": 1, "Queue": 0}

// sqlSafeStrings are standard functions that return text made only of their
// string arguments, which are then checked; sqlNumberFuncs return digits.
var sqlSafeStrings = map[string]bool{"strings.Join": true, "strings.Repeat": true, "strings.TrimSuffix": true, "strings.TrimPrefix": true,
	"strings.TrimSpace": true, "strings.ReplaceAll": true, "strings.Replace": true, "strings.ToUpper": true, "strings.ToLower": true,
	"strings.TrimRight": true, "strings.TrimLeft": true, "strings.Trim": true}
var sqlNumberFuncs = map[string]bool{"strconv.Itoa": true, "strconv.FormatInt": true, "strconv.FormatUint": true, "strconv.FormatFloat": true,
	"strconv.FormatBool": true, "len": true, "make": true}

var sqlVerb = regexp.MustCompile(`%[-+# 0]*[0-9*]*(?:\.[0-9*]+)?([a-zA-Z%])`)

type sqlBuildFinding struct {
	Site string // package/file.go:Func
	Expr string // the piece that is not built from constants, as the source spells it
	Line int
}

type sqlBuild struct {
	name    string
	fset    *token.FileSet
	values  map[string][]ast.Expr      // package-level constants and variables
	funcs   map[string][]*ast.FuncDecl // by name
	fileOf  map[*ast.FuncDecl]string
	calls   map[string][]sqlBuildCall // calls by called name
	scopes  map[*ast.FuncDecl]*sqlBuildScope
	results map[*ast.FuncDecl]string // memo: "" safe, else the unsafe piece
	busy    map[string]bool
}

type sqlBuildCall struct {
	call   *ast.CallExpr
	caller *ast.FuncDecl
}

// sqlBuildScope is what a function assigns to each local name.
type sqlBuildScope struct {
	assigned map[string][]ast.Expr // =, :=, += and the appended elements
	params   map[string]int
	closures map[string]*ast.FuncLit
	cparams  map[string]sqlClosureParam // closure parameter -> closure and index
	ranges   map[string]sqlBuildRange
	results  map[string][]sqlResult // assigned from a call with several results
	opaque   map[string]bool        // received some other way (a type switch, a channel)
	names    map[string]bool        // every local name, whatever it declares
}

// sqlKey names a local by its declaration, so that a name declared again in
// an inner block (teams, sessions := split(...)) is another variable. A
// name declared in another file of the package has no declaration here and
// is read by its name.
func sqlLocalKey(id *ast.Ident) string {
	if id.Obj != nil {
		return fmt.Sprintf("%s@%p", id.Name, id.Obj)
	}
	return id.Name
}

type sqlBuildRange struct {
	over  ast.Expr
	value bool // the second variable of the range
}

func readSQLBuild(t testing.TB, name, dir string) *sqlBuild {
	t.Helper()
	b := &sqlBuild{name: name, fset: token.NewFileSet(), values: map[string][]ast.Expr{}, funcs: map[string][]*ast.FuncDecl{},
		fileOf: map[*ast.FuncDecl]string{}, calls: map[string][]sqlBuildCall{}, scopes: map[*ast.FuncDecl]*sqlBuildScope{},
		results: map[*ast.FuncDecl]string{}, busy: map[string]bool{}}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(b.fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		read++
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						for i, n := range vs.Names {
							if i < len(vs.Values) {
								b.values[n.Name] = append(b.values[n.Name], vs.Values[i])
							}
						}
					}
				}
			case *ast.FuncDecl:
				b.funcs[d.Name.Name] = append(b.funcs[d.Name.Name], d)
				b.fileOf[d] = filepath.Base(file)
				if d.Body != nil {
					ast.Inspect(d.Body, func(n ast.Node) bool {
						if call, ok := n.(*ast.CallExpr); ok {
							b.calls[calledName(call)] = append(b.calls[calledName(call)], sqlBuildCall{call, d})
						}
						return true
					})
				}
			}
		}
	}
	if read == 0 {
		t.Fatalf("no Go files in %s", dir)
	}
	return b
}

func (b *sqlBuild) scope(fn *ast.FuncDecl) *sqlBuildScope {
	if s := b.scopes[fn]; s != nil {
		return s
	}
	s := &sqlBuildScope{assigned: map[string][]ast.Expr{}, params: map[string]int{}, closures: map[string]*ast.FuncLit{},
		cparams: map[string]sqlClosureParam{}, ranges: map[string]sqlBuildRange{}, results: map[string][]sqlResult{}, opaque: map[string]bool{}, names: map[string]bool{}}
	b.scopes[fn] = s
	index := 0
	if fn.Type.Params != nil {
		for _, field := range fn.Type.Params.List {
			for _, n := range field.Names {
				s.params[sqlLocalKey(n)] = index
				s.names[n.Name] = true
				index++
			}
			if len(field.Names) == 0 {
				index++
			}
		}
	}
	if fn.Body == nil {
		return s
	}
	note := func(lhs ast.Expr, rhs ast.Expr) {
		// x[i] = v: one more element of x.
		if index, ok := lhs.(*ast.IndexExpr); ok {
			lhs = index.X
		}
		id, ok := lhs.(*ast.Ident)
		if !ok || id.Name == "_" {
			return
		}
		s.names[id.Name] = true
		if lit, ok := rhs.(*ast.FuncLit); ok {
			s.closures[sqlLocalKey(id)] = lit
			i := 0
			for _, field := range lit.Type.Params.List {
				for _, n := range field.Names {
					s.cparams[sqlLocalKey(n)] = sqlClosureParam{closure: sqlLocalKey(id), index: i}
					s.names[n.Name] = true
					i++
				}
			}
			return
		}
		// x = append(x, a, b...): what x holds is what was appended.
		if call, ok := rhs.(*ast.CallExpr); ok && calledName(call) == "append" && len(call.Args) > 0 {
			if base, ok := call.Args[0].(*ast.Ident); ok && sqlLocalKey(base) == sqlLocalKey(id) {
				s.assigned[sqlLocalKey(id)] = append(s.assigned[sqlLocalKey(id)], call.Args[1:]...)
				return
			}
		}
		s.assigned[sqlLocalKey(id)] = append(s.assigned[sqlLocalKey(id)], rhs)
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.AssignStmt:
			if len(v.Lhs) == len(v.Rhs) {
				for i := range v.Lhs {
					note(v.Lhs[i], v.Rhs[i])
				}
			} else {
				call, isCall := v.Rhs[0].(*ast.CallExpr)
				for i, lhs := range v.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
						s.names[id.Name] = true
						if isCall && len(v.Rhs) == 1 {
							s.results[sqlLocalKey(id)] = append(s.results[sqlLocalKey(id)], sqlResult{call: call, index: i})
						} else {
							s.opaque[sqlLocalKey(id)] = true
						}
					}
				}
			}
		case *ast.ValueSpec:
			for i, n := range v.Names {
				if i < len(v.Values) {
					note(n, v.Values[i])
				}
			}
		case *ast.RangeStmt:
			if id, ok := v.Key.(*ast.Ident); ok && id.Name != "_" {
				s.ranges[sqlLocalKey(id)] = sqlBuildRange{over: v.X}
				s.names[id.Name] = true
			}
			if id, ok := v.Value.(*ast.Ident); ok && id.Name != "_" {
				s.ranges[sqlLocalKey(id)] = sqlBuildRange{over: v.X, value: true}
				s.names[id.Name] = true
			}
		}
		return true
	})
	return s
}

func (b *sqlBuild) text(e ast.Expr) string {
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, b.fset, e)
	return strings.Join(strings.Fields(buf.String()), " ")
}

func sqlQualified(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		if pkg, ok := f.X.(*ast.Ident); ok {
			return pkg.Name + "." + f.Sel.Name
		}
	}
	return ""
}

// unsafe returns "" when e is built only from constants, or the first piece
// that is not, as the source spells it.
func (b *sqlBuild) unsafe(e ast.Expr, fn *ast.FuncDecl, depth int) string {
	if e == nil {
		return ""
	}
	if depth > 400 {
		return b.text(e) + " (too deep to follow)"
	}
	switch v := e.(type) {
	case *ast.BasicLit:
		return ""
	case *ast.ParenExpr:
		return b.unsafe(v.X, fn, depth+1)
	case *ast.BinaryExpr:
		if v.Op != token.ADD {
			return "" // a comparison or arithmetic: a bool or a number
		}
		if u := b.unsafe(v.X, fn, depth+1); u != "" {
			return u
		}
		return b.unsafe(v.Y, fn, depth+1)
	case *ast.CompositeLit:
		for _, elt := range v.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if u := b.unsafe(kv.Key, fn, depth+1); u != "" {
					return u
				}
				elt = kv.Value
			}
			if u := b.unsafe(elt, fn, depth+1); u != "" {
				return u
			}
		}
		return ""
	case *ast.Ident:
		return b.unsafeName(v, fn, depth)
	case *ast.IndexExpr:
		// An element of a list or map is what the collection holds.
		return b.unsafe(v.X, fn, depth+1)
	case *ast.SliceExpr:
		return b.unsafe(v.X, fn, depth+1)
	case *ast.CallExpr:
		return b.unsafeCall(v, fn, depth)
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			return b.unsafe(v.X, fn, depth+1)
		}
	case *ast.StarExpr:
		return b.unsafe(v.X, fn, depth+1)
	case *ast.SelectorExpr:
		return b.unsafeField(v, fn, depth)
	}
	return b.text(e)
}

// unsafeField: x.f is the f of every struct literal x can be. A literal
// that does not name f leaves it empty. A value that is not a literal the
// source spells (a filter a caller built, a configuration) is not a
// constant.
func (b *sqlBuild) unsafeField(sel *ast.SelectorExpr, fn *ast.FuncDecl, depth int) string {
	lits, ok := b.literals(sel.X, fn, depth, map[string]bool{})
	if !ok || len(lits) == 0 {
		return b.text(sel)
	}
	for _, found := range lits {
		positional := false
		for _, elt := range found.lit.Elts {
			kv, isKV := elt.(*ast.KeyValueExpr)
			if !isKV {
				positional = true
				break
			}
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name == sel.Sel.Name {
				if u := b.unsafe(kv.Value, found.fn, depth+1); u != "" {
					return u
				}
			}
		}
		if positional {
			// Fields by position: every element must be a constant.
			if u := b.unsafe(found.lit, found.fn, depth+1); u != "" {
				return u
			}
		}
	}
	return ""
}

type sqlBuildLiteral struct {
	lit *ast.CompositeLit
	fn  *ast.FuncDecl
}

// literals resolves an expression to the struct literals it can hold: a
// literal, a name assigned literals, a range over a list of them, a
// parameter of an unexported function by what its callers pass, a
// package-level value, the result of a function that returns them.
func (b *sqlBuild) literals(e ast.Expr, fn *ast.FuncDecl, depth int, seen map[string]bool) ([]sqlBuildLiteral, bool) {
	if depth > 400 {
		return nil, false
	}
	switch v := e.(type) {
	case *ast.ParenExpr:
		return b.literals(v.X, fn, depth+1, seen)
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			return b.literals(v.X, fn, depth+1, seen)
		}
	case *ast.StarExpr:
		return b.literals(v.X, fn, depth+1, seen)
	case *ast.CompositeLit:
		return []sqlBuildLiteral{{v, fn}}, true
	case *ast.IndexExpr:
		return b.elements(v.X, fn, depth+1, seen)
	case *ast.Ident:
		key := b.fileOf[fn] + ":" + fn.Name.Name + ":" + sqlLocalKey(v)
		if seen[key] {
			return nil, true
		}
		seen[key] = true
		s := b.scope(fn)
		if r, ok := s.ranges[sqlLocalKey(v)]; ok && r.value {
			return b.elements(r.over, fn, depth+1, seen)
		}
		var out []sqlBuildLiteral
		if exprs, ok := s.assigned[sqlLocalKey(v)]; ok {
			for _, e := range exprs {
				lits, ok := b.literals(e, fn, depth+1, seen)
				if !ok {
					return nil, false
				}
				out = append(out, lits...)
			}
			if _, param := s.params[sqlLocalKey(v)]; !param {
				return out, true
			}
		}
		if index, ok := s.params[sqlLocalKey(v)]; ok {
			if fn.Name.IsExported() {
				return nil, false
			}
			for _, call := range b.calls[fn.Name.Name] {
				if index >= len(call.call.Args) || !sqlBuildFits(fn, call.call) {
					continue
				}
				lits, ok := b.literals(call.call.Args[index], call.caller, depth+1, seen)
				if !ok {
					return nil, false
				}
				out = append(out, lits...)
			}
			return out, true
		}
		if exprs, ok := b.values[v.Name]; ok {
			for _, e := range exprs {
				lits, ok := b.literals(e, sqlPackageScope, depth+1, seen)
				if !ok {
					return nil, false
				}
				out = append(out, lits...)
			}
			return out, true
		}
	case *ast.CallExpr:
		var out []sqlBuildLiteral
		decls := b.funcs[calledName(v)]
		if len(decls) == 0 {
			return nil, false
		}
		for _, decl := range decls {
			if decl.Body == nil {
				return nil, false
			}
			failed := false
			ast.Inspect(decl.Body, func(n ast.Node) bool {
				if _, nested := n.(*ast.FuncLit); nested {
					return false
				}
				if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) > 0 {
					lits, ok := b.literals(ret.Results[0], decl, depth+1, seen)
					if !ok {
						failed = true
					}
					out = append(out, lits...)
				}
				return true
			})
			if failed {
				return nil, false
			}
		}
		return out, true
	}
	return nil, false
}

// elements resolves a list or map expression to the struct literals it holds.
func (b *sqlBuild) elements(e ast.Expr, fn *ast.FuncDecl, depth int, seen map[string]bool) ([]sqlBuildLiteral, bool) {
	lits, ok := b.literals(e, fn, depth+1, seen)
	if !ok {
		return nil, false
	}
	var out []sqlBuildLiteral
	for _, list := range lits {
		for _, elt := range list.lit.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				elt = kv.Value
			}
			switch el := elt.(type) {
			case *ast.CompositeLit:
				out = append(out, sqlBuildLiteral{el, list.fn})
			case *ast.UnaryExpr:
				if lit, ok := el.X.(*ast.CompositeLit); ok {
					out = append(out, sqlBuildLiteral{lit, list.fn})
				} else {
					return nil, false
				}
			default:
				return nil, false
			}
		}
	}
	return out, true
}

var sqlPackageScope = &ast.FuncDecl{Name: ast.NewIdent("package"), Type: &ast.FuncType{}}

// unsafeResult: result number index of a call to a function of the package.
func (b *sqlBuild) unsafeResult(call *ast.CallExpr, index int, fn *ast.FuncDecl, depth int) string {
	if depth > 400 {
		return b.text(call) + " (too deep to follow)"
	}
	decls := b.funcs[calledName(call)]
	if id, ok := call.Fun.(*ast.Ident); ok {
		if lit := b.scope(fn).closures[sqlLocalKey(id)]; lit != nil {
			return b.unsafeReturnsAt(lit.Body, fn, index, depth)
		}
	}
	if len(decls) == 0 {
		return b.text(call)
	}
	for _, decl := range decls {
		key := fmt.Sprintf("result%d:%s:%s", index, b.fileOf[decl], decl.Name.Name)
		if b.busy[key] || decl.Body == nil {
			continue
		}
		b.busy[key] = true
		u := b.unsafeReturnsAt(decl.Body, decl, index, depth)
		delete(b.busy, key)
		if u != "" {
			return u
		}
	}
	return ""
}

func (b *sqlBuild) unsafeReturnsAt(body *ast.BlockStmt, fn *ast.FuncDecl, index, depth int) string {
	found := ""
	ast.Inspect(body, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		if _, nested := n.(*ast.FuncLit); nested {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		switch {
		case len(ret.Results) == 1 && index > 0 || len(ret.Results) == 1 && isSQLBuildCall(ret.Results[0]) && len(fn.Type.Results.List) > 1:
			// return f(x): the same result of f.
			if call, ok := ret.Results[0].(*ast.CallExpr); ok {
				found = b.unsafeResult(call, index, fn, depth+1)
			}
		case index < len(ret.Results):
			if !isSQLBuildNonText(ret.Results[index]) {
				found = b.unsafe(ret.Results[index], fn, depth+1)
			}
		case len(ret.Results) == 0 && fn.Type.Results != nil:
			// Named results: what the function assigned to that name.
			i := 0
			for _, field := range fn.Type.Results.List {
				for _, n := range field.Names {
					if i == index {
						found = b.unsafeName(n, fn, depth+1)
					}
					i++
				}
			}
		}
		return found == ""
	})
	return found
}

func isSQLBuildCall(e ast.Expr) bool {
	_, ok := e.(*ast.CallExpr)
	return ok
}

func (b *sqlBuild) unsafeName(id *ast.Ident, fn *ast.FuncDecl, depth int) string {
	if id.Name == "true" || id.Name == "false" || id.Name == "nil" {
		return ""
	}
	s := b.scope(fn)
	key := b.fileOf[fn] + ":" + fn.Name.Name + ":" + sqlLocalKey(id)
	if b.busy[key] {
		return "" // a name built from itself (x += ...): its other pieces decide
	}
	b.busy[key] = true
	defer delete(b.busy, key)
	if cp, ok := s.cparams[sqlLocalKey(id)]; ok {
		// A closure's parameter: every call of the closure in the function.
		for _, call := range b.calls[strings.SplitN(cp.closure, "@", 2)[0]] {
			called, isIdent := call.call.Fun.(*ast.Ident)
			if isIdent && sqlLocalKey(called) == cp.closure && call.caller == fn && cp.index < len(call.call.Args) {
				if u := b.unsafe(call.call.Args[cp.index], fn, depth+1); u != "" {
					return u
				}
			}
		}
		return ""
	}
	if r, ok := s.ranges[sqlLocalKey(id)]; ok {
		return b.unsafeRange(r, fn, depth)
	}
	if exprs, ok := s.assigned[sqlLocalKey(id)]; ok || s.opaque[sqlLocalKey(id)] || len(s.results[sqlLocalKey(id)]) > 0 {
		if s.opaque[sqlLocalKey(id)] {
			return id.Name + " (not set by an assignment the check can read)"
		}
		for _, r := range s.results[sqlLocalKey(id)] {
			if u := b.unsafeResult(r.call, r.index, fn, depth+1); u != "" {
				return u
			}
		}
		for _, e := range exprs {
			if u := b.unsafe(e, fn, depth+1); u != "" {
				return u
			}
		}
		if _, param := s.params[sqlLocalKey(id)]; !param {
			return ""
		}
	}
	if index, ok := s.params[sqlLocalKey(id)]; ok {
		return b.unsafeParam(fn, id.Name, index, depth)
	}
	if exprs, ok := b.values[id.Name]; ok {
		for _, e := range exprs {
			// A package-level value is read in no function's scope.
			if u := b.unsafe(e, sqlPackageScope, depth+1); u != "" {
				return u
			}
		}
		return ""
	}
	return id.Name
}

// unsafeRange: the key of a map literal is its keys, the value of a range
// its elements.
func (b *sqlBuild) unsafeRange(r sqlBuildRange, fn *ast.FuncDecl, depth int) string {
	over := r.over
	if id, ok := over.(*ast.Ident); ok {
		s := b.scope(fn)
		if exprs := s.assigned[sqlLocalKey(id)]; len(exprs) == 1 {
			if lit, ok := exprs[0].(*ast.CompositeLit); ok {
				over = lit
			}
		} else if exprs := b.values[id.Name]; len(exprs) == 1 {
			over = exprs[0]
		}
	}
	lit, ok := over.(*ast.CompositeLit)
	if !ok {
		if !r.value {
			return "" // the index of a list or the key of a computed map is judged with the collection
		}
		return b.unsafe(over, fn, depth+1)
	}
	for _, elt := range lit.Elts {
		kv, isKV := elt.(*ast.KeyValueExpr)
		switch {
		case isKV && !r.value:
			elt = kv.Key
		case isKV:
			elt = kv.Value
		case !r.value:
			continue // the index of a list
		}
		if u := b.unsafe(elt, fn, depth+1); u != "" {
			return u
		}
	}
	return ""
}

// unsafeParam: a parameter is what the package's calls pass. An exported
// function can be called from anywhere, so its parameter is not a constant.
func (b *sqlBuild) unsafeParam(fn *ast.FuncDecl, name string, index, depth int) string {
	if fn.Name.IsExported() {
		return name + " (a parameter of the exported " + fn.Name.Name + ")"
	}
	for _, call := range b.calls[fn.Name.Name] {
		if index >= len(call.call.Args) || !sqlBuildFits(fn, call.call) {
			continue
		}
		if u := b.unsafe(call.call.Args[index], call.caller, depth+1); u != "" {
			return u
		}
	}
	return ""
}

// sqlBuildFits says whether a call can be a call of fn: calls are matched by
// name, and two functions of one name differ in how many arguments they take.
func sqlBuildFits(fn *ast.FuncDecl, call *ast.CallExpr) bool {
	count, variadic := 0, false
	if fn.Type.Params != nil {
		for _, field := range fn.Type.Params.List {
			n := len(field.Names)
			if n == 0 {
				n = 1
			}
			count += n
			if _, ok := field.Type.(*ast.Ellipsis); ok {
				variadic = true
			}
		}
	}
	_, method := call.Fun.(*ast.SelectorExpr)
	if method != (fn.Recv != nil) {
		return false
	}
	if variadic {
		return len(call.Args) >= count-1
	}
	return len(call.Args) == count
}

func (b *sqlBuild) unsafeCall(call *ast.CallExpr, fn *ast.FuncDecl, depth int) string {
	name := sqlQualified(call)
	switch {
	case sqlNumberFuncs[name]:
		return ""
	case sqlSafeStrings[name]:
		for _, arg := range call.Args {
			if u := b.unsafe(arg, fn, depth+1); u != "" {
				return u
			}
		}
		return ""
	case name == "fmt.Sprintf" && len(call.Args) > 0:
		if u := b.unsafe(call.Args[0], fn, depth+1); u != "" {
			return u
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok {
			// A format that is not a literal here: every argument must be safe.
			for _, arg := range call.Args[1:] {
				if u := b.unsafe(arg, fn, depth+1); u != "" {
					return u
				}
			}
			return ""
		}
		format, _ := strconv.Unquote(lit.Value)
		arg := 1
		for _, m := range sqlVerb.FindAllStringSubmatch(format, -1) {
			if m[1] == "%" {
				continue
			}
			if arg >= len(call.Args) {
				break
			}
			// A number's verb prints digits; any other verb prints the value.
			if !strings.ContainsAny(m[1], "dfgeFGExXbot") {
				if u := b.unsafe(call.Args[arg], fn, depth+1); u != "" {
					return u
				}
			}
			arg++
		}
		return ""
	case name == "fmt.Sprint":
		for _, arg := range call.Args {
			if u := b.unsafe(arg, fn, depth+1); u != "" {
				return u
			}
		}
		return ""
	case name == "string" && len(call.Args) == 1:
		return b.unsafe(call.Args[0], fn, depth+1)
	}
	// A closure of the function: what it returns.
	if id, ok := call.Fun.(*ast.Ident); ok {
		if lit := b.scope(fn).closures[sqlLocalKey(id)]; lit != nil {
			return b.unsafeReturns(lit.Body, fn, depth)
		}
	}
	// A function or method of the package: every value it can return.
	decls := b.funcs[calledName(call)]
	if _, selector := call.Fun.(*ast.SelectorExpr); selector && name != "" {
		// pkg.Func of another package is not ours, whatever its name.
		if _, local := b.values[strings.SplitN(name, ".", 2)[0]]; !local && !b.receiverOrLocal(fn, strings.SplitN(name, ".", 2)[0]) {
			decls = nil
		}
	}
	if len(decls) == 0 {
		return b.text(call)
	}
	for _, decl := range decls {
		u, done := b.results[decl]
		if !done {
			key := "returns:" + b.fileOf[decl] + ":" + decl.Name.Name
			if b.busy[key] {
				continue
			}
			b.busy[key] = true
			u = ""
			if decl.Body != nil {
				u = b.unsafeReturns(decl.Body, decl, depth)
			}
			delete(b.busy, key)
			b.results[decl] = u
		}
		if u != "" {
			return u
		}
	}
	return ""
}

// receiverOrLocal says whether name is the function's receiver, a parameter
// or a local: then name.Method() is a call on a value, not on a package.
func (b *sqlBuild) receiverOrLocal(fn *ast.FuncDecl, name string) bool {
	if fn.Recv != nil {
		for _, field := range fn.Recv.List {
			for _, n := range field.Names {
				if n.Name == name {
					return true
				}
			}
		}
	}
	return b.scope(fn).names[name]
}

// unsafeReturns: every string a body returns. A function with several
// results is judged on all of them: the others are arguments or errors,
// which hold no SQL text built here.
func (b *sqlBuild) unsafeReturns(body *ast.BlockStmt, fn *ast.FuncDecl, depth int) string {
	found := ""
	ast.Inspect(body, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		if _, nested := n.(*ast.FuncLit); nested {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		for _, result := range ret.Results {
			if isSQLBuildNonText(result) {
				continue
			}
			if u := b.unsafe(result, fn, depth+1); u != "" {
				found = u
				return false
			}
		}
		return true
	})
	return found
}

// isSQLBuildNonText: results that are plainly not SQL text (an error, nil,
// the arguments list by its conventional name).
func isSQLBuildNonText(e ast.Expr) bool {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name == "nil" || v.Name == "err" || v.Name == "args" || v.Name == "true" || v.Name == "false" || v.Name == "ok"
	case *ast.CallExpr:
		name := sqlQualified(v)
		return strings.HasPrefix(name, "errors.") || strings.HasPrefix(name, "fmt.Errorf")
	}
	return false
}

// findings reads every statement the package sends.
func (b *sqlBuild) findings() ([]sqlBuildFinding, int) {
	var out []sqlBuildFinding
	sinks := 0
	for _, decls := range b.funcs {
		for _, fn := range decls {
			if fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var texts []ast.Expr
				name := calledName(call)
				if index, sink := sqlBuildSinks[name]; sink && len(call.Args) > index && (index == 0 || len(call.Args) >= 2) {
					if _, method := call.Fun.(*ast.SelectorExpr); method {
						texts = append(texts, call.Args[index])
					}
				}
				if name == "CopyFrom" && len(call.Args) >= 4 {
					texts = append(texts, call.Args[1], call.Args[2])
				}
				for _, text := range texts {
					sinks++
					if u := b.unsafe(text, fn, 0); u != "" {
						if len(u) > 96 {
							u = u[:96] + "..."
						}
						out = append(out, sqlBuildFinding{Site: b.name + "/" + b.fileOf[fn] + ":" + fn.Name.Name, Expr: u, Line: b.fset.Position(call.Pos()).Line})
					}
				}
				return true
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Site != out[j].Site {
			return out[i].Site < out[j].Site
		}
		return out[i].Expr < out[j].Expr
	})
	return out, sinks
}

// parseSQLBuildAllowances reads "site | expression | reason" lines.
func parseSQLBuildAllowances(text string) (map[string]string, error) {
	out := map[string]string{}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, " | ", 3)
		if len(parts) != 3 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" || len(strings.TrimSpace(parts[2])) < 20 {
			return nil, fmt.Errorf("line %d: expected 'package/file.go:Func | expression | reason of 20 characters or more'", i+1)
		}
		key := strings.TrimSpace(parts[0]) + " | " + strings.TrimSpace(parts[1])
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("line %d: %s is listed twice", i+1, key)
		}
		out[key] = strings.TrimSpace(parts[2])
	}
	return out, nil
}

func checkSQLBuild(findings []sqlBuildFinding, allowed map[string]string) []string {
	var problems []string
	used := map[string]bool{}
	for _, f := range findings {
		key := f.Site + " | " + f.Expr
		// package/* accepts the fragment in every function of the package.
		wide := f.Site[:strings.Index(f.Site, "/")+1] + "* | " + f.Expr
		if _, ok := allowed[key]; ok {
			used[key] = true
			continue
		}
		if _, ok := allowed[wide]; ok {
			used[wide] = true
			continue
		}
		problems = append(problems, fmt.Sprintf("%s (line %d): SQL text is built from %s, which is not a constant", f.Site, f.Line, f.Expr))
	}
	for key := range allowed {
		if !used[key] {
			problems = append(problems, key+": the exception matches nothing; remove it")
		}
	}
	sort.Strings(problems)
	return problems
}

// Every statement of both stores is built from constants, apart from the
// reviewed fragments.
func TestStoreSQLIsBuiltFromConstants(t *testing.T) {
	t.Run("planted statements", sqlBuildReportsPlantedViolations)
	t.Run("the allow list fails closed", sqlBuildAllowancesFailClosed)
	text, err := os.ReadFile(sqlBuildAllowList)
	if err != nil {
		t.Fatal(err)
	}
	allowed, err := parseSQLBuildAllowances(string(text))
	if err != nil {
		t.Fatal(sqlBuildAllowList, err)
	}
	// Fail closed: a reader that lost the statements would find nothing.
	minimum := map[string]int{"store": 2500, "clickhousestore": 80}
	var findings []sqlBuildFinding
	for _, name := range []string{"store", "clickhousestore"} {
		got, sinks := readSQLBuild(t, name, sqlRuleDirs[name]).findings()
		if sinks < minimum[name] {
			t.Fatalf("%s: read %d statements, expected at least %d; the reader no longer finds them", name, sinks, minimum[name])
		}
		t.Logf("%s: %d statements read, %d with a reviewed fragment", name, sinks, len(got))
		findings = append(findings, got...)
	}
	if problems := checkSQLBuild(findings, allowed); len(problems) > 0 {
		t.Fatalf("%d statement(s) build SQL text from a value that is not a constant (pass the value as an argument, or add the reviewed fragment with its reason to %s):\n%s",
			len(problems), sqlBuildAllowList, strings.Join(problems, "\n"))
	}
}

// The rule on planted statements: each bad one is reported with the piece
// that is not a constant, and each correct twin is not.
func sqlBuildReportsPlantedViolations(t *testing.T) {
	got, sinks := readSQLBuild(t, "planted", "testdata/sqlbuild/planted").findings()
	var lines []string
	for _, f := range got {
		lines = append(lines, strings.TrimPrefix(f.Site, "planted/planted.go:")+" "+f.Expr)
	}
	want := []string{
		"BadExportedParameter table (a parameter of the exported BadExportedParameter)",
		"badColumnPassedThrough f.Sort",
		"badConcat f.Team",
		"badParameter f.Column",
		"badShadow f.Team",
		"badSprintf f.Sort",
		"badThroughHelper f.Team",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("planted findings:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if sinks != 17 {
		t.Fatalf("read %d statements in the fixture, want 17: a statement was not read", sinks)
	}
}

// The allow list accepts a reviewed fragment at its site or across a
// package, and fails closed on anything else.
func sqlBuildAllowancesFailClosed(t *testing.T) {
	finding := sqlBuildFinding{Site: "store/a.go:List", Expr: "f.Sort", Line: 7}
	reason := "checked against the fixed list of sort columns before use"
	for name, tc := range map[string]struct {
		allow string
		want  string
	}{
		"no exception":        {"", "store/a.go:List (line 7): SQL text is built from f.Sort, which is not a constant"},
		"its site":            {"store/a.go:List | f.Sort | " + reason, ""},
		"the whole package":   {"store/* | f.Sort | " + reason, ""},
		"another expression":  {"store/a.go:List | f.Team | " + reason, "store/a.go:List (line 7)"},
		"another function":    {"store/a.go:Get | f.Sort | " + reason, "store/a.go:Get | f.Sort: the exception matches nothing; remove it"},
		"another package":     {"clickhousestore/* | f.Sort | " + reason, "clickhousestore/* | f.Sort: the exception matches nothing; remove it"},
		"a stale second line": {"store/a.go:List | f.Sort | " + reason + "\nstore/b.go:Old | x | " + reason, "store/b.go:Old | x: the exception matches nothing; remove it"},
	} {
		allowed, err := parseSQLBuildAllowances(tc.allow)
		if err != nil {
			t.Fatal(name, err)
		}
		problems := strings.Join(checkSQLBuild([]sqlBuildFinding{finding}, allowed), "\n")
		if (tc.want == "") != (problems == "") || !strings.Contains(problems, tc.want) {
			t.Fatalf("%s: %q, want %q", name, problems, tc.want)
		}
	}
	for _, bad := range []string{"store/a.go:List | f.Sort", "store/a.go:List | f.Sort | short", " | f.Sort | " + reason,
		"store/a.go:List | f.Sort | " + reason + "\nstore/a.go:List | f.Sort | " + reason} {
		if _, err := parseSQLBuildAllowances(bad); err == nil {
			t.Fatalf("%q was accepted", bad)
		}
	}
}
