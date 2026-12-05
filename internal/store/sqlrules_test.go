package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Two architecture rules of the stores, as tests over the SQL their source
// sends (sqlrules_extract_test.go reads it):
//
//   - tenant-filter: a list or aggregate read of an organization-owned
//     table compares its owner with a bound value or goes through the
//     organization filter. The organization is the tenant, so a read that
//     returns or counts rows of many owners without naming one is either a
//     cross-organization leak or a deliberate system-wide read (a worker, a
//     retention sweep, a global administrator's report) that says why.
//   - identity-key: a key that decides whether two rows are the same (a
//     unique index or constraint, an ON CONFLICT target, the sort key of a
//     deduplicating analytics table, a page cursor, the join of a batch
//     against what is already stored) carries the owner, so two
//     organizations that use the same natural ID keep a row each.
//
// A table is organization-owned when it has an owner column (ownerColumns)
// in the schema the migrations build. An exception names its function, how
// many statements of the function it covers, and why, in
// testdata/sqlrules-allow.txt; an exception that no longer matches fails
// too, so the list only holds what is still true.

// ownerColumns name the owner of a row: its team or its organization.
var ownerColumns = []string{"team_id", "team", "organization_id", "owner_team"}

// organizationFilters are the store's organization filter, the fragments
// every scoped read of recorded data is meant to go through
// (organization_scope.go and teamPredicate; teamScope, currentOrganization
// and teamScopeClause in the analytics store).
var organizationFilters = []string{
	"teamRows", "teamScopeRows", "teamPredicate", "teamsCurrentOrganization", "inCurrentOrganization",
	"inOrganizationOf", "recordedIn", "recordedForReader", "requestRows", "targetRows",
	"requestInCurrentOrganization", "traceInCurrentOrganization", "targetInCurrentOrganization",
	"currentOrganizationOf", "teamScope", "currentOrganization", "teamScopeClause",
}

// sqlRuleDirs are the stores the rules read, by the name the allow list
// uses.
var sqlRuleDirs = map[string]string{"store": ".", "clickhousestore": "../clickhousestore"}

type sqlFinding struct {
	Rule, Site string // Site is package/file.go:Function
	Line       int
	Detail     string
	Hash       string // the statement and the finding, see newSQLFinding
}

// newSQLFinding records a finding with the hash an exception names it by:
// the first 12 hex digits of the SHA-256 of the finding and the statement,
// lower case with its white space collapsed. Moving a statement keeps its
// exception; changing or replacing it needs a new review.
func newSQLFinding(rule, site string, st sqlStatement, detail string) sqlFinding {
	sum := sha256.Sum256([]byte(detail + "\n" + strings.Join(strings.Fields(sqlNormal(st.Text)), " ")))
	return sqlFinding{Rule: rule, Site: site + "/" + st.File + ":" + st.Func, Line: st.Line, Detail: detail, Hash: hex.EncodeToString(sum[:6])}
}

// sqlSchema is what the rules need of the schema: the owned tables and the
// columns that reference an owned table (a parent's ID).
type sqlSchema struct {
	owned   map[string]map[string]bool
	parents map[string]map[string]bool // per table: columns referencing an owned table
	keyed   map[string]*regexp.Regexp  // per set of tables: their keyed-read pattern
}

var (
	sqlCallMarker   = regexp.MustCompile(`\{[A-Za-z0-9_]+\(\)\}`)
	sqlValueMarker  = regexp.MustCompile(`\{\?(\w*)\}`)
	sqlName         = `((?:[\w?]+\.)?[\w?]+)`
	ruleCreateTable = regexp.MustCompile(`create\s+(?:unlogged\s+)?table\s+(?:if\s+not\s+exists\s+)?` + sqlName + `\s*\(`)
	ruleAlterTable  = regexp.MustCompile(`alter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?` + sqlName + `\s+([^;]*)`)
	sqlRenameTable  = regexp.MustCompile(`alter\s+table\s+(?:if\s+exists\s+)?` + sqlName + `\s+rename\s+to\s+` + sqlName)
	sqlAddColumn    = regexp.MustCompile(`add\s+column\s+(?:if\s+not\s+exists\s+)?(\w+)([^,;]*)`)
	sqlReferences   = regexp.MustCompile(`\breferences\s+(\w+)`)
	sqlForeignKey   = regexp.MustCompile(`foreign\s+key\s*\(([^)]*)\)\s*references\s+(\w+)`)
	sqlTableRef     = regexp.MustCompile(`\b(?:from|join)\s+(?:only\s+)?` + sqlName + `(\s*\()?`)
	sqlAggregate    = regexp.MustCompile(`\b(?:count|sum|avg|min|max|array_agg|json_agg|jsonb_agg|string_agg|bool_or|bool_and|percentile_cont|percentile_disc|uniq|uniqexact|uniqif|countif|sumif|grouparray|groupuniqarray|quantiles?\w*)\s*\(|\bgroup\s+by\b`)
	sqlOwner        = `(?:\b[a-z_][a-z0-9_]*\.)?(?:team_id|team|organization_id|owner_team)\b`
	sqlOwnerColumn  = regexp.MustCompile(sqlOwner)
	// A bound value: a parameter, a non-empty literal, ANY of a parameter.
	sqlBound     = `(?:\$|\?|'[^']+'|any\s*\(\s*[$?])`
	sqlOwnerTest = []*regexp.Regexp{
		regexp.MustCompile(sqlOwner + `\)?\s*=\s*` + sqlBound),
		regexp.MustCompile(sqlOwner + `\s+in\s*(?:\?|\(\s*(?:[$?']|select\b))`),
		regexp.MustCompile(sqlOwner + `\s+is\s+null\b`),
		regexp.MustCompile(`(?:\$\d+|\?)\s*=\s*(?:any\s*\(\s*)?` + sqlOwner),
		regexp.MustCompile(`coalesce\(\s*` + sqlOwner + `\s*,[^)]*\)\s*=\s*` + sqlBound),
		regexp.MustCompile(`\([^()]*` + sqlOwner + `[^()]*\)\s*(?:=|\bin\b)\s*\(\s*(?:select\b|[$?])`),
		regexp.MustCompile(`has\(\s*[$?][^,()]*,\s*(?:tostring\(\s*)?` + sqlOwner),
		regexp.MustCompile(`->>'(?:team_id|team|organization_id)'\)?\s*=\s*` + sqlBound),
	}
	sqlUnnestAlias = regexp.MustCompile(`unnest\s*\([^)]*\)\s*(?:as\s+)?(\w+)\s*\(`)
	sqlUniqueIndex = regexp.MustCompile(`create\s+unique\s+index\s+(?:concurrently\s+)?(?:if\s+not\s+exists\s+)?([\w?]+)\s+on\s+(?:only\s+)?` + sqlName + `\s*(?:using\s+\w+\s*)?\(`)
	sqlAddKey      = regexp.MustCompile(`add\s+(?:constraint\s+(\w+)\s+)?(?:unique|primary\s+key)\s*(?:nulls\s+not\s+distinct\s*)?\(`)
	sqlDropKey     = regexp.MustCompile(`drop\s+(?:constraint|index)\s+(?:concurrently\s+)?(?:if\s+exists\s+)?([\w.]+)`)
	sqlOnConflict  = regexp.MustCompile(`on\s+conflict\s*\(`)
	sqlInsertInto  = regexp.MustCompile(`insert\s+into\s+` + sqlName)
	sqlCreated     = regexp.MustCompile(`create\s+table\s+(?:if\s+not\s+exists\s+)?` + sqlName)
	sqlKeysetTuple = regexp.MustCompile(`\(\s*([a-z_][\w.]*(?:\s*,\s*[a-z_][\w.]*)+)\s*\)\s*[<>]=?\s*\(\s*[$?]`)
	sqlValue       = `[^\s()]+(?:\([^()]*\))?` // a parameter or a call on parameters
	sqlKeysetLink  = regexp.MustCompile(`\bor\s*\(\s*(?:tostring\(\s*)?([a-z_][\w.]*)\)?\s*=\s*` + sqlValue + `\s+and\s+\(?\s*(?:tostring\(\s*)?([a-z_][\w.]*)\)?\s*[<>]`)
	sqlBoundBefore = regexp.MustCompile(`(?:tostring\(\s*)?([a-z_][\w.]*)\)?\s*[<>]=?\s*` + sqlValue + `\s*$`)
	sqlUnnestJoin  = regexp.MustCompile(`join\s+unnest\s*\(`)
	sqlClauseEnd   = regexp.MustCompile(`\b(?:where|order\s+by|group\s+by|limit|join|union)\b`)
	sqlSortKey     = regexp.MustCompile(`engine\s*=\s*replacingmergetree\b[^;]*?\border\s+by\s*\(([^)]*)\)`)
)

// sqlNormal is a statement's text for the table and column patterns: no
// call markers, a marker of an unknown value as ?name, no quoting,
// lower case.
func sqlNormal(text string) string {
	text = sqlCallMarker.ReplaceAllString(text, "")
	text = sqlValueMarker.ReplaceAllString(text, "?$1")
	return strings.ToLower(strings.ReplaceAll(text, "`", ""))
}

func sqlBaseName(name string) string {
	return name[strings.LastIndex(name, ".")+1:]
}

// sqlBalanced returns the text inside the parenthesis opened just before
// start.
func sqlBalanced(text string, start int) string {
	depth := 1
	for i := start; i < len(text); i++ {
		switch text[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return text[start:i]
			}
		}
	}
	return text[start:]
}

// sqlSplitTop splits a list at its top-level commas.
func sqlSplitTop(list string) []string {
	var parts []string
	depth, from := 0, 0
	for i := 0; i < len(list); i++ {
		switch list[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(list[from:i]))
				from = i + 1
			}
		}
	}
	return append(parts, strings.TrimSpace(list[from:]))
}

func isOwnerColumn(name string) bool {
	for _, c := range ownerColumns {
		if name == c {
			return true
		}
	}
	return false
}

// namesOwner says whether a key's column list names an owner column.
func namesOwner(columns string) bool {
	return sqlOwnerColumn.MatchString(columns)
}

// isRowID says whether a key is the row's own generated ID alone.
func isRowID(columns string) bool {
	return strings.TrimSpace(columns) == "id"
}

// readSQLSchema builds the owned tables and parent keys from the DDL the
// statements hold. A table that ever had an owner column counts as owned,
// also after a later migration drops it: the rules then hold more tables,
// never fewer.
func readSQLSchema(stmts []sqlStatement) sqlSchema {
	owned := map[string]map[string]bool{}
	refs := map[string]map[string]string{}
	own := func(table, column string) {
		if owned[table] == nil {
			owned[table] = map[string]bool{}
		}
		owned[table][column] = true
	}
	ref := func(table, column, parent string) {
		if refs[table] == nil {
			refs[table] = map[string]string{}
		}
		refs[table][column] = parent
	}
	for _, st := range stmts {
		q := sqlNormal(st.Text)
		for _, m := range ruleCreateTable.FindAllStringSubmatchIndex(q, -1) {
			table := sqlBaseName(q[m[2]:m[3]])
			for _, part := range sqlSplitTop(sqlBalanced(q, m[1])) {
				words := strings.Fields(part)
				if len(words) == 0 {
					continue
				}
				if isOwnerColumn(words[0]) {
					own(table, words[0])
				}
				for _, fk := range sqlForeignKey.FindAllStringSubmatch(part, -1) {
					for _, c := range strings.Split(fk[1], ",") {
						ref(table, strings.TrimSpace(c), fk[2])
					}
				}
				if r := sqlReferences.FindStringSubmatch(part); r != nil && !strings.HasPrefix(part, "foreign") && !strings.HasPrefix(part, "constraint") {
					ref(table, words[0], r[1])
				}
			}
		}
		for _, m := range ruleAlterTable.FindAllStringSubmatch(q, -1) {
			table := sqlBaseName(m[1])
			for _, c := range sqlAddColumn.FindAllStringSubmatch(m[2], -1) {
				if isOwnerColumn(c[1]) {
					own(table, c[1])
				}
				if r := sqlReferences.FindStringSubmatch(c[2]); r != nil {
					ref(table, c[1], r[1])
				}
			}
			for _, fk := range sqlForeignKey.FindAllStringSubmatch(m[2], -1) {
				for _, c := range strings.Split(fk[1], ",") {
					ref(table, strings.TrimSpace(c), fk[2])
				}
			}
		}
	}
	// A renamed table keeps its owner and references under its new name.
	renames := [][2]string{}
	for _, st := range stmts {
		for _, m := range sqlRenameTable.FindAllStringSubmatch(sqlNormal(st.Text), -1) {
			renames = append(renames, [2]string{sqlBaseName(m[1]), sqlBaseName(m[2])})
		}
	}
	for changed := true; changed; {
		changed = false
		for _, r := range renames {
			for column := range owned[r[0]] {
				if !owned[r[1]][column] {
					own(r[1], column)
					changed = true
				}
			}
			for column, parent := range refs[r[0]] {
				if refs[r[1]][column] == "" {
					ref(r[1], column, parent)
					changed = true
				}
			}
		}
	}
	parents := map[string]map[string]bool{}
	for table, columns := range refs {
		for column, parent := range columns {
			if owned[parent] != nil {
				if parents[table] == nil {
					parents[table] = map[string]bool{}
				}
				parents[table][column] = true
			}
		}
	}
	return sqlSchema{owned: owned, parents: parents, keyed: map[string]*regexp.Regexp{}}
}

// ownedTables lists the owned tables a statement reads (FROM and JOIN).
func (s sqlSchema) ownedTables(q string) []string {
	var out []string
	for _, m := range sqlTableRef.FindAllStringSubmatch(q, -1) {
		if m[2] != "" { // a function: unnest(...), generate_series(...)
			continue
		}
		if table := sqlBaseName(m[1]); s.owned[table] != nil {
			out = append(out, table)
		}
	}
	return out
}

// keyedRead says whether a read is keyed by row IDs, or by the ID of an
// owned parent one of the tables it reads references, compared with a bound
// value: a point read, or the children of one parent, whose ID the caller
// obtained through a read that named the owner.
func (s sqlSchema) keyedRead(q string, tables []string) bool {
	columns := []string{"id"}
	for _, table := range tables {
		for column := range s.parents[table] {
			columns = append(columns, regexp.QuoteMeta(column))
		}
	}
	columns = uniqueSorted(columns)
	key := strings.Join(columns, "|")
	re := s.keyed[key]
	if re == nil {
		re = regexp.MustCompile(`(?:\b[a-z_][a-z0-9_]*\.)?\b(?:` + key + `)\s*(?:=\s*(?:any\s*\(\s*)?[$?]|\bin\s*\(\s*[$?])`)
		s.keyed[key] = re
	}
	return re.MatchString(q)
}

// carriesOwner says whether a key of table carries its owner: an owner
// column, the ID of an owned parent the table references, or the row's own
// ID alone.
func (s sqlSchema) carriesOwner(table, columns string) bool {
	if namesOwner(columns) || isRowID(columns) {
		return true
	}
	for _, column := range sqlSplitTop(columns) {
		if fields := strings.Fields(column); len(fields) > 0 && s.parents[table][sqlBaseName(fields[0])] {
			return true
		}
	}
	return false
}

// namesOwnerPredicate says whether a statement compares an owner column
// with something: a value, a list, another row's owner.
func namesOwnerPredicate(q string) bool {
	for _, re := range sqlOwnerTest {
		if re.MatchString(q) {
			return true
		}
	}
	// A batch joined from bound arrays: an owner compared with one of
	// its columns is compared with a bound value.
	for _, m := range sqlUnnestAlias.FindAllStringSubmatch(q, -1) {
		alias := regexp.QuoteMeta(m[1])
		if regexp.MustCompile(sqlOwner + `\s*=\s*` + alias + `\.\w+|\b` + alias + `\.\w+\s*=\s*` + sqlOwner).MatchString(q) {
			return true
		}
	}
	return false
}

// usesOrganizationFilter says whether one of the organization filter's
// fragments built the statement.
func usesOrganizationFilter(text string) bool {
	for _, name := range organizationFilters {
		if strings.Contains(text, "{"+name+"()}") {
			return true
		}
	}
	return false
}

// isRead says whether a statement is a list read (rows through Query) or an
// aggregate (one row of counts or sums through QueryRow). A single row read
// that aggregates nothing is a point read, outside the tenant rule.
func isRead(st sqlStatement, q string) (list, aggregate bool) {
	head := strings.TrimLeft(q, " \t\n(")
	if !strings.HasPrefix(head, "select") && !strings.HasPrefix(head, "with") {
		return false, false
	}
	switch st.Call {
	case "Query":
		return true, false
	case "QueryRow":
		return false, sqlAggregate.MatchString(q)
	}
	return false, false
}

// tenantFilterFindings are the list and aggregate reads of owned tables
// that name no owner, use no organization filter and are not keyed reads.
func tenantFilterFindings(site string, stmts []sqlStatement, schema sqlSchema) []sqlFinding {
	var out []sqlFinding
	for _, st := range stmts {
		q := sqlNormal(st.Text)
		list, aggregate := isRead(st, q)
		if !list && !aggregate {
			continue
		}
		tables := schema.ownedTables(q)
		if len(tables) == 0 {
			// A read the source does not spell whole cannot be shown to
			// name its owner: it fails closed.
			if unknown := schema.unnamedTables(q); len(unknown) > 0 && !usesOrganizationFilter(st.Text) && !namesOwnerPredicate(q) {
				out = append(out, newSQLFinding("tenant-filter", site, st, "reads "+strings.Join(unknown, ",")+", a table the source does not name"))
			}
			continue
		}
		if usesOrganizationFilter(st.Text) || namesOwnerPredicate(q) || schema.keyedRead(q, referencedTables(q)) {
			continue
		}
		out = append(out, newSQLFinding("tenant-filter", site, st, "reads "+strings.Join(uniqueSorted(tables), ",")+" naming no owner"))
	}
	// A list or aggregate the source does not spell at all.
	for _, st := range stmts {
		if st.Call != "Query" && st.Call != "QueryRow" {
			continue
		}
		if !startsWithSQL(sqlNormal(st.Text)) {
			out = append(out, newSQLFinding("tenant-filter", site, st, "a statement the source does not spell"))
		}
	}
	return out
}

// referencedTables lists every table a statement reads (FROM and JOIN),
// owned or not.
func referencedTables(q string) []string {
	var out []string
	for _, m := range sqlTableRef.FindAllStringSubmatch(q, -1) {
		if m[2] == "" {
			out = append(out, sqlBaseName(m[1]))
		}
	}
	return uniqueSorted(out)
}

// unnamedTables lists the tables a statement reads whose names the source
// does not spell (a name passed in at run time).
func (s sqlSchema) unnamedTables(q string) []string {
	var out []string
	for _, m := range sqlTableRef.FindAllStringSubmatch(q, -1) {
		if table := sqlBaseName(m[1]); m[2] == "" && strings.HasPrefix(table, "?") {
			out = append(out, table)
		}
	}
	return uniqueSorted(out)
}

// sqlKey is one unique or primary key the migrations declare, under the
// name PostgreSQL gives it.
type sqlKey struct {
	st      sqlStatement
	table   string
	name    string
	columns string
}

// identityKeyFindings are the identity keys of owned tables that carry no
// owner: neither an owner column, nor the ID of an owned parent (a rule, a
// prompt, a key: the parent's row names the owner), nor the row's own ID
// alone.
func identityKeyFindings(site string, stmts []sqlStatement, schema sqlSchema) []sqlFinding {
	var out []sqlFinding
	// A statement sent once per element of a list is read once per
	// element: one finding per site and key.
	reported := map[string]bool{}
	add := func(st sqlStatement, detail string) {
		f := newSQLFinding("identity-key", site, st, detail)
		if !reported[f.Site+" "+f.Hash] {
			reported[f.Site+" "+f.Hash] = true
			out = append(out, f)
		}
	}
	var keys []sqlKey
	dropped := map[string]bool{}
	for _, st := range stmts {
		q := sqlNormal(st.Text)
		for _, m := range sqlUniqueIndex.FindAllStringSubmatchIndex(q, -1) {
			keys = append(keys, sqlKey{st, sqlBaseName(q[m[4]:m[5]]), q[m[2]:m[3]], sqlBalanced(q, m[1])})
		}
		for _, m := range ruleCreateTable.FindAllStringSubmatchIndex(q, -1) {
			table := sqlBaseName(q[m[2]:m[3]])
			for _, part := range sqlSplitTop(sqlBalanced(q, m[1])) {
				if name, columns, ok := tableKey(table, part); ok {
					keys = append(keys, sqlKey{st, table, name, columns})
				}
			}
		}
		for _, m := range ruleAlterTable.FindAllStringSubmatch(q, -1) {
			table := sqlBaseName(m[1])
			for _, c := range sqlAddColumn.FindAllStringSubmatch(m[2], -1) {
				rest := " " + strings.Join(strings.Fields(c[2]), " ") + " "
				switch {
				case strings.Contains(rest, " primary key "):
					keys = append(keys, sqlKey{st, table, table + "_pkey", c[1]})
				case strings.Contains(rest, " unique "):
					keys = append(keys, sqlKey{st, table, table + "_" + c[1] + "_key", c[1]})
				}
			}
			for _, k := range sqlAddKey.FindAllStringSubmatchIndex(m[2], -1) {
				name := ""
				switch {
				case k[2] >= 0:
					name = m[2][k[2]:k[3]]
				case strings.Contains(m[2][k[0]:k[1]], "primary"):
					name = table + "_pkey"
				}
				keys = append(keys, sqlKey{st, table, name, sqlBalanced(m[2], k[1])})
			}
		}
		for _, m := range sqlDropKey.FindAllStringSubmatch(q, -1) {
			dropped[sqlBaseName(m[1])] = true
		}
		// ON CONFLICT targets, against the table of the INSERT before them.
		for _, m := range sqlOnConflict.FindAllStringIndex(q, -1) {
			inserts := sqlInsertInto.FindAllStringSubmatch(q[:m[0]], -1)
			if len(inserts) == 0 {
				continue
			}
			table := sqlBaseName(inserts[len(inserts)-1][1])
			if columns := sqlBalanced(q, m[1]); schema.owned[table] != nil && !schema.carriesOwner(table, columns) {
				add(st, "on conflict target of "+table+"("+columns+")")
			}
		}
		// The deduplicating sort key of an analytics table.
		for _, m := range sqlSortKey.FindAllStringSubmatch(q, -1) {
			if table := sqlCreated.FindStringSubmatch(q); table != nil && schema.owned[sqlBaseName(table[1])] != nil && !schema.carriesOwner(sqlBaseName(table[1]), m[1]) {
				add(st, "deduplicating sort key of "+sqlBaseName(table[1])+"("+m[1]+")")
			}
		}
		// Page cursors and batch joins of reads of owned tables.
		if len(schema.ownedTables(q)) == 0 {
			continue
		}
		for _, m := range sqlKeysetTuple.FindAllStringSubmatch(q, -1) {
			if columns := strings.Split(m[1], ","); !namesOwner(m[1]) && sqlBaseName(strings.TrimSpace(columns[len(columns)-1])) != "id" {
				add(st, "page cursor ("+strings.Join(strings.Fields(m[1]), "")+")")
			}
		}
		for _, cursor := range keysetChains(q) {
			if !namesOwner(strings.Join(cursor, ",")) && sqlBaseName(cursor[len(cursor)-1]) != "id" {
				add(st, "page cursor ("+strings.Join(cursor, ",")+")")
			}
		}
		// A batch joined against stored rows (a repeat check) matches by
		// identity; inside a read that already names the owner it cannot
		// reach another owner's rows.
		scoped := usesOrganizationFilter(st.Text) || namesOwnerPredicate(q)
		for _, m := range sqlUnnestJoin.FindAllStringIndex(q, -1) {
			if scoped {
				break
			}
			rest := q[m[1]:]
			on := strings.Index(rest, " on ")
			if on < 0 {
				continue
			}
			cond := rest[on+4:]
			if end := sqlClauseEnd.FindStringIndex(cond); end != nil {
				cond = cond[:end[0]]
			}
			if !namesOwner(cond) {
				add(st, "batch joined on ("+strings.Join(strings.Fields(cond), " ")+")")
			}
		}
	}
	// A key a migration drops is judged by what stands under its name
	// afterwards: dropped with no other definition, it is gone; replaced by
	// a definition that carries the owner, the replacement holds; defined
	// again without the owner (dropped and created unchanged), it is
	// reported.
	byName := map[string][]sqlKey{}
	for _, k := range keys {
		byName[k.table+" "+k.name] = append(byName[k.table+" "+k.name], k)
	}
	for _, k := range keys {
		if schema.owned[k.table] == nil || schema.carriesOwner(k.table, k.columns) {
			continue
		}
		if k.name != "" && dropped[k.name] {
			same := byName[k.table+" "+k.name]
			replaced := len(same) == 1
			for _, other := range same {
				replaced = replaced || schema.carriesOwner(other.table, other.columns)
			}
			if replaced {
				continue
			}
		}
		add(k.st, "key of "+k.table+"("+strings.Join(strings.Fields(k.columns), " ")+")")
	}
	return out
}

// keysetChains are the page cursors a statement spells as a chain, the
// form of a store without row-value comparison: a < ? OR (a = ? AND (b <
// ? OR (b = ? AND c < ?))) is the cursor (a, b, c).
func keysetChains(q string) [][]string {
	var out [][]string
	var cursor []string
	for _, i := range sqlKeysetLink.FindAllStringSubmatchIndex(q, -1) {
		m := []string{q[i[0]:i[1]], q[i[2]:i[3]], q[i[4]:i[5]]}
		if len(cursor) > 0 && cursor[len(cursor)-1] == m[1] {
			cursor = append(cursor, m[2])
			continue
		}
		// A link opens a cursor only after its column's own bound
		// (a < ? OR (a = ? AND ...)); anything else is an ordinary filter.
		if bound := sqlBoundBefore.FindStringSubmatch(q[:i[0]]); bound == nil || bound[1] != m[1] {
			continue
		}
		if len(cursor) > 0 {
			out = append(out, cursor)
		}
		cursor = []string{m[1], m[2]}
	}
	if len(cursor) > 0 {
		out = append(out, cursor)
	}
	return out
}

// tableKey reads a key from one part of a CREATE TABLE body: a table
// constraint, or a column declared UNIQUE or PRIMARY KEY, under the name
// PostgreSQL gives it.
func tableKey(table, part string) (name, columns string, ok bool) {
	head := part
	if strings.HasPrefix(head, "constraint ") {
		fields := strings.Fields(head)
		if len(fields) < 3 {
			return "", "", false
		}
		name, head = fields[1], strings.Join(fields[2:], " ")
	}
	for _, prefix := range []string{"unique", "primary key"} {
		if !strings.HasPrefix(head, prefix) {
			continue
		}
		i := strings.Index(head, "(")
		if i < 0 {
			return "", "", false
		}
		columns = sqlBalanced(head, i+1)
		if name == "" {
			name = table + "_pkey"
			if prefix == "unique" {
				name = table + "_" + strings.Join(strings.Fields(strings.ReplaceAll(columns, ",", " ")), "_") + "_key"
			}
		}
		return name, columns, true
	}
	words := strings.Fields(head)
	if len(words) < 2 || strings.HasPrefix(head, "foreign") || strings.HasPrefix(head, "check") || strings.HasPrefix(head, "exclude") {
		return "", "", false
	}
	rest := " " + strings.Join(words[1:], " ") + " "
	switch {
	case strings.Contains(rest, " primary key "):
		return table + "_pkey", words[0], true
	case strings.Contains(rest, " unique "):
		return table + "_" + words[0] + "_key", words[0], true
	}
	return "", "", false
}

// sqlAllowance is one reviewed exception: how many findings of one rule
// one function may have, and why.
type sqlAllowance struct {
	count  int
	reason string
}

// sqlAllowList is where the reviewed exceptions live.
const sqlAllowList = "testdata/sqlrules-allow.txt"

// parseSQLAllowances reads the exceptions: per line a rule, a site
// (package/file.go:Function), the statement's hash (newSQLFinding), how
// many such statements the function sends, and the reason, which may not
// be empty.
func parseSQLAllowances(text string) (map[string]sqlAllowance, error) {
	out := map[string]sqlAllowance{}
	for n, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.SplitN(line, " ", 5)
		if len(fields) < 5 || strings.TrimSpace(fields[4]) == "" {
			return nil, fmt.Errorf("line %d: want <rule> <package/file.go:Function> <hash> <count> <reason>", n+1)
		}
		if fields[0] != "tenant-filter" && fields[0] != "identity-key" {
			return nil, fmt.Errorf("line %d: unknown rule %q", n+1, fields[0])
		}
		if len(fields[2]) != 12 || strings.Trim(fields[2], "0123456789abcdef") != "" {
			return nil, fmt.Errorf("line %d: the hash is 12 lower-case hex digits", n+1)
		}
		count, err := strconv.Atoi(fields[3])
		if err != nil || count < 1 {
			return nil, fmt.Errorf("line %d: the count must be a positive number", n+1)
		}
		key := fields[0] + " " + fields[1] + " " + fields[2]
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("line %d: %s is listed twice", n+1, key)
		}
		out[key] = sqlAllowance{count: count, reason: strings.TrimSpace(fields[4])}
	}
	return out, nil
}

// checkSQLAllowances compares findings with the exceptions, statement by
// statement: a finding with no exception (a new statement, or a reviewed
// one changed), a different count, or an exception with no finding left
// all fail.
func checkSQLAllowances(findings []sqlFinding, allowed map[string]sqlAllowance) []string {
	got := map[string][]sqlFinding{}
	for _, f := range findings {
		key := f.Rule + " " + f.Site + " " + f.Hash
		got[key] = append(got[key], f)
	}
	var problems []string
	for key, fs := range got {
		a, ok := allowed[key]
		if ok && a.count == len(fs) {
			continue
		}
		var lines []string
		for _, f := range fs {
			lines = append(lines, fmt.Sprintf("    line %d: %s", f.Line, f.Detail))
		}
		if !ok {
			problems = append(problems, fmt.Sprintf("%s %d: %d finding(s), no exception:\n%s", key, len(fs), len(fs), strings.Join(lines, "\n")))
		} else {
			problems = append(problems, fmt.Sprintf("%s: %d finding(s), the exception allows %d:\n%s", key, len(fs), a.count, strings.Join(lines, "\n")))
		}
	}
	for key := range allowed {
		if _, ok := got[key]; !ok {
			problems = append(problems, key+": the exception matches nothing; remove it")
		}
	}
	sort.Strings(problems)
	return problems
}

// storeSQLFindings runs both rules over one store's directory.
func storeSQLFindings(t *testing.T, name, dir string) ([]sqlFinding, []sqlStatement, sqlSchema) {
	t.Helper()
	stmts := readSQLStatements(t, dir)
	schema := readSQLSchema(stmts)
	return append(tenantFilterFindings(name, stmts, schema), identityKeyFindings(name, stmts, schema)...), stmts, schema
}

// Every list and aggregate read of an organization-owned table names its
// owner, and every identity key carries it, in both stores, apart from the
// reviewed exceptions.
func TestStoreSQLFollowsTheTenantRules(t *testing.T) {
	b, err := os.ReadFile(sqlAllowList)
	if err != nil {
		t.Fatal(err)
	}
	allowed, err := parseSQLAllowances(string(b))
	if err != nil {
		t.Fatal(sqlAllowList, err)
	}
	// Fail closed: a reader that lost the statements or the schema would
	// find nothing to report.
	anchors := map[string][]string{
		"store":           {"gateway_spans", "gateway_usage_events", "gateway_eval_scores", "gateway_console_invitations", "gateway_teams"},
		"clickhousestore": {"gateway_spans_v1", "gateway_evaluation_results_v1", "gateway_trace_summaries_v1"},
	}
	minimum := map[string]int{"store": 2500, "clickhousestore": 80}
	var findings []sqlFinding
	for _, name := range []string{"store", "clickhousestore"} {
		got, stmts, schema := storeSQLFindings(t, name, sqlRuleDirs[name])
		if len(stmts) < minimum[name] {
			t.Fatalf("%s: read %d statements, expected at least %d; the reader no longer finds them", name, len(stmts), minimum[name])
		}
		for _, table := range anchors[name] {
			if schema.owned[table] == nil {
				t.Fatalf("%s: %s is not an owned table; the schema reader no longer finds its owner", name, table)
			}
		}
		findings = append(findings, got...)
	}
	if problems := checkSQLAllowances(findings, allowed); len(problems) > 0 {
		t.Fatalf("store SQL against the tenant rules (fix the statement, or add a reviewed exception with its reason to %s):\n%s", sqlAllowList, strings.Join(problems, "\n"))
	}
}

// The rules on planted violations: each statement the fixture marks is
// reported, with the reason, and its correct twin is not.
func TestSQLRulesReportPlantedViolations(t *testing.T) {
	got, _, _ := storeSQLFindings(t, "planted", "testdata/sqlrules/planted")
	var lines []string
	for _, f := range got {
		lines = append(lines, f.Rule+" "+strings.TrimPrefix(f.Site, "planted/planted.go:")+" "+f.Detail)
	}
	sort.Strings(lines)
	want := []string{
		"identity-key EventPage page cursor (at,event_id)",
		"identity-key StoredNames batch joined on (g.name=k.n)",
		"identity-key ThingPage page cursor (created_at,name)",
		"identity-key UpsertThing on conflict target of gateway_things(name)",
		"identity-key migrate deduplicating sort key of gateway_events_v1(event_id)",
		"identity-key migrate key of gateway_notes(label)",
		"identity-key migrate key of gateway_tags(tag)",
		"identity-key migrate key of gateway_things(name)",
		"tenant-filter CountThings reads gateway_things naming no owner",
		"tenant-filter EachStatement reads gateway_notes naming no owner",
		"tenant-filter FromAMap a statement the source does not spell",
		"tenant-filter StoredNames reads gateway_things naming no owner",
		"tenant-filter TagsOfThing reads gateway_tags naming no owner",
		"tenant-filter ThingsLabelled reads gateway_notes,gateway_things naming no owner",
		"tenant-filter ThingsNamed reads gateway_things naming no owner",
		"tenant-filter ThingsThroughWrapper reads gateway_things naming no owner",
		"tenant-filter ThingsWithNotes reads gateway_notes,gateway_things naming no owner",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("planted findings:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

// The span identity fix replaced a repeat check and two page cursors that
// ignored the team: the rules report each statement as it stood before the
// fix, and none as the fix wrote it.
func TestSQLRulesReportWhatTheSpanIdentityFixReplaced(t *testing.T) {
	before, _, _ := storeSQLFindings(t, "before", "testdata/sqlrules/spanidentity-before")
	var lines []string
	for _, f := range before {
		lines = append(lines, f.Rule+" "+strings.TrimPrefix(f.Site, "before/spans.go:")+" "+f.Detail)
	}
	sort.Strings(lines)
	want := []string{
		"identity-key ListSpans page cursor (started_at,span_id)",
		"identity-key listSpans page cursor (started_at,span_id)",
		"identity-key withoutStoredSpans batch joined on (g.trace_id=k.t and g.span_id=k.sp and g.started_at=k.st)",
		"tenant-filter withoutStoredSpans reads gateway_spans naming no owner",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("before the fix:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if after, _, _ := storeSQLFindings(t, "after", "testdata/sqlrules/spanidentity-after"); len(after) != 0 {
		t.Fatalf("after the fix: %+v", after)
	}
}

// The exception list fails closed: a finding without an exception, a count
// that no longer matches and an exception left over all fail, and a line
// without a reason is refused.
func TestSQLAllowancesFailClosed(t *testing.T) {
	findings := []sqlFinding{
		{Rule: "tenant-filter", Site: "store/a.go:F", Line: 1, Detail: "x", Hash: "aaaaaaaaaaaa"},
		{Rule: "tenant-filter", Site: "store/a.go:F", Line: 2, Detail: "x", Hash: "aaaaaaaaaaaa"},
		{Rule: "identity-key", Site: "store/b.go:G", Line: 3, Detail: "z", Hash: "bbbbbbbbbbbb"},
	}
	allowed, err := parseSQLAllowances("# reviewed\ntenant-filter store/a.go:F aaaaaaaaaaaa 2 a worker reads every organization\n")
	if err != nil {
		t.Fatal(err)
	}
	if problems := checkSQLAllowances(findings[:2], allowed); len(problems) != 0 {
		t.Fatal("matching exception", problems)
	}
	problems := checkSQLAllowances(findings, allowed)
	if len(problems) != 1 || !strings.Contains(problems[0], "identity-key store/b.go:G bbbbbbbbbbbb 1: 1 finding(s), no exception") {
		t.Fatal("finding without an exception", problems)
	}
	problems = checkSQLAllowances(findings[:1], allowed)
	if len(problems) != 1 || !strings.Contains(problems[0], "the exception allows 2") {
		t.Fatal("count that no longer matches", problems)
	}
	problems = checkSQLAllowances(nil, allowed)
	if len(problems) != 1 || !strings.Contains(problems[0], "matches nothing") {
		t.Fatal("left-over exception", problems)
	}
	// A reviewed statement swapped for another in the same function is a
	// new finding, and the old exception is left over.
	swapped := []sqlFinding{findings[0], findings[1]}
	swapped[1].Hash = "cccccccccccc"
	if problems = checkSQLAllowances(swapped, allowed); len(problems) != 2 {
		t.Fatal("swapped statement", problems)
	}
	for _, bad := range []string{
		"tenant-filter store/a.go:F aaaaaaaaaaaa 2",
		"tenant-filter store/a.go:F aaaaaaaaaaaa 2  ",
		"tenant-filter store/a.go:F 2 a reason without a hash",
		"tenant-filter store/a.go:F aaaaaaaaaaaa two reason",
		"tenant-filter store/a.go:F aaaaaaaaaaaa 0 reason",
		"other-rule store/a.go:F aaaaaaaaaaaa 1 reason",
		"tenant-filter store/a.go:F aaaaaaaaaaaa 1 reason\ntenant-filter store/a.go:F aaaaaaaaaaaa 1 again",
	} {
		if _, err := parseSQLAllowances(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
