package api_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The API contract of the last public release is kept as its surface, one
// line per element a client can depend on, in releaseSurfaceFile:
//
//	GET /v1/models                                   an operation
//	GET /v1/models parameter query:limit             a parameter
//	GET /v1/models response 200 .data[].id           a field of an inline schema
//	schema Model .owned_by                           a field of a named schema
//	schema Model .status = "active"                  an enum or const value
//	GET /v1/models response 200 .data[] -> Model     a reference to a named schema
//
// TestAPIContractAgainstRelease fails when the current contract no longer has
// one of them, unless CHANGELOG.md's [Unreleased] section has a Breaking
// entry naming it. A reference is followed through: a field that moved from
// an inline schema into a named one, or back, is not a removal.
const releaseSurfaceFile = "openapi-release-surface.txt"

// refreshReleaseSurface, set to the release's version, rewrites the
// baseline from the current contract (RELEASED.md, publishing a release).
const refreshReleaseSurface = "GATEWAY_REFRESH_API_BASELINE"

func TestAPIContractAgainstRelease(t *testing.T) {
	current := loadOpenAPI(t, "openapi.yaml")
	if version := os.Getenv(refreshReleaseSurface); version != "" {
		var out bytes.Buffer
		fmt.Fprintf(&out, "# The API contract of the last public release: the lines\n# TestAPIContractAgainstRelease (api/release_contract_test.go) compares.\n# Refreshed when a release is published (RELEASED.md).\n# release: %s\n", version)
		for _, line := range current.surface() {
			fmt.Fprintln(&out, line)
		}
		if err := os.WriteFile(releaseSurfaceFile, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		// Never green: the refreshed file is reviewed and committed.
		t.Fatalf("%s rewritten for release %s: review and commit it, then run the test without %s", releaseSurfaceFile, version, refreshReleaseSurface)
	}
	baseline, err := readReleaseSurface(releaseSurfaceFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(baseline) < 1000 {
		t.Fatalf("%s holds %d lines: the baseline is missing or truncated", releaseSurfaceFile, len(baseline))
	}
	changelog, err := os.ReadFile("../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range contractBreaks(baseline, current, breakingNames(string(changelog))) {
		t.Error(v)
	}
}

func readReleaseSurface(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		if line := sc.Text(); line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	return lines, sc.Err()
}

// contractBreaks lists each baseline line the current contract no longer
// has and no Breaking entry names.
func contractBreaks(baseline []string, current *openAPI, named []string) []string {
	have := map[string]bool{}
	for _, line := range current.surface() {
		have[line] = true
	}
	// A name counts only when it is a whole element of the release: a
	// stray `GET` or `schema` in a Breaking entry waives nothing.
	inBaseline := map[string]bool{}
	for _, line := range baseline {
		inBaseline[line] = true
	}
	named = slices.DeleteFunc(slices.Clone(named), func(n string) bool { return !inBaseline[n] })
	byName := map[string][]string{}
	for _, line := range baseline {
		if rest, ok := strings.CutPrefix(line, "schema "); ok {
			name, tail, _ := strings.Cut(rest, " ")
			byName[name] = append(byName[name], tail)
		}
	}
	var out []string
	for _, line := range baseline {
		if have[line] || current.resolvesLine(line, byName) || coveredByBreaking(line, named) {
			continue
		}
		out = append(out, fmt.Sprintf("the API contract no longer has `%s`, which the last release has (api/%s): restore it, or add a **Breaking** entry under [Unreleased] in CHANGELOG.md that names it in backticks", line, releaseSurfaceFile))
	}
	return out
}

var breakingCode = regexp.MustCompile("`([^`]+)`")

// breakingNames returns the backticked names of the Breaking entries in the
// [Unreleased] section: lines that carry "**Breaking".
func breakingNames(changelog string) []string {
	_, unreleased, ok := strings.Cut(changelog, "\n## [Unreleased]")
	if !ok {
		return nil
	}
	if i := strings.Index(unreleased, "\n## "); i >= 0 {
		unreleased = unreleased[:i]
	}
	var names []string
	for _, line := range strings.Split(unreleased, "\n") {
		if strings.Contains(line, "**Breaking") {
			for _, m := range breakingCode.FindAllStringSubmatch(line, -1) {
				names = append(names, m[1])
			}
		}
	}
	return names
}

// coveredByBreaking: a name covers its line and everything under it, so
// naming an operation or a schema covers its parameters, fields and values.
func coveredByBreaking(line string, named []string) bool {
	for _, n := range named {
		if line == n || strings.HasPrefix(line, n) && strings.ContainsRune(" .[{", rune(line[len(n)])) {
			return true
		}
	}
	return false
}

type openAPI struct{ root *yaml.Node }

func loadOpenAPI(t *testing.T, path string) *openAPI {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseOpenAPI(b)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func parseOpenAPI(b []byte) (*openAPI, error) {
	var n yaml.Node
	if err := yaml.Unmarshal(b, &n); err != nil {
		return nil, err
	}
	if len(n.Content) != 1 || n.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("the OpenAPI document is not a mapping")
	}
	return &openAPI{root: n.Content[0]}, nil
}

func field(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func entries(n *yaml.Node, visit func(key string, value *yaml.Node)) {
	if n == nil || n.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		visit(n.Content[i].Value, n.Content[i+1])
	}
}

// deref follows a local reference ("#/components/..."); anything else
// comes back unchanged.
func (d *openAPI) deref(n *yaml.Node) *yaml.Node {
	for seen := 0; n != nil && seen < 32; seen++ {
		ref := field(n, "$ref")
		if ref == nil {
			return n
		}
		target, ok := strings.CutPrefix(ref.Value, "#/")
		if !ok {
			return n
		}
		next := d.root
		for _, part := range strings.Split(target, "/") {
			part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
			next = field(next, part)
		}
		n = next
	}
	return n
}

var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// operations visits every operation with its location ("GET /v1/models")
// and its parameters, path-level ones included, by "in:name".
func (d *openAPI) operations(visit func(loc string, op *yaml.Node, params map[string]*yaml.Node)) {
	entries(field(d.root, "paths"), func(path string, item *yaml.Node) {
		item = d.deref(item)
		for _, m := range methods {
			op := field(item, m)
			if op == nil {
				continue
			}
			params := map[string]*yaml.Node{}
			for _, list := range []*yaml.Node{field(item, "parameters"), field(op, "parameters")} {
				if list == nil {
					continue
				}
				for _, p := range list.Content {
					p = d.deref(p)
					if in, name := field(p, "in"), field(p, "name"); in != nil && name != nil {
						params[in.Value+":"+name.Value] = p
					}
				}
			}
			visit(strings.ToUpper(m)+" "+path, op, params)
		}
	})
}

// bodies returns the schemas of a request body or of one response, across
// its media types.
func (d *openAPI) bodies(n *yaml.Node) []*yaml.Node {
	var out []*yaml.Node
	entries(field(d.deref(n), "content"), func(_ string, media *yaml.Node) {
		if s := field(media, "schema"); s != nil {
			out = append(out, s)
		}
	})
	return out
}

// surface lists the contract's lines, sorted and unique.
func (d *openAPI) surface() []string {
	set := map[string]bool{}
	d.operations(func(loc string, op *yaml.Node, params map[string]*yaml.Node) {
		set[loc] = true
		for key, p := range params {
			ploc := loc + " parameter " + key
			set[ploc] = true
			d.schemaLines(set, ploc, "", field(p, "schema"))
		}
		for _, s := range d.bodies(field(op, "requestBody")) {
			d.schemaLines(set, loc+" request", "", s)
		}
		entries(field(op, "responses"), func(code string, resp *yaml.Node) {
			for _, s := range d.bodies(resp) {
				d.schemaLines(set, loc+" response "+code, "", s)
			}
		})
	})
	entries(field(field(d.root, "components"), "schemas"), func(name string, s *yaml.Node) {
		set["schema "+name] = true
		d.schemaLines(set, "schema "+name, "", s)
	})
	out := make([]string, 0, len(set))
	for line := range set {
		out = append(out, line)
	}
	slices.Sort(out)
	return out
}

func joinLine(loc, path, tail string) string {
	s := loc
	if path != "" {
		s += " " + path
	}
	if tail != "" {
		s += " " + tail
	}
	return s
}

func scalarJSON(n *yaml.Node) string {
	var v any
	if err := n.Decode(&v); err != nil {
		return n.Value
	}
	b, err := json.Marshal(v)
	if err != nil {
		return n.Value
	}
	return string(b)
}

// schemaLines adds the lines of one schema written at loc/path, without
// following references: a reference is a line of its own.
func (d *openAPI) schemaLines(set map[string]bool, loc, path string, s *yaml.Node) {
	if s == nil || s.Kind != yaml.MappingNode {
		return
	}
	if ref := field(s, "$ref"); ref != nil {
		set[joinLine(loc, path, "-> "+refName(ref.Value))] = true
		return
	}
	if enum := field(s, "enum"); enum != nil {
		for _, v := range enum.Content {
			set[joinLine(loc, path, "= "+scalarJSON(v))] = true
		}
	}
	if c := field(s, "const"); c != nil {
		set[joinLine(loc, path, "= "+scalarJSON(c))] = true
	}
	entries(field(s, "properties"), func(name string, p *yaml.Node) {
		set[joinLine(loc, path+"."+name, "")] = true
		d.schemaLines(set, loc, path+"."+name, p)
	})
	d.schemaLines(set, loc, path+"[]", field(s, "items"))
	if ap := field(s, "additionalProperties"); ap != nil && ap.Kind == yaml.MappingNode {
		d.schemaLines(set, loc, path+"{}", ap)
	}
	for _, key := range []string{"allOf", "oneOf", "anyOf", "prefixItems"} {
		if list := field(s, key); list != nil {
			sub := path
			if key == "prefixItems" {
				sub += "[]"
			}
			for _, branch := range list.Content {
				d.schemaLines(set, loc, sub, branch)
			}
		}
	}
}

// refName names a component schema by its name and anything else by its
// pointer.
func refName(ref string) string {
	if name, ok := strings.CutPrefix(ref, "#/components/schemas/"); ok {
		return name
	}
	return ref
}

var pathParam = regexp.MustCompile(`\{[^}]*\}`)

// operationLoc finds the current operation a baseline location names,
// ignoring the names of path parameters, which a client never sends.
func (d *openAPI) operationLoc(loc string) (string, *yaml.Node, map[string]*yaml.Node) {
	want := pathParam.ReplaceAllString(loc, "{}")
	var foundLoc string
	var foundOp *yaml.Node
	var foundParams map[string]*yaml.Node
	d.operations(func(l string, op *yaml.Node, params map[string]*yaml.Node) {
		if foundOp == nil && pathParam.ReplaceAllString(l, "{}") == want {
			foundLoc, foundOp, foundParams = l, op, params
		}
	})
	return foundLoc, foundOp, foundParams
}

var lineShape = regexp.MustCompile(`^(schema \S+|[A-Z]+ \S+(?: parameter \S+| request| response \S+)?)(?: ([.\[{]\S*))?(?: (= .*|-> \S+))?$`)

// resolvesLine reports whether a baseline line the current surface lacks
// still holds once references are followed: a renamed path parameter, a
// field now reached through a named schema, or a named schema inlined.
func (d *openAPI) resolvesLine(line string, byName map[string][]string) bool {
	return d.resolves(line, byName, map[string]bool{})
}

func (d *openAPI) resolves(line string, byName map[string][]string, seen map[string]bool) bool {
	m := lineShape.FindStringSubmatch(line)
	if m == nil {
		return false
	}
	loc, path, tail := m[1], m[2], m[3]
	roots := d.roots(loc)
	if roots == nil {
		return false
	}
	if path == "" && tail == "" {
		// The operation, parameter or schema itself is still there.
		return true
	}
	nodes := d.walkPath(roots, path)
	switch {
	case len(nodes) == 0:
		return false
	case tail == "":
		return true
	case strings.HasPrefix(tail, "= "):
		return d.allows(nodes, strings.TrimPrefix(tail, "= "))
	default:
		target := strings.TrimPrefix(tail, "-> ")
		key := line
		if seen[key] {
			return true
		}
		seen[key] = true
		// Every line the named schema had in the release must still hold
		// here.
		for _, rel := range byName[target] {
			sub := path
			value := ""
			if rel != "" {
				p, v, _ := strings.Cut(rel, " ")
				if strings.HasPrefix(p, "=") || strings.HasPrefix(p, "->") {
					value = rel
				} else {
					sub += p
					value = v
				}
			}
			if !d.resolves(joinLine(loc, sub, value), byName, seen) {
				return false
			}
		}
		return true
	}
}

// roots returns the schemas a location starts from, or nil when the
// location itself is gone. An operation or parameter with no schema
// returns an empty, non-nil list.
func (d *openAPI) roots(loc string) []*yaml.Node {
	if name, ok := strings.CutPrefix(loc, "schema "); ok {
		if s := field(field(field(d.root, "components"), "schemas"), name); s != nil {
			return []*yaml.Node{s}
		}
		return nil
	}
	fields := strings.Fields(loc)
	if len(fields) < 2 {
		return nil
	}
	currentLoc, op, params := d.operationLoc(fields[0] + " " + fields[1])
	if op == nil {
		return nil
	}
	out := []*yaml.Node{}
	switch {
	case len(fields) == 2:
		return out
	case fields[2] == "parameter" && len(fields) == 4:
		in, name, _ := strings.Cut(fields[3], ":")
		if in == "path" {
			// A path parameter is known by its place in the path, whatever
			// it is called now.
			was := slices.Index(pathParam.FindAllString(fields[1], -1), "{"+name+"}")
			now := pathParam.FindAllString(currentLoc, -1)
			if was < 0 || was >= len(now) {
				return nil
			}
			name = strings.Trim(now[was], "{}")
		}
		p, ok := params[in+":"+name]
		if !ok {
			return nil
		}
		if s := field(p, "schema"); s != nil {
			out = append(out, s)
		}
		return out
	case fields[2] == "request":
		if field(op, "requestBody") == nil {
			return nil
		}
		return append(out, d.bodies(field(op, "requestBody"))...)
	case fields[2] == "response" && len(fields) == 4:
		resp := field(field(op, "responses"), fields[3])
		if resp == nil {
			return nil
		}
		return append(out, d.bodies(resp)...)
	}
	return nil
}

// expand follows references and composition down to the schemas that
// describe a value themselves.
func (d *openAPI) expand(nodes []*yaml.Node) []*yaml.Node {
	var out []*yaml.Node
	var visit func(n *yaml.Node, depth int)
	visit = func(n *yaml.Node, depth int) {
		if n == nil || depth > 32 {
			return
		}
		n = d.deref(n)
		if n == nil {
			return
		}
		out = append(out, n)
		for _, key := range []string{"allOf", "oneOf", "anyOf"} {
			if list := field(n, key); list != nil {
				for _, b := range list.Content {
					visit(b, depth+1)
				}
			}
		}
	}
	for _, n := range nodes {
		visit(n, 0)
	}
	return out
}

var pathStep = regexp.MustCompile(`\.[^.\[{]+|\[\]|\{\}`)

func (d *openAPI) walkPath(nodes []*yaml.Node, path string) []*yaml.Node {
	for _, step := range pathStep.FindAllString(path, -1) {
		var next []*yaml.Node
		for _, n := range d.expand(nodes) {
			switch {
			case step == "[]":
				if items := field(n, "items"); items != nil {
					next = append(next, items)
				}
				if prefix := field(n, "prefixItems"); prefix != nil {
					next = append(next, prefix.Content...)
				}
			case step == "{}":
				if ap := field(n, "additionalProperties"); ap != nil && ap.Kind == yaml.MappingNode {
					next = append(next, ap)
				}
			default:
				if p := field(field(n, "properties"), step[1:]); p != nil {
					next = append(next, p)
				}
			}
		}
		nodes = next
		if len(nodes) == 0 {
			return nil
		}
	}
	return nodes
}

// allows reports whether a value is still accepted by one of the schemas
// found at the path: by its enum and const, by every allOf branch and by
// one oneOf or anyOf branch. A schema that constrains nothing accepts it.
func (d *openAPI) allows(nodes []*yaml.Node, value string) bool {
	for _, n := range nodes {
		if d.allowsValue(n, value, 0) {
			return true
		}
	}
	return false
}

func (d *openAPI) allowsValue(n *yaml.Node, value string, depth int) bool {
	n = d.deref(n)
	if n == nil || depth > 32 {
		return false
	}
	if enum := field(n, "enum"); enum != nil && !slices.ContainsFunc(enum.Content, func(v *yaml.Node) bool { return scalarJSON(v) == value }) {
		return false
	}
	if c := field(n, "const"); c != nil && scalarJSON(c) != value {
		return false
	}
	if list := field(n, "allOf"); list != nil {
		for _, b := range list.Content {
			if !d.allowsValue(b, value, depth+1) {
				return false
			}
		}
	}
	for _, key := range []string{"oneOf", "anyOf"} {
		if list := field(n, key); list != nil && !slices.ContainsFunc(list.Content, func(b *yaml.Node) bool { return d.allowsValue(b, value, depth+1) }) {
			return false
		}
	}
	return true
}

// TestAPIContractBreaksPlanted runs the comparison on two small contracts:
// a release, and a change that removes an element of every kind, moves
// fields between inline and named schemas, renames a path parameter and
// drops an enum, with and without the Breaking entries that announce them.
func TestAPIContractBreaksPlanted(t *testing.T) {
	release := `
openapi: 3.1.0
paths:
  /v1/items/{id}:
    get:
      parameters:
        - {name: id, in: path, required: true, schema: {type: string}}
        - {name: order, in: query, schema: {type: string, enum: [asc, desc]}}
        - {name: page, in: query, schema: {type: integer}}
      responses:
        "200":
          content:
            application/json:
              schema:
                type: object
                properties:
                  id: {type: string}
                  owner: {type: object, properties: {name: {type: string}}}
                  item: {$ref: "#/components/schemas/Item"}
                  kind: {type: string, enum: [a, b]}
    delete:
      responses: {"204": {description: gone}}
  /v1/orgs/{org}/items/{item}:
    get:
      parameters:
        - {name: org, in: path, required: true, schema: {type: string, enum: [a, b]}}
        - {name: item, in: path, required: true, schema: {type: string}}
      responses: {"200": {description: ok}}
  /v1/other:
    get:
      responses: {"200": {description: ok}}
components:
  schemas:
    Flag:
      type: object
      properties:
        state: {type: string, enum: ["on", "off"]}
    Item:
      type: object
      properties:
        sku: {type: string}
        status: {type: string, enum: [active, retired]}
        tags: {type: array, items: {type: string, enum: [x, y]}}
    Gone:
      type: object
      properties:
        a: {type: string}
`
	change := `
openapi: 3.1.0
paths:
  /v1/items/{key}:
    get:
      parameters:
        - {name: key, in: path, required: true, schema: {type: string}}
        - {name: order, in: query, schema: {type: string, enum: [asc]}}
      responses:
        "200":
          content:
            application/json:
              schema:
                type: object
                properties:
                  id: {type: string}
                  owner: {$ref: "#/components/schemas/Owner"}
                  item:
                    type: object
                    properties:
                      sku: {type: string}
                      tags: {type: array, items: {type: string, enum: [x, y]}}
                  kind: {type: string}
  /v1/orgs/{o}/items/{i}:
    get:
      parameters:
        - {name: i, in: path, required: true, schema: {type: string}}
        - {name: o, in: path, required: true, schema: {type: string, enum: [a]}}
      responses: {"200": {description: ok}}
  /v1/other:
    get:
      responses: {"200": {description: ok}}
components:
  schemas:
    Flag:
      type: object
      properties:
        state:
          allOf:
            - {type: string}
            - {enum: ["on"]}
    Owner:
      allOf:
        - type: object
          properties:
            name: {type: string}
    Item:
      type: object
      properties:
        sku: {type: string}
        status: {type: string, enum: [active]}
        tags: {type: array, items: {type: string, enum: [x, y]}}
`
	before, err := parseOpenAPI([]byte(release))
	if err != nil {
		t.Fatal(err)
	}
	after, err := parseOpenAPI([]byte(change))
	if err != nil {
		t.Fatal(err)
	}
	baseline := before.surface()
	// Not removals: the path parameters renamed (and listed in another
	// order), owner.name now reached through Owner's allOf, kind's enum
	// dropped (any value is accepted). Removals: the DELETE operation, the
	// page parameter, the order value desc, the first path parameter's
	// value b, Item's status inlined without it, Item's value retired,
	// Flag's value off narrowed away by an allOf branch, and the Gone
	// schema with its field.
	want := []string{
		"`DELETE /v1/items/{id}`",
		"`GET /v1/items/{id} parameter query:order = \"desc\"`",
		"`GET /v1/items/{id} parameter query:page`",
		"`GET /v1/items/{id} response 200 .item -> Item`",
		"`GET /v1/orgs/{org}/items/{item} parameter path:org = \"b\"`",
		"`schema Flag .state = \"off\"`",
		"`schema Gone .a`",
		"`schema Gone`",
		"`schema Item .status = \"retired\"`",
	}
	check := func(named []string, want []string) {
		t.Helper()
		got := contractBreaks(baseline, after, named)
		slices.Sort(got)
		if len(got) != len(want) {
			t.Fatalf("breaks:\n%s\nwant %d", strings.Join(got, "\n"), len(want))
		}
		for i := range want {
			if !strings.Contains(got[i], want[i]) {
				t.Errorf("break %d = %q, want %s", i, got[i], want[i])
			}
		}
	}
	check(nil, want)
	// The contract unchanged is never a break.
	if got := contractBreaks(baseline, before, nil); len(got) != 0 {
		t.Fatalf("unchanged contract: %v", got)
	}
	// Breaking entries under [Unreleased] cover what they name and what is
	// under it; the same text elsewhere does not count.
	changelog := "# Changelog\n\n## [Unreleased]\n\n### Removed\n\n" +
		"- **Breaking:** `DELETE /v1/items/{id}` and the `page` parameter (`GET /v1/items/{id} parameter query:page`) are gone.\n" +
		"- **Breaking:** the `Gone` schema (`schema Gone`).\n" +
		"- Item no longer reports `schema Item .status = \"retired\"` (not marked Breaking).\n" +
		"- **Breaking:** `GET` on `/v1/orgs/{org}/items/{item}` and every `schema` now need a key.\n\n" +
		"## [0.0.1] - 2026-01-01\n\n- **Breaking:** `GET /v1/items/{id} response 200 .item -> Item`\n"
	named := breakingNames(changelog)
	check(named, []string{
		"`GET /v1/items/{id} parameter query:order = \"desc\"`",
		"`GET /v1/items/{id} response 200 .item -> Item`",
		"`GET /v1/orgs/{org}/items/{item} parameter path:org = \"b\"`",
		"`schema Flag .state = \"off\"`",
		"`schema Item .status = \"retired\"`",
	})
	// A name covers only whole elements: `schema Go` is not `schema Gone`.
	if coveredByBreaking("schema Gone .a", []string{"schema Go"}) || !coveredByBreaking("schema Gone .a", []string{"schema Gone"}) {
		t.Fatal("a Breaking name must cover whole elements only")
	}
}
