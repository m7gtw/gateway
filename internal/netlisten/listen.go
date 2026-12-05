// Package netlisten opens the gateway's TCP listeners with an explicit
// accept-queue length.
//
// Go asks every system for SOMAXCONN. Linux and macOS then apply their own
// limit (net.core.somaxconn, kern.ipc.somaxconn), which operators already
// tune. Windows turns SOMAXCONN into a fixed queue of about 200 pending
// connections, with no system setting, and a later listen() does not change
// it: measured on Windows Server 2025, a burst of 512 simultaneous connects
// had 311 refused, and a socket listening with SOMAXCONN_HINT(4096) had none.
// On Windows, Listen therefore creates and binds the socket itself, listens
// with SOMAXCONN_HINT(backlog) and hands the socket to the net package; on
// the other systems it is net.Listen.
package netlisten

import "net"

// DefaultBacklog matches the Linux default of net.core.somaxconn.
const DefaultBacklog = 4096

// MinBacklog and MaxBacklog are the range Windows accepts for SOMAXCONN_HINT.
const (
	MinBacklog = 200
	MaxBacklog = 65535
)

// Listen opens a TCP listener on address ("host:port", as net.Listen takes
// for "tcp"). backlog applies on Windows only and is clamped to
// [MinBacklog, MaxBacklog]; zero means DefaultBacklog.
func Listen(address string, backlog int) (net.Listener, error) {
	switch {
	case backlog == 0:
		backlog = DefaultBacklog
	case backlog < MinBacklog:
		backlog = MinBacklog
	case backlog > MaxBacklog:
		backlog = MaxBacklog
	}
	return listen(address, backlog)
}
