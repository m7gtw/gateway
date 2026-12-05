// Package durability holds the shared protected-write error classification.
package durability

import "errors"

// ErrUnavailable retains its legacy text for PostgreSQL compatibility. Native
// backends expose a sanitized engine-specific error wrapping this classification.
var ErrUnavailable = errors.New("durable usage requires PostgreSQL fsync enabled")
