package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

type edit struct {
	name, old, new string
	exists         bool
}

type stagedEdit struct {
	edit
	next, backup          string
	original, replacement fs.FileInfo
}

func current(t *tree, name, expected string, identity fs.FileInfo) error {
	info, err := t.Lstat(name)
	if identity == nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("expected unoccupied output %s", name)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !os.SameFile(identity, info) {
		return fmt.Errorf("file replaced: %s", name)
	}
	data, err := readRaw(t.Root, name)
	if err != nil {
		return err
	}
	if data != expected {
		return fmt.Errorf("file changed: %s", name)
	}
	return nil
}
func writeTemp(t *tree, name, text string, mode fs.FileMode) (string, fs.FileInfo, error) {
	tmp := path.Join(path.Dir(name), ".release-content-"+rand.Text())
	f, err := t.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", nil, err
	}
	_, writeErr := f.WriteString(text)
	chmodErr := f.Chmod(mode)
	info, statErr := f.Stat()
	if err := errors.Join(writeErr, chmodErr, statErr, f.Close()); err != nil {
		_ = t.Remove(tmp)
		return "", nil, err
	}
	return tmp, info, nil
}
func prepare(t *tree, e edit) (stagedEdit, error) {
	f := stagedEdit{edit: e}
	mode := fs.FileMode(0644)
	if e.exists {
		info, err := t.Lstat(e.name)
		if err != nil {
			return f, err
		}
		f.original = info
		mode = info.Mode().Perm()
	}
	if err := current(t, e.name, e.old, f.original); err != nil {
		return f, err
	}
	var err error
	f.next, f.replacement, err = writeTemp(t, e.name, e.new, mode)
	if err != nil {
		return f, err
	}
	if e.exists {
		f.backup, _, err = writeTemp(t, e.name, e.old, mode)
	}
	return f, err
}
func (f stagedEdit) install(t *tree) error {
	if err := current(t, f.name, f.old, f.original); err != nil {
		return err
	}
	if !f.exists {
		return t.Link(f.next, f.name)
	} // link fails if another writer created it.
	return t.Rename(f.next, f.name)
}
func (f *stagedEdit) restore(t *tree) error {
	if err := current(t, f.name, f.new, f.replacement); err != nil {
		if f.backup != "" {
			backup := f.backup
			f.backup = ""
			return fmt.Errorf("%w; original saved in %s", err, backup)
		}
		return err
	}
	if !f.exists {
		return t.Remove(f.name)
	}
	if err := t.Rename(f.backup, f.name); err != nil {
		backup := f.backup
		f.backup = ""
		return fmt.Errorf("%w; original saved in %s", err, backup)
	}
	return nil
}
func cleanup(t *tree, files []stagedEdit) {
	for _, f := range files {
		if f.next != "" {
			_ = t.Remove(f.next)
		}
		if f.backup != "" {
			_ = t.Remove(f.backup)
		}
	}
}
func commit(t *tree, files []stagedEdit) error {
	for i, f := range files {
		if err := f.install(t); err != nil {
			for j := i - 1; j >= 0; j-- {
				err = errors.Join(err, files[j].restore(t))
			}
			return err
		}
	}
	return nil
}
func apply(t *tree, edits []edit) error {
	if len(edits) == 0 {
		return nil
	}
	unlock, err := lockWrites(t.Root)
	if err != nil {
		return err
	}
	defer unlock()
	var files []stagedEdit
	defer func() { cleanup(t, files) }()
	for _, e := range edits {
		f, err := prepare(t, e)
		files = append(files, f)
		if err != nil {
			return err
		}
	}
	return commit(t, files)
}
func normalize(text string) string {
	return strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
}
func fix(t *tree) ([]edit, []string, error) {
	b, err := loadBaseline(t)
	if err != nil {
		return nil, nil, err
	}
	pub, err := t.publicLog()
	if err != nil {
		return nil, nil, err
	}
	var edits []edit
	var report []string
	for _, name := range slices.Compact([]string{changelog, pub}) {
		text, err := readRaw(t.Root, name)
		if err != nil {
			return nil, nil, err
		}
		ss, ok := pending(parseLog(text), b.Version)
		if !ok {
			return nil, nil, fmt.Errorf("release %s has no section in %s", b.Version, name)
		}
		lines := publicfiles.Lines(text)
		drop := map[int]bool{}
		for _, pair := range twins(ss) {
			start := pair.drop.line - 1
			drop[start] = true
			for i := start + 1; i < len(lines); i++ {
				line := lines[i]
				if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") || listItem.MatchString(line) {
					break
				}
				drop[i] = true
			}
			report = append(report, fmt.Sprintf("%s:%d %s", name, start+1, pair.drop.head()))
		}
		if len(drop) == 0 {
			continue
		}
		// Preserve the original line endings and all unrelated bytes.
		var out strings.Builder
		remaining := text
		for i, line := range lines {
			if !strings.HasPrefix(remaining, line) {
				return nil, nil, errors.New("cannot locate changelog line")
			}
			n := len(line)
			if len(remaining) > n {
				for _, sep := range []string{"\r\n", "\n", "\r", "\v", "\f", "\x1c", "\x1d", "\x1e", "\u0085", "\u2028", "\u2029"} {
					if strings.HasPrefix(remaining[n:], sep) {
						n += len(sep)
						break
					}
				}
			}
			if !drop[i] {
				out.WriteString(remaining[:n])
			}
			remaining = remaining[n:]
		}
		out.WriteString(remaining)
		edits = append(edits, edit{name, text, out.String(), true})
	}
	return edits, report, nil
}
