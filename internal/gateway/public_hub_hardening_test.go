package gateway

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http/httptest"
	"strings"
	"testing"
)

// Request input never reaches the hub listings: the endpoints accept no
// query parameter and ignore every one, and headers change nothing. The
// response keeps JSON, nosniff and no-store.
func TestPublicHubIgnoresRequestInputAndKeepsSafeHeaders(t *testing.T) {
	s, _ := publicHubFixture(t)
	for _, path := range []string{"/v1/hub/mcp-servers", "/v1/hub/agents", "/v1/hub/skills"} {
		plain := adminGet(s, path, "")
		r := httptest.NewRequest("GET", path+"?id=docs'%20OR%201=1--&limit=-1&published=false&team=secret-team", nil)
		r.Header.Set("X-Forwarded-Host", "evil.example")
		r.Header.Set("Accept", "text/html")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 || w.Body.String() != plain.Body.String() {
			t.Fatal("request input changed a hub listing", path, w.Code, w.Body.String())
		}
		h := w.Header()
		if !strings.HasPrefix(h.Get("Content-Type"), "application/json") || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" {
			t.Fatal("hub response headers", path, h)
		}
	}
}

// Every statement in the hub store reader is a constant SQL literal with
// numbered parameters; nothing is concatenated or formatted into SQL.
func TestPublicHubStoreSQLIsConstantAndParameterized(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "../store/public_hub.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	statements := 0
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Query" && sel.Sel.Name != "QueryRow" && sel.Sel.Name != "Exec") || len(call.Args) < 2 {
			return true
		}
		statements++
		if lit, ok := call.Args[1].(*ast.BasicLit); !ok || lit.Kind != token.STRING {
			t.Errorf("SQL statement is not a constant literal: %T", call.Args[1])
		}
		return true
	})
	if statements < 6 {
		t.Fatal("expected the hub store statements", statements)
	}
}
