//go:build !unix

package main

// The release runner is Unix. Other hosts still check file identity and type.
const readFlags = 0
