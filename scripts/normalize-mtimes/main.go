// Command normalize-mtimes gives each checkout file a content-derived time
// for Go's test cache. Untracked outputs follow tracked inputs in build order.
package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	epochNS int64 = 946684800_000000000 // 2000-01-01 UTC
	spanNS        = 100000000_000000000
	stepNS        = 1000_000000000 // a separate 1000-second window for each output
)

type generated struct {
	path     string
	original int64
	hash     uint64
}

type normalizer struct {
	root    *os.Root
	dirs    map[string]bool
	outputs []generated
	files   int
}

func (n *normalizer) includeDir(name string) {
	for !n.dirs[name] {
		n.dirs[name] = true
		name = filepath.Dir(name)
	}
}

func (n *normalizer) hashFile(name string, info fs.FileInfo) (uint64, error) {
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := n.root.Readlink(name)
		if err != nil {
			return 0, err
		}
		sum := sha256.Sum256([]byte(target))
		return binary.BigEndian.Uint64(sum[:]), nil
	}
	file, err := n.root.OpenFile(name, os.O_RDONLY|nonblock, 0)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return 0, fmt.Errorf("input changed during normalization: %s", name)
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint64(digest.Sum(nil)), nil
}

func (n *normalizer) visit(name string, tracked, walking bool) error {
	info, err := n.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		n.includeDir(name)
		switch filepath.Base(name) {
		case "node_modules", ".git":
			return nil
		}
		dir, err := n.root.Open(name)
		if err != nil {
			return err
		}
		entries, err := dir.ReadDir(-1)
		closeErr := dir.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := n.visit(filepath.Join(name, e.Name()), false, true); err != nil {
				return err
			}
		}
		return nil
	}
	if info.Mode()&os.ModeSymlink != 0 && walking {
		// A directory link encountered inside a generated tree receives a
		// directory's fixed time. Never recurse into the link.
		// Query only the target's type, as a directory walk does, including
		// for external links. No content or timestamp operation follows it.
		if target, err := os.Stat(filepath.Join(n.root.Name(), name)); err == nil && target.IsDir() {
			n.includeDir(name)
			return nil
		}
	}
	if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	hash, err := n.hashFile(name, info)
	if err != nil {
		return err
	}
	if tracked {
		if err := setTime(n.root, name, epochNS+int64(hash%spanNS)); err != nil {
			return err
		}
	} else {
		n.outputs = append(n.outputs, generated{name, info.ModTime().UnixNano(), hash})
	}
	n.files++
	n.includeDir(filepath.Dir(name))
	return nil
}

// Git paths are bytes on Unix. Match the legacy Unicode sort even for file
// names that use surrogate escapes (an undecodable byte b sorts at U+DC00+b).
func pathOrder(a, b string) int {
	if utf8.ValidString(a) && utf8.ValidString(b) {
		return cmp.Compare(a, b)
	}
	next := func(s string) (rune, int) {
		r, n := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && n == 1 {
			return 0xdc00 + rune(s[0]), n
		}
		return r, n
	}
	for len(a) > 0 && len(b) > 0 {
		left, l := next(a)
		right, r := next(b)
		if left != right {
			return cmp.Compare(left, right)
		}
		a, b = a[l:], b[r:]
	}
	return cmp.Compare(len(a), len(b))
}

func normalize(dir string) (int, int, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, 0, err
	}
	defer root.Close()
	n := normalizer{root: root, dirs: map[string]bool{".": true}}
	// Snapshot both lists before changing times. --others intentionally includes
	// ignored files: Go tests can read the untracked console build.
	list := func(cmd *exec.Cmd) ([]byte, error) {
		cmd.Dir = dir
		// The explicit root owns the Git inventory, including linked
		// worktrees. A surrounding Git hook or test can export a different
		// repository, index or object database.
		cmd.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool {
			return strings.HasPrefix(strings.ToUpper(entry), "GIT_")
		})
		return cmd.Output()
	}
	tracked, err := list(exec.Command("git", "ls-files", "-z", "--cached"))
	if err != nil {
		return 0, 0, fmt.Errorf("list tracked files: %w", err)
	}
	others, err := list(exec.Command("git", "ls-files", "-z", "--others", "--directory"))
	if err != nil {
		return 0, 0, fmt.Errorf("list untracked files: %w", err)
	}
	for i, paths := range [][]byte{tracked, others} {
		for raw := range bytes.SplitSeq(paths, []byte{0}) {
			if len(raw) == 0 {
				continue
			}
			name := filepath.FromSlash(strings.TrimSuffix(string(raw), "/"))
			if !filepath.IsLocal(name) {
				return 0, 0, fmt.Errorf("invalid Git path: %q", name)
			}
			// Refuse an indexed path whose parent was replaced with a link.
			// Git can still list its old descendants in a dirty working tree.
			for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
				info, err := root.Lstat(parent)
				if errors.Is(err, fs.ErrNotExist) {
					break
				}
				if err != nil {
					return 0, 0, err
				}
				if info.Mode()&os.ModeSymlink != 0 {
					return 0, 0, fmt.Errorf("refusing indexed path through symlink %s", parent)
				}
			}
			if err := n.visit(name, i == 0, false); err != nil {
				return 0, 0, err
			}
		}
	}
	slices.SortFunc(n.outputs, func(a, b generated) int {
		if byTime := cmp.Compare(a.original, b.original); byTime != 0 {
			return byTime
		}
		return pathOrder(a.path, b.path)
	})
	for rank, file := range n.outputs {
		when := epochNS + spanNS + int64(rank)*stepNS + int64(file.hash%stepNS)
		if err := setTime(root, file.path, when); err != nil {
			return 0, 0, err
		}
	}
	for name := range n.dirs {
		if err := setTime(root, name, epochNS); err != nil {
			return 0, 0, err
		}
	}
	return n.files, len(n.dirs), nil
}

func main() {
	dir := flag.String("root", ".", "Git checkout to normalize")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	files, dirs, err := normalize(*dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "normalize-mtimes:", err)
		os.Exit(1)
	}
	fmt.Printf("normalize-mtimes: %d files and %d directories set from their content\n", files, dirs)
}
