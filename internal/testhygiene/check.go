// Package testhygiene checks the Go tests themselves, statically, for the
// habits that let a suite pass without proving anything, or hang without
// saying why:
//
//   - sleeping to synchronize: every file's time.Sleep count is held to a
//     checked-in budget that may only shrink (scripts/test-sleep-budget.json);
//   - skipping on a missing service: a test that reads a service variable of
//     the owned fixture and skips (or returns) when it is empty passes in a
//     run where the fixture failed to provide it; such tests take the service
//     from internal/testservices, which fails instead while the fixture runs;
//   - assertion-less tests: a Test function that never reports a failure and
//     never hands its *testing.T to anything that could;
//   - a fake HTTP server that holds a request without a deadline: a handler
//     that waits on a channel (a bare receive, or a select with no deadline
//     case) keeps httptest.Server.Close waiting when the test fails before
//     the release, and the run ends at the package timeout without the
//     failure's message. Holds go through internal/testwait, bounded by the
//     test's context and a limit that names the request.
//
// It reads source only and never runs a test.
package testhygiene

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// BudgetFile is the checked-in sleep budget, relative to the repository root.
const BudgetFile = "scripts/test-sleep-budget.json"

// supportList names the test-support packages, whose non-test files are
// test code too (rule 10 of AGENTS.md).
const supportList = "scripts/test-support-packages.txt"

// servicesPackage is the one place allowed to read the fixture's service
// variables and decide between skipping and failing.
const servicesPackage = "internal/testservices"

// serviceVariables are the variables the owned fixture
// (scripts/with-test-services.py) sets for a test process; internal/testservices
// holds them as constants, and any of its members read with os.Getenv counts
// as one of them.
var serviceVariables = func(names ...string) map[string]bool {
	set := map[string]bool{}
	for _, name := range names {
		set[name] = true
	}
	return set
}("GATEWAY_TEST_DATABASE_URL", "GATEWAY_TEST_REDIS_URL", "GATEWAY_TEST_MEMCACHED_ADDRESS",
	"GATEWAY_TEST_CLICKHOUSE_ADDRESS", "GATEWAY_TEST_CLICKHOUSE_USER", "GATEWAY_TEST_CLICKHOUSE_PASSWORD")

// HoldMessage is the finding for a handler that waits without a deadline;
// it names the fix.
const HoldMessage = "fake HTTP server holds the request without a deadline: use testwait.Hold or testwait.Gone, or bound the select with testwait.NewDeadline (`defer d.Stop()`, `case <-d.C:`; internal/testwait), so a stuck test fails in seconds naming the request instead of hanging until the package timeout"

// failureMethods report a failure on a *testing.T; Run delegates to a
// subtest, which is checked through its own function literal.
var failureMethods = map[string]bool{
	"Error": true, "Errorf": true, "Fatal": true, "Fatalf": true, "Fail": true, "FailNow": true,
}

// Finding is one violation, with the file relative to the root.
type Finding struct {
	File    string
	Line    int
	Message string
}

func (f Finding) String() string {
	if f.Line == 0 {
		return f.File + ": " + f.Message
	}
	return f.File + ":" + strconv.Itoa(f.Line) + ": " + f.Message
}

// Report is the result of one scan.
type Report struct {
	Findings []Finding
	// Sleeps is every scanned file's time.Sleep count, files with none
	// omitted.
	Sleeps map[string]int
	Files  int
}

// Tree scans every Go test file under root, plus the files of the listed
// test-support packages, and compares the sleep counts with budget.
func Tree(root string, budget map[string]int) (Report, error) {
	support, err := supportPackages(root)
	if err != nil {
		return Report{}, err
	}
	// Files are read through the root, so a link the walk meets cannot lead
	// the read outside the tree being checked.
	tree, err := os.OpenRoot(root)
	if err != nil {
		return Report{}, err
	}
	defer tree.Close()
	report := Report{Sleeps: map[string]int{}}
	err = filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		base := entry.Name()
		if entry.IsDir() {
			if name != root && (strings.HasPrefix(base, ".") || base == "node_modules" || base == "testdata" || base == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(base, ".go") {
			return nil
		}
		local, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(local)
		isTest := strings.HasSuffix(base, "_test.go")
		if !isTest && !support[path.Dir(rel)] {
			return nil
		}
		src, err := tree.ReadFile(local)
		if err != nil {
			return err
		}
		sleeps, findings, err := Source(rel, src)
		if err != nil {
			return err
		}
		report.Files++
		if sleeps > 0 {
			report.Sleeps[rel] = sleeps
		}
		report.Findings = append(report.Findings, findings...)
		return nil
	})
	if err != nil {
		return Report{}, err
	}
	report.Findings = append(report.Findings, CompareBudget(report.Sleeps, budget)...)
	sort.Slice(report.Findings, func(i, j int) bool {
		a, b := report.Findings[i], report.Findings[j]
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	return report, nil
}

func supportPackages(root string) (map[string]bool, error) {
	data, err := os.ReadFile(filepath.Join(root, supportList)) // #nosec G304 -- a fixed file of the repository the tool checks
	if err != nil {
		return nil, fmt.Errorf("test-support package list: %w", err)
	}
	packages := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			packages[line] = true
		}
	}
	if len(packages) == 0 {
		return nil, errors.New("test-support package list is empty")
	}
	return packages, nil
}

// CompareBudget holds every file to its budget exactly: more sleeps fail,
// and so do fewer, until the budget is lowered to match, so a removed
// sleep can never be spent again elsewhere in the file.
func CompareBudget(sleeps, budget map[string]int) []Finding {
	var findings []Finding
	for file, count := range sleeps {
		allowed := budget[file]
		if count > allowed {
			findings = append(findings, Finding{File: file, Message: fmt.Sprintf("time.Sleep budget exceeded: %d calls, budget %d (%s); wait on the condition instead (testing/synctest, a channel, bounded polling)", count, allowed, BudgetFile)})
		}
	}
	for file, allowed := range budget {
		count := sleeps[file]
		if allowed <= 0 {
			findings = append(findings, Finding{File: file, Message: fmt.Sprintf("invalid budget entry %d in %s", allowed, BudgetFile)})
		} else if count < allowed {
			findings = append(findings, Finding{File: file, Message: fmt.Sprintf("time.Sleep budget not lowered: %d calls, budget %d; run go run ./cmd/testhygiene -lower to shrink %s", count, allowed, BudgetFile)})
		}
	}
	return findings
}

// ReadBudget parses the budget file: a JSON object from file to count.
func ReadBudget(root string) (map[string]int, error) {
	data, err := os.ReadFile(filepath.Join(root, BudgetFile)) // #nosec G304 -- a fixed file of the repository the tool checks
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	budget := map[string]int{}
	if err := decoder.Decode(&budget); err != nil {
		return nil, fmt.Errorf("%s: %w", BudgetFile, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("%s: data after the budget object", BudgetFile)
	}
	return budget, nil
}

// EncodeBudget renders a budget the way the file is kept: sorted keys,
// one file per line.
func EncodeBudget(sleeps map[string]int) []byte {
	files := make([]string, 0, len(sleeps))
	for file, count := range sleeps {
		if count > 0 {
			files = append(files, file)
		}
	}
	sort.Strings(files)
	var out bytes.Buffer
	out.WriteString("{\n")
	for i, file := range files {
		key, _ := json.Marshal(file)
		fmt.Fprintf(&out, "  %s: %d", key, sleeps[file])
		if i < len(files)-1 {
			out.WriteString(",")
		}
		out.WriteString("\n")
	}
	out.WriteString("}\n")
	return out.Bytes()
}

// Source checks one file and returns its time.Sleep count and its
// service-skip and assertion findings.
func Source(name string, src []byte) (int, []Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		return 0, nil, err
	}
	imports := importNames(file)
	sleeps := 0
	if timeName, ok := imports["time"]; ok {
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sleep" {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == timeName {
					sleeps++
				}
				return false
			}
			// A dot import makes it a bare Sleep.
			if ident, ok := n.(*ast.Ident); ok && timeName == "." && ident.Name == "Sleep" {
				sleeps++
			}
			return true
		})
	}
	var findings []Finding
	for _, pos := range handlerHolds(file, imports) {
		findings = append(findings, Finding{File: name, Line: fset.Position(pos).Line, Message: HoldMessage})
	}
	inServices := path.Dir(filepath.ToSlash(name)) == servicesPackage
	scope := newServiceScope(file, imports)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if !inServices {
			for _, pos := range serviceSkips(fn, scope) {
				findings = append(findings, Finding{File: name, Line: fset.Position(pos).Line, Message: "skips or returns when a service of the owned fixture is unset: take it from internal/testservices, which fails instead while the fixture runs"})
			}
		}
		if strings.HasSuffix(name, "_test.go") && isTestFunc(fn, imports) && !asserts(fn, imports) {
			findings = append(findings, Finding{File: name, Line: fset.Position(fn.Pos()).Line, Message: fn.Name.Name + " has no assertion: it never reports a failure and never passes its *testing.T to a helper that could"})
		}
	}
	return sleeps, findings, nil
}

// importNames maps an import path to its local name in the file.
func importNames(file *ast.File) map[string]string {
	names := map[string]string{}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(importPath)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		names[importPath] = name
	}
	return names
}

func isTestFunc(fn *ast.FuncDecl, imports map[string]string) bool {
	name := fn.Name.Name
	if fn.Recv != nil || !strings.HasPrefix(name, "Test") || name == "TestMain" {
		return false
	}
	if rest := strings.TrimPrefix(name, "Test"); rest != "" && rest[0] >= 'a' && rest[0] <= 'z' {
		return false
	}
	params := fn.Type.Params.List
	return len(params) == 1 && isTestingT(params[0].Type, imports)
}

func isTestingT(expr ast.Expr, imports map[string]string) bool {
	star, ok := expr.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "T" {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == imports["testing"]
}

// asserts reports whether the test, or any function literal inside it that
// takes a *testing.T, reports a failure, hands a *testing.T to a call (a
// helper or an assertion library may fail it), or panics explicitly.
func asserts(fn *ast.FuncDecl, imports map[string]string) bool {
	testers := map[string]bool{}
	for _, name := range fn.Type.Params.List[0].Names {
		if name.Name != "_" {
			testers[name.Name] = true
		}
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			for _, field := range lit.Type.Params.List {
				if isTestingT(field.Type, imports) {
					for _, name := range field.Names {
						testers[name.Name] = true
					}
				}
			}
		}
		return true
	})
	// A *testing.T used other than as a method receiver (passed to a call,
	// stored in a struct, assigned) is handed to code that may fail it.
	receivers := map[*ast.Ident]bool{}
	params := map[*ast.Ident]bool{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.SelectorExpr:
			if x, ok := e.X.(*ast.Ident); ok {
				receivers[x] = true
			}
		case *ast.Field:
			for _, name := range e.Names {
				params[name] = true
			}
		}
		return true
	})
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch e := n.(type) {
		case *ast.CallExpr:
			if ident, ok := e.Fun.(*ast.Ident); ok && ident.Name == "panic" {
				found = true
			}
			if sel, ok := e.Fun.(*ast.SelectorExpr); ok {
				if x, ok := sel.X.(*ast.Ident); ok && testers[x.Name] && failureMethods[sel.Sel.Name] {
					found = true
				}
			}
		case *ast.Ident:
			if testers[e.Name] && !receivers[e] && !params[e] {
				found = true
			}
		}
		return !found
	})
	return found
}

// serviceScope tracks, for one file or one function in it, what reads a
// service variable of the owned fixture: names holding a variable's name,
// variables holding a read's result, and same-file functions whose body
// reads one.
type serviceScope struct {
	osName, servicesName string
	hasServices          bool
	names, tainted       map[string]bool
	readers              map[string]bool
}

func newServiceScope(file *ast.File, imports map[string]string) *serviceScope {
	osName, hasOS := imports["os"]
	if !hasOS {
		osName = ""
	}
	servicesName, hasServices := imports["github.com/m7gtw/gateway/"+servicesPackage]
	scope := &serviceScope{osName: osName, servicesName: servicesName, hasServices: hasServices,
		names: map[string]bool{}, tainted: map[string]bool{}, readers: map[string]bool{}}
	// Package-level constants and variables, then the functions that read,
	// twice so a reader of a reader counts.
	for range 2 {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if value, ok := spec.(*ast.ValueSpec); ok {
						scope.assign(identExprs(value.Names), value.Values)
					}
				}
			case *ast.FuncDecl:
				if d.Body != nil && d.Type.Results != nil && scope.mentions(d.Body) {
					scope.readers[d.Name.Name] = true
				}
			}
		}
	}
	return scope
}

func identExprs(names []*ast.Ident) []ast.Expr {
	exprs := make([]ast.Expr, len(names))
	for i, name := range names {
		exprs[i] = name
	}
	return exprs
}

func (s *serviceScope) clone() *serviceScope {
	c := *s
	c.names, c.tainted = maps.Clone(s.names), maps.Clone(s.tainted)
	return &c
}

func (s *serviceScope) isName(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.BasicLit:
		value, err := strconv.Unquote(e.Value)
		return e.Kind == token.STRING && err == nil && serviceVariables[value]
	case *ast.SelectorExpr:
		x, ok := e.X.(*ast.Ident)
		return s.hasServices && ok && x.Name == s.servicesName
	case *ast.Ident:
		return s.names[e.Name]
	case *ast.ParenExpr:
		return s.isName(e.X)
	}
	return false
}

func (s *serviceScope) isRead(n ast.Node) bool {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return false
	}
	if ident, ok := call.Fun.(*ast.Ident); ok {
		return s.readers[ident.Name]
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) != 1 || (sel.Sel.Name != "Getenv" && sel.Sel.Name != "LookupEnv") {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && s.osName != "" && x.Name == s.osName && s.isName(call.Args[0])
}

func (s *serviceScope) mentions(node ast.Node) bool {
	if node == nil {
		return false
	}
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if found {
			return false
		}
		if ident, ok := n.(*ast.Ident); ok && s.tainted[ident.Name] {
			found = true
		}
		if s.isRead(n) {
			found = true
		}
		return !found
	})
	return found
}

func (s *serviceScope) assign(lhs, rhs []ast.Expr) {
	if len(rhs) == 0 {
		return
	}
	for i, left := range lhs {
		ident, ok := left.(*ast.Ident)
		if !ok || ident.Name == "_" {
			continue
		}
		value := rhs[0]
		if len(rhs) == len(lhs) {
			value = rhs[i]
		}
		if s.isName(value) {
			s.names[ident.Name] = true
		}
		if s.mentions(value) {
			s.tainted[ident.Name] = true
		}
	}
}

// serviceSkips finds Skip calls, and bare returns of a Test function,
// guarded by an if or switch whose condition reads a service variable of the
// owned fixture: directly, through a variable assigned from such a read, or
// through a same-file function that reads one.
func serviceSkips(fn *ast.FuncDecl, file *serviceScope) []token.Pos {
	scope := file.clone()
	// Two passes reach a variable copied from a tainted one.
	for range 2 {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch s := n.(type) {
			case *ast.AssignStmt:
				scope.assign(s.Lhs, s.Rhs)
			case *ast.ValueSpec:
				scope.assign(identExprs(s.Names), s.Values)
			}
			return true
		})
	}
	isTest := strings.HasPrefix(fn.Name.Name, "Test") && fn.Recv == nil
	var positions []token.Pos
	var walk func(node ast.Node, guarded, topLevel bool)
	walkIf := func(s *ast.IfStmt, guarded, topLevel bool) {
		for s != nil {
			if s.Init != nil {
				walk(s.Init, guarded, topLevel)
			}
			guarded = guarded || scope.mentions(s.Init) || scope.mentions(s.Cond)
			walk(s.Body, guarded, topLevel)
			next, _ := s.Else.(*ast.IfStmt)
			if block, ok := s.Else.(*ast.BlockStmt); ok {
				walk(block, guarded, topLevel)
			}
			s = next
		}
	}
	walkSwitch := func(s *ast.SwitchStmt, guarded, topLevel bool) {
		if s.Init != nil {
			walk(s.Init, guarded, topLevel)
		}
		guarded = guarded || scope.mentions(s.Init) || scope.mentions(s.Tag)
		for _, stmt := range s.Body.List {
			clause := stmt.(*ast.CaseClause)
			caseGuarded := guarded
			for _, expr := range clause.List {
				caseGuarded = caseGuarded || scope.mentions(expr)
			}
			for _, body := range clause.Body {
				walk(body, caseGuarded, topLevel)
			}
		}
	}
	walk = func(node ast.Node, guarded, topLevel bool) {
		ast.Inspect(node, func(n ast.Node) bool {
			switch s := n.(type) {
			case *ast.IfStmt:
				walkIf(s, guarded, topLevel)
				return false
			case *ast.SwitchStmt:
				walkSwitch(s, guarded, topLevel)
				return false
			case *ast.FuncLit:
				// A closure's return leaves the closure, not the test.
				walk(s.Body, guarded, false)
				return false
			case *ast.ReturnStmt:
				if guarded && topLevel && isTest && len(s.Results) == 0 {
					positions = append(positions, s.Pos())
				}
			case *ast.CallExpr:
				if sel, ok := s.Fun.(*ast.SelectorExpr); ok && guarded {
					switch sel.Sel.Name {
					case "Skip", "Skipf", "SkipNow":
						positions = append(positions, s.Pos())
					}
				}
			}
			return true
		})
	}
	walk(fn.Body, false, true)
	return positions
}

// handlerParams returns the request parameter's name when the function has
// the shape of an HTTP handler, func(http.ResponseWriter, *http.Request).
func handlerParams(fn *ast.FuncType, imports map[string]string) (string, bool) {
	httpName, ok := imports["net/http"]
	if !ok || fn.Params == nil {
		return "", false
	}
	var types []ast.Expr
	var names []string
	for _, field := range fn.Params.List {
		if len(field.Names) == 0 {
			types, names = append(types, field.Type), append(names, "")
		}
		for _, name := range field.Names {
			types, names = append(types, field.Type), append(names, name.Name)
		}
	}
	if len(types) != 2 {
		return "", false
	}
	isHTTP := func(expr ast.Expr, name string) bool {
		sel, ok := expr.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != name {
			return false
		}
		x, ok := sel.X.(*ast.Ident)
		return ok && x.Name == httpName
	}
	star, ok := types[1].(*ast.StarExpr)
	if !ok || !isHTTP(types[0], "ResponseWriter") || !isHTTP(star.X, "Request") {
		return "", false
	}
	return names[1], true
}

// handlerHolds finds, in every function with a handler's shape, the places
// where it waits on a channel with no deadline: a receive outside a select,
// and a select without a default whose cases include no deadline. Code a
// handler starts in another goroutine, or keeps in a nested function, does
// not hold the request.
func handlerHolds(file *ast.File, imports map[string]string) []token.Pos {
	var positions []token.Pos
	timeName := imports["time"]
	// deadline reports whether a received expression ends by itself: a
	// timer (a testwait.Deadline's C among them), or the context of something
	// other than the request (the test's, which ends before its cleanups).
	deadline := func(expr ast.Expr, request string) bool {
		for {
			paren, ok := expr.(*ast.ParenExpr)
			if !ok {
				break
			}
			expr = paren.X
		}
		if sel, ok := expr.(*ast.SelectorExpr); ok {
			return sel.Sel.Name == "C"
		}
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		if x, ok := sel.X.(*ast.Ident); ok {
			if timeName != "" && x.Name == timeName && sel.Sel.Name == "After" {
				return true
			}
		}
		// X.Context().Done() of anything but the request.
		if sel.Sel.Name != "Done" {
			return false
		}
		inner, ok := sel.X.(*ast.CallExpr)
		if !ok {
			return false
		}
		context, ok := inner.Fun.(*ast.SelectorExpr)
		if !ok || context.Sel.Name != "Context" {
			return false
		}
		owner, ok := context.X.(*ast.Ident)
		return ok && owner.Name != request
	}
	received := func(stmt ast.Stmt) ast.Expr {
		var expr ast.Expr
		switch s := stmt.(type) {
		case *ast.ExprStmt:
			expr = s.X
		case *ast.AssignStmt:
			if len(s.Rhs) == 1 {
				expr = s.Rhs[0]
			}
		}
		if unary, ok := expr.(*ast.UnaryExpr); ok && unary.Op == token.ARROW {
			return unary.X
		}
		return nil
	}
	var scan func(node ast.Node, request string)
	scan = func(node ast.Node, request string) {
		ast.Inspect(node, func(n ast.Node) bool {
			switch e := n.(type) {
			case *ast.FuncLit, *ast.GoStmt:
				return false
			case *ast.SelectStmt:
				bounded := false
				for _, clause := range e.Body.List {
					comm := clause.(*ast.CommClause)
					if comm.Comm == nil {
						bounded = true
					} else if expr := received(comm.Comm); expr != nil && deadline(expr, request) {
						bounded = true
					}
				}
				if !bounded {
					positions = append(positions, e.Pos())
				}
				for _, clause := range e.Body.List {
					for _, stmt := range clause.(*ast.CommClause).Body {
						scan(stmt, request)
					}
				}
				return false
			case *ast.UnaryExpr:
				if e.Op == token.ARROW && !deadline(e.X, request) {
					positions = append(positions, e.Pos())
				}
			}
			return true
		})
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.FuncLit:
			if request, ok := handlerParams(e.Type, imports); ok {
				scan(e.Body, request)
			}
		case *ast.FuncDecl:
			if request, ok := handlerParams(e.Type, imports); ok && e.Body != nil {
				scan(e.Body, request)
			}
		}
		return true
	})
	return positions
}
