// Command check-dast-reports evaluates previously collected reports without network access.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

type exception struct {
	ID        string
	Name      string
	Paths     []string
	Statement string
	Flaky     bool
}
type key struct{ rule, operation string }
type policy map[key]bool // true permits an intermittently absent finding
var ruleID = regexp.MustCompile(`^[0-9]{1,6}(-[0-9]+)?$`)
var operation = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS) /[^\s*?#]*$`)

func exceptions(r io.Reader) (policy, error) {
	var doc struct{ Rules *[]exception }
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	if doc.Rules == nil {
		return nil, errors.New("missing rules")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("expected one exception document")
	}
	result := policy{}
	ids := map[string]bool{}
	for _, v := range *doc.Rules {
		if !ruleID.MatchString(v.ID) || ids[v.ID] || len(v.Paths) == 0 || len([]rune(strings.TrimSpace(v.Statement))) < 20 {
			return nil, fmt.Errorf("invalid or duplicate exception for rule %q", v.ID)
		}
		ids[v.ID] = true
		for _, p := range v.Paths {
			k := key{v.ID, p}
			_, seen := result[k]
			if !operation.MatchString(p) || seen {
				return nil, fmt.Errorf("invalid or duplicate operation for rule %s", v.ID)
			}
			result[k] = v.Flaky
		}
	}
	return result, nil
}

type metadata struct {
	Profile            string
	Passes             []string
	Imported, Declared *int32
	Provider           *int32 `json:"provider_reached"`
}
type instance struct{ Method, URI, Evidence, Otherinfo string }
type alert struct {
	PluginID  json.RawMessage
	RiskCode  json.Number
	Instances []instance
}
type site struct{ Alerts *[]alert }
type report struct{ Site *[]site }
type routeState struct{ reached, success bool }
type evidence struct {
	routes                                              map[string]routeState
	seen                                                map[key]bool
	requests, unavailable, provider, imported, declared int64
}

func (e *evidence) alerts(part report, allowed policy) error {
	if part.Site == nil || len(*part.Site) == 0 {
		return errors.New("missing report sites")
	}
	for _, site := range *part.Site {
		if site.Alerts == nil {
			return errors.New("missing alerts array")
		}
		for _, a := range *site.Alerts {
			id := string(a.PluginID)
			if strings.HasPrefix(id, "\"") {
				if err := json.Unmarshal(a.PluginID, &id); err != nil {
					return err
				}
			}
			risk, err := strconv.Atoi(a.RiskCode.String())
			if err != nil || risk < 0 || risk > 3 || !ruleID.MatchString(id) || len(a.Instances) == 0 {
				return errors.New("invalid report alert")
			}
			for _, v := range a.Instances {
				u, err := url.Parse(v.URI)
				if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
					return errors.New("invalid report URI")
				}
				p := u.EscapedPath()
				if p == "" {
					p = "/"
				}
				method := strings.ToUpper(v.Method)
				if !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "TRACE", "CONNECT"}, method) {
					return errors.New("invalid report method")
				}
				k := key{id, method + " " + p}
				e.seen[k] = true
				heuristic := id == "40018" && v.Evidence == "" && strings.Contains(v.Otherinfo, "The page results were successfully manipulated using the boolean conditions")
				if _, ok := allowed[k]; !ok && risk > 0 && id != "100000" && id != "100001" && !heuristic {
					return fmt.Errorf("unaccepted rule %s of risk %d on a %s request (see report)", id, risk, method)
				}
			}
		}
	}
	return nil
}

var panicLine = regexp.MustCompile(`"panic in request"|^panic: |goroutine [0-9]+ \[running\]`)

func (e *evidence) log(r io.Reader) error {
	start := e.requests
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 64<<10), 4<<20)
	for scan.Scan() {
		line := scan.Bytes()
		if panicLine.Match(line) {
			return errors.New("gateway panic in report")
		}
		var row struct {
			Msg, Route string
			Status     *int
		}
		if err := json.Unmarshal(line, &row); err != nil {
			if bytes.HasPrefix(bytes.TrimSpace(line), []byte("{")) {
				return errors.New("malformed gateway log record")
			}
			continue // text emitted during startup
		}
		if row.Msg != "request" {
			continue
		}
		if row.Status == nil || *row.Status < 100 || *row.Status > 599 {
			return errors.New("invalid request status in log")
		}
		s := *row.Status
		e.requests++
		if s == 503 {
			e.unavailable++
		} else if s >= 500 {
			return fmt.Errorf("HTTP %d in gateway log", s)
		}
		if row.Route != "" {
			state := e.routes[row.Route]
			state.success = state.success || s >= 200 && s < 300
			state.reached = state.reached || !slices.Contains([]int{401, 403, 404, 405}, s)
			e.routes[row.Route] = state
		}
	}
	if err := scan.Err(); err != nil {
		return err
	}
	if e.requests == start {
		return errors.New("no request records in pass")
	}
	return nil
}

var requiredRoutes = []string{"POST /v1/chat/completions", "POST /v1/messages", "POST /v1/embeddings", "POST /v1/moderations", "POST /v1/images/generations", "POST /v1/audio/speech", "POST /v1/decisions", "GET /api/v1/admin/keys", "GET /api/v1/admin/config", "GET /api/v1/admin/audit"}

func (e *evidence) floors(profile string, allowed policy) error {
	minShare := 10
	if profile == "all-flags" {
		minShare = 55
		for k, flaky := range allowed {
			if !flaky && !e.seen[k] {
				return fmt.Errorf("unused exception %s on %s", k.rule, k.operation)
			}
		}
	}
	reached := 0
	for _, s := range e.routes {
		if s.reached {
			reached++
		}
	}
	if e.requests == 0 || 100*e.unavailable > e.requests {
		return fmt.Errorf("availability floor failed: %d unavailable of %d requests", e.unavailable, e.requests)
	}
	if len(e.routes) == 0 || reached*100 < minShare*len(e.routes) {
		return fmt.Errorf("route coverage floor failed: %d of %d", reached, len(e.routes))
	}
	for _, route := range requiredRoutes {
		if !e.routes[route].success {
			return fmt.Errorf("missing successful response on %s", route)
		}
	}
	if e.provider == 0 || e.declared == 0 || 100*e.imported < 80*e.declared {
		return fmt.Errorf("coverage floor failed: %d provider requests, %d imported of %d operations", e.provider, e.imported, e.declared)
	}
	return nil
}

func readData(dir *os.Root, name string, limit int64) ([]byte, error) {
	// Downloaded evidence is immutable during verification. Reject links and
	// special files before opening, including FIFOs that would block on open.
	entry, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !entry.Mode().IsRegular() || entry.Size() > limit {
		return nil, fmt.Errorf("unexpected type or size for %s", name)
	}
	f, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(entry, info) || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("unexpected type or size for %s", name)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("oversize %s", name)
	}
	return b, err
}
func (e *evidence) readPass(root *os.Root, profile, pass string, allowed policy) error {
	dir, err := root.OpenRoot(profile + "-" + pass)
	if err != nil {
		return err
	}
	defer dir.Close()
	raw, err := readData(dir, "scan.json", 1<<20)
	if err != nil {
		return err
	}
	var m metadata
	if err = json.Unmarshal(raw, &m); err != nil {
		return err
	}
	if m.Profile != profile || !slices.Equal(m.Passes, []string{pass}) || m.Declared == nil || *m.Declared <= 0 || m.Provider == nil || *m.Provider < 0 || m.Imported == nil || *m.Imported <= 0 {
		return errors.New("missing or inconsistent scan metadata")
	}
	e.provider += int64(*m.Provider)
	e.imported += int64(*m.Imported)
	e.declared += int64(*m.Declared)
	raw, err = readData(dir, "zap-report.json", 96<<20)
	if err != nil {
		return err
	}
	var part report
	if err = json.Unmarshal(raw, &part); err != nil {
		return err
	}
	if err = e.alerts(part, allowed); err != nil {
		return err
	}
	raw, err = readData(dir, "gateway.log", 256<<20)
	if err != nil {
		return err
	}
	return e.log(bytes.NewReader(raw))
}
func check(path string, allowed policy) error {
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, profile := range []string{"shipped", "all-flags"} {
		e := evidence{routes: map[string]routeState{}, seen: map[key]bool{}}
		for _, pass := range []string{"inference", "admin"} {
			if err := e.readPass(root, profile, pass, allowed); err != nil {
				return fmt.Errorf("%s/%s: %w", profile, pass, err)
			}
		}
		if err := e.floors(profile, allowed); err != nil {
			return fmt.Errorf("%s: %w", profile, err)
		}
		fmt.Printf("%s: %d requests, %d unavailable, %d routes, %d provider requests, %d URLs imported for %d operations\n", profile, e.requests, e.unavailable, len(e.routes), e.provider, e.imported, e.declared)
	}
	return nil
}
func run() error {
	if len(os.Args) != 2 {
		return errors.New("usage: check-dast-reports REPORT_DIRECTORY")
	}
	raw, err := os.ReadFile("scripts/dast-exceptions.yaml")
	if err != nil {
		return err
	}
	allowed, err := exceptions(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	return check(os.Args[1], allowed)
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
