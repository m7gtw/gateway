package store

import (
	"strings"
	"testing"
)

// The rules read the schema from the migrations' source; the database the
// migrations build is the oracle. Every table with an owner column must be
// owned for the rules, and every unique key of an owned table that carries
// no owner (judged by the database's own foreign keys) must be one the
// identity rule reports, so a key the source reader misses cannot pass
// unseen.
func TestSQLRulesReadTheMigratedSchemaPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	stmts := readSQLStatements(t, ".")
	schema := readSQLSchema(stmts)

	live := map[string]map[string]bool{}
	rows, err := s.pool.Query(ctx, `SELECT c.relname, a.attname FROM pg_class c
 JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped
 WHERE c.relnamespace=current_schema()::regnamespace AND c.relkind IN ('r','p') AND NOT c.relispartition AND a.attname = ANY($1)`, ownerColumns)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatal(err)
		}
		if live[table] == nil {
			live[table] = map[string]bool{}
		}
		live[table][column] = true
		if !schema.owned[table][column] {
			t.Errorf("%s.%s names the owner in the database, but the rules do not read it from the migrations", table, column)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(live) < 50 {
		t.Fatalf("the database has %d owned tables; the query no longer finds them", len(live))
	}

	parents := map[string]map[string]bool{}
	rows, err = s.pool.Query(ctx, `SELECT c.relname, a.attname, p.relname FROM pg_constraint k
 JOIN pg_class c ON c.oid=k.conrelid
 JOIN pg_class p ON p.oid=k.confrelid
 JOIN pg_attribute a ON a.attrelid=k.conrelid AND a.attnum=k.conkey[1]
 WHERE k.contype='f' AND k.connamespace=current_schema()::regnamespace AND cardinality(k.conkey)=1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var table, column, parent string
		if err := rows.Scan(&table, &column, &parent); err != nil {
			t.Fatal(err)
		}
		if live[parent] != nil {
			if parents[table] == nil {
				parents[table] = map[string]bool{}
			}
			parents[table][column] = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	reported := map[string]bool{}
	for _, f := range identityKeyFindings("store", stmts, schema) {
		if rest, ok := strings.CutPrefix(f.Detail, "key of "); ok {
			reported[strings.Join(strings.Fields(rest), "")] = true
		}
	}
	rows, err = s.pool.Query(ctx, `SELECT t.relname, lower(pg_get_indexdef(x.indexrelid)) FROM pg_index x
 JOIN pg_class t ON t.oid=x.indrelid
 WHERE x.indisunique AND t.relnamespace=current_schema()::regnamespace AND NOT t.relispartition`)
	if err != nil {
		t.Fatal(err)
	}
	keys := 0
	for rows.Next() {
		var table, definition string
		if err := rows.Scan(&table, &definition); err != nil {
			t.Fatal(err)
		}
		keys++
		open := strings.Index(definition, " (")
		if live[table] == nil || open < 0 {
			continue
		}
		columns := sqlBalanced(definition, open+2)
		carries := namesOwner(columns) || isRowID(columns)
		for _, column := range sqlSplitTop(columns) {
			carries = carries || parents[table][column]
		}
		if !carries && !reported[table+"("+strings.Join(strings.Fields(columns), "")+")"] {
			t.Errorf("unique key %s(%s) carries no owner and the identity rule does not report it", table, columns)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if keys < 100 {
		t.Fatalf("the database has %d unique keys; the query no longer finds them", keys)
	}
}
