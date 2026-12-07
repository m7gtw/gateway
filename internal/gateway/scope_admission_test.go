package gateway

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// TestScopeAdmissionTableIsComplete: every scope a key can hold is either
// counted or exempt with a written reason, never both and never neither,
// and the exemptions are exactly the ones this test names. The grantable
// scopes (routeScopes) are the oracle, so a scope added there without an
// admission class fails here.
func TestScopeAdmissionTableIsComplete(t *testing.T) {
	want := map[string]bool{metricsReadScope: true}
	for scope := range routeScopes {
		// "route:*" is a grant of every route scope; no route asks for it.
		if scope != "route:*" {
			want[scope] = true
		}
	}
	for scope := range want {
		_, exempt := exemptScopes[scope]
		if countedScopes[scope] == exempt {
			t.Errorf("scope %q: counted=%v exempt=%v; it must be in exactly one table of scope_admission.go", scope, countedScopes[scope], exempt)
		}
	}
	for scope := range countedScopes {
		if !want[scope] {
			t.Errorf("counted scope %q is not a scope a key can hold", scope)
		}
	}
	// An exemption needs the owner's specific reason: adding one is a
	// decision this list makes visible in review.
	exemptions := []string{}
	for scope, reason := range exemptScopes {
		exemptions = append(exemptions, scope)
		if !want[scope] {
			t.Errorf("exempt scope %q is not a scope a key can hold", scope)
		}
		if len(strings.Fields(reason)) < 12 {
			t.Errorf("exempt scope %q needs a written reason, got %q", scope, reason)
		}
	}
	sort.Strings(exemptions)
	if got := strings.Join(exemptions, " "); got != "mcp:read metrics:read route:models" {
		t.Errorf("exempt scopes: %s", got)
	}
	for _, capability := range []string{"chat", "embeddings", "realtime", "ocr", "passthrough"} {
		if counts, known := scopeCounts("route:" + capability); !counts || !known {
			t.Errorf("route:%s must count", capability)
		}
	}

	// A scope in neither table is refused before anything else happens.
	s := fixture(t, "http://127.0.0.1:1/v1")
	k := &config.Key{ID: "k", Scopes: []string{"new:scope"}}
	w := httptest.NewRecorder()
	if s.admitScope(w, httptest.NewRequest("GET", "/v1/new", nil), k, "new:scope", false) || w.Code != 500 || !strings.Contains(w.Body.String(), "scope_unclassified") {
		t.Fatalf("unclassified scope admitted or misreported: %d %s", w.Code, w.Body.String())
	}
}

// keyAuthenticators are the only functions that may turn a credential into
// a key (authenticate, caller). Each one either ends in the scope tables
// (counts: its body calls admitScope or countCaller) or says why it does
// not. A new handler that authenticates a key by itself, around the tables,
// fails here.
var keyAuthenticators = map[string]struct {
	counts bool
	why    string
}{
	"caller":                     {false, "the authentication step itself; every caller below is in this list"},
	"admitCaller":                {true, ""},
	"publicKeyFor":               {true, ""},
	"assetDiscovery":             {true, ""},
	"quotaVideoReauthorize":      {false, "re-reads the key inside a video route already admitted and counted under route:video"},
	"metricsCaller":              {false, "metrics:read is exempt by name (exemptScopes)"},
	"withSubscriptionCredential": {false, "only tells an unknown gateway key from a known one, to refuse it in the status the client can show; the request is then admitted by its route's callerFor"},
	"foreignCredential":          {false, "only tells whether a second credential on the request is a gateway key; the request is then admitted by its route's callerFor"},
}

// slotFreeDeferrals are the routes that defer their count and never take a
// concurrency slot for it; they still count in RPM (countRequest).
var slotFreeDeferrals = map[string]string{
	"mcpIngressStream":  "always answers 405 and does no work",
	"mcpIngressDelete":  "ends the key's own MCP session",
	"responseRoutes":    "defers only a cancellation, which stops a background response that may hold the key's slot; the other methods are counted by callerFor",
	"interactionRoutes": "defers only a cancellation, which stops a background interaction that may hold the key's slot; the other methods are counted by callerFor",
}

func TestKeyAuthenticationEndsInScopeAdmission(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	seen := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, e.Name(), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			authenticates, counted, defers, slotted, requested := false, false, false, false, false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					switch sel.Sel.Name {
					case "authenticate", "caller":
						authenticates = true
					case "admitScope":
						counted = true
					case "countCaller":
						counted, slotted = true, true
					case "countRequest":
						requested = true
					}
				}
				if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "deferSlot" {
					defers = true
				}
				return true
			})
			// A route that defers its count must count the request:
			// with a concurrency slot (countCaller), or say why not and
			// count it in RPM alone (countRequest).
			if defers && !slotted && !requested {
				t.Errorf("%s: %s defers the count of its request (deferSlot) and never counts it (countCaller or countRequest)", e.Name(), fn.Name.Name)
			}
			if defers && !slotted && slotFreeDeferrals[fn.Name.Name] == "" {
				t.Errorf("%s: %s defers the count of its request (deferSlot) and never takes a concurrency slot (countCaller); list it in slotFreeDeferrals with the reason", e.Name(), fn.Name.Name)
			}
			if !authenticates {
				continue
			}
			allowed, ok := keyAuthenticators[fn.Name.Name]
			switch {
			case !ok:
				t.Errorf("%s: %s authenticates a key by itself; use callerFor, or admit the key with admitScope and list the function in keyAuthenticators", e.Name(), fn.Name.Name)
			case allowed.counts && !counted:
				t.Errorf("%s: %s authenticates a key and no longer counts it (admitScope or countCaller)", e.Name(), fn.Name.Name)
			case !allowed.counts && allowed.why == "":
				t.Errorf("%s needs a reason in keyAuthenticators", fn.Name.Name)
			}
			seen[fn.Name.Name] = true
		}
	}
	for name := range keyAuthenticators {
		if !seen[name] {
			t.Errorf("keyAuthenticators lists %s, which authenticates no key any more", name)
		}
	}
}

// One request is counted once, however many times it is admitted: the MCP
// ingress admits its inner tool call and a code-mode program each step on
// the same request.
func TestRequestAdmittedTwiceIsCountedOnce(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	c.Features["rate_limits"], c.Features["concurrency_limits"] = true, true
	c.Keys[0].Scopes = append(c.Keys[0].Scopes, "mcp:execute")
	c.RatePolicies = []config.RatePolicy{{ID: "key", Subject: "key", SubjectID: c.Keys[0].ID, RPM: 100, MaxConcurrent: 1}}
	q := &countingRateRepository{}
	s.SetQuotaRepository(q)
	cfg, network := s.providerNetworkSnapshot()
	request := func() (*usageState, func(scope string) bool) {
		u := &usageState{}
		base := httptest.NewRequest("POST", "/v1/mcp", nil)
		base.Header.Set("Authorization", "Bearer "+testToken)
		r := base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: u})
		return u, func(scope string) bool { return s.callerFor(httptest.NewRecorder(), r, scope) != nil }
	}
	u, admit := request()
	for i := range 3 {
		if !admit("mcp:execute") {
			t.Fatalf("admission %d of one request was refused", i+1)
		}
	}
	if got := q.rpm.Load(); got != 1 {
		t.Fatalf("one request admitted three times counted %d requests", got)
	}
	if got := inFlight(s, c, "key"); got != 1 {
		t.Fatalf("one request holds %d slots", got)
	}
	// The next request of the key meets the cap, and counts once it fits.
	_, second := request()
	if second("route:chat") {
		t.Fatal("a second request passed a cap of one")
	}
	u.releaseConcurrency()
	if !second("route:chat") || q.rpm.Load() != 2 {
		t.Fatalf("the second request after the release: counted %d", q.rpm.Load())
	}
}

// A pass exempt from RPM (a shadow copy, a provider batch line's staging or
// replay) is settled for it all the same: the calls made inside it with the
// same key are part of it and are not counted either.
func TestExemptPassSettlesItsHelperCalls(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	c.Features["rate_limits"] = true
	c.RatePolicies = []config.RatePolicy{{ID: "key", Subject: "key", SubjectID: c.Keys[0].ID, RPM: 1}}
	q := &countingRateRepository{}
	s.SetQuotaRepository(q)
	cfg, network := s.providerNetworkSnapshot()
	u := &usageState{}
	base := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	shadow := context.WithValue(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: u}, shadowRouteKey{}, shadowRoute{})
	r := base.WithContext(shadow)
	if !s.countRequest(httptest.NewRecorder(), r, &c.Keys[0], false) || q.rpm.Load() != 0 {
		t.Fatalf("a shadow copy was counted: %d", q.rpm.Load())
	}
	inner := httptest.NewRequest("POST", "/v1/embeddings", nil)
	inner = inner.WithContext(withCountedParent(inner.Context(), r))
	if !countedByParent(inner, &c.Keys[0]) || countedByParent(inner, &config.Key{ID: "other"}) {
		t.Fatal("a call inside the shadow copy is not part of it, or another key's is")
	}
}
