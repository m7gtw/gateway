//go:build !unix && !windows

package securefile

import (
	"errors"
	"os"
)

func open(string) (*os.File, error) {
	return nil, errors.New("mounted certificate files require a validated Unix or Windows deployment profile")
}
