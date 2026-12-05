package gateway

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// Realtime frame relay: both directions of a realtime session are
// read as WebSocket messages (RFC 6455) and forwarded whole, so the gateway
// can read the events it accounts for, drop a client message, and inject its
// own messages between two others without splitting a fragmented one.
// permessage-deflate is never negotiated (the client's offer is not
// forwarded), so a frame with an RSV bit set is outside what is followed.

const (
	wsOpContinuation = 0x0
	wsOpText         = 0x1
	wsOpBinary       = 0x2
	wsOpClose        = 0x8
	wsOpPing         = 0x9
	wsOpPong         = 0xa
)

// realtimeMaxMessage bounds one assembled message in either direction. The
// largest legitimate event is a client audio append (the provider documents
// up to 15 MiB of audio per event); server events are far smaller.
const realtimeMaxMessage = 16 << 20

var (
	// errWSProtocol: a frame the reader cannot follow (compression bits, a
	// wrong mask, an unknown opcode, a fragmented control frame...).
	errWSProtocol = errors.New("websocket frame outside the supported profile")
	// errWSTooLarge: a message above realtimeMaxMessage.
	errWSTooLarge = errors.New("websocket message above the size limit")
)

// wsMessage is one complete data message or one control frame, with the
// exact bytes that carried it, so forwarding it changes nothing on the wire.
type wsMessage struct {
	opcode  byte
	payload []byte // unmasked
	raw     []byte // the frames as they arrived, masking kept
}

func (m wsMessage) control() bool { return m.opcode >= wsOpClose }

// wsReader assembles messages from one peer. Control frames are returned as
// soon as they arrive, even between the fragments of a data message (RFC
// 6455 5.4); the fragments are held until the message is complete.
type wsReader struct {
	r      *bufio.Reader
	masked bool // frames from this peer must be masked (client) or must not (server)
	limit  int64
	// The data message being assembled.
	opcode  byte
	payload []byte
	raw     []byte
	// partial holds the bytes of the frame being read, so a reader that
	// stops following the stream can hand them on untouched.
	partial []byte
}

func newWSReader(r *bufio.Reader, masked bool) *wsReader {
	return &wsReader{r: r, masked: masked, limit: realtimeMaxMessage}
}

// unforwarded returns every byte read from the peer that was not returned
// in a message: the held fragments and the frame being read. A relay that
// gives up parsing writes them before copying the rest of the stream.
func (w *wsReader) unforwarded() []byte {
	out := append([]byte{}, w.raw...)
	return append(out, w.partial...)
}

func (w *wsReader) read(n int) ([]byte, error) {
	start := len(w.partial)
	w.partial = append(w.partial, make([]byte, n)...)
	got, err := io.ReadFull(w.r, w.partial[start:])
	w.partial = w.partial[:start+got]
	return w.partial[start : start+got], err
}

func (w *wsReader) next() (wsMessage, error) {
	for {
		w.partial = nil
		h, err := w.read(2)
		if err != nil {
			return wsMessage{}, err
		}
		fin, opcode := h[0]&0x80 != 0, h[0]&0x0f
		masked, size := h[1]&0x80 != 0, int64(h[1]&0x7f)
		if h[0]&0x70 != 0 {
			return wsMessage{}, fmt.Errorf("%w: reserved bits set (compression)", errWSProtocol)
		}
		if masked != w.masked {
			return wsMessage{}, fmt.Errorf("%w: unexpected masking", errWSProtocol)
		}
		switch opcode {
		case wsOpContinuation, wsOpText, wsOpBinary, wsOpClose, wsOpPing, wsOpPong:
		default:
			return wsMessage{}, fmt.Errorf("%w: unknown opcode %d", errWSProtocol, opcode)
		}
		switch size {
		case 126:
			ext, err := w.read(2)
			if err != nil {
				return wsMessage{}, err
			}
			size = int64(binary.BigEndian.Uint16(ext))
		case 127:
			ext, err := w.read(8)
			if err != nil {
				return wsMessage{}, err
			}
			n := binary.BigEndian.Uint64(ext)
			// RFC 6455 5.2: the most significant bit must be 0.
			if n > 1<<63-1 {
				return wsMessage{}, fmt.Errorf("%w: invalid 64-bit length", errWSProtocol)
			}
			size = int64(n)
		}
		control := opcode >= wsOpClose
		if control && (!fin || size > 125) {
			return wsMessage{}, fmt.Errorf("%w: fragmented or oversized control frame", errWSProtocol)
		}
		if !control {
			if opcode == wsOpContinuation && w.opcode == 0 {
				return wsMessage{}, fmt.Errorf("%w: continuation without a message", errWSProtocol)
			}
			if opcode != wsOpContinuation && w.opcode != 0 {
				return wsMessage{}, fmt.Errorf("%w: new message inside a fragmented one", errWSProtocol)
			}
			if int64(len(w.payload))+size > w.limit {
				return wsMessage{}, errWSTooLarge
			}
		}
		var key []byte
		if masked {
			if key, err = w.read(4); err != nil {
				return wsMessage{}, err
			}
			key = append([]byte{}, key...)
		}
		body, err := w.read(int(size))
		if err != nil {
			return wsMessage{}, err
		}
		payload := append([]byte{}, body...)
		if masked {
			for i := range payload {
				payload[i] ^= key[i%4]
			}
		}
		frame := w.partial
		w.partial = nil
		if control {
			return wsMessage{opcode: opcode, payload: payload, raw: frame}, nil
		}
		if opcode != wsOpContinuation {
			w.opcode = opcode
		}
		w.payload = append(w.payload, payload...)
		w.raw = append(w.raw, frame...)
		if fin {
			m := wsMessage{opcode: w.opcode, payload: w.payload, raw: w.raw}
			w.opcode, w.payload, w.raw = 0, nil, nil
			return m, nil
		}
	}
}

// wsEncode builds one unfragmented frame; a client-to-server frame is
// masked with a fresh random key, as RFC 6455 5.3 requires.
func wsEncode(opcode byte, payload []byte, mask bool) []byte {
	out := make([]byte, 0, len(payload)+14)
	out = append(out, 0x80|opcode)
	bit := byte(0)
	if mask {
		bit = 0x80
	}
	switch n := len(payload); {
	case n < 126:
		out = append(out, bit|byte(n))
	case n <= 0xffff:
		out = append(out, bit|126, byte(n>>8), byte(n)) // #nosec G115 -- this case bounds n to 126..0xffff, the RFC 6455 16-bit length
	default:
		out = append(out, bit|127)
		out = binary.BigEndian.AppendUint64(out, uint64(n))
	}
	if !mask {
		return append(out, payload...)
	}
	var key [4]byte
	_, _ = rand.Read(key[:])
	out = append(out, key[:]...)
	start := len(out)
	out = append(out, payload...)
	for i := range payload {
		out[start+i] ^= key[i%4]
	}
	return out
}

// wsClosePayload is the body of a close frame: a status code and a short
// reason (control frames carry at most 125 bytes).
func wsClosePayload(code uint16, reason string) []byte {
	if len(reason) > 123 {
		reason = reason[:123]
	}
	return append(binary.BigEndian.AppendUint16(nil, code), reason...)
}

// wsWriter serializes writes to one peer: each call writes whole messages,
// so an injected message never lands inside a forwarded one.
type wsWriter struct {
	mu   sync.Mutex
	w    io.Writer
	mask bool
	// deadline, when set, bounds each write: a peer that stops reading
	// must not block the other direction of the session forever.
	deadline func(time.Time) error
	err      error
	// raw: the direction is relayed byte for byte (copyFrom); a message of
	// the gateway could land inside a frame, so none is injected any more.
	raw bool
	// closed: a close frame went out; RFC 6455 allows only one.
	closed bool
}

const realtimeWriteTimeout = 30 * time.Second

func (w *wsWriter) write(chunks ...[]byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	if w.deadline != nil {
		_ = w.deadline(time.Now().Add(realtimeWriteTimeout))
	}
	for _, c := range chunks {
		if _, err := w.w.Write(c); err != nil {
			w.err = err
			return err
		}
	}
	return nil
}

// inject writes one frame built by the gateway (an error event, a cancel,
// a close), between two forwarded messages.
func (w *wsWriter) inject(opcode byte, payload []byte) error {
	w.mu.Lock()
	skip := w.raw || (opcode == wsOpClose && w.closed)
	w.mu.Unlock()
	if skip {
		return nil
	}
	if opcode == wsOpClose {
		return w.close(wsEncode(opcode, payload, w.mask))
	}
	return w.write(wsEncode(opcode, payload, w.mask))
}

// close writes a close frame, forwarded or built, unless one already went.
func (w *wsWriter) close(frame []byte) error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	w.mu.Unlock()
	return w.write(frame)
}

// text injects one text message built by the gateway.
func (w *wsWriter) text(payload []byte) error { return w.inject(wsOpText, payload) }

// copyFrom relays the rest of a stream untouched, for a direction the
// gateway stopped parsing. It reports whether the writing side failed
// (rather than the reading side ending).
func (w *wsWriter) copyFrom(r io.Reader) (writeFailed bool) {
	w.mu.Lock()
	w.raw = true
	w.mu.Unlock()
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if w.write(buf[:n]) != nil {
				return true
			}
		}
		if err != nil {
			return false
		}
	}
}
