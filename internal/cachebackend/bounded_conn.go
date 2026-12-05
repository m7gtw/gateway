package cachebackend

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"strconv"
	"syscall"
)

// boundedReplyConn guards allocation-bearing headers before a mature client's
// decoder sees them. It does not implement commands, routing, auth or CAS. Body
// bytes remain streamed unchanged, including embedded CRLF/header-like strings.
type boundedReplyConn struct {
	net.Conn
	reader        *bufio.Reader
	protocol      string
	maxValue      int64
	pending       []byte
	bodyRemaining int64
	failed        bool
	respStack     []int64
	respFrames    int
	respBytes     int64
	memBytes      int64
	memValues     int
	// maxAggregate bounds one RESP aggregate and maxFrames the header
	// lines of one reply: 64 and 512 for the exact cache, larger for the
	// chat cache's bucket list.
	maxAggregate int64
	maxFrames    int
	failure      error
}

func boundedConn(conn net.Conn, protocol string, maxValue int) net.Conn {
	return boundedListConn(conn, protocol, maxValue, 64)
}

// boundedListConn also admits arrays of up to maxAggregate elements, with
// as many header lines plus the exact cache's 512.
func boundedListConn(conn net.Conn, protocol string, maxValue, maxAggregate int) net.Conn {
	bounded := &boundedReplyConn{Conn: conn, reader: bufio.NewReaderSize(conn, 4096), protocol: protocol, maxValue: int64(maxValue), maxAggregate: int64(maxAggregate), maxFrames: 512 + max(0, maxAggregate-64)}
	if raw, ok := conn.(syscall.Conn); ok {
		return &checkableReplyConn{boundedReplyConn: bounded, raw: raw}
	}
	return bounded
}

// checkableReplyConn exposes the socket of a plain TCP connection so the
// Redis pool's idle-connection check sees it. Without it the check is
// skipped, a connection the server closed (a Redis Pod deleted and back, a
// restart without persistence) is handed out again, and with retries off the
// first command after the restart fails: one bypass with backend_error per
// restart. A TLS connection has no syscall.Conn and stays unchecked, as the
// client itself keeps it: peeking under TLS would read its control records.
type checkableReplyConn struct {
	*boundedReplyConn
	raw syscall.Conn
}

func (c *checkableReplyConn) SyscallConn() (syscall.RawConn, error) { return c.raw.SyscallConn() }

// errReplyRejected is a reply the frame guard refused: a value, aggregate or
// header past the bounds. It says nothing about the server's health.
var errReplyRejected = fmt.Errorf("%w: reply outside the frame bounds", ErrUnavailable)

func (c *boundedReplyConn) reject() (int, error) {
	return c.fail(errReplyRejected)
}

// fail closes the connection and keeps returning err: a frame violation
// as errReplyRejected, a network failure (timeout, reset) as itself, so a
// paused or unreachable server is never mistaken for an oversized reply.
func (c *boundedReplyConn) fail(err error) (int, error) {
	c.failed, c.failure = true, err
	_ = c.Conn.Close()
	return 0, err
}
func (c *boundedReplyConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if c.failed {
		return 0, c.failure
	}
	if len(c.pending) > 0 {
		n := copy(p, c.pending)
		c.pending = c.pending[n:]
		return n, nil
	}
	if c.bodyRemaining > 0 {
		size := len(p)
		if int64(size) > c.bodyRemaining {
			size = int(c.bodyRemaining)
		}
		n, e := c.reader.Read(p[:size])
		c.bodyRemaining -= int64(n)
		return n, e
	}
	line, e := c.reader.ReadSlice('\n')
	if e != nil {
		if e == io.EOF && len(line) == 0 {
			return 0, e
		}
		// A connection closed in the middle of a line is the network, not
		// an oversized reply: it must reach the breaker as such.
		if e == io.EOF {
			return c.fail(io.ErrUnexpectedEOF)
		}
		if e != bufio.ErrBufferFull {
			return c.fail(e)
		}
		return c.reject()
	}
	if len(line) < 2 || !bytes.HasSuffix(line, []byte("\r\n")) {
		return c.reject()
	}
	if c.protocol == "memcached" {
		c.memBytes += int64(len(line))
		if c.memBytes > c.maxValue+4096 {
			return c.reject()
		}
		if bytes.HasPrefix(line, []byte("VALUE ")) {
			fields := bytes.Fields(line)
			if len(fields) != 4 && len(fields) != 5 {
				return c.reject()
			}
			size, err := strconv.ParseInt(string(fields[3]), 10, 64)
			if err != nil || size < 0 || size > c.maxValue {
				return c.reject()
			}
			c.memValues++
			c.memBytes += size + 2
			if c.memValues > 32 || c.memBytes > c.maxValue+4096 {
				return c.reject()
			}
			c.bodyRemaining = size + 2
		}
	} else {
		if len(c.respStack) == 0 {
			c.respFrames = 0
			c.respBytes = 0
		}
		c.respFrames++
		c.respBytes += int64(len(line))
		if c.respFrames > c.maxFrames || c.respBytes > c.maxValue+4096 {
			return c.reject()
		}
		if len(c.respStack) > 0 {
			c.respStack[len(c.respStack)-1]--
		}
		switch line[0] {
		case '$', '!', '=': // RESP bulk/blob error/verbatim strings allocate their advertised body.
			size, err := strconv.ParseInt(string(line[1:len(line)-2]), 10, 64)
			if err != nil || size < -1 || size > c.maxValue {
				return c.reject()
			}
			if size >= 0 {
				c.respBytes += size + 2
				if c.respBytes > c.maxValue+4096 {
					return c.reject()
				}
				c.bodyRemaining = size + 2
			}
		case '*', '%', '~', '>', '|': // Bound aggregate allocations used by HELLO/RESP3 handshakes too.
			count, err := strconv.ParseInt(string(line[1:len(line)-2]), 10, 64)
			if err != nil || count < -1 || count > c.maxAggregate {
				return c.reject()
			}
			if count > 0 {
				if len(c.respStack) >= 16 {
					return c.reject()
				}
				if line[0] == '%' || line[0] == '|' {
					count *= 2
				}
				c.respStack = append(c.respStack, count)
			}
		}
		for len(c.respStack) > 0 && c.respStack[len(c.respStack)-1] == 0 {
			c.respStack = c.respStack[:len(c.respStack)-1]
		}
	}
	c.pending = line
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}
