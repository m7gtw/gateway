// Package publicfiles inventories files without following links outside a checkout.
package publicfiles

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// Git commands read only the named checkout, including in isolated test fixtures.
func Git(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...) // #nosec G204 -- fixed Git read commands, revision follows --end-of-options.
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_OPTIONAL_LOCKS=0"}
	return cmd
}

// CheckoutRoot uses the nearest Git checkout, including linked worktrees.
// A source snapshot outside Git is inventoried starting at the supplied directory.
func CheckoutRoot(start string) (string, error) {
	abs, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	for dir := abs; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if filepath.Dir(dir) == dir {
			return abs, nil
		}
	}
}

func Inventory(root *os.Root, walk bool, skip []string) ([]string, error) {
	var names []string
	if !walk {
		_, err := root.Stat(".git")
		if err == nil {
			raw, err := Git(root.Name(), "ls-files", "-z", "-co", "--exclude-standard").Output()
			if err != nil {
				return nil, fmt.Errorf("list Git files: %w", err)
			}
			for item := range bytes.SplitSeq(raw, []byte{0}) {
				if len(item) > 0 {
					names = append(names, string(item))
				}
			}
			slices.Sort(names)
			return names, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	// Read native names: an untracked directory can contain bytes that are
	// not valid UTF-8 and therefore cannot be addressed through io/fs.
	dirs := []string{"."}
	for len(dirs) > 0 {
		current := dirs[len(dirs)-1]
		dirs = dirs[:len(dirs)-1]
		d, err := root.OpenFile(current, os.O_RDONLY|nonblock, 0)
		if err != nil {
			return nil, err
		}
		entries, readErr := d.ReadDir(-1)
		if err := errors.Join(readErr, d.Close()); err != nil {
			return nil, err
		}
		for _, e := range entries {
			name := filepath.ToSlash(filepath.Join(current, e.Name()))
			if !e.IsDir() {
				names = append(names, name)
				continue
			}
			if !slices.Contains(skip, e.Name()) {
				dirs = append(dirs, name)
			}
		}
	}
	slices.Sort(names)
	return names, nil
}

func Read(root *os.Root, name string) ([]byte, bool, error) {
	info, err := root.Stat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	} // Tracked deletion or dangling link.
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, nil
	}
	f, err := root.OpenFile(name, os.O_RDONLY|nonblock, 0)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, false, errors.New("public file changed while opening")
	}
	data, err := io.ReadAll(f)
	return data, true, err
}

// Lines accounts for every Unicode line separator, including CRLF as one.
func Lines(s string) []string {
	if !strings.ContainsAny(s, "\r\v\f\x1c\x1d\x1e\u0085\u2028\u2029") {
		if s == "" {
			return nil
		}
		return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	}
	var lines []string
	start := 0
	for i, r := range s {
		switch r {
		case '\n':
			if i > 0 && s[i-1] == '\r' {
				start = i + 1
				continue
			}
		case '\r', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', '\u2028', '\u2029':
		default:
			continue
		}
		lines = append(lines, s[start:i])
		start = i + len(string(r))
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

func Word(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) }
