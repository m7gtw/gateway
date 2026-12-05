package netlisten

import (
	"errors"
	"math"
	"net"
	"strconv"
	"syscall"
)

// sockaddr makes the choices net.Listen makes for a TCP listener, so the
// hand-made Windows socket behaves like the one Go would open. It has no build
// tag so its rules are tested on every system; only Windows calls it.
//
// Any wildcard, 0.0.0.0 included, becomes a dual-stack IPv6 wildcard (Go's
// favoriteAddrFamily listens on [::] with IPV6_V6ONLY=0 for both).
//
//lint:ignore U1000 Windows-only: listen_windows.go calls it; no build tag, so its tests run on every system
func sockaddr(addr *net.TCPAddr) (int, syscall.Sockaddr, error) {
	if wildcard(addr) {
		return syscall.AF_INET6, &syscall.SockaddrInet6{Port: addr.Port}, nil
	}
	if ip4 := addr.IP.To4(); ip4 != nil {
		sa := &syscall.SockaddrInet4{Port: addr.Port}
		copy(sa.Addr[:], ip4)
		return syscall.AF_INET, sa, nil
	}
	sa := &syscall.SockaddrInet6{Port: addr.Port}
	copy(sa.Addr[:], addr.IP.To16())
	if addr.Zone != "" {
		zone, err := zoneIndex(addr.Zone)
		if err != nil {
			return 0, nil, err
		}
		sa.ZoneId = zone
	}
	return syscall.AF_INET6, sa, nil
}

//lint:ignore U1000 Windows-only: listen_windows.go calls it; no build tag, so its tests run on every system
func wildcard(addr *net.TCPAddr) bool { return addr.IP == nil || addr.IP.IsUnspecified() }

// zoneIndex accepts an interface name or, as Go's zone cache does, its index
// in decimal: Windows usually writes link-local addresses as fe80::1%12. A
// zone that is neither is refused instead of silently binding without one.
//
//lint:ignore U1000 Windows-only: listen_windows.go calls it; no build tag, so its tests run on every system
func zoneIndex(zone string) (uint32, error) {
	if ifi, err := net.InterfaceByName(zone); err == nil {
		// An index outside uint32 cannot be a Windows interface (gosec G115).
		// Compared as int64: on 32-bit targets MaxUint32 overflows int.
		if ifi.Index < 0 || int64(ifi.Index) > math.MaxUint32 {
			return 0, errors.New("IPv6 zone " + strconv.Quote(zone) + " has an out-of-range interface index")
		}
		return uint32(ifi.Index), nil
	}
	index, err := strconv.ParseUint(zone, 10, 32)
	if err != nil {
		return 0, errors.New("unknown IPv6 zone " + strconv.Quote(zone))
	}
	return uint32(index), nil
}

// listenError has net.Listen's shape, so logs keep the operation and address.
//
//lint:ignore U1000 Windows-only: listen_windows.go calls it; no build tag, so its tests run on every system
func listenError(addr *net.TCPAddr, err error) error {
	op := &net.OpError{Op: "listen", Net: "tcp", Err: err}
	if addr != nil {
		op.Addr = addr
	}
	return op
}
