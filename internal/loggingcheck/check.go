// Package loggingcheck checks explicit HTTP failure ownership in gateway code.
// It is a syntactic admission check, not a whole-program logging proof.
package loggingcheck

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type Finding struct {
	File, Function, Rule string
	Line                 int
}

func (f Finding) String() string {
	return fmt.Sprintf("%s:%d: %s: %s", f.File, f.Line, f.Function, f.Rule)
}

// Source checks one production Go file. Test snippets use the same parser.
// Reviewed annotations must be immediately adjacent to the response call;
// an annotation on another branch or a whole function does not grant a waiver.
func Source(name string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	httpNames := map[string]bool{}
	for _, spec := range file.Imports {
		if spec.Path.Value == `"net/http"` {
			alias := "http"
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			httpNames[alias] = true
		}
	}
	annotations := map[int]string{}
	for _, group := range file.Comments {
		for _, comment := range group.List {
			text := strings.TrimSpace(strings.TrimPrefix(comment.Text, "//"))
			if strings.HasPrefix(text, "gateway:problem-") {
				annotations[fset.Position(comment.End()).Line] = text
			}
		}
	}
	var findings []Finding
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		serverVars := map[string]bool{}
		if fn.Recv != nil {
			for _, field := range fn.Recv.List {
				if isServer(field.Type) {
					for _, id := range field.Names {
						serverVars[id.Name] = true
					}
				}
			}
		}
		for _, field := range fn.Type.Params.List {
			if isServer(field.Type) {
				for _, id := range field.Names {
					serverVars[id.Name] = true
				}
			}
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			pos := fset.Position(call.Pos())
			add := func(rule string) {
				findings = append(findings, Finding{name, fn.Name.Name, rule, pos.Line})
			}
			name, statusArg, causeArg := writer(call, httpNames, serverVars)
			if causeArg >= 0 {
				if len(call.Args) <= causeArg || isNil(call.Args[causeArg]) {
					add("failure helper requires an explicit non-nil cause")
				}
				if statusArg == -1 {
					return true
				}
			}
			if statusArg == -1 || statusArg >= 0 && len(call.Args) <= statusArg {
				return true
			}
			status, known := 0, false
			if statusArg >= 0 {
				status, known = statusValue(call.Args[statusArg], httpNames)
			}
			if known && (status < 100 || status > 599) {
				add("invalid HTTP response status")
				return true
			}
			if known && status < 500 {
				return true
			}
			annotation := annotations[pos.Line-1]
			if annotation == "" {
				annotation = annotations[fset.Position(call.End()).Line]
			}
			if !validAnnotation(annotation, known && status >= 500) {
				add(name + " server/dynamic status needs a failure helper or adjacent reviewed policy/log/client ownership")
			}
			return true
		})
	}
	return findings, nil
}

func isNil(e ast.Expr) bool {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name == "nil"
	case *ast.ParenExpr:
		return isNil(v.X)
	case *ast.CallExpr:
		if len(v.Args) == 1 {
			if id, ok := v.Fun.(*ast.Ident); ok && (id.Name == "error" || id.Name == "any") {
				return isNil(v.Args[0])
			}
			if _, ok := v.Fun.(*ast.ParenExpr); ok {
				return isNil(v.Args[0])
			}
		}
	}
	return false
}

func isServer(e ast.Expr) bool {
	if p, ok := e.(*ast.StarExpr); ok {
		if id, ok := p.X.(*ast.Ident); ok {
			return id.Name == "Server"
		}
	}
	return false
}

// statusArg is zero based. A causeArg is checked at its fixed signature
// position, so optional slog attributes cannot hide a nil error argument.
func writer(call *ast.CallExpr, httpNames, serverVars map[string]bool) (name string, statusArg, causeArg int) {
	statusArg, causeArg = -1, -1
	switch f := call.Fun.(type) {
	case *ast.Ident:
		switch f.Name {
		case "problem", "writeManagedJSON", "scimError":
			return f.Name, 1, -1
		case "writeUpstreamProblem":
			return f.Name, -2, 2
		}
	case *ast.SelectorExpr:
		if id, ok := f.X.(*ast.Ident); ok && serverVars[id.Name] {
			switch f.Sel.Name {
			case "fail", "failCtx":
				return f.Sel.Name, -1, 5
			case "failAs":
				return f.Sel.Name, -1, 6
			case "failWith":
				return f.Sel.Name, -1, 7
			case "scimFailure":
				return f.Sel.Name, -1, 4
			}
		}
		switch f.Sel.Name {
		case "WriteHeader":
			return "WriteHeader", 0, -1
		case "WriteManagedJSON":
			// The same writer from its shared home (corekit.WriteManagedJSON).
			return "writeManagedJSON", 1, -1
		case "Error":
			if id, ok := f.X.(*ast.Ident); ok && httpNames[id.Name] {
				return "http.Error", 2, -1
			}
		}
	}
	return "", -1, -1
}

func validAnnotation(raw string, server bool) bool {
	parts := strings.Fields(raw)
	if len(parts) < 3 { // A category alone is not an explanation.
		return false
	}
	switch parts[0] {
	case "gateway:problem-policy", "gateway:problem-logged":
		return true
	case "gateway:problem-client":
		return !server
	}
	return false
}

func statusValue(e ast.Expr, httpNames map[string]bool) (int, bool) {
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind == token.INT {
			n, err := strconv.ParseInt(v.Value, 0, 32)
			return int(n), err == nil
		}
	case *ast.ParenExpr:
		return statusValue(v.X, httpNames)
	case *ast.CallExpr:
		if id, ok := v.Fun.(*ast.Ident); ok && len(v.Args) == 1 {
			switch id.Name {
			case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64":
				return statusValue(v.Args[0], httpNames)
			}
		}
	case *ast.UnaryExpr:
		n, ok := statusValue(v.X, httpNames)
		if ok && v.Op == token.SUB {
			return -n, true
		}
		if ok && v.Op == token.ADD {
			return n, true
		}
	case *ast.BinaryExpr:
		left, lok := statusValue(v.X, httpNames)
		right, rok := statusValue(v.Y, httpNames)
		if lok && rok {
			switch v.Op {
			case token.ADD:
				return left + right, true
			case token.SUB:
				return left - right, true
			}
		}
	case *ast.SelectorExpr:
		if id, ok := v.X.(*ast.Ident); ok && httpNames[id.Name] {
			if n, ok := httpStatuses[v.Sel.Name]; ok {
				return n, true
			}
		}
	}
	return 0, false
}

// Unknown expressions are deliberately reviewed, not assumed to be client
// errors. This table covers the standard net/http constants used by the app.
var httpStatuses = map[string]int{
	"StatusContinue": 100, "StatusSwitchingProtocols": 101,
	"StatusOK": 200, "StatusCreated": 201, "StatusAccepted": 202, "StatusNoContent": 204, "StatusPartialContent": 206,
	"StatusMovedPermanently": 301, "StatusFound": 302, "StatusSeeOther": 303, "StatusNotModified": 304, "StatusTemporaryRedirect": 307, "StatusPermanentRedirect": 308,
	"StatusBadRequest": 400, "StatusUnauthorized": 401, "StatusForbidden": 403, "StatusNotFound": 404, "StatusMethodNotAllowed": 405,
	"StatusRequestTimeout": 408, "StatusConflict": 409, "StatusGone": 410, "StatusLengthRequired": 411, "StatusPreconditionFailed": 412,
	"StatusRequestEntityTooLarge": 413, "StatusUnsupportedMediaType": 415, "StatusUnprocessableEntity": 422, "StatusTooManyRequests": 429,
	"StatusInternalServerError": 500, "StatusNotImplemented": 501, "StatusBadGateway": 502, "StatusServiceUnavailable": 503, "StatusGatewayTimeout": 504,
	"StatusHTTPVersionNotSupported": 505, "StatusVariantAlsoNegotiates": 506, "StatusInsufficientStorage": 507, "StatusLoopDetected": 508, "StatusNotExtended": 510, "StatusNetworkAuthenticationRequired": 511,
}

// Tree scans only the executable gateway boundaries (the Enterprise
// modules under ee/ included), never tests, vendor
// code or ignored manual probes. Diagnostics contain locations, not payloads.
func Tree(root string) ([]Finding, error) {
	var findings []Finding
	for _, dir := range []string{"internal/gateway", "cmd/gateway", "ee"} {
		// A tree without the Enterprise modules has no ee/ to scan.
		if _, err := os.Stat(filepath.Join(root, dir)); dir == "ee" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			name, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			src, err := fs.ReadFile(os.DirFS(root), filepath.ToSlash(name))
			if err != nil {
				return err
			}
			found, err := Source(filepath.ToSlash(name), src)
			findings = append(findings, found...)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		return findings[i].Line < findings[j].Line
	})
	return findings, nil
}
