package gateway

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// The store-less backends exist only in test code. Product code may
// declare the seams and fill the two fields from their hooks, never define a
// backend or assign one otherwise, so the binary has PostgreSQL as its one
// backend for the chat cache and the realtime session limit.
func TestStoreLessBackendsAreTestOnly(t *testing.T) {
	hooks := map[string]bool{"newStoreLessSemanticCache": true, "newStoreLessRealtimeLeases": true}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	signature := func(fields *ast.FieldList) string {
		if fields == nil {
			return ""
		}
		var parts []string
		for _, field := range fields.List {
			for range max(1, len(field.Names)) {
				parts = append(parts, types.ExprString(field.Type))
			}
		}
		return strings.Join(parts, ",")
	}
	methods := map[string]map[string]string{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.AssignStmt:
				for i, left := range n.Lhs {
					switch target := left.(type) {
					case *ast.Ident:
						if hooks[target.Name] {
							t.Fatal(name, "fills a store-less hook in product code")
						}
					case *ast.SelectorExpr:
						if target.Sel.Name != "semanticMem" && target.Sel.Name != "storeLess" {
							continue
						}
						call, ok := n.Rhs[min(i, len(n.Rhs)-1)].(*ast.CallExpr)
						if !ok {
							t.Fatal(name, "assigns a store-less backend outside its hook")
						}
						if hook, isIdent := call.Fun.(*ast.Ident); !isIdent || !hooks[hook.Name] {
							t.Fatal(name, "assigns a store-less backend outside its hook")
						}
					}
				}
			case *ast.KeyValueExpr:
				// A composite literal such as Server{semanticMem: ...}.
				if key, ok := n.Key.(*ast.Ident); ok && (key.Name == "semanticMem" || key.Name == "storeLess") {
					call, ok := n.Value.(*ast.CallExpr)
					if !ok {
						t.Fatal(name, "assigns a store-less backend outside its hook")
					}
					if hook, isIdent := call.Fun.(*ast.Ident); !isIdent || !hooks[hook.Name] {
						t.Fatal(name, "assigns a store-less backend outside its hook")
					}
				}
			case *ast.FuncDecl:
				if n.Recv == nil || len(n.Recv.List) != 1 {
					return true
				}
				receiver := strings.TrimPrefix(types.ExprString(n.Recv.List[0].Type), "*")
				if methods[receiver] == nil {
					methods[receiver] = map[string]string{}
				}
				methods[receiver][n.Name.Name] = signature(n.Type.Params) + "->" + signature(n.Type.Results)
			}
			return true
		})
	}
	for receiver, set := range methods {
		if set["acquire"] == "string,int->func(),bool" {
			t.Fatal(receiver, "is a store-less realtime lease backend in product code")
		}
		if set["purge"] == "string->int64" && set["counts"] == "time.Time->map[string]int64" {
			t.Fatal(receiver, "is a store-less chat cache in product code")
		}
	}
}

// Without a store and without a test backend (the binary's state if it ever
// ran without PostgreSQL), the chat cache bypasses and realtime refuses: no
// silent per-process fallback.
func TestStoreLessServerWithoutTestBackendsHasNoFallback(t *testing.T) {
	s := fixture(t)
	s.semanticMem = nil
	s.realtimeState.storeLess = nil
	sess := &semanticSession{}
	if s.semanticLookup(t.Context(), sess, nil) {
		t.Fatal("chat cache answered without a backend")
	}

	w := httptest.NewRecorder()
	release, ok := s.acquireRealtimeLease(w, httptest.NewRequest("GET", "/v1/realtime", nil), "session", "key", 1)
	if ok || release != nil || w.Code != 503 || !strings.Contains(w.Body.String(), "realtime_session_limit_unavailable") {
		t.Fatal("realtime without a backend", w.Code, w.Body.String())
	}
}

// The cache admin reports and purges only a backend that exists: with none it
// says so (503), instead of a purge of zero entries that confirms nothing.
func TestSemanticCacheAdminWithoutBackendIsUnavailable(t *testing.T) {
	s, cookie := adminFixture(t)
	// Console flags validate against a database URL; none is opened here.
	t.Setenv("STORE_LESS_UNOPENED_DATABASE_URL", "postgres://unopened.invalid/gateway")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Storage.DatabaseURLEnv = "STORE_LESS_UNOPENED_DATABASE_URL" })
	enableSemanticCache(t, s, semanticPolicy())
	if got := adminGet(s, "/api/admin/semantic-cache", cookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"backend":"memory"`) {
		t.Fatal("test backend status", got.Code, got.Body.String())
	}
	s.semanticMem = nil
	if got := adminGet(s, "/api/admin/semantic-cache", cookie); got.Code != 503 || !strings.Contains(got.Body.String(), "cache_unavailable") {
		t.Fatal("status without a backend", got.Code, got.Body.String())
	}
}

// With no backend the chat cache does not even apply: the request goes
// upstream without an embedding call and without a cache verdict.
func TestSemanticCacheWithoutBackendDoesNotEmbed(t *testing.T) {
	f := semanticCacheFixture(t, semanticPolicy())
	f.s.semanticMem = nil
	for range 2 {
		got := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function")))
		if got.Code != 200 || got.Header().Get("X-Gateway-Cache") != "" {
			t.Fatal("chat without a cache backend", got.Code, got.Header().Get("X-Gateway-Cache"))
		}
	}
	if f.embeddings.Load() != 0 || f.chats.Load() != 2 {
		t.Fatal("embedding calls without a cache backend", f.embeddings.Load(), f.chats.Load())
	}
}
