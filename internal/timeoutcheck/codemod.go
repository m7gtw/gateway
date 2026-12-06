package timeoutcheck

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// CodemodOptions name the helpers the rewrite calls. They are flags so the
// codemod follows a helper's name before and after it changes.
type CodemodOptions struct {
	// Helper is the Server method of internal/gateway (s.Helper(parent, d)).
	Helper string
	// EEHelper is the eehooks host method of an Enterprise module
	// (m.h.EEHelper(parent, d)).
	EEHelper string
	// Apply writes the files; otherwise RunCodemod prints a diff.
	Apply bool
	// ListRefusals prints every refused site with its reason.
	ListRefusals bool
}

// DefaultCodemod is the admin helper of internal/gateway/database_admission.go
// and of the Enterprise host (internal/eehooks).
var DefaultCodemod = CodemodOptions{Helper: "adminStoreContext", EEHelper: "AdminStoreContext"}

// CodemodRoots are the trees whose handlers the codemod rewrites.
var CodemodRoots = []string{"internal/gateway", "ee"}

// Rewrite is one site the codemod changes.
type Rewrite struct {
	File, Function string
	Line           int
	Before, After  string
}

// Refusal is a candidate site the codemod cannot prove to be a console or
// admin database step; it is left for a decision by hand.
type Refusal struct {
	File, Function string
	Line           int
	Expr, Reason   string
	Detail         string
}

// CodemodResult is what a run found and, per changed file, the old and new
// source.
type CodemodResult struct {
	Rewrites []Rewrite
	Refusals []Refusal
	Before   map[string][]byte
	After    map[string][]byte
}

// Codemod finds every context.WithTimeout whose parent is an HTTP request's
// context in the codemod roots and rewrites those it can prove are one
// console or admin API database step:
//
//   - the statement is ctx, cancel := context.WithTimeout(parent, d), with
//     parent holding r.Context() of the enclosing handler and d constant;
//   - the handler is a method of the gateway's Server, or of an Enterprise
//     module holding an eehooks host, registered only under /api/admin/;
//   - every use of ctx is an argument of a store call (s.store.X, the
//     host's Store().X), of a method of the same receiver whose own context
//     reaches only the store (proven the same way), or ctx.Err();
//   - the helper exists: a Server method named Helper, or an eehooks host
//     interface declaring EEHelper.
//
// Anything else is refused with its reason. The rewrite replaces only the
// callee (context.WithTimeout -> s.adminStoreContext), keeping the parent
// and the duration, drops an import of context left unused and formats the
// file; a second run finds nothing left to change.
func Codemod(root string, opts CodemodOptions) (*CodemodResult, error) {
	if opts.Helper == "" || opts.EEHelper == "" {
		return nil, fmt.Errorf("the codemod needs both helper names")
	}
	l, err := load(root, CodemodRoots)
	if err != nil {
		return nil, err
	}
	result := &CodemodResult{Before: map[string][]byte{}, After: map[string][]byte{}}
	for _, p := range l.pkgs {
		if err := l.codemodPackage(p, opts, result); err != nil {
			return nil, err
		}
	}
	sort.Slice(result.Refusals, func(i, j int) bool {
		a, b := result.Refusals[i], result.Refusals[j]
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	return result, nil
}

// receiverStyle says how a method of one receiver type reaches the store
// and the admin helper.
type receiverStyle struct {
	storeRoot  func(recv string) string
	helperCall func(recv string) string
	missing    string // why the helper cannot be called, or ""
}

type ctxMethod struct {
	fn    *ast.FuncDecl
	f     *file
	index int
	obj   types.Object
	recv  string
}

type edit struct {
	start, end int
	text       string
}

func (l *loader) codemodPackage(p *pkg, opts CodemodOptions, result *CodemodResult) error {
	styles := l.receiverStyles(p, opts)
	if len(styles) == 0 {
		return nil
	}
	routes := routeTable(p)
	methods := l.storeOnlyMethods(p, styles)
	for _, f := range p.files {
		var edits []edit
		var rewritten []*ast.SelectorExpr
		for _, d := range f.ast.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			parents := parentMap(fn.Body)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || !isFunc(f.pkg.info, call, "context", "WithTimeout") || len(call.Args) != 2 || !requestContext(call.Args[0]) {
					return true
				}
				refuse := func(reason, detail string) {
					result.Refusals = append(result.Refusals, Refusal{File: f.name, Function: funcName(fn), Line: l.fset.Position(call.Pos()).Line, Expr: l.print(call), Reason: reason, Detail: detail})
				}
				helper, reason, detail := l.provable(f, fn, call, parents, styles, routes, methods)
				if reason != "" {
					refuse(reason, detail)
					return true
				}
				sel := call.Fun.(*ast.SelectorExpr)
				edits = append(edits, edit{start: l.fset.Position(sel.Pos()).Offset, end: l.fset.Position(sel.End()).Offset, text: helper})
				rewritten = append(rewritten, sel)
				before := l.print(call)
				result.Rewrites = append(result.Rewrites, Rewrite{File: f.name, Function: funcName(fn), Line: l.fset.Position(call.Pos()).Line, Before: before, After: helper + strings.TrimPrefix(before, l.print(sel))})
				return true
			})
		}
		if len(edits) == 0 {
			continue
		}
		src, err := fs.ReadFile(l.tree, f.name)
		if err != nil {
			return err
		}
		if spec := l.unusedContextImport(f, rewritten); spec != nil {
			start, end := l.lineSpan(src, f.ast, spec)
			edits = append(edits, edit{start: start, end: end})
		}
		sort.Slice(edits, func(i, j int) bool { return edits[i].start > edits[j].start })
		out := append([]byte(nil), src...)
		for _, e := range edits {
			out = append(out[:e.start:e.start], append([]byte(e.text), out[e.end:]...)...)
		}
		formatted, err := format.Source(out)
		if err != nil {
			return fmt.Errorf("%s: the rewrite does not parse: %w", f.name, err)
		}
		result.Before[f.name], result.After[f.name] = src, formatted
	}
	return nil
}

// provable returns the helper call replacing the callee, or the reason the
// site is refused.
func (l *loader) provable(f *file, fn *ast.FuncDecl, call *ast.CallExpr, parents map[ast.Node]ast.Node, styles map[string]receiverStyle, routes map[string][]string, methods map[*types.Func]ctxMethod) (helper, reason, detail string) {
	assign, ok := parents[call].(*ast.AssignStmt)
	if !ok || assign.Tok != token.DEFINE || len(assign.Lhs) != 2 || len(assign.Rhs) != 1 {
		return "", "not a ctx, cancel := statement", ""
	}
	if !l.eval(f, call.Args[1]).constant {
		return "", "the duration is not a constant", l.print(call.Args[1])
	}
	line := l.fset.Position(call.Pos()).Line
	if _, ok := f.annotations[line-1]; ok {
		return "", "an annotated exception", ""
	}
	if _, ok := f.annotations[line]; ok {
		return "", "an annotated exception", ""
	}
	if fn.Recv == nil || len(fn.Recv.List) != 1 || len(fn.Recv.List[0].Names) != 1 {
		return "", "not a method of the server or of a module with a host", ""
	}
	recvType := receiverType(fn.Recv.List[0].Type)
	style, ok := styles[recvType]
	if !ok {
		return "", "not a method of the server or of a module with a host", recvType
	}
	recv := fn.Recv.List[0].Names[0].Name
	request := handlerRequest(f, fn)
	if request == "" || !usesRequestContext(call.Args[0], request) {
		return "", "not the request context of an HTTP handler", ""
	}
	patterns := routes[fn.Name.Name]
	if len(patterns) == 0 {
		return "", "not registered as a route handler", "called from another function"
	}
	for _, pattern := range patterns {
		if !strings.HasPrefix(pattern, "/api/admin/") {
			return "", "registered outside /api/admin/", pattern
		}
	}
	ctxID, ok := assign.Lhs[0].(*ast.Ident)
	if !ok || f.pkg.info.Defs[ctxID] == nil {
		return "", "the context variable is not declared by this statement", ""
	}
	stores, offending := l.contextUses(f, fn.Body, f.pkg.info.Defs[ctxID], recv, style.storeRoot(recv), methods)
	if offending != "" {
		return "", "the context reaches a call that is not the store", offending
	}
	if stores == 0 {
		return "", "no store call uses the context", ""
	}
	if style.missing != "" {
		return "", "the helper is not available", style.missing
	}
	return style.helperCall(recv), "", ""
}

// receiverStyles finds the receiver types whose methods the codemod can
// rewrite: the gateway's Server (it has the store), and every struct of an
// Enterprise module holding an eehooks host.
func (l *loader) receiverStyles(p *pkg, opts CodemodOptions) map[string]receiverStyle {
	styles := map[string]receiverStyle{}
	eehooks := l.module + "/internal/eehooks"
	for _, f := range p.files {
		for _, d := range f.ast.Decls {
			gen, ok := d.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				ts := spec.(*ast.TypeSpec)
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				for _, field := range st.Fields.List {
					if ts.Name.Name == "Server" && len(field.Names) == 1 && field.Names[0].Name == "store" {
						missing := ""
						if !hasMethod(p.info.TypeOf(ts.Name), p.types, opts.Helper) {
							missing = "Server has no method " + opts.Helper
						}
						helper := opts.Helper
						styles["Server"] = receiverStyle{
							storeRoot:  func(recv string) string { return recv + ".store" },
							helperCall: func(recv string) string { return recv + "." + helper },
							missing:    missing,
						}
					}
					sel, ok := field.Type.(*ast.SelectorExpr)
					if !ok || importedPath(p.info, sel.X) != eehooks {
						continue
					}
					path := ""
					if len(field.Names) == 1 {
						path = "." + field.Names[0].Name
					} else if len(field.Names) > 1 {
						continue
					}
					missing := ""
					if !hasMethod(p.info.TypeOf(field.Type), p.types, opts.EEHelper) {
						missing = "eehooks." + sel.Sel.Name + " has no method " + opts.EEHelper
					}
					helper := opts.EEHelper
					styles[ts.Name.Name] = receiverStyle{
						storeRoot:  func(recv string) string { return recv + path + ".Store()" },
						helperCall: func(recv string) string { return recv + path + "." + helper },
						missing:    missing,
					}
				}
			}
		}
	}
	return styles
}

// hasMethod reports whether a value of type t (or a pointer to it) has
// the method, declared or promoted, embedded interfaces included.
func hasMethod(t types.Type, from *types.Package, method string) bool {
	if t == nil {
		return false
	}
	obj, _, _ := types.LookupFieldOrMethod(t, true, from, method)
	_, ok := obj.(*types.Func)
	return ok
}

var routePattern = lazyregexp.New(`^(?:(?:GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS|CONNECT|TRACE) )?(/\S*)$`)

// routeTable maps each method name a route registration names to the
// paths it is registered on: the selectors (s.handler, m.handler) in a call
// or composite literal that also holds a route pattern literal.
func routeTable(p *pkg) map[string][]string {
	routes := map[string][]string{}
	for _, f := range p.files {
		collect := func(pattern string, nodes []ast.Expr) {
			for _, n := range nodes {
				ast.Inspect(n, func(child ast.Node) bool {
					sel, ok := child.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					if id, ok := sel.X.(*ast.Ident); ok && importedPath(p.info, id) == "" {
						routes[sel.Sel.Name] = append(routes[sel.Sel.Name], pattern)
					}
					return true
				})
			}
		}
		patternIn := func(nodes []ast.Expr) string {
			for _, n := range nodes {
				if kv, ok := n.(*ast.KeyValueExpr); ok {
					n = kv.Value
				}
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				if m := routePattern.FindStringSubmatch(strings.Trim(lit.Value, "\"`")); m != nil {
					return m[1]
				}
			}
			return ""
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.CallExpr:
				if pattern := patternIn(v.Args); pattern != "" {
					collect(pattern, v.Args)
				}
			case *ast.CompositeLit:
				if pattern := patternIn(v.Elts); pattern != "" {
					collect(pattern, v.Elts)
				}
			}
			return true
		})
	}
	return routes
}

// storeOnlyMethods are the methods of the rewritable receivers whose
// context parameter reaches only the store (directly, through ctx.Err(), or
// through another such method): the largest set closed under that rule.
func (l *loader) storeOnlyMethods(p *pkg, styles map[string]receiverStyle) map[*types.Func]ctxMethod {
	candidates := map[*types.Func]ctxMethod{}
	for _, f := range p.files {
		for _, d := range f.ast.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Recv == nil || len(fn.Recv.List) != 1 || len(fn.Recv.List[0].Names) != 1 {
				continue
			}
			if _, ok := styles[receiverType(fn.Recv.List[0].Type)]; !ok {
				continue
			}
			obj, ok := p.info.Defs[fn.Name].(*types.Func)
			if !ok {
				continue
			}
			params := obj.Type().(*types.Signature).Params()
			for i := 0; i < params.Len(); i++ {
				if isContextType(params.At(i).Type()) {
					candidates[obj] = ctxMethod{fn: fn, f: f, index: i, obj: params.At(i), recv: fn.Recv.List[0].Names[0].Name}
				}
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for key, m := range candidates {
			style := styles[receiverType(m.fn.Recv.List[0].Type)]
			if _, offending := l.contextUses(m.f, m.fn.Body, m.obj, m.recv, style.storeRoot(m.recv), candidates); offending != "" {
				delete(candidates, key)
				changed = true
			}
		}
	}
	return candidates
}

func isContextType(t types.Type) bool { return isNamed(t, "context", "Context") }

// contextUses checks every use of obj in body; it returns the store calls
// it reaches and the first use that is not one, printed.
func (l *loader) contextUses(f *file, body *ast.BlockStmt, obj types.Object, recv, storeRoot string, methods map[*types.Func]ctxMethod) (stores int, offending string) {
	parents := parentMap(body)
	ast.Inspect(body, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || f.pkg.info.Uses[id] != obj || offending != "" {
			return offending == ""
		}
		switch parent := parents[id].(type) {
		case *ast.SelectorExpr:
			if call, ok := parents[parent].(*ast.CallExpr); ok && parent.Sel.Name == "Err" && call.Fun == parent && len(call.Args) == 0 {
				return true
			}
			offending = l.print(parent)
		case *ast.CallExpr:
			index := -1
			for i, arg := range parent.Args {
				if arg == id {
					index = i
				}
			}
			sel, ok := parent.Fun.(*ast.SelectorExpr)
			if index < 0 || !ok {
				offending = l.print(parent.Fun)
				return false
			}
			x := l.print(sel.X)
			if x == storeRoot || strings.HasPrefix(x, storeRoot+".") {
				stores++
				return true
			}
			if xid, ok := sel.X.(*ast.Ident); ok && xid.Name == recv {
				if m, ok := methods[calleeOf(f.pkg.info, parent)]; ok && m.index == index {
					stores++
					return true
				}
			}
			offending = l.print(parent.Fun)
		default:
			offending = fmt.Sprintf("%s used as %T", obj.Name(), parent)
		}
		return offending == ""
	})
	return stores, offending
}

func parentMap(root ast.Node) map[ast.Node]ast.Node {
	parents := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		if len(stack) > 0 {
			parents[n] = stack[len(stack)-1]
		}
		stack = append(stack, n)
		return true
	})
	return parents
}

// requestContext: the parent holds a call x.Context() with no argument.
func requestContext(parent ast.Expr) bool {
	found := false
	ast.Inspect(parent, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && len(call.Args) == 0 {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Context" {
				if _, ok := sel.X.(*ast.Ident); ok {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func usesRequestContext(parent ast.Expr, request string) bool {
	found := false
	ast.Inspect(parent, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && len(call.Args) == 0 {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Context" {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == request {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

// handlerRequest is the *http.Request parameter of an http.HandlerFunc
// shaped declaration, or "".
func handlerRequest(f *file, fn *ast.FuncDecl) string {
	obj, ok := f.pkg.info.Defs[fn.Name].(*types.Func)
	if !ok {
		return ""
	}
	params := obj.Type().(*types.Signature).Params()
	if params.Len() != 2 || !isNamed(params.At(0).Type(), "net/http", "ResponseWriter") {
		return ""
	}
	ptr, ok := params.At(1).Type().(*types.Pointer)
	if !ok || !isNamed(ptr.Elem(), "net/http", "Request") || params.At(1).Name() == "" || params.At(1).Name() == "_" {
		return ""
	}
	return params.At(1).Name()
}

func isNamed(t types.Type, pkgPath, name string) bool {
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == pkgPath && named.Obj().Name() == name
}

// unusedContextImport is the import of context the rewrite leaves unused,
// or nil.
func (l *loader) unusedContextImport(f *file, rewritten []*ast.SelectorExpr) *ast.ImportSpec {
	gone := map[*ast.SelectorExpr]bool{}
	for _, sel := range rewritten {
		gone[sel] = true
	}
	used := false
	ast.Inspect(f.ast, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && !gone[sel] && importedPath(f.pkg.info, sel.X) == "context" {
			used = true
		}
		return !used
	})
	if used {
		return nil
	}
	for _, spec := range f.ast.Imports {
		if spec.Path.Value == `"context"` {
			return spec
		}
	}
	return nil
}

// lineSpan is the byte range of the import's whole line; a single
// parenthesis-less import declaration goes with its line.
func (l *loader) lineSpan(src []byte, f *ast.File, spec *ast.ImportSpec) (int, int) {
	start := l.fset.Position(spec.Pos()).Offset
	end := l.fset.Position(spec.End()).Offset
	for _, d := range f.Decls {
		if gen, ok := d.(*ast.GenDecl); ok && gen.Tok == token.IMPORT && !gen.Lparen.IsValid() && len(gen.Specs) == 1 && gen.Specs[0] == spec {
			start = l.fset.Position(gen.Pos()).Offset
		}
	}
	for start > 0 && src[start-1] != '\n' {
		start--
	}
	for end < len(src) && src[end] != '\n' {
		end++
	}
	if end < len(src) {
		end++
	}
	return start, end
}

// RunCodemod runs the codemod and prints its diff (or applies it), then a
// summary: how many sites were rewritten and how many refused, by reason.
func RunCodemod(root string, opts CodemodOptions, stdout, stderr io.Writer) int {
	result, err := Codemod(root, opts)
	if err != nil {
		fmt.Fprintln(stderr, "Timeout codemod failed:", err)
		return 1
	}
	files := make([]string, 0, len(result.After))
	for name := range result.After {
		files = append(files, name)
	}
	sort.Strings(files)
	for _, name := range files {
		if opts.Apply {
			if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), result.After[name], 0o644); err != nil { // #nosec G306 -- a source file of the repository, rewritten in place
				fmt.Fprintln(stderr, "Timeout codemod write failed:", err)
				return 1
			}
			continue
		}
		fmt.Fprint(stdout, UnifiedDiff(name, result.Before[name], result.After[name]))
	}
	if opts.ListRefusals {
		for _, r := range result.Refusals {
			detail := ""
			if r.Detail != "" {
				detail = " (" + r.Detail + ")"
			}
			fmt.Fprintf(stdout, "refused %s:%d: %s: %s: %s%s\n", r.File, r.Line, r.Function, r.Expr, r.Reason, detail)
		}
	}
	reasons := map[string]int{}
	for _, r := range result.Refusals {
		reasons[r.Reason]++
	}
	names := make([]string, 0, len(reasons))
	for name := range reasons {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if reasons[names[i]] != reasons[names[j]] {
			return reasons[names[i]] > reasons[names[j]]
		}
		return names[i] < names[j]
	})
	verb := "rewritable"
	if opts.Apply {
		verb = "rewritten"
	}
	fmt.Fprintf(stdout, "Timeout codemod: %d sites %s in %d files, %d refused\n", len(result.Rewrites), verb, len(files), len(result.Refusals))
	for _, name := range names {
		fmt.Fprintf(stdout, "  refused, %s: %d\n", name, reasons[name])
	}
	return 0
}

// UnifiedDiff renders the line changes between two versions of a file,
// without context lines (git apply --unidiff-zero applies it).
func UnifiedDiff(name string, before, after []byte) string {
	a, b := splitLines(before), splitLines(after)
	ops := diffLines(a, b)
	var out bytes.Buffer
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", name, name)
	i, j := 0, 0
	for k := 0; k < len(ops); {
		if ops[k] == '=' {
			i, j, k = i+1, j+1, k+1
			continue
		}
		startA, startB := i, j
		var removed, added []string
		for k < len(ops) && ops[k] != '=' {
			if ops[k] == '-' {
				removed = append(removed, a[i])
				i++
			} else {
				added = append(added, b[j])
				j++
			}
			k++
		}
		fmt.Fprintf(&out, "@@ -%s +%s @@\n", hunkRange(startA, len(removed)), hunkRange(startB, len(added)))
		for _, line := range removed {
			out.WriteString("-" + line + "\n")
		}
		for _, line := range added {
			out.WriteString("+" + line + "\n")
		}
	}
	return out.String()
}

func hunkRange(start, count int) string {
	if count == 0 {
		return fmt.Sprintf("%d,0", start)
	}
	if count == 1 {
		return fmt.Sprintf("%d", start+1)
	}
	return fmt.Sprintf("%d,%d", start+1, count)
}

func splitLines(src []byte) []string {
	s := strings.TrimSuffix(string(src), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// diffLines is Myers' shortest edit script over lines: '=' keeps a line,
// '-' removes one of a, '+' adds one of b.
func diffLines(a, b []string) []byte {
	n, m := len(a), len(b)
	max := n + m
	offset := max + 1
	v := make([]int, 2*max+2)
	var trace [][]int
	for d := 0; d <= max; d++ {
		snapshot := append([]int(nil), v...)
		trace = append(trace, snapshot)
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || k != d && v[offset+k-1] < v[offset+k+1] {
				x = v[offset+k+1]
			} else {
				x = v[offset+k-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x, y = x+1, y+1
			}
			v[offset+k] = x
			if x >= n && y >= m {
				return backtrack(trace, a, b, offset, d)
			}
		}
	}
	return nil
}

func backtrack(trace [][]int, a, b []string, offset, depth int) []byte {
	x, y := len(a), len(b)
	var ops []byte
	for d := depth; d > 0; d-- {
		v := trace[d]
		k := x - y
		var prevK int
		if k == -d || k != d && v[offset+k-1] < v[offset+k+1] {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := v[offset+prevK]
		prevY := prevX - prevK
		for x > prevX && y > prevY {
			ops = append(ops, '=')
			x, y = x-1, y-1
		}
		if x == prevX {
			ops = append(ops, '+')
		} else {
			ops = append(ops, '-')
		}
		x, y = prevX, prevY
	}
	for x > 0 && y > 0 {
		ops = append(ops, '=')
		x, y = x-1, y-1
	}
	for i, j := 0, len(ops)-1; i < j; i, j = i+1, j-1 {
		ops[i], ops[j] = ops[j], ops[i]
	}
	return ops
}
