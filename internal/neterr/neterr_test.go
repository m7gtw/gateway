package neterr

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"testing"
)

func TestRefusedMatchesARealRefusedDial(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	_, err = net.Dial("tcp", address)
	if err == nil {
		t.Skip("the closed port accepted a connection")
	}
	if !Refused(err) || !Unreachable(err) {
		t.Fatalf("a refused dial was not classified: %v", err)
	}
}

func TestWrappedAndUnrelatedErrors(t *testing.T) {
	wrapped := fmt.Errorf("probe: %w", &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)})
	if !Refused(wrapped) {
		t.Fatal("a wrapped ECONNREFUSED was missed")
	}
	if Refused(errors.New("connection refused")) || Refused(syscall.ECONNRESET) || Unreachable(nil) {
		t.Fatal("an unrelated error was classified as refused")
	}
	for posix, alt := range winsock {
		if !Is(alt, posix) {
			t.Fatalf("Winsock %d not matched for %v", alt, posix)
		}
	}
}
