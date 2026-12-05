package cachebackend

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
)

type testReplyConn struct {
	net.Conn
	input  io.Reader
	closed bool
}

func (c *testReplyConn) Read(p []byte) (int, error) { return c.input.Read(p) }
func (c *testReplyConn) Close() error               { c.closed = true; return nil }

func TestBoundedReplyFramePreservesBodiesAndRejectsAllocationHeaders(t *testing.T) {
	body := []byte("opaque\r\nVALUE key 0 999999999\r\nEND\r\n$999999999\r\n")
	for _, protocol := range []string{"redis", "memcached"} {
		header := fmt.Sprintf("VALUE key 0 %d 1\r\n", len(body))
		suffix := "\r\nEND\r\n"
		if protocol == "redis" {
			header = fmt.Sprintf("$%d\r\n", len(body))
			suffix = "\r\n"
		}
		wire := append(append([]byte(header), body...), []byte(suffix)...)
		source := &testReplyConn{input: bytes.NewReader(wire)}
		guard := boundedConn(source, protocol, 128)
		var output bytes.Buffer
		buffer := make([]byte, 3)
		if _, err := io.CopyBuffer(&output, guard, buffer); err != nil {
			t.Fatalf("%s valid payload rejected: %v", protocol, err)
		}
		if !bytes.Equal(output.Bytes(), wire) {
			t.Fatal("frame/body changed")
		}
		for _, bad := range []string{strings.Repeat("x", 5000) + "\r\n", header[:len(header)-2] + "\n"} {
			source = &testReplyConn{input: strings.NewReader(bad)}
			if _, err := io.ReadAll(boundedConn(source, protocol, 128)); err == nil || !source.closed {
				t.Fatal("malformed/unbounded header accepted")
			}
		}
	}
	for _, bad := range []struct{ protocol, wire string }{{"redis", "$16777216\r\n"}, {"redis", "*16777216\r\n"}, {"redis", "%16777216\r\n"}, {"redis", "$-2\r\n"}, {"memcached", "VALUE key 0 16777216 1\r\n"}, {"memcached", "VALUE key 0 -1 1\r\n"}} {
		source := &testReplyConn{input: strings.NewReader(bad.wire)}
		if _, err := io.ReadAll(boundedConn(source, bad.protocol, 128)); err == nil || !source.closed {
			t.Fatal("allocation header not rejected", bad.protocol)
		}
	}
}

func TestBoundedRESPAggregateDepthFramesAndWireBudget(t *testing.T) {
	normal := "%2\r\n+server\r\n+redis\r\n+modules\r\n*1\r\n%1\r\n+name\r\n+synthetic\r\n"
	source := &testReplyConn{input: strings.NewReader(normal)}
	out, err := io.ReadAll(boundedConn(source, "redis", 1280))
	if err != nil || string(out) != normal {
		t.Fatal("normal two-level HELLO map rejected", err)
	}
	manyFrames := "*64\r\n" + strings.Repeat("*8\r\n"+strings.Repeat(":1\r\n", 8), 64)
	manyBytes := "*64\r\n" + strings.Repeat("$1200\r\n"+strings.Repeat("x", 1200)+"\r\n", 64)
	for _, wire := range []string{strings.Repeat("*1\r\n", 17) + "+OK\r\n", manyFrames, manyBytes} {
		source = &testReplyConn{input: strings.NewReader(wire)}
		if _, err = io.ReadAll(boundedConn(source, "redis", 1280)); err == nil || !source.closed {
			t.Fatal("aggregate resource limit was not enforced")
		}
	}
	// Memcached transports live for one bounded backend operation; an unexpected
	// unbounded sequence of VALUE items cannot create an unlimited callback list.
	source = &testReplyConn{input: strings.NewReader(strings.Repeat("VALUE key 0 1 1\r\nx\r\n", 33) + "END\r\n")}
	if _, err = io.ReadAll(boundedConn(source, "memcached", 1280)); err == nil || !source.closed {
		t.Fatal("unbounded VALUE list accepted")
	}
}

type timeoutConn struct{ net.Conn }

func (timeoutConn) Read([]byte) (int, error) { return 0, os.ErrDeadlineExceeded }
func (timeoutConn) Close() error             { return nil }

// A network failure is passed through as itself, never as a frame
// violation: a paused server must not look like an oversized reply.
func TestBoundedReplyKeepsNetworkFailures(t *testing.T) {
	guard := boundedConn(timeoutConn{}, "redis", 1024)
	for range 2 {
		_, err := guard.Read(make([]byte, 16))
		if !errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, errReplyRejected) {
			t.Fatalf("read error %v", err)
		}
	}
	if causeClass(unavailable("read", os.ErrDeadlineExceeded)) == causeClass(errReplyRejected) {
		t.Fatal("timeout and frame rejection share a class")
	}
	// A connection closed in the middle of a line is the network too: an
	// unexpected EOF, classed "connection closed", never a rejected frame.
	source := &testReplyConn{input: strings.NewReader("$12")}
	cut := boundedConn(source, "redis", 1024)
	if _, err := cut.Read(make([]byte, 16)); !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, errReplyRejected) || !source.closed {
		t.Fatalf("partial line: %v", err)
	}
	for _, err := range []error{io.EOF, io.ErrUnexpectedEOF, fmt.Errorf("read: %w", io.ErrUnexpectedEOF)} {
		if got := causeClass(err); got != "connection closed" {
			t.Fatalf("%v classed %q", err, got)
		}
	}
}
