package netlisten

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The Windows socket must choose what net.Listen chooses: every wildcard is a
// dual-stack IPv6 wildcard, a concrete IPv4 address stays IPv4.
func TestSockaddrMatchesNetListenFamilies(t *testing.T) {
	for _, address := range []string{":8080", "0.0.0.0:8080", "[::]:8080"} {
		addr, err := net.ResolveTCPAddr("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		family, sa, err := sockaddr(addr)
		six, ok := sa.(*syscall.SockaddrInet6)
		if err != nil || family != syscall.AF_INET6 || !ok || six.Port != 8080 || six.Addr != [16]byte{} || six.ZoneId != 0 {
			t.Fatal("wildcard is not the dual-stack IPv6 wildcard", address, family, sa, err)
		}
	}
	addr, _ := net.ResolveTCPAddr("tcp", "127.0.0.1:9090")
	family, sa, err := sockaddr(addr)
	if four, ok := sa.(*syscall.SockaddrInet4); err != nil || family != syscall.AF_INET || !ok || four.Port != 9090 || four.Addr != [4]byte{127, 0, 0, 1} {
		t.Fatal("IPv4 address", family, sa, err)
	}
	addr, _ = net.ResolveTCPAddr("tcp", "[::1]:9090")
	family, sa, err = sockaddr(addr)
	if six, ok := sa.(*syscall.SockaddrInet6); err != nil || family != syscall.AF_INET6 || !ok || six.Addr != [16]byte{15: 1} {
		t.Fatal("IPv6 loopback", family, sa, err)
	}
}

// Windows usually writes link-local zones as interface indexes (fe80::1%12).
func TestSockaddrZoneByNameOrIndex(t *testing.T) {
	addr := &net.TCPAddr{IP: net.ParseIP("fe80::1"), Port: 1, Zone: "12"}
	_, sa, err := sockaddr(addr)
	if err != nil || sa.(*syscall.SockaddrInet6).ZoneId != 12 {
		t.Fatal("numeric zone", sa, err)
	}
	if interfaces, _ := net.Interfaces(); len(interfaces) > 0 {
		addr.Zone = interfaces[0].Name
		if _, sa, err = sockaddr(addr); err != nil || sa.(*syscall.SockaddrInet6).ZoneId != uint32(interfaces[0].Index) {
			t.Fatal("named zone", sa, err)
		}
	}
	for _, zone := range []string{"no-such-interface", "-1", "4294967296"} {
		addr.Zone = zone
		if _, _, err := sockaddr(addr); err == nil {
			t.Fatal("unknown zone accepted", zone)
		}
	}
}

// Errors keep net.Listen's shape: operation, network and resolved address.
func TestListenErrorKeepsTheAddress(t *testing.T) {
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080}
	cause := errors.New("bind: address in use")
	err := listenError(addr, cause)
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "listen" || op.Net != "tcp" || op.Addr.String() != "127.0.0.1:8080" || !errors.Is(err, cause) {
		t.Fatal(err)
	}
	if !strings.Contains(err.Error(), "listen tcp 127.0.0.1:8080") {
		t.Fatal(err.Error())
	}
	// A resolve failure has no address, and never a typed-nil one.
	if err := listenError(nil, cause); !errors.As(err, &op) || op.Addr != nil {
		t.Fatal("nil address", err)
	}
	// The real listener on this system has the same shape for a taken port.
	first, err := Listen("127.0.0.1:0", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	_, port, _ := net.SplitHostPort(first.Addr().String())
	_, err = Listen("127.0.0.1:"+port, 0)
	if !errors.As(err, &op) || op.Op != "listen" || op.Addr == nil || !strings.HasSuffix(op.Addr.String(), ":"+strconv.Itoa(first.Addr().(*net.TCPAddr).Port)) {
		t.Fatal("address-in-use error lost its address", err)
	}
}
