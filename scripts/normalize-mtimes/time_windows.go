package main

import (
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const nonblock = 0

func setTime(root *os.Root, name string, ns int64) error {
	if name == "." {
		when := time.Unix(0, ns)
		return root.Chtimes(name, when, when)
	}
	dir, err := root.Open(filepath.Dir(name))
	if err != nil {
		return err
	}
	defer dir.Close()
	base, err := windows.NewNTUnicodeString(filepath.Base(name))
	if err != nil {
		return err
	}
	attr := windows.OBJECT_ATTRIBUTES{RootDirectory: windows.Handle(dir.Fd()), ObjectName: base}
	attr.Length = uint32(unsafe.Sizeof(attr))
	var file windows.Handle
	var status windows.IO_STATUS_BLOCK
	// Open the directory entry itself, also for directory links and junctions.
	err = windows.NtCreateFile(&file, windows.FILE_WRITE_ATTRIBUTES, &attr, &status, nil, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN,
		windows.FILE_OPEN_REPARSE_POINT, 0, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(file)
	when := windows.NsecToFiletime(ns)
	return windows.SetFileTime(file, nil, &when, &when)
}
