package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInventory(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, output)
		}
	}
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "--quiet")
	write(".gitignore", []byte("ignored\n"))
	write("ignored", []byte("\x7fELF"))
	write("wasm", []byte("\x00asm"))
	write("class", []byte("\xca\xfe\xba\xbe\x00\x00\x00\x41"))
	write("text", []byte("MZ is not a PE file\n"))
	write("deleted", []byte("gone"))
	git("add", "deleted")
	if err := os.Remove(filepath.Join(dir, "deleted")); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	if err := check(dir, &out, &diag); err != nil {
		t.Fatal(err)
	}
	pe := make([]byte, 128)
	copy(pe, "MZ")
	binary.LittleEndian.PutUint32(pe[60:], 64)
	copy(pe[64:], "PE\x00\x00")
	badFiles := map[string][]byte{"tool.exe": pe, "fat": []byte("\xca\xfe\xba\xbe\x00\x00\x00\x02"), "mach": []byte("\xcf\xfa\xed\xfe"), "linux\nfile": []byte("\x7fELF"), "large": make([]byte, maxBytes+1)}
	for name, data := range badFiles {
		write(name, data)
	}
	if err := check(dir, &out, &diag); err == nil {
		t.Fatal("accepted build outputs")
	}
	for name := range badFiles {
		if !strings.Contains(diag.String(), name+":") {
			t.Errorf("missing diagnostic for %q", name)
		}
	}
}
