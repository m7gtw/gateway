//go:build windows

package netlisten

import (
	"net"
	"os"
	"syscall"
)

func listen(address string, backlog int) (net.Listener, error) {
	addr, err := net.ResolveTCPAddr("tcp", address)
	if err != nil {
		return nil, listenError(nil, err)
	}
	family, sa, err := sockaddr(addr)
	if err != nil {
		return nil, listenError(addr, err)
	}
	s, err := syscall.Socket(family, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
	if err != nil && family == syscall.AF_INET6 && wildcard(addr) {
		// No IPv6 stack: the wildcard falls back to IPv4, as net.Listen does.
		family, sa = syscall.AF_INET, &syscall.SockaddrInet4{Port: addr.Port}
		s, err = syscall.Socket(family, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
	}
	if err != nil {
		return nil, listenError(addr, os.NewSyscallError("socket", err))
	}
	file := os.NewFile(uintptr(s), "listener")
	defer file.Close() // the net package keeps its own duplicate
	// As net.Listen: never inherited by child processes; a wildcard IPv6
	// socket serves IPv4 too; no SO_REUSEADDR (Windows reuses addresses
	// already, and the option would let another socket take the port).
	if err := syscall.SetHandleInformation(s, syscall.HANDLE_FLAG_INHERIT, 0); err != nil {
		return nil, listenError(addr, os.NewSyscallError("sethandleinformation", err))
	}
	if family == syscall.AF_INET6 {
		// Go ignores a failure here too (sockopt_windows.go): the socket
		// then keeps the system default and still serves IPv6.
		_ = syscall.SetsockoptInt(s, syscall.IPPROTO_IPV6, syscall.IPV6_V6ONLY, 0)
	}
	if err := syscall.Bind(s, sa); err != nil {
		return nil, listenError(addr, os.NewSyscallError("bind", err))
	}
	// SOMAXCONN_HINT(n) is passed as -n.
	if err := syscall.Listen(s, -backlog); err != nil {
		return nil, listenError(addr, os.NewSyscallError("listen", err))
	}
	ln, err := net.FileListener(file)
	if err != nil {
		return nil, listenError(addr, err)
	}
	return ln, nil
}
