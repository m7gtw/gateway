package store

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

var updateBenchReadSQL = flag.Bool("update-bench-read-sql", false, "rewrite scripts/bench-analytics-store.sql.json from the store's statements")

const benchSQLPath = "../../scripts/bench-analytics-store.sql.json"

// sentSQL returns the text of the first statement the named function of a
// store source file hands to Query or QueryRow, with every Go expression
// in it other than a string literal replaced by its entry in parts (keyed
// by the expression as written). A statement built with fmt.Sprintf is
// its format, whose single %s is the entry "%s". The benchmark file is
// built from these, so a statement that is written inline in the store is
// shared without being copied anywhere.
func sentSQL(t *testing.T, file, function string, parts map[string]string) string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var eval func(ast.Expr) string
	eval = func(e ast.Expr) string {
		switch v := e.(type) {
		case *ast.BasicLit:
			if v.Kind == token.STRING {
				text, err := strconv.Unquote(v.Value)
				if err != nil {
					t.Fatal(err)
				}
				return text
			}
		case *ast.ParenExpr:
			return eval(v.X)
		case *ast.BinaryExpr:
			if v.Op == token.ADD {
				return eval(v.X) + eval(v.Y)
			}
		case *ast.CallExpr:
			if types.ExprString(v.Fun) == "fmt.Sprintf" {
				verb, ok := parts["%s"]
				if format := eval(v.Args[0]); ok && strings.Count(format, "%") == 1 && strings.Contains(format, "%s") {
					return strings.Replace(format, "%s", verb, 1)
				}
				t.Fatalf("%s %s: a format this test cannot fill", file, function)
			}
		}
		text, ok := parts[types.ExprString(e)]
		if !ok {
			t.Fatalf("%s %s: the statement now contains %s; say in bench_read_sql_test.go what the benchmark puts there", file, function, types.ExprString(e))
		}
		return text
	}
	var sql string
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != function {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || sql != "" {
				return sql == ""
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Query" || sel.Sel.Name == "QueryRow") && len(call.Args) >= 2 {
				sql = eval(call.Args[1])
				return false
			}
			return true
		})
	}
	if sql == "" {
		t.Fatalf("%s: no statement found in %s", file, function)
	}
	return sql
}

// benchmarkSQL is every statement the store benchmarks run against
// PostgreSQL, as the store sends it for the benchmark's fixed shape: no
// origin or helper filter, the default request log order, no query
// language expression. The scripts fill in the <<...>> marks.
func benchmarkSQL(t *testing.T) map[string]string {
	t.Helper()
	where := whereUsageOf(Filter{})
	usage := map[string]string{"whereUsageOf(f)": where, "usageAggregates": usageAggregates}
	logs, args, err := logWhere(LogFilter{})
	if err != nil {
		t.Fatal(err)
	}
	ordering, err := logOrdering("", "")
	if err != nil {
		t.Fatal(err)
	}
	logPage := sentSQL(t, "postgres.go", "ListUsage", map[string]string{"where": logs, "ordering": ordering})
	// The script binds the request log parameters by position.
	if highest := highestParameter(logPage); highest != len(args) {
		t.Fatalf("the request log page uses $%d and logWhere binds %d arguments", highest, len(args))
	}
	return map[string]string{
		"summary":     sentSQL(t, "analytics.go", "Summary", usage),
		"timeline":    sentSQL(t, "analytics.go", "Analytics", map[string]string{"whereUsageOf(f)": where, "usageAggregates": usageAggregates, "%s": "<<granularity>>"}),
		"breakdown":   sentSQL(t, "analytics.go", "usageBreakdownOf", map[string]string{"whereUsageOf(f)": where, "column": "<<column>>", "aggregates": usageAggregates, "extra": ""}),
		"by_tag":      sentSQL(t, "analytics.go", "usageTagBreakdown", usage),
		"by_end_user": sentSQL(t, "analytics.go", "endUserBreakdown", usage),
		"recent":      sentSQL(t, "analytics.go", "recentEvents", usage),
		"log_page":    logPage,
		// The script fills the three groups in per query.
		"mixed_sql": mixedSQL("<<rollup_group>>", "<<event_group>>", "<<tail>>"),
		// What the rollup build writes for whole days [$1, $2], which is
		// how the benchmarks seed their rollups.
		"rollup_build": rollupBuildSQL,
		"rollup_days":  rollupDaysSQL,
	}
}

func highestParameter(sql string) int {
	highest := 0
	for _, m := range regexp.MustCompile(`\$(\d+)`).FindAllStringSubmatch(sql, -1) {
		if n, _ := strconv.Atoi(m[1]); n > highest {
			highest = n
		}
	}
	return highest
}

// TestBenchmarkReadSQLIsTheProducts keeps the statements the store
// benchmarks run (scripts/bench-analytics-store.py and
// scripts/bench-gateway-store.py) the ones the store runs. The scripts
// read them from the checked-in file this test compares with the store's
// own text, so a change to the Team filter, to how requests are counted,
// to the request log page or to the rollup build fails here instead of
// leaving a benchmark timing a statement the product no longer runs. It
// needs no database.
func TestBenchmarkReadSQLIsTheProducts(t *testing.T) {
	var text bytes.Buffer
	enc := json.NewEncoder(&text)
	enc.SetEscapeHTML(false) // the comparisons stay readable in the file
	enc.SetIndent("", "  ")
	if err := enc.Encode(benchmarkSQL(t)); err != nil {
		t.Fatal(err)
	}
	want := text.Bytes()
	if *updateBenchReadSQL {
		if err := os.WriteFile(benchSQLPath, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(benchSQLPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is not the store's SQL any more; rewrite it with: go test ./internal/store -run TestBenchmarkReadSQLIsTheProducts -update-bench-read-sql", benchSQLPath)
	}
}

// TestBenchmarkSQLRunsPostgres: no gate runs the benchmark scripts against
// a database, so this prepares every statement of the checked-in file the
// way the scripts do (PREPARE, then EXECUTE with literals, as psql sends
// them) and has PostgreSQL plan it with the scripts' parameter shapes. A
// statement that no longer parses, or whose parameters the scripts would
// bind in the wrong number or type, fails here.
func TestBenchmarkSQLRunsPostgres(t *testing.T) {
	s, _ := inventoryTestStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	raw, err := os.ReadFile(benchSQLPath)
	if err != nil {
		t.Fatal(err)
	}
	var sql map[string]string
	if err := json.Unmarshal(raw, &sql); err != nil {
		t.Fatal(err)
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	const from, to, firstWhole, lastWhole = `'2026-08-03 12:00:00+00'`, `'2026-10-31 12:00:00+00'`, `'2026-08-04 00:00:00+00'`, `'2026-10-31 00:00:00+00'`
	usage := from + `,` + to + `,'','model-0','team_1','','','','{"env":"prod"}',''`
	mixed := func(rollupGroup, eventGroup, tail string) string {
		return strings.NewReplacer("<<rollup_group>>", rollupGroup, "<<event_group>>", eventGroup, "<<tail>>", tail).Replace(sql["mixed_sql"])
	}
	planned := map[string]bool{}
	for _, c := range []struct{ key, statement, values string }{
		{"summary", sql["summary"], usage},
		{"timeline", strings.ReplaceAll(sql["timeline"], "<<granularity>>", "hour"), usage},
		{"breakdown", strings.ReplaceAll(sql["breakdown"], "<<column>>", "status::text"), usage},
		{"by_tag", sql["by_tag"], usage + `,'app'`},
		{"by_end_user", sql["by_end_user"], usage},
		{"recent", sql["recent"], usage},
		{"log_page", sql["log_page"], from + `,` + to + `,'','','team_3','','','','provider-7','images','error',502,'{}',51,10000,'','','','','',''`},
		{"mixed_sql", mixed("''::text", "''::text", ""), usage + `,` + firstWhole + `,` + lastWhole},
		{"mixed_sql", mixed("day::timestamp AT TIME ZONE 'UTC'", "date_trunc('day', occurred_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'", "ORDER BY g"), usage + `,` + firstWhole + `,` + lastWhole},
		{"mixed_sql", mixed("model", "model", "ORDER BY 2 DESC,1 LIMIT 21"), usage + `,` + firstWhole + `,` + lastWhole},
		{"rollup_build", sql["rollup_build"], firstWhole + `,` + lastWhole},
		{"rollup_days", sql["rollup_days"], `'2026-08-04','2026-10-31'`},
	} {
		planned[c.key] = true
		if _, err := conn.Exec(ctx, `PREPARE bench AS `+c.statement); err != nil {
			t.Fatalf("%s does not prepare: %v", c.key, err)
		}
		if _, err := conn.Exec(ctx, `EXPLAIN EXECUTE bench(`+c.values+`)`); err != nil {
			t.Fatalf("%s does not plan with the benchmark's parameters: %v", c.key, err)
		}
		if _, err := conn.Exec(ctx, `DEALLOCATE bench`); err != nil {
			t.Fatal(err)
		}
	}
	for key := range sql {
		if !planned[key] {
			t.Errorf("%s is in the file and not planned here", key)
		}
	}
}
