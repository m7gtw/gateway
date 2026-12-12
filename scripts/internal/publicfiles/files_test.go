package publicfiles

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestUnusualGitNamesAndCheckoutScope(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("byte filenames and symlinks require POSIX")
	}
	dir := t.TempDir()
	home := t.TempDir()
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(data))
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	wanted := []string{"sp ace.txt", "line\nbreak.go", "tab\tname.md", "invalid-\xff"}
	for _, name := range wanted {
		if err := root.WriteFile(name, []byte("ok"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "other"))
	t.Setenv("GIT_INDEX_FILE", filepath.Join(t.TempDir(), "other"))
	got, err := Inventory(root, false, nil)
	slices.Sort(wanted)
	if err != nil || !slices.Equal(got, wanted) {
		t.Fatal(got, err)
	}
	badDir := "dir-\xff"
	if err := root.Mkdir(badDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(filepath.Join(badDir, "file"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := Inventory(root, true, []string{".git"})
	if err != nil || !slices.Contains(snapshot, badDir+"/file") {
		t.Fatal(snapshot, err)
	}
	outside := filepath.Join(t.TempDir(), "private")
	if err := os.WriteFile(outside, []byte("out of scope"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "outside-link")); err != nil {
		t.Fatal(err)
	}
	if data, _, err := Read(root, "outside-link"); err == nil || data != nil {
		t.Fatal("unconfined file read")
	}
}

func TestCheckoutRootInSubdirectory(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "nested", "deeper")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	// Worktrees use a file here instead of a directory.
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: elsewhere"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := CheckoutRoot(sub)
	if err != nil || got != dir {
		t.Fatalf("root from subdirectory = %q, %v; want %q", got, err, dir)
	}
}
