//go:build windows

package main

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// The lock file cannot be shared and is deleted by the kernel at close,
// including process termination. CREATE_NEW never replaces another file.
func lockEE(root *os.Root) (func() error, error) {
	name, err := windows.UTF16PtrFromString(filepath.Join(root.Name(), "ee", ".new-ee-module.lock"))
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.DELETE, 0, nil, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_TEMPORARY|windows.FILE_FLAG_DELETE_ON_CLOSE, 0)
	if err != nil {
		return nil, err
	}
	return func() error { return windows.CloseHandle(handle) }, nil
}
