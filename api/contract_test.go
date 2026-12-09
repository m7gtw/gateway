package api_test

import (
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gateway"
	"go.yaml.in/yaml/v3"
)

func TestDocumentedOperationsAreRouted(t *testing.T) {
	b, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		OpenAPI string                          `yaml:"openapi"`
		Paths   map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.OpenAPI != "3.1.0" {
		t.Fatalf("OpenAPI version = %q", spec.OpenAPI)
	}
	features := map[string]bool{}
	for _, feature := range config.FeatureCatalog {
		features[feature.ID] = true
	}
	// A different callback host makes start fail locally before discovery. This
	// route-parity test must never contact an identity provider or use secrets.
	c := &config.Config{Features: features, Admin: config.Admin{OIDC: &config.OIDC{RedirectURL: "https://gateway.example.test/api/v1/admin/auth/oidc/callback"}}}
	h := gateway.New(c, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	seen := map[string]bool{}
	for path, methods := range spec.Paths {
		for method, node := range methods {
			if method == "parameters" {
				continue
			}
			var operation struct {
				OperationID string         `yaml:"operationId"`
				Responses   map[string]any `yaml:"responses"`
			}
			if err := node.Decode(&operation); err != nil {
				t.Fatal(err)
			}
			if operation.OperationID == "" || seen[operation.OperationID] {
				t.Fatalf("missing or duplicate operationId: %s %s", method, path)
			}
			seen[operation.OperationID] = true
			if len(operation.Responses) == 0 {
				t.Fatalf("missing responses: %s %s", method, path)
			}
			requestPath := strings.ReplaceAll(path, "{model}", "public")
			// The Code Assist route is RPC-style: {call} is v1internal:{method}
			// and only a method the route serves reaches its handler.
			requestPath = strings.NewReplacer("/code-assist/{call}", "/code-assist/v1internal:loadCodeAssist", "/operations/{operation}", "/operations/op-1").Replace(requestPath)
			if strings.Contains(path, ":streamGenerateContent") {
				requestPath += "?alt=sse"
			}
			r := httptest.NewRequest(strings.ToUpper(method), requestPath, nil)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			// Only the mux's own plain-text 404 means "no route": a routed handler
			// may answer a JSON 404 for the literal placeholder ID it receives.
			unrouted := w.Code == 404 && w.Body.String() == "404 page not found\n"
			if unrouted || w.Code == 405 {
				t.Errorf("documented route not registered: %s %s => %d", method, path, w.Code)
			} else if w.Code == 404 && !strings.Contains(w.Body.String(), `"code":"not_found"`) {
				t.Errorf("documented route answered an unexplained 404: %s %s => %s", method, path, w.Body.String())
			}
		}
	}
}

// The reverse of TestDocumentedOperationsAreRouted: a new route without
// documentation disappears from the console's API reference, which is
// generated from the OpenAPI. The route list comes from the HandleFunc calls
// in the code, because ServeMux does not expose the registered patterns.
func TestRegisteredRoutesAreDocumented(t *testing.T) {
	b, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	param := regexp.MustCompile(`\{[^}]+\}`)
	normalize := func(path string) string {
		path = strings.TrimSuffix(param.ReplaceAllString(path, "{}"), "/")
		return strings.Replace(path, "/api/admin/", "/api/v1/admin/", 1)
	}
	documented := map[string]bool{}
	for path, methods := range spec.Paths {
		for method := range methods {
			documented[strings.ToUpper(method)+" "+normalize(path)] = true
		}
	}
	// Outside the API: the console, the public Hub and research pages (HTML,
	// like /ui; the self-service customer view page), Swagger and Gemini's /v1beta/models/ prefix, documented as
	// :generateContent and :streamGenerateContent.
	exempt := map[string]bool{"GET /customer-view": true, "GET /hub": true, "GET /hub/{}": true, "GET /registry": true, "GET /registry/{}": true, "GET /ui/{}": true, "GET /docs": true, "GET /docs/swagger/{}": true, "GET /llms.txt": true, "GET /favicon.ico": true, "GET /llms-full.txt": true, "POST /v1beta/models": true}
	route := regexp.MustCompile(`HandleFunc\("(GET|HEAD|POST|PUT|PATCH|DELETE) (/[^"]*)"`)
	files, err := filepath.Glob("../internal/*/*.go")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range route.FindAllStringSubmatch(string(source), -1) {
			count++
			key := m[1] + " " + normalize(m[2])
			if !documented[key] && !exempt[key] {
				t.Errorf("%s: route %s %s is not in openapi.yaml", file, m[1], m[2])
			}
		}
	}
	if count < 300 {
		t.Fatalf("found only %d routes; the source scan is broken", count)
	}
}
