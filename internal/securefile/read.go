// Package securefile reads bounded regular operator-mounted files. Unix secret
// symlinks are supported, but FIFOs/devices cannot block startup or validation.
// On Windows the file must also be protected by its access control lists: see
// open_windows.go for that contract.
package securefile

import (
	"errors"
	"io"
)

// ErrUnsafe marks a file refused because accounts other than the trusted ones
// could change or replace it, or because it is a link. The wrapped text names
// the reason and, where relevant, the account's SID; it never holds the path
// or the contents, so callers may show it to the operator.
var ErrUnsafe = errors.New("file is not protected from untrusted accounts")

func Read(path string, limit int64) ([]byte, error) {
	if limit < 1 {
		return nil, errors.New("invalid file limit")
	}
	f, err := open(path)
	if err != nil {
		if errors.Is(err, ErrUnsafe) {
			return nil, err
		}
		return nil, errors.New("file cannot be opened")
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Size() > limit {
		return nil, errors.New("file must be regular and bounded")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, errors.New("file exceeds read limit")
	}
	return b, nil
}
