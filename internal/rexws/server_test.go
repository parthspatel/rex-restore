package rexws

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

// frame is one frame as the test server saw it.
type frame struct {
	op     byte
	masked bool
	data   []byte
}

// server is the far end of a connection, played by the test.
type server struct {
	t   *testing.T
	nc  net.Conn
	br  *bufio.Reader
	wmu sync.Mutex

	request *http.Request
	hello   map[string]any
	helloN  int

	// handle answers a request; nil result and nil error mean no response.
	handle func(method string, payload json.RawMessage) (any, *Error)

	mu     sync.Mutex
	frames []frame // control frames received
	done   chan struct{}
}

// pipe starts a client against a test server and returns both, with the
// welcome the server is to send.
func pipe(t *testing.T, o Options, welcome string, handle func(string, json.RawMessage) (any, *Error)) (*Client, *server) {
	t.Helper()
	a, b := net.Pipe()
	s := &server{t: t, nc: b, br: bufio.NewReader(b), handle: handle, done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() { ready <- s.accept(welcome) }()
	c, err := start(a, time.Now().Add(HandshakeTimeout), o)
	if err != nil {
		a.Close()
		b.Close()
		t.Fatalf("start: %v (server: %v)", err, <-ready)
	}
	if err := <-ready; err != nil {
		t.Fatal(err)
	}
	go s.serve()
	t.Cleanup(func() { c.Close(); b.Close() })
	return c, s
}

const goodWelcome = `{"type":"welcome","protocol":"rex.control.v1","limits":{"max_message_bytes":1048576},"api_revision":31,"api_server_revision":31}`

func (s *server) upgrade(accept func(key string) string) error {
	req, err := http.ReadRequest(s.br)
	if err != nil {
		return err
	}
	s.request = req
	_, err = fmt.Fprintf(s.nc, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Accept: %s\r\nSec-WebSocket-Protocol: rex.control.v1\r\n\r\n", accept(req.Header.Get("Sec-WebSocket-Key")))
	return err
}

func acceptKey(key string) string {
	sum := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func (s *server) accept(welcome string) error {
	if err := s.upgrade(acceptKey); err != nil {
		return err
	}
	f, err := s.readFrame()
	if err != nil {
		return err
	}
	if !f.masked || f.op != opText {
		return fmt.Errorf("hello frame: op %d masked %v", f.op, f.masked)
	}
	s.helloN = len(f.data)
	if err := json.Unmarshal(f.data, &s.hello); err != nil {
		return err
	}
	return s.send(opText, []byte(welcome))
}

func (s *server) readFrame() (frame, error) {
	var head [2]byte
	if _, err := io.ReadFull(s.br, head[:]); err != nil {
		return frame{}, err
	}
	f := frame{op: head[0] & 0x0F, masked: head[1]&0x80 != 0}
	n := uint64(head[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(s.br, b[:]); err != nil {
			return f, err
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(s.br, b[:]); err != nil {
			return f, err
		}
		n = binary.BigEndian.Uint64(b[:])
	}
	var mask [4]byte
	if f.masked {
		if _, err := io.ReadFull(s.br, mask[:]); err != nil {
			return f, err
		}
	}
	f.data = make([]byte, n)
	if _, err := io.ReadFull(s.br, f.data); err != nil {
		return f, err
	}
	for i := range f.data {
		f.data[i] ^= mask[i&3]
	}
	return f, nil
}

// raw writes one server frame with the given first byte.
func (s *server) raw(first byte, data []byte) error {
	buf := []byte{first}
	switch n := len(data); {
	case n <= 125:
		buf = append(buf, byte(n))
	case n <= 0xFFFF:
		buf = append(buf, 126)
		buf = binary.BigEndian.AppendUint16(buf, uint16(n))
	default:
		buf = append(buf, 127)
		buf = binary.BigEndian.AppendUint64(buf, uint64(n))
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.nc.Write(append(buf, data...))
	return err
}

func (s *server) send(op byte, data []byte) error { return s.raw(0x80|op, data) }

func (s *server) event(payload string) {
	if err := s.send(opText, []byte(`{"type":"event","seq":1,"payload":`+payload+`}`)); err != nil {
		s.t.Logf("server: event not sent: %v", err)
	}
}

func (s *server) serve() {
	defer close(s.done)
	for {
		f, err := s.readFrame()
		if err != nil {
			return
		}
		if !f.masked {
			s.t.Errorf("client frame op %d is not masked", f.op)
		}
		if f.op != opText {
			s.mu.Lock()
			s.frames = append(s.frames, f)
			s.mu.Unlock()
			if f.op == opClose {
				return
			}
			continue
		}
		var req struct {
			Type, ID, Method string
			Payload          json.RawMessage
		}
		if err := json.Unmarshal(f.data, &req); err != nil || req.Type != "request" || req.ID == "" {
			s.t.Errorf("bad request: %s", f.data)
			continue
		}
		go func() {
			if s.handle == nil {
				return
			}
			res, rerr := s.handle(req.Method, req.Payload)
			if res == nil && rerr == nil {
				return
			}
			msg := map[string]any{"type": "response", "id": req.ID, "seq": 0}
			if rerr != nil {
				msg["error"] = rerr
			} else {
				msg["payload"] = res
			}
			raw, _ := json.Marshal(msg)
			_ = s.send(opText, raw)
		}()
	}
}

// control waits for a control frame with opcode op from the client.
func (s *server) control(op byte) frame {
	s.t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		s.mu.Lock()
		for _, f := range s.frames {
			if f.op == op {
				s.mu.Unlock()
				return f
			}
		}
		s.mu.Unlock()
	}
	s.t.Fatalf("no frame with opcode %#x from the client", op)
	return frame{}
}
