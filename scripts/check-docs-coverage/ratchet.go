package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const growthTrailer = "Parity-Baseline-Growth"

var paritySurfaces = []string{"api", "console"}

type baseline map[key]bool

func parseBaseline(data []byte) (baseline, error) {
	if !utf8.Valid(data) {
		return nil, errors.New(baselinePath + ": invalid UTF-8")
	}
	out := baseline{}
	seen := map[string]bool{}
	d := json.NewDecoder(bytes.NewReader(data))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New(baselinePath + ": expected an object")
	}
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return nil, err
		}
		surface, ok := token.(string)
		if !ok || !slices.Contains(paritySurfaces, surface) || seen[surface] {
			return nil, fmt.Errorf("%s: invalid or duplicate surface %q", baselinePath, surface)
		}
		seen[surface] = true
		var names []string
		if err = d.Decode(&names); err != nil || names == nil {
			return nil, fmt.Errorf("%s: %s must be a list", baselinePath, surface)
		}
		for i, name := range names {
			if name == "" || i > 0 && names[i-1] >= name {
				return nil, fmt.Errorf("%s: %s must be sorted and without duplicates", baselinePath, surface)
			}
			out[key{surface, name}] = true
		}
	}
	if _, err = d.Token(); err != nil {
		return nil, err
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, fmt.Errorf("%s: trailing content", baselinePath)
	}
	return out, nil
}

func sortedKeys(b baseline) []key {
	return slices.SortedFunc(maps.Keys(b), func(a, b key) int {
		if n := strings.Compare(a.surface, b.surface); n != 0 {
			return n
		}
		return strings.Compare(a.name, b.name)
	})
}

func readBaseline(tree fs.FS) (baseline, error) {
	raw, err := sourceText(tree, baselinePath)
	if errors.Is(err, fs.ErrNotExist) {
		return baseline{}, nil
	}
	if err != nil {
		return nil, err
	}
	return parseBaseline(raw)
}

func (r *report) baseline(known baseline) {
	for _, k := range sortedKeys(known) {
		if _, gap := r.gaps[k]; gap {
			delete(r.gaps, k)
		} else {
			r.stale = append(r.stale, fmt.Sprintf("%s '%s' is no longer a gap: remove its line from %s (the baseline only shrinks)", k.surface, k.name, baselinePath))
		}
	}
}

type ratchet struct {
	dir, head, base, prefix string
	notes, failures         []string
}

func (r *ratchet) git(args ...string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// #nosec G204 -- fixed read-only Git subcommands, paths under -- and input refs after --end-of-options.
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_OPTIONAL_LOCKS=0"}
	b, err := cmd.Output()
	return strings.TrimSpace(string(b)), err == nil
}

func (r *ratchet) commit(ref string) (string, bool) {
	return r.git("rev-parse", "--verify", "-q", "--end-of-options", ref+"^{commit}")
}

func (r *ratchet) derive(branch string) string {
	targets := []string{"origin/main"}
	if branch != "" {
		targets = append([]string{"origin/" + branch}, targets...)
	}
	for _, ref := range targets {
		if sha, ok := r.commit(ref); ok {
			if base, ok := r.git("merge-base", "HEAD", sha); ok && base != r.head {
				return base
			}
			break
		}
	}
	for _, rev := range []string{"HEAD", "HEAD^"} {
		tag, ok := r.git("describe", "--tags", "--abbrev=0", "--match", "v[0-9]*", rev)
		if !ok {
			return ""
		}
		if base, ok := r.commit(tag); ok && base != r.head {
			return base
		}
	}
	return ""
}

func (r *ratchet) selectBase(env func(string) string) {
	ci := env("GITHUB_ACTIONS") == "true"
	explicit := strings.TrimSpace(env("GATEWAY_PARITY_BASE_REF"))
	head, ok := r.commit("HEAD")
	prefix, okPrefix := r.git("rev-parse", "--show-prefix")
	if !ok || !okPrefix {
		if ci || explicit != "" {
			r.failures = append(r.failures, "the parity ratchet cannot read HEAD: is this a git checkout with its history?")
		} else {
			r.notes = append(r.notes, "no git history, so the baseline is not compared with a base")
		}
		return
	}
	r.head, r.prefix = head, prefix
	if explicit != "" {
		base, ok := r.commit(explicit)
		switch {
		case !ok:
			r.failures = append(r.failures, fmt.Sprintf("GATEWAY_PARITY_BASE_REF=%s does not resolve to a commit: fetch the history and tags (fetch-depth 0)", explicit))
		case base == head:
			r.failures = append(r.failures, "the parity ratchet base is HEAD itself: it would compare the baseline with itself")
		default:
			r.base = base
		}
		return
	}
	r.base = r.derive(env("GITHUB_BASE_REF"))
	if r.base == "" {
		if ci {
			r.failures = append(r.failures, "no base commit for the parity ratchet under GitHub Actions: fetch the history and tags (fetch-depth 0) or set GATEWAY_PARITY_BASE_REF")
		} else {
			r.notes = append(r.notes, "no base commit to compare the baseline with (set GATEWAY_PARITY_BASE_REF)")
		}
	}
}

// at distinguishes a missing file from an empty baseline or unreadable history.
func (r *ratchet) at(rev string) (baseline, bool, error) {
	path := r.prefix + baselinePath
	listing, ok := r.git("ls-tree", "--name-only", rev, "--", ":(top)"+path)
	if !ok {
		return nil, false, fmt.Errorf("cannot read git tree %s", rev)
	}
	if listing == "" {
		return baseline{}, false, nil
	}
	raw, ok := r.git("show", rev+":"+path)
	if !ok {
		return nil, false, fmt.Errorf("git could not read %s at %s", baselinePath, rev)
	}
	b, err := parseBaseline([]byte(raw))
	return b, true, err
}

func (r *ratchet) before() (baseline, error) {
	b, present, err := r.at(r.base)
	if err != nil || present {
		return b, err
	}
	history, ok := r.git("log", "--diff-filter=A", "--format=%H", r.base+"..HEAD", "--", ":(top)"+r.prefix+baselinePath)
	if !ok {
		return nil, fmt.Errorf("git could not find the introduction of %s", baselinePath)
	}
	intros := strings.Fields(history)
	if len(intros) == 0 || intros[len(intros)-1] == r.head {
		r.notes = append(r.notes, fmt.Sprintf("%s is absent at the base %s and new at HEAD, so nothing to compare", baselinePath, r.base[:12]))
		return nil, nil
	}
	intro := intros[len(intros)-1]
	r.notes = append(r.notes, fmt.Sprintf("%s is absent at the base %s: compared from %s, which introduced it", baselinePath, r.base[:12], intro[:12]))
	r.base = intro
	b, _, err = r.at(intro)
	return b, err
}

func (r *ratchet) compare(current baseline) error {
	if r.base == "" {
		return nil
	}
	base, err := r.before()
	if err != nil || base == nil {
		return err
	}
	state := map[key]string{}
	for k := range base {
		state[k] = "present at the base"
	}
	// Length-delimit each line's identity from the free-text trailer.
	log, ok := r.git("log", "--reverse", "--topo-order", "--full-history", "--no-merges", "-z", "--format=%H%x00%(trailers:key="+growthTrailer+",valueonly,separator=%x20)", r.base+"..HEAD", "--", ":(top)"+r.prefix+baselinePath)
	if !ok {
		return errors.New("git could not read the parity ratchet commits")
	}
	if log != "" {
		fields := strings.Split(strings.TrimSuffix(log, "\x00"), "\x00")
		if len(fields)%2 != 0 {
			return errors.New("incomplete Git baseline history")
		}
		for i := 0; i < len(fields); i += 2 {
			sha, reason := fields[i], strings.TrimSpace(fields[i+1])
			before, _, err := r.at(sha + "^")
			if err != nil {
				return err
			}
			after, _, err := r.at(sha)
			if err != nil {
				return err
			}
			for k := range before {
				if !after[k] {
					delete(state, k)
				}
			}
			for k := range after {
				if !before[k] {
					state[k] = reason
				}
			}
		}
	}
	explained := map[string][]string{}
	for _, k := range sortedKeys(current) {
		if reason := state[k]; reason == "" {
			r.failures = append(r.failures, fmt.Sprintf("%s '%s' was added to %s since %s by no commit with a '%s: <reason>' trailer: the baseline only shrinks", k.surface, k.name, baselinePath, r.base[:12], growthTrailer))
		} else if !base[k] {
			explained[reason] = append(explained[reason], k.surface+" "+k.name)
		}
	}
	for _, reason := range slices.Sorted(maps.Keys(explained)) {
		r.notes = append(r.notes, fmt.Sprintf("added since %s under %s (%s): %s", r.base[:12], growthTrailer, reason, strings.Join(explained[reason], ", ")))
	}
	if len(explained)+len(r.failures) == 0 {
		r.notes = append(r.notes, "not grown since "+r.base[:12])
	}
	return nil
}
