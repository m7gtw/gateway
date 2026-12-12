//go:build !unix

package main

import "os"

func openBuiltFile(root *os.Root) (*os.File, error) { return root.Open("denynet") }
