package testhygiene

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func check(t *testing.T, name, src string) (int, []Finding) {
	t.Helper()
	sleeps, findings, err := Source(name, []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return sleeps, findings
}

// Every spelling of time.Sleep counts, and nothing else does: not another
// package's Sleep, not a comment or a string.
func TestSleepCount(t *testing.T) {
	for name, tc := range map[string]struct {
		src  string
		want int
	}{
		"call":            {"package p\nimport \"time\"\nfunc f(){ time.Sleep(1); time.Sleep(2) }", 2},
		"renamed import":  {"package p\nimport tm \"time\"\nfunc f(){ tm.Sleep(1) }", 1},
		"method value":    {"package p\nimport \"time\"\nvar pause = time.Sleep", 1},
		"comment, string": {"package p\nimport \"time\"\n// time.Sleep(1)\nvar s = \"time.Sleep(1)\"\nvar d = time.Second", 0},
		"other package":   {"package p\nimport \"example.com/clock\"\nfunc f(){ clock.Sleep(1) }", 0},
		"shadowed name":   {"package p\nimport tm \"time\"\nfunc f(time fake){ time.Sleep(1); tm.Sleep(1) }", 1},
		"no time import":  {"package p\nfunc f(){ time.Sleep(1) }", 0},
		"dot import":      {"package p\nimport . \"time\"\nfunc f(){ Sleep(1); Sleep(Second) }", 2},
	} {
		if got, _ := check(t, "p/x_test.go", tc.src); got != tc.want {
			t.Errorf("%s: %d sleeps, want %d", name, got, tc.want)
		}
	}
}

// The budget holds each file exactly: growth fails, a shrink not written
// back fails, an entry for a file without sleeps fails.
func TestBudgetOnlyShrinks(t *testing.T) {
	for name, tc := range map[string]struct {
		sleeps, budget map[string]int
		want           string
	}{
		"within":     {map[string]int{"a_test.go": 2}, map[string]int{"a_test.go": 2}, ""},
		"grew":       {map[string]int{"a_test.go": 3}, map[string]int{"a_test.go": 2}, "budget exceeded: 3 calls, budget 2"},
		"new file":   {map[string]int{"b_test.go": 1}, map[string]int{}, "budget exceeded: 1 calls, budget 0"},
		"shrank":     {map[string]int{"a_test.go": 1}, map[string]int{"a_test.go": 2}, "budget not lowered: 1 calls, budget 2"},
		"stale file": {map[string]int{}, map[string]int{"gone_test.go": 1}, "budget not lowered: 0 calls, budget 1"},
		"invalid":    {map[string]int{}, map[string]int{"a_test.go": 0}, "invalid budget entry 0"},
	} {
		findings := CompareBudget(tc.sleeps, tc.budget)
		if tc.want == "" {
			if len(findings) != 0 {
				t.Errorf("%s: unexpected %v", name, findings)
			}
			continue
		}
		if len(findings) != 1 || !strings.Contains(findings[0].Message, tc.want) {
			t.Errorf("%s: %v, want one finding with %q", name, findings, tc.want)
		}
	}
}

const testingImport = "package p\nimport (\n\"os\"\n\"testing\"\nts \"github.com/m7gtw/gateway/internal/testservices\"\n)\nvar _ = ts.FixtureRun\nvar _ = os.Getenv\n"

// A skip (or a test's bare return) on an unset fixture service fails the
// check however the variable reaches the condition.
func TestServiceSkipsAreRefused(t *testing.T) {
	for name, body := range map[string]string{
		"literal":               `func TestA(t *testing.T){ if os.Getenv("GATEWAY_TEST_DATABASE_URL") == "" { t.Skip("no db") } }`,
		"through variable":      `func TestA(t *testing.T){ dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL"); if dsn == "" { t.Skipf("no %s", "db") } }`,
		"copied variable":       `func TestA(t *testing.T){ dsn := os.Getenv("GATEWAY_TEST_REDIS_URL"); url := dsn; if len(url) == 0 { t.SkipNow() } }`,
		"variable name":         `func TestA(t *testing.T){ env := "GATEWAY_TEST_REDIS_URL"; if kind { env = "GATEWAY_TEST_MEMCACHED_ADDRESS" }; endpoint := os.Getenv(env); if endpoint == "" { t.Skip() } }`,
		"package constant":      `func TestA(t *testing.T){ if os.Getenv(ts.DatabaseURL) == "" { t.Skip() } }`,
		"lookup":                `func TestA(t *testing.T){ if _, ok := os.LookupEnv("GATEWAY_TEST_CLICKHOUSE_ADDRESS"); !ok { t.Skip() } }`,
		"two at once":           `func TestA(t *testing.T){ a, b := os.Getenv("GATEWAY_TEST_REDIS_URL"), os.Getenv("GATEWAY_TEST_MEMCACHED_ADDRESS"); if a == "" || b == "" { t.Skip() } }`,
		"else if":               `func TestA(t *testing.T){ if x { } else if os.Getenv("GATEWAY_TEST_DATABASE_URL") == "" { t.Skip() } }`,
		"nested":                `func TestA(t *testing.T){ if os.Getenv("GATEWAY_TEST_DATABASE_URL") == "" { if true { t.Skip() } } }`,
		"in a subtest":          `func TestA(t *testing.T){ t.Run("x", func(t *testing.T){ if os.Getenv("GATEWAY_TEST_DATABASE_URL") == "" { t.Skip() } }) }`,
		"in a helper":           `func need(tb testing.TB) string { v := os.Getenv("GATEWAY_TEST_DATABASE_URL"); if v == "" { tb.Skip() }; return v }`,
		"silent pass":           `func TestA(t *testing.T){ if os.Getenv("GATEWAY_TEST_DATABASE_URL") == "" { return }; t.Fatal() }`,
		"declared with var":     `func TestA(t *testing.T){ var dsn = os.Getenv("GATEWAY_TEST_DATABASE_URL"); if dsn == "" { t.Skip() } }`,
		"package constant name": "const env = \"GATEWAY_TEST_DATABASE_URL\"\n" + `func TestA(t *testing.T){ if os.Getenv(env) == "" { t.Skip() } }`,
		"package variable":      "var dsn = os.Getenv(\"GATEWAY_TEST_DATABASE_URL\")\n" + `func TestA(t *testing.T){ if dsn == "" { t.Skip() } }`,
		"reading helper":        "func db() string { return os.Getenv(\"GATEWAY_TEST_DATABASE_URL\") }\n" + `func TestA(t *testing.T){ if db() == "" { t.Skip() } }`,
		"switch tag":            `func TestA(t *testing.T){ switch os.Getenv("GATEWAY_TEST_REDIS_URL") { case "": t.Skip() } }`,
		"switch case":           `func TestA(t *testing.T){ switch { case os.Getenv("GATEWAY_TEST_REDIS_URL") == "": t.Skip() } }`,
		"renamed os package":    "",
	} {
		src := testingImport + body
		if name == "renamed os package" {
			src = "package p\nimport (\nsys \"os\"\n\"testing\"\n)\nfunc TestA(t *testing.T){ if sys.Getenv(\"GATEWAY_TEST_DATABASE_URL\") == \"\" { t.Skip() } }"
		}
		_, findings := check(t, "internal/p/x_test.go", src)
		var skips []Finding
		for _, finding := range findings {
			if !strings.Contains(finding.Message, "has no assertion") {
				skips = append(skips, finding)
			}
		}
		if len(skips) != 1 || !strings.Contains(skips[0].Message, "internal/testservices") {
			t.Errorf("%s: %v, want one service-skip finding", name, findings)
		}
	}
}

// What the rule leaves alone: an opt-in that is not a fixture service, a
// service read that does not skip, a closure's return, and the testservices
// package itself, which owns the decision.
func TestServiceSkipNegatives(t *testing.T) {
	for name, tc := range map[string]struct{ file, body string }{
		"opt-in real call":    {"internal/p/x_test.go", `func TestA(t *testing.T){ if os.Getenv("GATEWAY_TEST_REAL_BEDROCK") == "" { t.Skip() }; t.Fatal() }`},
		"optional service":    {"internal/p/x_test.go", `func TestA(t *testing.T){ if os.Getenv("GATEWAY_TEST_DATABASE_URL") != "" { use(t) } }`},
		"short mode":          {"internal/p/x_test.go", `func TestA(t *testing.T){ if testing.Short() { t.Skip() }; t.Fatal() }`},
		"closure return":      {"internal/p/x_test.go", `func TestA(t *testing.T){ f := func(){ if os.Getenv("GATEWAY_TEST_DATABASE_URL") == "" { return } }; f(); t.Fatal() }`},
		"helper value return": {"internal/p/x_test.go", `func url() string { v := os.Getenv("GATEWAY_TEST_DATABASE_URL"); if v == "" { return "" }; return v }`},
		"the helpers' home":   {"internal/testservices/testservices.go", `func Database(t testing.TB) string { v := os.Getenv("GATEWAY_TEST_DATABASE_URL"); if v == "" { t.Skip() }; return v }`},
		"helper call":         {"internal/p/x_test.go", `func TestA(t *testing.T){ dsn := ts.Database(t); if dsn == "" { t.Fatal() } }`},
	} {
		_, findings := check(t, tc.file, testingImport+tc.body)
		if len(findings) != 0 {
			t.Errorf("%s: unexpected %v", name, findings)
		}
	}
}

// A Test function must be able to fail: it reports a failure, hands a
// *testing.T to something that could, or panics explicitly.
func TestAssertionlessTestsAreRefused(t *testing.T) {
	for name, body := range map[string]string{
		"empty":             `func TestA(t *testing.T){}`,
		"only calls":        `func TestA(t *testing.T){ compute(); _ = compute() }`,
		"only bookkeeping":  `func TestA(t *testing.T){ t.Parallel(); t.Helper(); t.Log("x"); t.Setenv("A", "b"); _ = t.TempDir() }`,
		"unnamed parameter": `func TestA(*testing.T){ compute() }`,
		"blank parameter":   `func TestA(_ *testing.T){ compute() }`,
		"returns early":     `func TestA(t *testing.T){ if os.Getenv("HELPER") == "" { return }; compute() }`,
		"another t's fatal": `func TestA(t *testing.T){ var other struct{ Fatal func() }; other.Fatal() }`,
		"digit after Test":  `func Test1(t *testing.T){}`,
	} {
		_, findings := check(t, "internal/p/x_test.go", testingImport+body)
		if len(findings) != 1 || !strings.Contains(findings[0].Message, "has no assertion") {
			t.Errorf("%s: %v, want one assertion finding", name, findings)
		}
	}
}

func TestAssertingTestsPass(t *testing.T) {
	for name, tc := range map[string]struct{ file, body string }{
		"fatal":                {"internal/p/x_test.go", `func TestA(t *testing.T){ if compute() != 1 { t.Fatal("x") } }`},
		"errorf":               {"internal/p/x_test.go", `func TestA(t *testing.T){ t.Errorf("x") }`},
		"fail now":             {"internal/p/x_test.go", `func TestA(t *testing.T){ t.FailNow() }`},
		"helper":               {"internal/p/x_test.go", `func TestA(t *testing.T){ assertEqual(t, compute(), 1) }`},
		"subtest":              {"internal/p/x_test.go", `func TestA(t *testing.T){ t.Run("x", func(t *testing.T){ t.Error() }) }`},
		"subtest renamed":      {"internal/p/x_test.go", `func TestA(t *testing.T){ t.Run("x", func(st *testing.T){ st.Error() }) }`},
		"cleanup assertion":    {"internal/p/x_test.go", `func TestA(t *testing.T){ t.Cleanup(func(){ t.Error() }) }`},
		"explicit panic":       {"internal/p/x_test.go", `func TestA(t *testing.T){ if compute() != 1 { panic("x") } }`},
		"other name":           {"internal/p/x_test.go", `func TestA(tt *testing.T){ tt.Fatal() }`},
		"stored in a struct":   {"internal/p/x_test.go", `func TestA(t *testing.T){ s := suite{t: t}; s.run() }`},
		"TestMain":             {"internal/p/x_test.go", `func TestMain(m *testing.M){ m.Run() }`},
		"lowercase after Test": {"internal/p/x_test.go", `func Testable(t *testing.T){}`},
		"method":               {"internal/p/x_test.go", `func (s suite) TestA(t *testing.T){}`},
		"benchmark":            {"internal/p/x_test.go", `func BenchmarkA(b *testing.B){ compute() }`},
		"not a test file":      {"internal/gatewaytest/x.go", `func TestA(t *testing.T){}`},
	} {
		_, findings := check(t, tc.file, testingImport+tc.body)
		if len(findings) != 0 {
			t.Errorf("%s: unexpected %v", name, findings)
		}
	}
}

// tree lays out a small repository: the support list, the budget and
// the given files.
func tree(t *testing.T, budget string, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	write := func(name, text string) {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(supportList, "# list\ninternal/support\n")
	if budget != "" {
		write(BudgetFile, budget)
	}
	for name, text := range files {
		write(name, text)
	}
	return root
}

const sleeper = "package p\nimport (\n\"testing\"\n\"time\"\n)\nfunc TestA(t *testing.T){ time.Sleep(1); t.Fatal() }\n"

// The whole command on a planted tree: test files and the test-support
// packages are scanned; product code, node_modules and testdata are not; a
// planted sleep beyond the budget fails, -lower writes a shrink back and
// refuses a growth.
func TestRunOnAPlantedTree(t *testing.T) {
	files := map[string]string{
		"internal/p/a_test.go":                sleeper,
		"internal/support/fixture.go":         "package support\nimport \"time\"\nfunc Wait(){ time.Sleep(1); time.Sleep(1) }\n",
		"internal/p/product.go":               "package p\nimport \"time\"\nfunc Wait(){ time.Sleep(1) }\n",
		"web/node_modules/m/x_test.go":        sleeper,
		"internal/p/testdata/fixture_test.go": "not Go at all",
	}
	run := func(root string, lower bool) (int, string) {
		var out, errs bytes.Buffer
		code := Run(root, lower, &out, &errs)
		return code, out.String() + errs.String()
	}
	exact := "{\n  \"internal/p/a_test.go\": 1,\n  \"internal/support/fixture.go\": 2\n}\n"
	if code, out := run(tree(t, exact, files), false); code != 0 || !strings.Contains(out, "3 time.Sleep calls in 2 files") {
		t.Fatalf("exact budget: %d %s", code, out)
	}
	grown := map[string]string{"internal/p/b_test.go": sleeper}
	for name, text := range files {
		grown[name] = text
	}
	root := tree(t, exact, grown)
	if code, out := run(root, false); code != 1 || !strings.Contains(out, "internal/p/b_test.go: time.Sleep budget exceeded: 1 calls, budget 0") {
		t.Fatalf("planted sleep: %d %s", code, out)
	}
	if code, out := run(root, true); code != 1 || !strings.Contains(out, "the budget only shrinks") {
		t.Fatalf("-lower accepted a growth: %d %s", code, out)
	}
	if data, _ := os.ReadFile(filepath.Join(root, BudgetFile)); string(data) != exact {
		t.Fatalf("a refused -lower rewrote the budget: %s", data)
	}
	shrunk := tree(t, "{\n  \"internal/p/a_test.go\": 4,\n  \"internal/support/fixture.go\": 2\n}\n", files)
	if code, out := run(shrunk, false); code != 1 || !strings.Contains(out, "budget not lowered: 1 calls, budget 4") {
		t.Fatalf("unlowered budget: %d %s", code, out)
	}
	if code, out := run(shrunk, true); code != 0 {
		t.Fatalf("-lower: %d %s", code, out)
	}
	if data, _ := os.ReadFile(filepath.Join(shrunk, BudgetFile)); string(data) != exact {
		t.Fatalf("lowered budget: %s", data)
	}
}

// Every input fails closed: no budget, a malformed or misspelled budget,
// no support list, a test file that does not parse.
func TestRunFailsClosed(t *testing.T) {
	for name, root := range map[string]string{
		"no budget":       tree(t, "", map[string]string{}),
		"malformed":       tree(t, "{\"a_test.go\": \"one\"}", map[string]string{}),
		"trailing data":   tree(t, "{} {}", map[string]string{}),
		"unparsable test": tree(t, "{}", map[string]string{"internal/p/x_test.go": "package p\nfunc {"}),
	} {
		var out, errs bytes.Buffer
		if code := Run(root, false, &out, &errs); code != 1 || !strings.Contains(errs.String(), "failed") {
			t.Errorf("%s: exit %d, %s%s", name, code, out.String(), errs.String())
		}
	}
	root := tree(t, "{}", map[string]string{})
	if err := os.Remove(filepath.Join(root, supportList)); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	if code := Run(root, false, &out, &errs); code != 1 || !strings.Contains(errs.String(), "test-support package list") {
		t.Errorf("no support list: exit %d, %s", code, errs.String())
	}
}

const handlerImports = "package p\nimport (\n\"net/http\"\n\"testing\"\n\"time\"\n\"github.com/m7gtw/gateway/internal/testwait\"\n)\nvar _ = time.Second\nvar _ = testwait.Limit\nvar _ testing.T\n"

// A fake server that waits on a channel with no deadline keeps its server's
// Close waiting when the test fails before the release: a bare receive, a
// receive of the request's own context (which net/http ends only once the
// body is read), a select between the two, an empty select.
func TestHandlerHoldsWithoutDeadlineFail(t *testing.T) {
	for name, body := range map[string]string{
		"bare receive":            `func f(release chan struct{}) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ <-release }) }`,
		"assigned receive":        `func f(release chan int) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ v := <-release; _ = v }) }`,
		"request context":         `func f() http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ <-r.Context().Done() }) }`,
		"select without deadline": `func f(release chan struct{}) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ select { case <-release: case <-r.Context().Done(): } }) }`,
		"empty select":            `func f() http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ select {} }) }`,
		"method":                  `type fake struct{ hold chan struct{} }` + "\n" + `func (f *fake) ServeHTTP(w http.ResponseWriter, req *http.Request){ <-f.hold }`,
		"other request name":      `func f(release chan struct{}) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request){ select { case <-release: case <-req.Context().Done(): } }) }`,
		"hold inside a case":      `func f(a, b chan struct{}) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ select { case <-a: <-b; default: } }) }`,
	} {
		_, findings := check(t, "internal/p/x_test.go", handlerImports+body)
		if len(findings) != 1 || findings[0].Message != HoldMessage {
			t.Errorf("%s: %v, want one hold finding", name, findings)
		}
	}
	// The fixtures of a test-support package are scanned too.
	if _, findings := check(t, "internal/gatewaytest/x.go", handlerImports+`func f(release chan struct{}) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ <-release }) }`); len(findings) != 1 {
		t.Errorf("support package: %v", findings)
	}
}

// A hold with a deadline passes: through internal/testwait, a timer, the
// test's own context, or a select that never blocks. So does waiting done
// by something the handler started, which does not hold the request.
func TestBoundedHandlerHoldsPass(t *testing.T) {
	for name, body := range map[string]string{
		"testwait hold":     `func f(t *testing.T, release chan struct{}) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ testwait.Hold(t, r, release, "release") }) }`,
		"testwait gone":     `func f(t *testing.T) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ testwait.Gone(t, r) }) }`,
		"testwait deadline": `func f(t *testing.T, release chan struct{}) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ d := testwait.NewDeadline(t, r, "release"); defer d.Stop(); select { case <-release: case <-r.Context().Done(): case <-d.C: } }) }`,
		"time.After":        `func f(release chan struct{}) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ select { case <-release: case <-time.After(time.Second): } }) }`,
		"timer":             `func f(release chan struct{}, timer *time.Timer) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ select { case <-release: case <-timer.C: } }) }`,
		"bounded pause":     `func f() http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ <-time.After(time.Millisecond) }) }`,
		"test context":      `func f(t *testing.T, release chan struct{}) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ select { case <-release: case <-t.Context().Done(): } }) }`,
		"default":           `func f(release chan struct{}) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ select { case <-release: default: } }) }`,
		"goroutine":         `func f(release chan struct{}) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ go func(){ <-release }() }) }`,
		"send":              `func f(arrived chan struct{}) http.Handler { return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request){ arrived <- struct{}{} }) }`,
		"not a handler":     `func f(release chan struct{}) { <-release }`,
	} {
		_, findings := check(t, "internal/p/x_test.go", handlerImports+body)
		if len(findings) != 0 {
			t.Errorf("%s: unexpected %v", name, findings)
		}
	}
}
