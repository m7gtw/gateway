// Package planted holds statements for sqlbuild_test.go: each function named
// bad... builds SQL text from a value the source does not spell and must be
// reported; each named good... is its correct twin and must not be.
package planted

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

type pool struct{}

func (pool) Query(ctx context.Context, sql string, args ...any) (any, error) { return nil, nil }
func (pool) Exec(ctx context.Context, sql string, args ...any) (any, error)  { return nil, nil }

type filter struct {
	Team, Sort, Column string
	Limit              int
}

var db pool

const columns = "id,team_id,name"

var sortColumns = map[string]string{"name": "name", "created": "created_at"}

// A request value joined into the text: the classic injection.
func badConcat(ctx context.Context, f filter) {
	db.Query(ctx, "SELECT "+columns+" FROM gateway_teams WHERE name='"+f.Team+"'")
}

func goodArgument(ctx context.Context, f filter) {
	db.Query(ctx, "SELECT "+columns+" FROM gateway_teams WHERE name=$1", f.Team)
}

// A request value formatted into the text.
func badSprintf(ctx context.Context, f filter) {
	db.Query(ctx, fmt.Sprintf("SELECT %s FROM gateway_teams ORDER BY %s LIMIT %d", columns, f.Sort, f.Limit))
}

func goodSprintf(ctx context.Context, f filter) {
	db.Query(ctx, fmt.Sprintf("SELECT %s FROM gateway_teams ORDER BY name LIMIT %d", columns, f.Limit))
}

// A value that reaches the text through a helper and a local.
func badThroughHelper(ctx context.Context, f filter) {
	where := []string{"true"}
	where = append(where, equals("team_id", f.Team))
	sql := "SELECT " + columns + " FROM gateway_teams WHERE " + strings.Join(where, " AND ")
	db.Query(ctx, sql)
}

func equals(column, value string) string { return column + "='" + value + "'" }

// The same shape with placeholders: the helper returns only a number.
func goodThroughHelper(ctx context.Context, f filter) {
	args := []any{}
	where := []string{"true"}
	add := func(clause string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(clause, "?", "$"+strconv.Itoa(len(args))))
	}
	add("team_id=?", f.Team)
	sql := "SELECT " + columns + " FROM gateway_teams WHERE " + strings.Join(where, " AND ")
	db.Query(ctx, sql, args...)
}

// An exported function can be called with anything.
func BadExportedParameter(ctx context.Context, table string) {
	db.Exec(ctx, "DELETE FROM "+table+" WHERE id=$1", 1)
}

func goodParameter(ctx context.Context, table string) {
	db.Exec(ctx, "DELETE FROM "+table+" WHERE id=$1", 1)
}

func callsGoodParameter(ctx context.Context) {
	goodParameter(ctx, "gateway_teams")
	goodParameter(ctx, "gateway_keys")
}

// An unexported function one caller feeds a request value.
func badParameter(ctx context.Context, table string) {
	db.Exec(ctx, "DELETE FROM "+table+" WHERE id=$1", 1)
}

func callsBadParameter(ctx context.Context, f filter) {
	badParameter(ctx, "gateway_teams")
	badParameter(ctx, f.Column)
}

// A column picked by the request from a fixed set is a constant; the
// request's own text is not.
func goodColumnSwitch(ctx context.Context, f filter) {
	db.Query(ctx, "SELECT "+columns+" FROM gateway_teams ORDER BY "+sortColumn(f.Sort))
}

func sortColumn(name string) string {
	switch name {
	case "created":
		return "created_at"
	}
	return "name"
}

func goodColumnMap(ctx context.Context, f filter) {
	db.Query(ctx, "SELECT "+columns+" FROM gateway_teams ORDER BY "+sortColumns[f.Sort])
}

func badColumnPassedThrough(ctx context.Context, f filter) {
	db.Query(ctx, "SELECT "+columns+" FROM gateway_teams ORDER BY "+passThrough(f.Sort))
}

func passThrough(name string) string {
	if name == "" {
		return "name"
	}
	return name
}

// A name declared again in an inner block is another variable: the outer
// one is a placeholder, the inner one request data that goes as an argument.
func goodShadow(ctx context.Context, f filter) {
	teams := "$1"
	if f.Team != "" {
		teams := strings.Split(f.Team, ",")
		db.Query(ctx, "SELECT 1 FROM gateway_teams WHERE id=ANY($1)", teams)
	}
	db.Query(ctx, "SELECT "+columns+" FROM gateway_teams WHERE id=ANY("+teams+")", f.Team)
}

func badShadow(ctx context.Context, f filter) {
	teams := "$1"
	if f.Team != "" {
		teams = f.Team
	}
	db.Query(ctx, "SELECT "+columns+" FROM gateway_teams WHERE id=ANY("+teams+")")
}

// A statement list sent in a loop, and a table of literals.
func goodStatementList(ctx context.Context) {
	for _, statement := range []string{"CREATE TABLE a(id int)", "CREATE INDEX a_id ON a(id)"} {
		db.Exec(ctx, statement)
	}
	for _, t := range []struct{ table, column string }{{"gateway_teams", "id"}, {"gateway_keys", "team_id"}} {
		db.Exec(ctx, "UPDATE "+t.table+" SET "+t.column+"="+t.column)
	}
}
