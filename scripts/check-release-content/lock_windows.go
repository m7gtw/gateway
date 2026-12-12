//go:build windows

package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/windows"
)

// A named mutex serializes publishers without leaving a lock file in a
// Windows artifact. Use one OS thread for ownership and release.
func lockWrites(root *os.Root) (func(), error) {
	p, err := filepath.Abs(root.Name())
	if err != nil {
		return nil, err
	}
	p, err = filepath.EvalSymlinks(p)
	if err != nil {
		return nil, err
	}
	name, err := windows.UTF16PtrFromString(fmt.Sprintf("Local\\m7gtw-release-content-%x", sha256.Sum256([]byte(strings.ToLower(p)))))
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateMutex(nil, false, name)
	if handle == 0 {
		return nil, err
	}
	runtime.LockOSThread()
	status, err := windows.WaitForSingleObject(handle, windows.INFINITE)
	if err != nil || (status != windows.WAIT_OBJECT_0 && status != windows.WAIT_ABANDONED) {
		windows.CloseHandle(handle)
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("cannot lock output: status %d, %v", status, err)
	}
	return func() { windows.ReleaseMutex(handle); windows.CloseHandle(handle); runtime.UnlockOSThread() }, nil
}
