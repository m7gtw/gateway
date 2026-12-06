package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"regexp"
	"regexp/syntax"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/api"
)

// Lexical search for Ask AI: grep and sed over what the asker may
// read, implemented here with Go's RE2, never by running a host program.
// RE2 matches in time linear in the input, so a pathological pattern
// cannot backtrack; the scan is further bounded in records, bytes, line
// length and time. Records come from the console's own GET endpoints with
// the asker's session (request logs, audit), so RBAC, team scope and flags
// are the screens'; text sources are the effective configuration (secrets
// redacted), the documentation build the gateway serves and the embedded
// OpenAPI. Everything returned is data: a logged value that reads like an
// instruction is just a matched string.

const (
	askSearchMaxPattern  = 512
	askSearchMaxRecords  = 2000
	askSearchPageSize    = 100
	askSearchMaxBytes    = 16 << 20
	askSearchMaxLine     = 2000
	askSearchMaxResults  = 50
	askSearchMaxTally    = 50
	askSearchMaxDocFile  = 2 << 20
	askSearchTimeBudget  = 10 * time.Second
	askReadDocMaxLines   = 200
	askSearchMaxContexts = 3
)

type askSearchArgs struct {
	Source     string `json:"source"`
	Pattern    string `json:"pattern"`
	IgnoreCase bool   `json:"ignore_case"`
	Field      string `json:"field"`
	Invert     bool   `json:"invert"`
	CountBy    string `json:"count_by"`
	Extract    string `json:"extract"`
	Context    int    `json:"context"`
	MaxResults int    `json:"max_results"`
	// Record source filters, passed to the console endpoint as is.
	From       string `json:"from"`
	To         string `json:"to"`
	Team       string `json:"team"`
	Model      string `json:"model"`
	Provider   string `json:"provider"`
	KeyID      string `json:"key_id"`
	Operation  string `json:"operation"`
	Status     string `json:"status"`
	StatusCode int    `json:"status_code"`
}

// askRecord is one flattened record: ordered field names and values.
type askRecord struct {
	keys   []string
	values map[string]string
}

func (r askRecord) line() string {
	var b strings.Builder
	for i, k := range r.keys {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(r.values[k])
	}
	return b.String()
}

// askLine is one line of a text source.
type askLine struct {
	file string
	no   int
	text string
}

// compileAskPattern compiles RE2 with the size bounds above. Go's parser
// already refuses repeat counts above 1000 and programs that are too large.
func compileAskPattern(pattern string, ignoreCase bool) (*regexp.Regexp, error) {
	if pattern == "" || len(pattern) > askSearchMaxPattern || !utf8.ValidString(pattern) {
		return nil, fmt.Errorf("pattern must be 1-%d bytes of UTF-8", askSearchMaxPattern)
	}
	if ignoreCase {
		pattern = "(?i)" + pattern
	}
	// RE2 is linear in the text but also in the size of the compiled
	// program: (.{0,30}){0,30} is ~1900 instructions run per byte. Counted
	// repeats above 100, a repetition inside a counted repeat above 10
	// ((.*){0,30}) and programs above 500 instructions are refused; nested
	// stars such as (\d+\.)+ stay allowed, they are linear in RE2. What
	// remains is bounded by the scan's time budget (scan_stopped).
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil, fmt.Errorf("invalid RE2 pattern: %s", strings.TrimPrefix(err.Error(), "error parsing regexp: "))
	}
	if askRepeatTooLarge(parsed) {
		return nil, fmt.Errorf("counted repeats above %d are not allowed", askMaxRepeat)
	}
	if askNestedRepeat(parsed, false) {
		return nil, fmt.Errorf("a repetition inside a counted repeat above %d is not allowed; simplify the pattern", askMaxNestedCount)
	}
	if prog, err := syntax.Compile(parsed.Simplify()); err != nil || len(prog.Inst) > askMaxProgram {
		return nil, fmt.Errorf("pattern too complex; use a simpler expression")
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("invalid RE2 pattern: %s", strings.TrimPrefix(err.Error(), "error parsing regexp: "))
	}
	return re, nil
}

const (
	askMaxRepeat  = 100
	askMaxProgram = 500
	// askCheckBytes is how much text is matched between deadline checks:
	// about a quarter second at the largest allowed program.
	askCheckBytes = 128 << 10
	// askMaxRecordBytes bounds one flattened record.
	askMaxRecordBytes = 64 << 10
	// askMaxNestedCount is the largest counted repeat that may contain
	// another repetition: (?:\d{1,3}\.){3} is fine, (.*){0,30} is not.
	askMaxNestedCount = 10
)

func askNestedRepeat(re *syntax.Regexp, insideCounted bool) bool {
	repeat := re.Op == syntax.OpStar || re.Op == syntax.OpPlus || re.Op == syntax.OpRepeat
	if repeat && insideCounted {
		return true
	}
	counted := re.Op == syntax.OpRepeat && (re.Max > askMaxNestedCount || re.Min > askMaxNestedCount)
	for _, sub := range re.Sub {
		if askNestedRepeat(sub, insideCounted || counted) {
			return true
		}
	}
	return false
}

func askRepeatTooLarge(re *syntax.Regexp) bool {
	if re.Op == syntax.OpRepeat && (re.Max > askMaxRepeat || re.Min > askMaxRepeat) {
		return true
	}
	for _, sub := range re.Sub {
		if askRepeatTooLarge(sub) {
			return true
		}
	}
	return false
}

// runAskSearch dispatches one search. It returns the tool result (JSON) and
// a one-line summary for the step list.
func (s *Server) runAskSearch(ctx context.Context, caller askCaller, a askSearchArgs) (map[string]any, string, int) {
	re, err := compileAskPattern(a.Pattern, a.IgnoreCase)
	if err != nil {
		return map[string]any{"error": "invalid_pattern", "message": err.Error()}, "invalid pattern", 400
	}
	if a.MaxResults <= 0 {
		a.MaxResults = 20
	}
	a.MaxResults = min(a.MaxResults, askSearchMaxResults)
	a.Context = min(max(a.Context, 0), askSearchMaxContexts)
	var extract string
	if a.Extract != "" {
		if len(a.Extract) > 200 {
			return map[string]any{"error": "invalid_extract", "message": "extract is at most 200 bytes"}, "invalid extract", 400
		}
		extract = a.Extract
	}
	// timeout-policy:fixed the search tool's time budget across pages, answered as partial when spent; each page is a console handler with its own admin bound
	ctx, cancel := context.WithTimeout(ctx, askSearchTimeBudget)
	defer cancel()
	switch a.Source {
	case "request_logs", "audit":
		records, scanned, partial, status, problemBody := s.askFetchRecords(ctx, caller, a)
		if status != 200 {
			return problemBody, fmt.Sprintf("source refused (%d)", status), status
		}
		out := grepRecords(ctx, records, re, a, extract)
		out["source"], out["records_scanned"] = a.Source, scanned
		if out["total_matches"] == 0 && scanned > 0 {
			out["hint"] = fmt.Sprintf("%d records exist in this range but none matched the pattern: that is not evidence that nothing happened. List them with pattern . or try another pattern.", scanned)
		}
		if partial != "" {
			out["scan_stopped"] = partial
		}
		return out, fmt.Sprintf("%v matches in %d records", out["total_matches"], scanned), 200
	case "config", "docs", "api":
		lines, status, problemBody := s.askTextLines(ctx, caller, a.Source)
		if status != 200 {
			return problemBody, fmt.Sprintf("source refused (%d)", status), status
		}
		out := grepLines(ctx, lines, re, a, extract)
		out["source"], out["lines_scanned"] = a.Source, len(lines)
		return out, fmt.Sprintf("%v matching lines in %d", out["total_matches"], len(lines)), 200
	}
	return map[string]any{"error": "invalid_source", "message": "source is request_logs, audit, config, docs or api"}, "invalid source", 400
}

// askFetchRecords pages through the console endpoint as the asker, up to
// the record, byte and time budget.
func (s *Server) askFetchRecords(ctx context.Context, caller askCaller, a askSearchArgs) ([]askRecord, int, string, int, map[string]any) {
	base := "/api/admin/logs"
	q := url.Values{}
	set := func(k, v string) {
		if v != "" && len(v) <= 256 {
			q.Set(k, v)
		}
	}
	// The range is resolved once: with to=now on every page, new requests
	// would push old ones onto the next page and count them twice.
	// A date that is not RFC 3339 is refused, never replaced by the
	// default range: the answer would be about a period nobody asked for.
	to := time.Now().UTC()
	if a.To != "" {
		t, err := time.Parse(time.RFC3339, a.To)
		if err != nil {
			return nil, 0, "", 400, map[string]any{"error": "invalid_range", "message": "to must be an RFC 3339 time, such as 2026-11-08T00:00:00Z"}
		}
		if t.Before(to) {
			to = t
		}
	}
	from := to.Add(-24 * time.Hour)
	if a.From != "" {
		t, err := time.Parse(time.RFC3339, a.From)
		if err != nil {
			return nil, 0, "", 400, map[string]any{"error": "invalid_range", "message": "from must be an RFC 3339 time, such as 2026-11-07T00:00:00Z"}
		}
		from = t
	}
	q.Set("from", from.Format(time.RFC3339Nano))
	q.Set("to", to.Format(time.RFC3339Nano))
	if a.Source == "audit" {
		base = "/api/admin/audit"
	} else {
		set("team", a.Team)
		set("model", a.Model)
		set("provider", a.Provider)
		set("key_id", a.KeyID)
		set("operation", a.Operation)
		if a.Status == "success" || a.Status == "error" {
			q.Set("status", a.Status)
		}
		if a.StatusCode >= 100 && a.StatusCode <= 599 {
			q.Set("status_code", strconv.Itoa(a.StatusCode))
		}
	}
	q.Set("limit", strconv.Itoa(askSearchPageSize))
	records := []askRecord{}
	bytes := 0
	for offset := 0; offset < askSearchMaxRecords; offset += askSearchPageSize {
		if ctx.Err() != nil {
			return records, len(records), "time budget reached; narrow the range or filters", 200, nil
		}
		q.Set("offset", strconv.Itoa(offset))
		status, body := caller.get(ctx, base+"?"+q.Encode())
		if status != 200 {
			if offset > 0 {
				return records, len(records), fmt.Sprintf("page at offset %d answered %d", offset, status), 200, nil
			}
			return nil, 0, "", status, askProblem(status, body)
		}
		var page struct {
			Items   []map[string]any `json:"items"`
			HasMore bool             `json:"has_more"`
		}
		if json.Unmarshal(body, &page) != nil {
			return nil, 0, "", 502, map[string]any{"error": "unreadable_source"}
		}
		bytes += len(body)
		for _, item := range page.Items {
			records = append(records, flattenRecord(item))
		}
		if !page.HasMore {
			return records, len(records), "", 200, nil
		}
		if bytes > askSearchMaxBytes {
			return records, len(records), "byte budget reached; narrow the range or filters", 200, nil
		}
	}
	return records, len(records), fmt.Sprintf("record budget of %d reached; narrow the range or filters", askSearchMaxRecords), 200, nil
}

// flattenRecord turns a JSON object into field=value pairs; nested objects
// become dotted names (tags.env=prod).
func flattenRecord(item map[string]any) askRecord {
	rec := askRecord{values: map[string]string{}}
	// A record holds at most 64 KB of text however many fields it nests,
	// so one record cannot outrun the deadline checks.
	budget := askMaxRecordBytes
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch x := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				name := k
				if prefix != "" {
					name = prefix + "." + k
				}
				walk(name, x[k])
			}
		case nil:
		default:
			if budget <= 0 {
				return
			}
			text := redactCredentials(askScalar(x))
			if len(text) > askSearchMaxLine {
				text = text[:askSearchMaxLine]
			}
			budget -= len(prefix) + len(text) + 2
			rec.keys = append(rec.keys, prefix)
			rec.values[prefix] = text
		}
	}
	walk("", item)
	return rec
}

func askScalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	default:
		raw, _ := json.Marshal(x)
		return string(raw)
	}
}

// grepRecords matches each record's line (or one field), collects up to
// max results, and tallies count_by / extract values over all matches.
func grepRecords(ctx context.Context, records []askRecord, re *regexp.Regexp, a askSearchArgs, extract string) map[string]any {
	matches := []map[string]string{}
	tally := map[string]int{}
	extracted := map[string]int{}
	total := 0
	stopped := false
	scanned := 0
	for _, rec := range records {
		// The deadline is checked by bytes matched, not records, so a run
		// of large records cannot overshoot the time budget.
		if scanned >= askCheckBytes {
			scanned = 0
			if ctx.Err() != nil {
				stopped = true
				break
			}
		}
		text := rec.line()
		scanned += len(text)
		if a.Field != "" {
			text = rec.values[a.Field]
		}
		loc := re.FindStringSubmatchIndex(text)
		if (loc != nil) == a.Invert {
			continue
		}
		total++
		if a.CountBy != "" {
			tally[rec.values[a.CountBy]]++
		}
		if extract != "" && loc != nil {
			extracted[string(re.ExpandString(nil, extract, text, loc))]++
		}
		if len(matches) < a.MaxResults {
			matches = append(matches, rec.values)
		}
	}
	out := map[string]any{"total_matches": total, "matches": matches, "matches_shown": len(matches)}
	if stopped {
		out["scan_stopped"] = "time budget reached while matching; narrow the range or simplify the pattern"
	}
	if a.CountBy != "" {
		out["count_by"] = topTally(tally)
	}
	if extract != "" {
		out["extracted"] = topTally(extracted)
	}
	return out
}

// grepLines is grep -n with optional -C context and a per-file count,
// which ranks the documentation pages for a term.
func grepLines(ctx context.Context, lines []askLine, re *regexp.Regexp, a askSearchArgs, extract string) map[string]any {
	matches := []map[string]any{}
	perFile := map[string]int{}
	extracted := map[string]int{}
	total := 0
	scanned := 0
	for i, l := range lines {
		if scanned += len(l.text) + 1; scanned >= askCheckBytes {
			scanned = 0
			if ctx.Err() != nil {
				break
			}
		}
		loc := re.FindStringSubmatchIndex(l.text)
		if (loc != nil) == a.Invert {
			continue
		}
		total++
		perFile[l.file]++
		if extract != "" && loc != nil {
			extracted[string(re.ExpandString(nil, extract, l.text, loc))]++
		}
		if len(matches) < a.MaxResults {
			m := map[string]any{"file": l.file, "line": l.no, "text": l.text}
			if a.Context > 0 {
				ctxLines := []string{}
				for j := max(0, i-a.Context); j <= min(len(lines)-1, i+a.Context); j++ {
					if j != i && lines[j].file == l.file {
						ctxLines = append(ctxLines, strconv.Itoa(lines[j].no)+": "+lines[j].text)
					}
				}
				m["context"] = ctxLines
			}
			matches = append(matches, m)
		}
	}
	out := map[string]any{"total_matches": total, "matches": matches, "matches_shown": len(matches), "files": topTally(perFile)}
	if extract != "" {
		out["extracted"] = topTally(extracted)
	}
	if ctx.Err() != nil {
		out["scan_stopped"] = "time budget reached"
	}
	return out
}

func topTally(t map[string]int) []map[string]any {
	type kv struct {
		k string
		n int
	}
	list := make([]kv, 0, len(t))
	for k, n := range t {
		list = append(list, kv{k, n})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].n != list[j].n {
			return list[i].n > list[j].n
		}
		return list[i].k < list[j].k
	})
	out := []map[string]any{}
	for i, e := range list {
		if i == askSearchMaxTally {
			break
		}
		out = append(out, map[string]any{"value": e.k, "count": e.n})
	}
	return out
}

// askTextLines loads a text source as numbered lines.
func (s *Server) askTextLines(ctx context.Context, caller askCaller, source string) ([]askLine, int, map[string]any) {
	switch source {
	case "config":
		status, body := caller.get(ctx, "/api/admin/config")
		if status != 200 {
			return nil, status, askProblem(status, body)
		}
		var doc any
		if json.Unmarshal(body, &doc) != nil {
			return nil, 502, map[string]any{"error": "unreadable_source"}
		}
		lines := []askLine{}
		var walk func(prefix string, v any)
		walk = func(prefix string, v any) {
			switch x := v.(type) {
			case map[string]any:
				keys := make([]string, 0, len(x))
				for k := range x {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					name := k
					if prefix != "" {
						name = prefix + "." + k
					}
					walk(name, x[k])
				}
			case []any:
				for i, e := range x {
					walk(prefix+"["+strconv.Itoa(i)+"]", e)
				}
			default:
				lines = append(lines, askLine{file: "config", no: len(lines) + 1, text: prefix + " = " + askScalar(x)})
			}
		}
		walk("", redactAskValue("", doc))
		return lines, 200, nil
	case "api":
		return splitAskLines("openapi.yaml", string(api.OpenAPI)), 200, nil
	case "docs":
		dir := caller.config.DocsSite.Dir
		if dir == "" || !caller.config.Features["ui"] || !caller.config.FeatureOn("docs_site") {
			return nil, 404, map[string]any{"error": "docs_not_served", "message": "This gateway serves no documentation build (docs_site.dir is unset or the docs flag is off); search the api source or read the published site"}
		}
		lines, err := cachedDocsLines(ctx, dir)
		if err != nil {
			return nil, 503, map[string]any{"error": "docs_unavailable", "message": "The documentation build could not be read"}
		}
		return lines, 200, nil
	}
	return nil, 400, map[string]any{"error": "invalid_source"}
}

func splitAskLines(file, text string) []askLine {
	out := []askLine{}
	for i, l := range strings.Split(text, "\n") {
		if len(l) > askSearchMaxLine {
			l = l[:askSearchMaxLine]
		}
		out = append(out, askLine{file: file, no: i + 1, text: l})
	}
	return out
}

// docsLines reads the Markdown pages of the documentation build through an
// os.Root, so neither ".." nor a symlink leaves the directory.
func docsLines(ctx context.Context, dir string) ([]askLine, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	site := root.FS()
	lines := []askLine{}
	total := 0
	err = fs.WalkDir(site, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil {
			return fs.SkipAll
		}
		if d.IsDir() || path.Ext(name) != ".md" || strings.HasPrefix(path.Base(name), ".") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > askSearchMaxDocFile || total+int(info.Size()) > askSearchMaxBytes {
			return nil
		}
		raw, err := fs.ReadFile(site, name)
		if err != nil || !utf8.Valid(raw) {
			return nil
		}
		total += len(raw)
		lines = append(lines, splitAskLines(name, string(raw))...)
		return nil
	})
	return lines, err
}

// readAskDocument is sed -n 'a,bp' over one documentation page or the
// OpenAPI file.
func (s *Server) readAskDocument(ctx context.Context, caller askCaller, file string, from, count int) (map[string]any, string, int) {
	from = max(from, 1)
	if count <= 0 || count > askReadDocMaxLines {
		count = askReadDocMaxLines
	}
	var lines []askLine
	if file == "openapi.yaml" {
		lines = splitAskLines(file, string(api.OpenAPI))
	} else {
		clean := strings.TrimPrefix(path.Clean("/"+file), "/")
		if !fs.ValidPath(clean) || path.Ext(clean) != ".md" {
			return map[string]any{"error": "invalid_file", "message": "file is a .md page from a docs search result, or openapi.yaml"}, "invalid file", 400
		}
		all, status, problemBody := s.askTextLines(ctx, caller, "docs")
		if status != 200 {
			return problemBody, fmt.Sprintf("source refused (%d)", status), status
		}
		for _, l := range all {
			if l.file == clean {
				lines = append(lines, l)
			}
		}
		if len(lines) == 0 {
			// A guessed page name: suggest the pages that mention its stem
			// most, which is what a search would have found.
			stem := strings.TrimSuffix(path.Base(clean), ".md")
			suggest := []map[string]any{}
			if re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(strings.ReplaceAll(stem, "-", " "))); err == nil && stem != "" {
				res := grepLines(ctx, all, re, askSearchArgs{MaxResults: 1}, "")
				suggest, _ = res["files"].([]map[string]any)
				if len(suggest) > 5 {
					suggest = suggest[:5]
				}
			}
			return map[string]any{"error": "not_found", "message": "No such page in the documentation build; read one of the suggested pages, which mention the term most", "suggested_files": suggest}, "not found", 404
		}
	}
	out := []string{}
	for _, l := range lines {
		if l.no >= from && l.no < from+count {
			out = append(out, strconv.Itoa(l.no)+": "+l.text)
		}
	}
	return map[string]any{"file": file, "from": from, "lines": out, "total_lines": len(lines)}, fmt.Sprintf("%d lines of %s", len(out), file), 200
}

// The documentation build changes only on deploy; one read serves the
// searches of the next minute instead of up to 16 MB per call.
var askDocsCache struct {
	sync.Mutex
	dir   string
	at    time.Time
	lines []askLine
}

func cachedDocsLines(ctx context.Context, dir string) ([]askLine, error) {
	askDocsCache.Lock()
	defer askDocsCache.Unlock()
	if askDocsCache.dir == dir && time.Since(askDocsCache.at) < time.Minute {
		return askDocsCache.lines, nil
	}
	lines, err := docsLines(ctx, dir)
	if err != nil || ctx.Err() != nil {
		return lines, err
	}
	askDocsCache.dir, askDocsCache.at, askDocsCache.lines = dir, time.Now(), lines
	return lines, nil
}
