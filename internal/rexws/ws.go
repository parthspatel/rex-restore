// Package rexws talks to a Rex server over its control connection: a
// WebSocket on the server's unix socket, carrying JSON text messages
// (subprotocol rex.control.v1).
//
// The WebSocket part is in this file and is the small subset a client of a
// local server needs: no TLS, no compression, text messages only.
package rexws

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	subprotocol = "rex.control.v1"
	wsGUID      = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

	opContinuation = 0x0
	opText         = 0x1
	opBinary       = 0x2
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA

	// writeTimeout bounds one frame. A frame that is cut short leaves the
	// stream unusable, so a write that times out ends the connection.
	writeTimeout = 5 * time.Second
	// closeTimeout bounds the close frame, which is a courtesy.
	closeTimeout = time.Second
)

// CloseError is the close frame the server sent.
type CloseError struct {
	Code   int
	Reason string
}

func (e *CloseError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("server closed the connection (%d)", e.Code)
	}
	return fmt.Sprintf("server closed the connection (%d): %s", e.Code, e.Reason)
}

// conn is one WebSocket connection. Reads are made by one goroutine; writes
// are serialised by wmu.
type conn struct {
	nc  net.Conn
	br  *bufio.Reader
	wmu sync.Mutex
	// until, when set, is the deadline of every write: the one deadline the
	// opening exchange as a whole has. Afterwards each frame has its own.
	until time.Time
	// broken is set, under wmu, by a write that failed.
	broken bool
}

// handshake upgrades nc. The caller has set deadline on nc.
func handshake(nc net.Conn, deadline time.Time) (*conn, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(nonce[:])
	// No Sec-WebSocket-Extensions: compression is not offered, so the server
	// cannot use it.
	req := "GET /api/control HTTP/1.1\r\n" +
		"Host: localhost\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\n" +
		"Sec-WebSocket-Protocol: " + subprotocol + "\r\n\r\n"
	if _, err := io.WriteString(nc, req); err != nil {
		return nil, err
	}
	br := bufio.NewReaderSize(nc, 64*1024)
	resp, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil {
		return nil, fmt.Errorf("websocket handshake: %w", err)
	}
	// A 101 has no body; nothing of the stream is consumed by closing it.
	resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return nil, fmt.Errorf("websocket handshake: server answered %s", resp.Status)
	}
	sum := sha1.Sum([]byte(key + wsGUID))
	switch {
	case !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket"):
		return nil, errors.New("websocket handshake: no upgrade")
	case resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]):
		return nil, errors.New("websocket handshake: wrong accept key")
	case resp.Header.Get("Sec-WebSocket-Protocol") != subprotocol:
		return nil, fmt.Errorf("websocket handshake: server did not accept %s", subprotocol)
	case resp.Header.Get("Sec-WebSocket-Extensions") != "":
		return nil, errors.New("websocket handshake: server turned on an extension that was not offered")
	}
	return &conn{nc: nc, br: br, until: deadline}, nil
}

// errBroken is returned for a write after one that failed part way: the
// stream is then out of step, and nothing more may be sent on it.
var errBroken = errors.New("websocket: an earlier write failed")

// newFrame builds one unfragmented, masked frame.
func newFrame(op byte, payload []byte) ([]byte, error) {
	n := len(payload)
	buf := make([]byte, 0, n+14)
	buf = append(buf, 0x80|op)
	switch {
	case n <= 125:
		buf = append(buf, 0x80|byte(n))
	case n <= 0xFFFF:
		buf = append(buf, 0x80|126)
		buf = binary.BigEndian.AppendUint16(buf, uint16(n))
	default:
		buf = append(buf, 0x80|127)
		buf = binary.BigEndian.AppendUint64(buf, uint64(n))
	}
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return nil, err
	}
	buf = append(buf, mask[:]...)
	start := len(buf)
	buf = append(buf, payload...)
	for i := start; i < len(buf); i++ {
		buf[i] ^= mask[(i-start)&3]
	}
	return buf, nil
}

// write sends one frame, by the time given or within writeTimeout, whichever
// is sooner. A zero time means writeTimeout alone.
func (c *conn) write(op byte, payload []byte, by time.Time) error {
	buf, err := newFrame(op, payload)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.send(buf, by)
}

// send writes a frame; the caller holds wmu.
func (c *conn) send(buf []byte, by time.Time) error {
	if c.broken {
		return errBroken
	}
	deadline := c.until
	if deadline.IsZero() {
		deadline = time.Now().Add(writeTimeout)
		if !by.IsZero() && by.Before(deadline) {
			deadline = by
		}
	}
	if err := c.nc.SetWriteDeadline(deadline); err != nil {
		c.broken = true
		return err
	}
	if _, err := c.nc.Write(buf); err != nil {
		// Part of the frame may have gone out.
		c.broken = true
		return err
	}
	return nil
}

// read returns the next text or binary message, at most limit bytes long. It
// answers pings itself and returns a *CloseError when the server closes.
func (c *conn) read(limit int) (op byte, msg []byte, err error) {
	var cur byte // opcode of the message being assembled; 0 when none
	for {
		var head [2]byte
		if _, err := io.ReadFull(c.br, head[:]); err != nil {
			return 0, nil, err
		}
		fin := head[0]&0x80 != 0
		code := head[0] & 0x0F
		if head[0]&0x70 != 0 {
			return 0, nil, errors.New("websocket: reserved bits set")
		}
		if head[1]&0x80 != 0 {
			return 0, nil, errors.New("websocket: masked frame from the server")
		}
		size := uint64(head[1] & 0x7F)
		switch size {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(c.br, b[:]); err != nil {
				return 0, nil, err
			}
			size = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(c.br, b[:]); err != nil {
				return 0, nil, err
			}
			size = binary.BigEndian.Uint64(b[:])
		}

		if code >= 0x8 { // control frame
			if !fin || size > 125 {
				return 0, nil, errors.New("websocket: bad control frame")
			}
			body := make([]byte, size)
			if _, err := io.ReadFull(c.br, body); err != nil {
				return 0, nil, err
			}
			switch code {
			case opPing:
				if err := c.write(opPong, body, time.Time{}); err != nil {
					return 0, nil, err
				}
			case opClose:
				ce := &CloseError{Code: 1005}
				if len(body) >= 2 {
					ce.Code = int(binary.BigEndian.Uint16(body))
					ce.Reason = string(body[2:])
				}
				return 0, nil, ce
			}
			continue
		}

		switch {
		case code == opContinuation && cur == 0:
			return 0, nil, errors.New("websocket: continuation without a start")
		case code != opContinuation && cur != 0:
			return 0, nil, errors.New("websocket: new message inside another")
		case code != opContinuation && code != opText && code != opBinary:
			return 0, nil, fmt.Errorf("websocket: unknown opcode %#x", code)
		}
		if code != opContinuation {
			cur = code
		}
		if size > uint64(limit) || uint64(len(msg))+size > uint64(limit) {
			return 0, nil, fmt.Errorf("websocket: message larger than %d bytes", limit)
		}
		at := len(msg)
		msg = append(msg, make([]byte, size)...)
		if _, err := io.ReadFull(c.br, msg[at:]); err != nil {
			return 0, nil, err
		}
		if fin {
			return cur, msg, nil
		}
	}
}

// close sends a close frame and closes the socket. The server forgets a client
// at once on a close frame; without one it keeps the client for a minute in
// case it reconnects. The frame is left out when it cannot be sent cleanly
// and at once: when a write is under way (closing the socket is what ends
// it) or an earlier one failed.
func (c *conn) close() error {
	// A write that is going well is over in microseconds; one that is not
	// is not waited for.
	locked := c.wmu.TryLock()
	for wait := 0; !locked && wait < 20; wait++ {
		time.Sleep(time.Millisecond)
		locked = c.wmu.TryLock()
	}
	if locked {
		if buf, err := newFrame(opClose, []byte{0x03, 0xE8}); err == nil { // 1000, normal
			_ = c.send(buf, time.Now().Add(closeTimeout))
		}
		c.wmu.Unlock()
	}
	return c.nc.Close()
}
