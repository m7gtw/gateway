// Command check-tracked-artifacts detects native executables and oversized
// files in the Git inventory, including untracked files that are not ignored.
package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
)

const maxBytes = 8 << 20

func classify(root *os.Root, name string) (string, error) {
	info, err := root.Stat(name)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	} // A tracked deletion.
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", nil
	}
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", nil
	}
	var h [64]byte
	n, err := f.ReadAt(h[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if n >= 4 {
		switch binary.BigEndian.Uint32(h[:4]) {
		case 0x7f454c46:
			return "ELF executable", nil
		case 0xfeedface, 0xfeedfacf, 0xcefaedfe, 0xcffaedfe:
			return "Mach-O executable", nil
		case 0xcafebabe:
			if n >= 8 {
				count := binary.BigEndian.Uint32(h[4:8])
				if count > 0 && count < 20 {
					return "Mach-O universal executable", nil
				}
			}
		}
	}
	if n == len(h) && string(h[:2]) == "MZ" {
		offset := int64(binary.LittleEndian.Uint32(h[60:]))
		if offset >= 64 && offset <= info.Size()-4 {
			var signature [4]byte
			if _, err := f.ReadAt(signature[:], offset); err != nil {
				return "", err
			}
			if string(signature[:]) == "PE\x00\x00" {
				return "PE executable", nil
			}
		}
	}
	if info.Size() > maxBytes {
		return "larger than 8 MiB", nil
	}
	return "", nil
}

func check(dir string, out, diagnostic io.Writer) error {
	// Git returns names relative to the chosen worktree root, NUL-separated.
	cmd := exec.Command("git", "ls-files", "-z", "-co", "--exclude-standard")
	cmd.Dir, cmd.Stderr = dir, diagnostic
	files, err := cmd.Output()
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	n, bad := 0, 0
	for _, path := range bytes.Split(files, []byte{0}) {
		if len(path) == 0 {
			continue
		}
		n++
		name := string(path)
		reason, err := classify(root, name)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if reason != "" {
			bad++
			fmt.Fprintf(diagnostic, "%s: %s; build outputs are not versioned (add it to .gitignore)\n", name, reason)
		}
	}
	if bad != 0 {
		return fmt.Errorf("%d build outputs in versioned files", bad)
	}
	fmt.Fprintf(out, "no tracked build outputs (%d files)\n", n)
	return nil
}

func main() {
	root := flag.String("root", "", "repository root (defaults to the current Git worktree)")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if *root == "" {
		b, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		*root = filepath.Clean(string(bytes.TrimSuffix(b, []byte{'\n'})))
	}
	if err := check(*root, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
