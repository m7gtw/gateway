package timeoutcheck

import (
	"bytes"
	"fmt"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const fixtureModule = "module github.com/m7gtw/gateway\n\ngo 1.26\n"

// serverType declares the receiver the fixtures' methods use: the scanned
// packages must type-check.
const serverType = "package gateway\n\ntype Server struct{}\n"

// writeTree builds a source tree in a temporary directory: the module file
// and the given files (slash paths).
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	files["go.mod"] = fixtureModule
	for name, src := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// The package beside the snippets: it type-checks, so every name a
// snippet uses is declared here (constants and variables in another file,
// a constant of another package, wrappers, the helpers).
var support = map[string]string{
	"internal/gateway/support.go": `package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"
)

type Server struct{ bound time.Duration }

const fileBound = 4 * time.Second

const lockBound = "200ms"

var fixedVar = 3 * time.Second

var mutableBound = time.Second

var configuredBound time.Duration

func setBound(d time.Duration) { mutableBound, configuredBound = d, d }

// cancelAfter turns d into a bound through time.AfterFunc: a wrapper.
func cancelAfter(d time.Duration, cancel context.CancelFunc) *time.Timer {
	return time.AfterFunc(d, cancel)
}

// impostor's methods share helpers' names: the helper list names objects,
// so they are checked like any other function.
type impostor struct{}

func (impostor) adminStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, own)
}

// tracer's fields end in timeout and deadline in lower case.
type tracer struct {
	timeout      time.Duration
	dialDeadline time.Time
	retryWait    time.Duration
}

func bounded(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, d)
}

func (s *Server) forward(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return bounded(parent, d)
}

// A pause, not a bound: no wrapper.
func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// A helper shaped like a wrapper: the allowlist, not its shape, decides.
func (s *Server) backgroundStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, own)
}

func (s *Server) adminStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, max(own, s.bound))
}

func (s *Server) StartupStoreContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, s.bound)
}

func (s *Server) admissionContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, s.bound)
}

type first struct{}

type second struct{}

func (first) wait(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, d)
}

func (second) wait(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return parent, func() {}
}

type host interface {
	AdminStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc)
}

type network struct{}

func (network) TotalTimeout() time.Duration { return time.Minute }

type Query struct{ Timeout time.Duration }

type Options struct {
	Timeout   int
	RetryWait time.Duration
}

type execer struct{}

func (execer) Exec(ctx context.Context, sql string, args ...any) {}

var (
	ctx0    = context.Background()
	results = make(chan int)
	errSlow = errors.New("slow")
	client  = &http.Client{}
	tx      execer
	cfg     struct{ RuntimeParams map[string]string }
	m       struct{ h host }
	c       struct{ Network network }
	x       second
	ms      int
	imp     impostor
)

func other() {}

// writeBudget's result bounds a write below; its fixed branch is a fixed
// bound. configuredBudget only returns configuration; fixedButUnused
// returns a constant nothing uses as a bound.
func (s *Server) writeBudget(settles bool) time.Duration {
	if !settles {
		return 1500 * time.Millisecond
	}
	return s.bound
}

func (s *Server) configuredBudget() time.Duration { return s.bound }

func fixedButUnused() time.Duration { return time.Second }

func (s *Server) write(ctx context.Context) {
	wctx, cancel := context.WithTimeout(ctx, s.writeBudget(false))
	defer cancel()
	d := s.configuredBudget()
	cctx, ccancel := context.WithTimeout(ctx, d)
	defer ccancel()
	_, _ = wctx, cctx
	_ = fixedButUnused()
}
`,
	"internal/shared/shared.go": `package shared

import "time"

const Bound = 2 * time.Second

func Configured() time.Duration { return Bound }
`,
}

// snippetFindings checks every body as one handler of a single package
// (one type-check for the whole table) and returns the findings by case.
func snippetFindings(t *testing.T, bodies map[string]string) map[string][]Finding {
	t.Helper()
	files := map[string]string{}
	for name, src := range support {
		files[name] = src
	}
	names := make([]string, 0, len(bodies))
	for name := range bodies {
		names = append(names, name)
	}
	sort.Strings(names)
	src := "package gateway\n\nimport (\n\t\"context\"\n\t\"fmt\"\n\t\"net\"\n\t\"net/http\"\n\t\"time\"\n\n\t\"github.com/m7gtw/gateway/internal/shared\"\n)\n"
	caseOf := map[string]string{}
	for i, name := range names {
		fn := fmt.Sprintf("case%d", i)
		caseOf["Server."+fn] = name
		src += "\nfunc (s *Server) " + fn + "(w http.ResponseWriter, r *http.Request) {\n" + bodies[name] + "\n}\n"
	}
	files["internal/gateway/snippet.go"] = src
	findings, err := Tree(writeTree(t, files))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]Finding{}
	for _, f := range findings {
		if f.File == "internal/gateway/snippet.go" {
			out[caseOf[f.Function]] = append(out[caseOf[f.Function]], f)
		}
	}
	return out
}

func TestFixedBoundsAreFound(t *testing.T) {
	cases := map[string]struct{ body, rule string }{
		"literal":                     {`ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)`, RuleWithTimeout},
		"parenthesized milliseconds":  {`ctx, cancel := context.WithTimeout(r.Context(), (1500 * time.Millisecond))`, RuleWithTimeout},
		"conversion":                  {`ctx, cancel := context.WithTimeout(ctx0, time.Duration(3)*time.Second)`, RuleWithTimeout},
		"bare unit":                   {`ctx, cancel := context.WithTimeout(ctx0, time.Minute)`, RuleWithTimeout},
		"constant of another file":    {`ctx, cancel := context.WithTimeout(ctx0, fileBound)`, RuleWithTimeout},
		"variable never reassigned":   {`ctx, cancel := context.WithTimeout(ctx0, fixedVar)`, RuleWithTimeout},
		"constant of another package": {`ctx, cancel := context.WithTimeout(ctx0, shared.Bound)`, RuleWithTimeout},
		"local constant":              {"const d = 2 * time.Second\nctx, cancel := context.WithTimeout(ctx0, d)", RuleWithTimeout},
		"local variable":              {"d := 2 * time.Second\nctx, cancel := context.WithTimeout(ctx0, d)", RuleWithTimeout},
		"max of constants":            {`ctx, cancel := context.WithTimeout(ctx0, max(time.Second, fileBound))`, RuleWithTimeout},
		"cause variant":               {`ctx, cancel := context.WithTimeoutCause(ctx0, time.Second, errSlow)`, RuleWithTimeout},
		"deadline":                    {`ctx, cancel := context.WithDeadline(ctx0, time.Now().Add(2*time.Second))`, RuleWithDeadline},
		"deadline variable":           {"deadline := time.Now().Add(fileBound)\nctx, cancel := context.WithDeadline(ctx0, deadline)", RuleWithDeadline},
		"time.After racing a result":  {"select {\ncase v := <-results:\n_ = v\ncase <-time.After(5 * time.Second):\n}", RuleTimeAfter},
		"client field":                {`client := &http.Client{Timeout: 10 * time.Second}`, RuleField},
		"transport field":             {`_ = &http.Transport{ResponseHeaderTimeout: 30 * time.Second}`, RuleField},
		"dialer field":                {`_ = net.Dialer{Timeout: 5 * time.Second}`, RuleField},
		"field assignment":            {`client.Timeout = 10 * time.Second`, RuleField},
		"query option constant":       {`_ = Query{Timeout: fileBound}`, RuleField},
		"sql literal":                 {`tx.Exec(ctx0, "SET LOCAL statement_timeout='5s'")`, RuleSQL},
		"sql concatenated constant":   {`tx.Exec(ctx0, "SET LOCAL lock_timeout='"+lockBound+"'")`, RuleSQL},
		"session parameter":           {`cfg.RuntimeParams["statement_timeout"] = "5000"`, RuleSQL},
		"wrapper":                     {`ctx, cancel := bounded(ctx0, 5*time.Second)`, RuleWrapper},
		"forwarding wrapper method":   {`ctx, cancel := s.forward(ctx0, fileBound)`, RuleWrapper},
		"unknown class":               {"// timeout-policy:skip because it is fine\nctx, cancel := context.WithTimeout(ctx0, time.Second)", RuleWithTimeout},
		"class alone":                 {"// timeout-policy:outbound\nctx, cancel := context.WithTimeout(ctx0, time.Second)", RuleWithTimeout},
		"annotation not adjacent":     {"// timeout-policy:outbound the provider deadline applies\n\nctx, cancel := context.WithTimeout(ctx0, time.Second)", RuleWithTimeout},
		"annotation next to nothing":  {"// timeout-policy:local a channel hand-off only\nother()", RuleAnnotation},
		"timer racing a result":       {"t := time.NewTimer(fileBound)\ndefer t.Stop()\nselect {\ncase <-results:\ncase <-t.C:\n}", RuleTimeAfter},
		// Every value that reaches the use counts (content
		// capture's 3 s or 5 s, a queue job's 5 s or 2 s).
		"constant either way":           {"d := 3 * time.Second\nif r.URL.Path != \"\" {\nd = 5 * time.Second\n}\nctx, cancel := context.WithTimeout(ctx0, d)", RuleWithTimeout},
		"constant kept on one path":     {"d := time.Second\nif r.URL.Path == \"\" {\nd = s.bound\n}\nctx, cancel := context.WithTimeout(ctx0, d)", RuleWithTimeout},
		"constant fallback":             {"d := s.bound\nif d <= 0 {\nd = 5 * time.Second\n}\nctx, cancel := context.WithTimeout(ctx0, d)", RuleWithTimeout},
		"constant in a switch":          {"d := s.bound\nswitch r.Method {\ncase \"GET\":\nd = time.Second\n}\nctx, cancel := context.WithTimeout(ctx0, d)", RuleWithTimeout},
		"variable set elsewhere":        {`ctx, cancel := context.WithTimeout(ctx0, mutableBound)`, RuleWithTimeout},
		"given later in a loop":         {"d := s.bound\nfor i := 0; i < 2; i++ {\nctx, cancel := context.WithTimeout(ctx0, d)\ncancel()\n_ = ctx\nd = time.Second\n}", RuleWithTimeout},
		"compound assignment":           {"d := time.Second\nd *= 2\nctx, cancel := context.WithTimeout(ctx0, d)", RuleWithTimeout},
		"deadline variable reassigned":  {"dl := time.Now().Add(s.bound)\nif r.URL.Path == \"\" {\ndl = time.Now().Add(time.Second)\n}\nctx, cancel := context.WithDeadline(ctx0, dl)", RuleWithDeadline},
		"timer variable reassigned":     {"t := time.NewTimer(s.bound)\nif r.URL.Path == \"\" {\nt = time.NewTimer(time.Second)\n}\nselect {\ncase <-results:\ncase <-t.C:\n}", RuleTimeAfter},
		"sql variable reassigned":       {"q := \"SET LOCAL lock_timeout=0\"\nif r.URL.Path == \"\" {\nq = \"SET LOCAL lock_timeout='2s'\"\n}\ntx.Exec(ctx0, q)", RuleSQL},
		"lowercase field":               {`_ = tracer{timeout: 5 * time.Second}`, RuleField},
		"lowercase field assignment":    {"var tr tracer\ntr.timeout = time.Second\n_ = tr", RuleField},
		"deadline field":                {`_ = tracer{dialDeadline: time.Now().Add(time.Second)}`, RuleField},
		"field from a reassigned var":   {"d := s.bound\nif d == 0 {\nd = time.Second\n}\n_ = &http.Client{Timeout: d}", RuleField},
		"after func cancel":             {"ctx, cancel := context.WithCancel(ctx0)\nt := time.AfterFunc(5*time.Second, cancel)\ndefer t.Stop()\n_ = ctx", RuleAfterFunc},
		"after func literal cancelling": {"ctx, cancel := context.WithCancelCause(ctx0)\ntime.AfterFunc(fileBound, func() { cancel(errSlow) })\n_ = ctx", RuleAfterFunc},
		"after func wrapper":            {"ctx, cancel := context.WithCancel(ctx0)\ncancelAfter(time.Second, cancel)\n_ = ctx", RuleWrapper},
		"connection deadline":           {"var conn net.Conn\n_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))", RuleConnDeadline},
		"response controller deadline":  {`_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Second))`, RuleConnDeadline},
		"connection deadline variable":  {"deadline := time.Now().Add(fileBound)\nvar conn net.Conn\n_ = conn.SetDeadline(deadline)", RuleConnDeadline},
		"set_config literal":            {`tx.Exec(ctx0, "SELECT set_config('statement_timeout', '5000', true)")`, RuleSQL},
		"set_config idle":               {`tx.Exec(ctx0, "SELECT set_config('idle_in_transaction_session_timeout','2s',true)")`, RuleSQL},
		"helper name on another type":   {`ctx, cancel := imp.adminStoreContext(ctx0, 5*time.Second)`, RuleWrapper},
	}
	bodies := map[string]string{}
	for name, tc := range cases {
		bodies[name] = tc.body
	}
	found := snippetFindings(t, bodies)
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			findings := found[name]
			for _, f := range findings {
				if f.Rule == tc.rule {
					return
				}
			}
			t.Fatalf("a fixed bound escaped the check: want %s, got %v", tc.rule, findings)
		})
	}
}

func TestNamedAndConfiguredBoundsPass(t *testing.T) {
	cases := map[string]string{
		"admin helper":                    `ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)`,
		"host helper":                     `ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)`,
		"background helper":               `ctx, cancel := s.backgroundStoreContext(ctx0, 3*time.Second)`,
		"startup helper":                  `ctx, cancel := s.StartupStoreContext(ctx0)`,
		"admission helper":                `ctx, cancel := s.admissionContext(r.Context())`,
		"configured":                      `ctx, cancel := context.WithTimeout(r.Context(), c.Network.TotalTimeout())`,
		"other package function":          `ctx, cancel := context.WithTimeout(ctx0, shared.Configured())`,
		"constant replaced on every path": "d := time.Second\nd = s.bound\nctx, cancel := context.WithTimeout(ctx0, d)",
		"replaced after a branch":         "d := time.Second\nif r.URL.Path == \"\" {\nd = 2 * time.Second\n}\nd = s.bound\nctx, cancel := context.WithTimeout(ctx0, d)",
		"replaced in a case":              "switch r.Method {\ncase \"GET\":\nd := time.Second\nd = s.bound\nctx, cancel := context.WithTimeout(ctx0, d)\ndefer cancel()\n_ = ctx\n}",
		"replaced by a tuple":             "d := time.Second\nd, _ = time.ParseDuration(r.URL.Query().Get(\"t\"))\nctx, cancel := context.WithTimeout(ctx0, d)",
		"given after the use":             "d := s.bound\nctx, cancel := context.WithTimeout(ctx0, d)\ndefer cancel()\n_ = ctx\nd = time.Second\n_ = d",
		"variable set elsewhere":          `ctx, cancel := context.WithTimeout(ctx0, configuredBound)`,
		"self-assigned in a loop":         "d := s.bound\nfor i := 0; i < 3; i++ {\nd = d * 2\n}\nctx, cancel := context.WithTimeout(ctx0, d)",
		"lowercase field configured":      `_ = tracer{timeout: s.bound, dialDeadline: time.Now().Add(s.bound)}`,
		"lowercase other field":           `_ = tracer{retryWait: time.Second}`,
		"after func delayed action":       `time.AfterFunc(time.Second, other)`,
		"after func configured":           "ctx, cancel := context.WithCancel(ctx0)\ntime.AfterFunc(s.bound, cancel)\n_ = ctx",
		"after func wrapper configured":   "ctx, cancel := context.WithCancel(ctx0)\ncancelAfter(s.bound, cancel)\n_ = ctx",
		"connection deadline configured":  `_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(s.bound))`,
		"connection deadline cleared":     "var conn net.Conn\n_ = conn.SetDeadline(time.Time{})\n_ = conn.SetReadDeadline(time.Now())",
		"set_config parameter":            `tx.Exec(ctx0, "SELECT set_config('statement_timeout', $1, true)", fmt.Sprint(ms))`,
		"set_config no limit":             `tx.Exec(ctx0, "SELECT set_config('lock_timeout', '0', true)")`,
		"field":                           `ctx, cancel := context.WithTimeout(ctx0, s.bound)`,
		"configured deadline":             `ctx, cancel := context.WithDeadline(ctx0, time.Now().Add(s.bound))`,
		"pause":                           "select {\ncase <-ctx0.Done():\ncase <-time.After(time.Second):\n}",
		"sleep":                           `<-time.After(time.Second)`,
		"sql no limit":                    `tx.Exec(ctx0, "SET LOCAL statement_timeout=0; SET LOCAL lock_timeout=DEFAULT")`,
		"sql configured":                  `tx.Exec(ctx0, fmt.Sprintf("SET LOCAL lock_timeout = %d", ms))`,
		"integer field":                   `_ = Options{Timeout: 5}`,
		"other field":                     `_ = Options{RetryWait: 5 * time.Second}`,
		"annotated above":                 "// timeout-policy:outbound the provider's own deadline applies first\nctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)",
		"annotated trailing":              "ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second) // timeout-policy:local a goroutine hand-off only",
		"annotated statement":             "// timeout-policy:fixed a latency cap on the relay path\nctx, cancel :=\ncontext.WithTimeout(r.Context(), time.Second)",
		"wrapper name shared":             `ctx, cancel := x.wait(ctx0, time.Second)`,
		"wrapper configured":              `ctx, cancel := bounded(ctx0, s.bound)`,
		"pause function":                  `pause(ctx0, 2*time.Second)`,
		"timer pause":                     "t := time.NewTimer(time.Second)\nselect {\ncase <-ctx0.Done():\ncase <-t.C:\n}",
		"configured timer":                "t := time.NewTimer(s.bound)\nselect {\ncase <-results:\ncase <-t.C:\n}",
	}
	found := snippetFindings(t, cases)
	for name := range cases {
		t.Run(name, func(t *testing.T) {
			if findings := found[name]; len(findings) != 0 {
				t.Fatalf("a named or configured bound was refused: %v", findings)
			}
		})
	}
}

// A function whose result bounds a step: its fixed return is the finding,
// at the return; a configured return and a constant nothing uses as a
// bound are not.
func TestFixedReturnOfABoundSource(t *testing.T) {
	files := map[string]string{}
	for name, src := range support {
		files[name] = src
	}
	findings, err := Tree(writeTree(t, files))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range findings {
		got = append(got, f.Function+" "+f.Rule+" "+f.Expr)
	}
	want := "Server.writeBudget bound-return return 1500 * time.Millisecond"
	if !containsString(got, want) {
		t.Fatalf("want %q among %v", want, got)
	}
	for _, g := range got {
		if strings.Contains(g, "configuredBudget") || strings.Contains(g, "fixedButUnused") {
			t.Fatalf("not a fixed bound: %s", g)
		}
	}
}

func TestScopeIsProductionCodeOfTheThreeTrees(t *testing.T) {
	literal := func(pkg string) string {
		return "package " + pkg + "\n\nimport (\n\t\"context\"\n\t\"time\"\n)\n\nfunc f(ctx context.Context) {\n\tctx, cancel := context.WithTimeout(ctx, time.Second)\n\tdefer cancel()\n}\n"
	}
	root := writeTree(t, map[string]string{
		"internal/gateway/a.go":          literal("gateway"),
		"internal/gateway/a_test.go":     literal("gateway"),
		"internal/gateway/probe.go":      "//go:build ignore\n\n" + literal("main"),
		"internal/gateway/testdata/x.go": literal("x"),
		"internal/gateway/sub/b.go":      literal("sub"),
		"internal/store/c.go":            literal("store"),
		"ee/mod/d.go":                    literal("mod"),
		"cmd/gateway/e.go":               literal("main"),
		"internal/other/f.go":            literal("other"),
		"internal/gateway/server.go":     serverType,
		// A helper's own body is its implementation.
		"internal/gateway/helper.go": "package gateway\n\nimport (\n\t\"context\"\n\t\"time\"\n)\n\nfunc (s *Server) adminStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {\n\treturn context.WithTimeout(parent, 2*time.Second)\n}\n",
		// An import alias does not hide the call.
		"internal/gateway/alias.go": "package gateway\n\nimport (\n\tstdctx \"context\"\n\t\"time\"\n)\n\nfunc g(ctx stdctx.Context) {\n\tctx, cancel := stdctx.WithTimeout(ctx, time.Second)\n\tdefer cancel()\n}\n",
	})
	findings, err := Tree(root)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range findings {
		got[f.File] = true
	}
	want := []string{"ee/mod/d.go", "internal/gateway/a.go", "internal/gateway/alias.go", "internal/gateway/sub/b.go", "internal/store/c.go"}
	if len(got) != len(want) {
		t.Fatalf("files with findings %v, want %v", got, want)
	}
	for _, name := range want {
		if !got[name] {
			t.Fatalf("files with findings %v, want %v", got, want)
		}
	}
	// Without ee/ (the tree a public export without it would be) the check
	// still runs.
	if err := os.RemoveAll(filepath.Join(root, "ee")); err != nil {
		t.Fatal(err)
	}
	if _, err := Tree(root); err != nil {
		t.Fatal(err)
	}
}

func TestFindingKeyIgnoresLines(t *testing.T) {
	src := func(pad string) map[string]string {
		return map[string]string{"internal/gateway/server.go": serverType, "internal/gateway/a.go": "package gateway\n" + pad + "\nimport (\n\t\"context\"\n\t\"time\"\n)\n\nfunc (s *Server) f(ctx context.Context) {\n\tctx, cancel := context.WithTimeout(ctx, 5*time.Second)\n\tdefer cancel()\n}\n"}
	}
	a, err := Tree(writeTree(t, src("")))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Tree(writeTree(t, src("\n\n// unrelated\n")))
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 1 || len(b) != 1 || a[0].Line == b[0].Line || a[0].Key() != b[0].Key() {
		t.Fatalf("keys must survive a shift of lines: %v / %v", a, b)
	}
	if want := "internal/gateway/a.go\tServer.f\twith-timeout\tcontext.WithTimeout(ctx, 5*time.Second)"; a[0].Key() != want {
		t.Fatalf("key %q, want %q", a[0].Key(), want)
	}
}

func run(t *testing.T, root string, opts Options) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(root, opts, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func plantedSite(n int) string {
	return "\tctx" + string(rune('a'+n)) + ", cancel" + string(rune('a'+n)) + " := context.WithTimeout(ctx, " + string(rune('1'+n)) + "*time.Second)\n\tdefer cancel" + string(rune('a'+n)) + "()\n\t_ = ctx" + string(rune('a'+n)) + "\n"
}

func ratchetSource(sites ...int) string {
	src := "package gateway\n\nimport (\n\t\"context\"\n\t\"time\"\n)\n\nfunc (s *Server) f(ctx context.Context) {\n"
	for _, n := range sites {
		src += plantedSite(n)
	}
	return src + "}\n"
}

func setSource(t *testing.T, root, src string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "internal/gateway/a.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBaselineOnlyShrinks(t *testing.T) {
	root := writeTree(t, map[string]string{"internal/gateway/server.go": serverType, "internal/gateway/a.go": ratchetSource(0, 1)})
	if code, _, stderr := run(t, root, Options{}); code == 0 || !strings.Contains(stderr, "cannot be read") {
		t.Fatalf("a missing baseline must fail closed: %d %s", code, stderr)
	}
	if code, _, _ := run(t, root, Options{WriteBaseline: true}); code == 0 {
		t.Fatal("writing a baseline that grows needs -allow-growth")
	}
	code, stdout, stderr := run(t, root, Options{WriteBaseline: true, AllowGrowth: true})
	if code != 0 || !strings.Contains(stdout, "2 entries (+2 added, -0 removed)") {
		t.Fatalf("seeding: %d %q %q", code, stdout, stderr)
	}
	if code, stdout, stderr := run(t, root, Options{}); code != 0 || !strings.Contains(stdout, "PASS") {
		t.Fatalf("the recorded debt passes: %d %s %s", code, stdout, stderr)
	}
	seeded, err := os.ReadFile(filepath.Join(root, BaselineFile))
	if err != nil {
		t.Fatal(err)
	}

	// A planted fixed bound fails, and the baseline refuses to take it.
	setSource(t, root, ratchetSource(0, 1, 2))
	code, _, stderr = run(t, root, Options{})
	if code == 0 || !strings.Contains(stderr, "context.WithTimeout(ctx, 3*time.Second)") || !strings.Contains(stderr, "1 new fixed bounds") {
		t.Fatalf("a planted literal must fail: %d %s", code, stderr)
	}
	if code, _, _ := run(t, root, Options{WriteBaseline: true}); code == 0 {
		t.Fatal("the baseline must refuse a new fixed bound")
	}
	if after, _ := os.ReadFile(filepath.Join(root, BaselineFile)); !bytes.Equal(after, seeded) {
		t.Fatal("a refused write changed the baseline")
	}

	// A removed bound leaves a stale entry, which fails until it is dropped.
	setSource(t, root, ratchetSource(1))
	code, _, stderr = run(t, root, Options{})
	if code == 0 || !strings.Contains(stderr, "baseline entry no longer found") || !strings.Contains(stderr, "1*time.Second") {
		t.Fatalf("a stale baseline entry must fail: %d %s", code, stderr)
	}
	code, stdout, _ = run(t, root, Options{WriteBaseline: true})
	if code != 0 || !strings.Contains(stdout, "1 entries (+0 added, -1 removed)") {
		t.Fatalf("shrinking: %d %s", code, stdout)
	}
	if code, _, stderr := run(t, root, Options{}); code != 0 {
		t.Fatalf("after shrinking: %s", stderr)
	}
}

func TestBaselineCountsDuplicates(t *testing.T) {
	src := "package gateway\n\nimport (\n\t\"context\"\n\t\"time\"\n)\n\nfunc (s *Server) f(ctx context.Context) {\n\tif true {\n\t\tctx, cancel := context.WithTimeout(ctx, time.Second)\n\t\tdefer cancel()\n\t\t_ = ctx\n\t}\n\tif true {\n\t\tctx, cancel := context.WithTimeout(ctx, time.Second)\n\t\tdefer cancel()\n\t\t_ = ctx\n\t}\n}\n"
	root := writeTree(t, map[string]string{"internal/gateway/server.go": serverType, "internal/gateway/a.go": src})
	findings, err := Tree(root)
	if err != nil || len(findings) != 2 {
		t.Fatal(findings, err)
	}
	added, stale := Compare(root, findings, []string{findings[0].Key()})
	if len(added) != 1 || len(stale) != 0 {
		t.Fatalf("two identical bounds need two entries: added %v stale %v", added, stale)
	}
	added, stale = Compare(root, findings[:1], []string{findings[0].Key(), findings[0].Key()})
	if len(added) != 0 || len(stale) != 1 {
		t.Fatalf("an entry left over is stale: added %v stale %v", added, stale)
	}
}

func TestBaselineKeepsEntriesOfAnAbsentRoot(t *testing.T) {
	root := writeTree(t, map[string]string{"internal/gateway/server.go": serverType, "internal/gateway/a.go": ratchetSource(0)})
	if code, _, _ := run(t, root, Options{WriteBaseline: true, AllowGrowth: true}); code != 0 {
		t.Fatal("seeding failed")
	}
	path := filepath.Join(root, BaselineFile)
	raw, _ := os.ReadFile(path)
	ee := "ee/mod/m.go\tmodule.f\twith-timeout\tcontext.WithTimeout(ctx, time.Second)\n"
	if err := os.WriteFile(path, append(raw, ee...), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := run(t, root, Options{}); code != 0 {
		t.Fatalf("an entry under a root the tree does not have is not stale: %s", stderr)
	}
	if code, _, _ := run(t, root, Options{WriteBaseline: true}); code != 0 {
		t.Fatal("rewrite failed")
	}
	if after, _ := os.ReadFile(path); !bytes.Contains(after, []byte(ee)) {
		t.Fatal("rewriting dropped the entry of an absent root")
	}
	if err := os.MkdirAll(filepath.Join(root, "ee/mod"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := run(t, root, Options{}); code == 0 || !strings.Contains(stderr, "no longer found") {
		t.Fatalf("with ee/ present the entry is checked: %s", stderr)
	}
}

func TestBaselineRefusesAMalformedLine(t *testing.T) {
	if _, err := parseBaseline([]byte("# header\ninternal/gateway/a.go\tf\twith-timeout\n")); err == nil {
		t.Fatal("a line without four fields must be refused")
	}
	keys, err := parseBaseline(EncodeBaseline([]string{"b\tf\tr\te", "a\tf\tr\te"}))
	if err != nil || len(keys) != 2 || keys[0] != "a\tf\tr\te" {
		t.Fatalf("round trip: %v %v", keys, err)
	}
}

// baselineFileProblem is what is wrong with a baseline file: unreadable,
// malformed, or not in the canonical order -write-baseline writes. An
// empty baseline (the goal: no debt) is well formed.
func baselineFileProblem(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	keys, err := parseBaseline(raw)
	if err != nil {
		return err
	}
	if !bytes.Equal(EncodeBaseline(keys), raw) {
		return fmt.Errorf("%s is not in its canonical order; regenerate it with go run ./cmd/timeoutcheck -write-baseline", BaselineFile)
	}
	return nil
}

// The committed baseline is well formed: the gate's input.
func TestCommittedBaselineParses(t *testing.T) {
	if err := baselineFileProblem("../../scripts/timeout-baseline.txt"); err != nil {
		t.Fatal(err)
	}
}

// An empty baseline passes; a missing, malformed or reordered one fails.
func TestBaselineFileProblems(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, raw []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if err := baselineFileProblem(write("empty", EncodeBaseline(nil))); err != nil {
		t.Fatal("an empty baseline is the goal, not an error:", err)
	}
	if err := baselineFileProblem(write("one", EncodeBaseline([]string{"a\tf\tr\te"}))); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{
		"malformed": append(EncodeBaseline(nil), "internal/gateway/a.go\tf\twith-timeout\n"...),
		"reordered": append(EncodeBaseline([]string{"b\tf\tr\te"}), "a\tf\tr\te\n"...),
	} {
		if err := baselineFileProblem(write(name, raw)); err == nil {
			t.Fatalf("a %s baseline must fail", name)
		}
	}
	if err := baselineFileProblem(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing baseline must fail")
	}
}

// Helpers are exempted by the object they are: the gateway's Server
// method, not any function or method that shares its name.
func TestHelpersAreExemptedByObject(t *testing.T) {
	header := "\n\nimport (\n\t\"context\"\n\t\"time\"\n)\n\n"
	root := writeTree(t, map[string]string{
		"internal/gateway/server.go": "package gateway" + header + `type Server struct{}

// The helper: its body is its implementation.
func (s *Server) adminStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, 2*time.Second)
}

type console struct{}

// Same name as a helper, another receiver.
func (console) backgroundStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, 3*time.Second)
}

// Same name as a helper method, a plain function.
func watchStep(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, 4*time.Second)
}
`,
		"internal/store/store.go": "package store" + header + `// Same name as a gateway helper, another package.
func adminStoreContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, 5*time.Second)
}
`,
		"internal/eehooks/eehooks.go": "package eehooks" + header + `type Host interface {
	AdminStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc)
}
`,
		"ee/mod/mod.go": "package mod" + header[:len(header)-3] + "\n\t\"github.com/m7gtw/gateway/internal/eehooks\"\n)\n\n" + `type module struct{ host eehooks.Host }

type ownHost struct{}

// Named like the host's helper, but a wrapper of this module.
func (ownHost) AdminStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, own)
}

func (m module) read(ctx context.Context, h ownHost) {
	a, cancelA := m.host.AdminStoreContext(ctx, 5*time.Second)
	defer cancelA()
	b, cancelB := h.AdminStoreContext(ctx, 6*time.Second)
	defer cancelB()
	_, _ = a, b
}
`,
	})
	findings, err := Tree(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range findings {
		got = append(got, f.File+" "+f.Function+" "+f.Rule)
	}
	sort.Strings(got)
	want := []string{
		"ee/mod/mod.go module.read wrapper-call",
		"internal/gateway/server.go console.backgroundStoreContext with-timeout",
		"internal/gateway/server.go watchStep with-timeout",
		"internal/store/store.go adminStoreContext with-timeout",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("findings\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Every Helpers entry names a function or method of the tree (the
// gateway, or an eehooks host interface): a renamed helper leaves no entry
// that exempts nothing.
func TestHelpersNameObjectsOfTheTree(t *testing.T) {
	l, err := load("../..", Roots)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	addNamed := func(named *types.Named) {
		for i := 0; i < named.NumMethods(); i++ {
			have[l.helperKey(named.Method(i))] = true
		}
		if iface, ok := named.Underlying().(*types.Interface); ok {
			for i := 0; i < iface.NumExplicitMethods(); i++ {
				have[l.helperKey(iface.ExplicitMethod(i))] = true
			}
		}
	}
	addScope := func(p *types.Package) {
		for _, name := range p.Scope().Names() {
			switch obj := p.Scope().Lookup(name).(type) {
			case *types.Func:
				have[l.helperKey(obj)] = true
			case *types.TypeName:
				if named, ok := obj.Type().(*types.Named); ok {
					addNamed(named)
				}
			}
		}
	}
	for _, p := range l.pkgs {
		addScope(p.types)
		for _, imp := range p.types.Imports() {
			if strings.HasPrefix(imp.Path(), l.module+"/") {
				addScope(imp)
			}
		}
	}
	for key := range Helpers {
		if !have[key] {
			t.Errorf("Helpers names %q, which the tree does not declare", key)
		}
	}
}
