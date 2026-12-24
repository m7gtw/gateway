package gateway

import (
	"context"
	"crypto/sha256"
	"sync/atomic"

	"github.com/m7gtw/gateway/internal/config"
)

type countingKeyReader struct {
	calls atomic.Int64
	key   *config.Key
	err   error
	block chan struct{} // when set, each lookup waits for it
	entry chan struct{} // when set, signalled as a lookup starts
}

func (r *countingKeyReader) LookupManagedKey(context.Context, []byte) (*config.Key, error) {
	r.calls.Add(1)
	if r.entry != nil {
		r.entry <- struct{}{}
	}
	if r.block != nil {
		<-r.block
	}
	return r.key, r.err
}

func digestOf(token string) []byte {
	d := sha256.Sum256([]byte(token))
	return d[:]
}

// size reports how many unknown digests this replica remembers; only tests
// look at it.
func (c *unknownKeyCache) size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}
