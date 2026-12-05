//go:build windows

package main

import (
	"errors"
	"os"
)

// inheritedLifeline: on Windows the launcher shares its console with the
// gateway, which receives the console's events itself, and sets no
// lifeline, so a value there is a mistake.
func inheritedLifeline(int) (*os.File, error) {
	return nil, errors.New("is not supported on Windows")
}

// markLifelineCloseOnExec does nothing on Windows, where no lifeline is set.
func markLifelineCloseOnExec(int) {}
