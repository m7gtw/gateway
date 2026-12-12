// Command check-docs-coverage verifies operator parameters against the published guide.
package main

import (
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/scripts/internal/parameters"
)

var surfaces = []string{"yaml", "env", "helm", "api", "api-query"}
var floors = map[string]int{"yaml": 900, "env": 10, "helm": 100, "api": 350, "api-query": 300}

type exception struct {
	surface string
	names   []string
	reason  string
}

const protocol = "called by the identity provider, not by an operator or the console: the OpenID Connect Back-Channel Logout, OAuth 2.0 (RFC 6749) and SAML HTTP-Redirect binding specifications fix what is sent; the guide page of the protocol explains the flow and the OpenAPI reference (Swagger) describes the operation"

var exceptions = []exception{
	{"api", []string{"/api/v1/admin/auth/oidc/backchannel-logout"}, "The OpenID Connect Back-Channel Logout endpoint: " + protocol},
	{"api-query", []string{"GET /api/v1/admin/auth/oidc/{id}/callback ?code", "GET /api/v1/admin/auth/oidc/{id}/callback ?state", "GET /api/v1/admin/mcp/oauth/callback ?code", "GET /api/v1/admin/mcp/oauth/callback ?error", "GET /api/v1/admin/saml/slo ?RelayState", "GET /api/v1/admin/saml/slo ?SigAlg", "GET /api/v1/admin/saml/slo ?Signature"}, "Parameters of the OAuth 2.0 and SAML redirect callbacks: " + protocol},
	{"env", []string{"GATEWAY_CLICKHOUSE_PASSWORD", "GATEWAY_CLICKHOUSE_USER", "GATEWAY_POSTGRES_AUTO_MIGRATE"}, "Retired names: the gateway refuses each at load with the new name in the message. No public release used them, so the reader pages do not list them (no internal history in the public docs)."},
}

type key struct{ surface, name string }
type detail struct{ group, note string }
type report struct {
	gaps   map[key]detail
	counts map[string]int
	stale  []string
	note   string
}

var variable = regexp.MustCompile(`\{[^}]+\}`)

const routeSpace = `\s\p{Z}\x{85}\x0b\x1c-\x1f`

var methodsBefore = regexp.MustCompile("((?:\\b(?:GET|PUT|POST|PATCH|DELETE)\\b[" + routeSpace + "`,|/]*(?:(?:and|or)[" + routeSpace + "`]+)?)+)[" + routeSpace + "`]*$")
var methodName = regexp.MustCompile("GET|PUT|POST|PATCH|DELETE")

func wordByte(c byte) bool {
	return c == '_' || c == '/' || c == '-' || c == '{' || c == '}' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

type mentions struct{ methods, pages map[string]bool }

func routeMentions(path string, literal map[string]bool, lines []parameters.Line) mentions {
	var b strings.Builder
	last := 0
	for _, m := range variable.FindAllStringIndex(path, -1) {
		b.WriteString(regexp.QuoteMeta(path[last:m[0]]))
		b.WriteString("[^/" + routeSpace + "`?]+")
		last = m[1]
	}
	b.WriteString(regexp.QuoteMeta(path[last:]))
	pattern := regexp.MustCompile(b.String())
	prefix, _, _ := strings.Cut(path, "{")
	seen := mentions{map[string]bool{}, map[string]bool{}}
	for _, line := range lines {
		text := line.Text
		if !strings.Contains(text, prefix) {
			continue
		}
		for _, m := range pattern.FindAllStringIndex(text, -1) {
			if m[0] > 0 && wordByte(text[m[0]-1]) || m[1] < len(text) && wordByte(text[m[1]]) {
				continue
			}
			if match := text[m[0]:m[1]]; match != path && literal[match] {
				continue
			}
			seen.pages[line.Page] = true
			prose := []rune(text[:m[0]])
			before := methodsBefore.FindString(string(prose[max(0, len(prose)-80):]))
			if before == "" {
				seen.methods[""] = true
				continue
			}
			for _, method := range methodName.FindAllString(before, -1) {
				seen.methods[method] = true
			}
		}
	}
	return seen
}

func (r *report) api(guide *parameters.Guide, ops []parameters.Operation) {
	byPath := map[string][]parameters.Operation{}
	literal := map[string]bool{}
	for _, op := range ops {
		byPath[op.Path] = append(byPath[op.Path], op)
		literal[op.Path] = !strings.Contains(op.Path, "{")
	}
	r.counts["api"] = len(byPath)
	for path, ops := range byPath {
		seen := routeMentions(path, literal, guide.Lines)
		resource, _, _ := strings.Cut(strings.TrimPrefix(path, parameters.Admin), "/")
		var unnamed, undescribed, methods []string
		for _, op := range ops {
			methods = append(methods, op.Method)
			if !seen.methods[""] && !seen.methods[op.Method] {
				unnamed = append(unnamed, op.Method)
			}
			if !op.Described {
				undescribed = append(undescribed, op.Method)
			}
			for name, described := range op.Queries {
				r.counts["api-query"]++
				if described {
					continue
				}
				covered := false
				for page := range seen.pages {
					if names := guide.Pages[page]; names[name] || names["?"+name] {
						covered = true
						break
					}
				}
				if !covered {
					r.gaps[key{"api-query", op.Method + " " + path + " ?" + name}] = detail{group: resource}
				}
			}
		}
		var problems []string
		if len(unnamed) > 0 {
			problems = append(problems, "no guide page names "+strings.Join(unnamed, ", "))
		}
		if len(undescribed) > 0 {
			problems = append(problems, "no description in the reference for "+strings.Join(undescribed, ", "))
		}
		if len(problems) > 0 {
			r.gaps[key{"api", path}] = detail{resource, strings.Join(problems, "; ") + " (" + strings.Join(methods, ", ") + ")"}
		}
	}
}

func collectDocs(tree fs.FS) (*report, error) {
	g, err := parameters.LoadGuide(tree)
	if err != nil {
		return nil, err
	}
	yaml, err := parameters.ConfigKeys(tree)
	if err != nil {
		return nil, err
	}
	helm, err := parameters.Helm(tree)
	if err != nil {
		return nil, err
	}
	env, err := parameters.Env(tree)
	if err != nil {
		return nil, err
	}
	ops, err := parameters.Operations(tree)
	if err != nil {
		return nil, err
	}
	r := &report{gaps: map[key]detail{}, counts: map[string]int{"yaml": len(yaml), "helm": len(helm), "env": len(env)}}
	paths := make([]string, len(yaml))
	for i, k := range yaml {
		paths[i] = k.Path
	}
	tails := parameters.ParentTails(paths)
	for _, k := range yaml {
		if !g.Key(k.Path, tails[k.Path]) {
			group := k.Path
			if i := strings.IndexAny(group, ".[{"); i >= 0 {
				group = group[:i]
			}
			r.gaps[key{"yaml", k.Path}] = detail{group, fmt.Sprintf("%s, %s:%d", k.Owner, k.File, k.Line)}
		}
	}
	tails = parameters.ParentTails(helm)
	for _, path := range helm {
		if !g.Key(path, tails[path]) {
			group, _, _ := strings.Cut(path, ".")
			r.gaps[key{"helm", path}] = detail{group: group}
		}
	}
	for name, files := range env {
		if !g.Names(name) {
			r.gaps[key{"env", name}] = detail{files[0], strings.Join(files[1:], ", ")}
		}
	}
	r.api(g, ops)
	return r, nil
}

type gate struct {
	name, advice string
	surfaces     []string
	collect      func(fs.FS) (*report, error)
	after        func(fs.FS, *report) error
}

var docsGate = gate{
	name: "docs coverage", advice: "document each parameter in a published guide page (inline code on a line that says what it is, how and where to use it), or add it to exceptions in scripts/check-docs-coverage/main.go with the statement of why", surfaces: surfaces, collect: collectDocs,
}

func (g gate) check(tree fs.FS, minimum map[string]int, except []exception) (*report, error) {
	r, err := g.collect(tree)
	if err != nil {
		return nil, err
	}
	var low []string
	for _, surface := range g.surfaces {
		if r.counts[surface] < minimum[surface] {
			low = append(low, fmt.Sprintf("%s read %d (at least %d expected)", surface, r.counts[surface], minimum[surface]))
		}
	}
	if len(low) > 0 {
		return nil, fmt.Errorf("%s: a source of truth changed format: %s", g.name, strings.Join(low, "; "))
	}
	for _, e := range except {
		if strings.TrimSpace(e.reason) == "" {
			r.stale = append(r.stale, e.surface+": an exception without a statement of why: "+strings.Join(e.names, ", "))
		}
		for _, name := range e.names {
			k := key{e.surface, name}
			if _, ok := r.gaps[k]; !ok {
				r.stale = append(r.stale, fmt.Sprintf("%s '%s' is not a gap (covered, renamed or gone): remove it from the exceptions (%s)", e.surface, name, e.reason))
			}
			delete(r.gaps, k)
		}
	}
	if g.after != nil {
		if err := g.after(tree, r); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func (r *report) format(g gate, w io.Writer, summary, measure bool) {
	var counts []string
	if !summary && (measure || len(r.gaps)+len(r.stale) > 0) {
		fmt.Fprintf(w, "%s: %d gap(s), %d other problem(s)\n", g.name, len(r.gaps), len(r.stale))
	}
	for _, surface := range g.surfaces {
		byGroup := map[string][]string{}
		count := 0
		for k, v := range r.gaps {
			if k.surface == surface {
				byGroup[v.group] = append(byGroup[v.group], k.name)
				count++
			}
		}
		switch {
		case summary:
			counts = append(counts, fmt.Sprintf("%s %d/%d", surface, count, r.counts[surface]))
		case !measure && len(r.gaps)+len(r.stale) == 0:
			counts = append(counts, fmt.Sprintf("%d %s", r.counts[surface], surface))
		default:
			fmt.Fprintf(w, "\n[%s] %d gap(s) of %d checked\n", surface, count, r.counts[surface])
			for _, group := range slices.Sorted(maps.Keys(byGroup)) {
				names := byGroup[group]
				if group != "" {
					fmt.Fprintf(w, "  %s (%d)\n", group, len(names))
				}
				slices.Sort(names)
				for _, name := range names {
					note := r.gaps[key{surface, name}].note
					if note != "" {
						note = "  -- " + note
					}
					fmt.Fprintf(w, "    %s%s\n", name, note)
				}
			}
		}
	}
	switch {
	case summary:
		fmt.Fprintf(w, "%s (report only): %d gap(s): %s; %d other problem(s)\n", g.name, len(r.gaps), strings.Join(counts, ", "), len(r.stale))
	case !measure && len(r.gaps)+len(r.stale) == 0:
		fmt.Fprintf(w, "%s: no gap (%s checked)%s\n", g.name, strings.Join(counts, ", "), r.note)
	default:
		for _, s := range r.stale {
			fmt.Fprintln(w, "problem:", s)
		}
	}
}

func (g gate) run(tree fs.FS, args []string, minimum map[string]int, except []exception, out, diag io.Writer) int {
	reportOnly := slices.Contains(args, "--report")
	summary := slices.Contains(args, "--summary")
	if (summary && !reportOnly) || slices.ContainsFunc(args, func(s string) bool { return s != "--report" && s != "--summary" }) {
		fmt.Fprintf(diag, "usage: %s [--report [--summary]]\n", g.name)
		return 2
	}
	r, err := g.check(tree, minimum, except)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	if !reportOnly && len(r.gaps)+len(r.stale) > 0 {
		r.format(g, diag, false, false)
		fmt.Fprintln(diag, g.name+": "+g.advice)
		return 1
	}
	r.format(g, out, summary, reportOnly)
	return 0
}

// Locate the module from any subdirectory, including an unpacked source tree.
func openCheckout(dir string) (*os.Root, error) {
	start, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for current := start; ; current = filepath.Dir(current) {
		info, err := os.Stat(filepath.Join(current, "scripts", "check-docs-coverage", "main.go"))
		if err == nil && info.Mode().IsRegular() {
			return os.OpenRoot(current)
		}
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if filepath.Dir(current) == current {
			return nil, fmt.Errorf("no gateway checkout above %s", start)
		}
	}
}

func main() {
	root, err := openCheckout(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	args := os.Args[1:]
	selected, minimum, except := docsGate, floors, exceptions
	if len(args) > 0 && args[0] == "catalog-ids" {
		code := catalogIDs(args[1:], os.Stdout, os.Stderr)
		_ = root.Close()
		os.Exit(code)
	}
	if len(args) > 0 && args[0] == "config-parity" {
		selected, minimum = configGate(root.Name(), os.Getenv), map[string]int{"api": 900, "console": 900}
		except, err = parityExceptions()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		args = args[1:]
	} else if len(args) > 0 && args[0] == "feature-flags" {
		selected, minimum, except = featureGate, featureFloors, bootExceptions
		args = args[1:]
	}
	code := selected.run(root.FS(), args, minimum, except, os.Stdout, os.Stderr)
	if err := root.Close(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(code)
}
