//go:build !windows

package netlisten

import "net"

// The system's own limit applies; Go asks for it.
func listen(address string, _ int) (net.Listener, error) { return net.Listen("tcp", address) }
