package timeoutcheck

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// BaselineFile holds the fixed bounds the check still allows: one line per
// finding, keyed by file, function, rule and normalized expression (never a
// line number), so an unrelated edit of the file leaves it valid. A finding
// it does not hold fails the check, and so does an entry no longer found:
// the list only shrinks. Two identical bounds in one function are two
// identical lines.
const BaselineFile = "scripts/timeout-baseline.txt"

const baselineHeader = `# Fixed timeouts and deadlines the timeout check still allows.
# AGENTS.md: every database step has a named, configurable bound, never a
# literal duration. This is the debt recorded when the check was born; it
# only shrinks. Move a bound to a named helper (internal/timeoutcheck
# Helpers) or annotate the reviewed exception (// timeout-policy:<class>
# <reason>), then drop its line:
#   go run ./cmd/timeoutcheck -write-baseline
# A new fixed bound is never added here: the command refuses growth.
# file	function	rule	expression
`

// ReadBaseline reads the baseline's keys. A missing file is an error: the
// check fails closed.
func ReadBaseline(root string) ([]string, error) {
	raw, err := fs.ReadFile(os.DirFS(root), BaselineFile)
	if err != nil {
		return nil, fmt.Errorf("the timeout baseline %s cannot be read: %w", BaselineFile, err)
	}
	return parseBaseline(raw)
}

func parseBaseline(raw []byte) ([]string, error) {
	var keys []string
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	number := 0
	for scanner.Scan() {
		number++
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if len(strings.Split(line, "\t")) != 4 {
			return nil, fmt.Errorf("%s:%d: want four tab-separated fields (file, function, rule, expression)", BaselineFile, number)
		}
		keys = append(keys, line)
	}
	return keys, scanner.Err()
}

// EncodeBaseline renders keys in their stable order under the header.
func EncodeBaseline(keys []string) []byte {
	sorted := append([]string(nil), keys...)
	sort.Strings(sorted)
	var b bytes.Buffer
	b.WriteString(baselineHeader)
	for _, key := range sorted {
		b.WriteString(key)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// Compare splits findings into those the baseline does not hold and lists
// the baseline entries no finding matches. Entries under a root the tree
// does not have (ee/ outside the private repository) are neither: they are
// kept as they are.
func Compare(root string, findings []Finding, baseline []string) (added []Finding, stale []string) {
	left := map[string]int{}
	for _, key := range baseline {
		left[key]++
	}
	for _, f := range findings {
		if left[f.Key()] > 0 {
			left[f.Key()]--
			continue
		}
		added = append(added, f)
	}
	for _, key := range baseline {
		if left[key] > 0 && rootPresent(root, key) {
			left[key]--
			stale = append(stale, key)
		}
	}
	return added, stale
}

func rootPresent(root, key string) bool {
	file, _, _ := strings.Cut(key, "\t")
	for _, r := range Roots {
		if file == r || strings.HasPrefix(file, r+"/") {
			_, err := os.Stat(filepath.Join(root, filepath.FromSlash(r)))
			return !errors.Is(err, fs.ErrNotExist)
		}
	}
	return true
}

// Options select what Run does.
type Options struct {
	// WriteBaseline rewrites the baseline to the current findings; it
	// refuses a finding the baseline does not hold unless AllowGrowth.
	WriteBaseline, AllowGrowth bool
}

// Run checks root against its baseline (or rewrites the baseline) and
// prints the verdict; it returns the process exit status.
func Run(root string, opts Options, stdout, stderr io.Writer) int {
	findings, err := Tree(root)
	if err != nil {
		fmt.Fprintln(stderr, "Timeout policy scan failed:", err)
		return 1
	}
	baseline, err := ReadBaseline(root)
	if err != nil && !(opts.WriteBaseline && opts.AllowGrowth && errors.Is(err, fs.ErrNotExist)) {
		fmt.Fprintln(stderr, "Timeout policy scan failed:", err)
		return 1
	}
	added, stale := Compare(root, findings, baseline)
	if opts.WriteBaseline {
		if len(added) > 0 && !opts.AllowGrowth {
			for _, f := range added {
				fmt.Fprintln(stderr, f.String())
			}
			fmt.Fprintf(stderr, "Timeout baseline not written: %d new fixed bounds; the baseline only shrinks. Use a named helper or annotate the reviewed exception.\n", len(added))
			return 1
		}
		keys := make([]string, 0, len(findings))
		for _, f := range findings {
			keys = append(keys, f.Key())
		}
		for _, key := range baseline {
			if !rootPresent(root, key) {
				keys = append(keys, key)
			}
		}
		path := filepath.Join(root, filepath.FromSlash(BaselineFile))
		err := os.MkdirAll(filepath.Dir(path), 0o755) // #nosec G301 -- a directory of the repository
		if err == nil {
			err = os.WriteFile(path, EncodeBaseline(keys), 0o644) // #nosec G306 -- the baseline is versioned in the repository, as public as the source
		}
		if err != nil {
			fmt.Fprintln(stderr, "Timeout baseline write failed:", err)
			return 1
		}
		fmt.Fprintf(stdout, "Timeout baseline %s: %d entries (+%d added, -%d removed)\n", BaselineFile, len(keys), len(added), len(stale))
		return 0
	}
	for _, f := range added {
		fmt.Fprintln(stderr, f.String())
	}
	for _, key := range stale {
		fmt.Fprintf(stderr, "%s: baseline entry no longer found: %s; drop it with go run ./cmd/timeoutcheck -write-baseline\n", BaselineFile, strings.ReplaceAll(key, "\t", " | "))
	}
	if len(added) > 0 || len(stale) > 0 {
		fmt.Fprintf(stderr, "Timeout policy FAIL: %d new fixed bounds, %d stale baseline entries\n", len(added), len(stale))
		return 1
	}
	fmt.Fprintf(stdout, "Timeout policy PASS: %d fixed bounds, all in the shrinking baseline (%d entries)\n", len(findings), len(baseline))
	return 0
}
