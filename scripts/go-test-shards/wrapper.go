package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// The launcher creates this directory privately. Verify the built leaf itself
// is a regular executable and retain its open handle until qualification ends.
type builtWrapper struct{ file *os.File }

func openWrapper(dir string) (*builtWrapper, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	named, err := root.Lstat("denynet")
	if err != nil {
		return nil, err
	}
	if !named.Mode().IsRegular() || named.Mode().Perm()&0111 == 0 {
		return nil, errors.New("network wrapper is not a regular executable")
	}
	f, err := openBuiltFile(root)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || opened.Mode().Perm()&0111 == 0 || !os.SameFile(named, opened) {
		return nil, errors.Join(errors.New("network wrapper changed while opening"), err, f.Close())
	}
	return &builtWrapper{f}, nil
}

func (w *builtWrapper) command(ctx context.Context, dir string, argv ...string) *exec.Cmd {
	if runtime.GOOS == "linux" {
		// exec resolves fd 3 in the child after ExtraFiles is installed.
		// Both the proof and each invocation use the very same open inode.
		cmd := exec.CommandContext(ctx, "/proc/self/fd/3", append([]string{"-from-fd"}, argv...)...) // #nosec G204 -- fixed descriptor of the verified executable, Go arguments are passed directly.
		cmd.ExtraFiles = []*os.File{w.file}
		cmd.Dir = dir
		return cmd
	}
	return w.directoryCommand(ctx, dir, argv...)
}

func (w *builtWrapper) directoryCommand(ctx context.Context, dir string, argv ...string) *exec.Cmd {
	// macOS has no Linux procfs. Execute a fixed name in the private build
	// directory, checking its identity first, then enter the intended cwd.
	// As with any named spawn, this assumes no same-UID writer races Start.
	working, err := filepath.Abs(dir)
	cmd := exec.CommandContext(ctx, "./denynet", append([]string{"-workdir", working}, argv...)...) // #nosec G204 -- fixed executable name and checked inode in the private build directory; no shell.
	cmd.Dir = filepath.Dir(w.file.Name())
	if err != nil {
		cmd.Err = err
		return cmd
	}
	named, err := os.Lstat(w.file.Name())
	if err != nil {
		cmd.Err = err
		return cmd
	}
	opened, err := w.file.Stat()
	if err != nil {
		cmd.Err = err
		return cmd
	}
	if !named.Mode().IsRegular() || !os.SameFile(named, opened) {
		cmd.Err = errors.New("network wrapper changed after build")
	}
	return cmd
}
