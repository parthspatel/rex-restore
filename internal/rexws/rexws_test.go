package rexws

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func echo(method string, payload json.RawMessage) (any, *Error) {
	return map[string]any{"method": method, "payload": payload}, nil
}

func TestHello(t *testing.T) {
	_, s := pipe(t, Options{Name: "rex-restore", Version: strings.Repeat("9", 300)}, goodWelcome, nil)
	h := s.request.Header
	if s.request.URL.Path != "/api/control" || h.Get("Sec-WebSocket-Protocol") != "rex.control.v1" || h.Get("Sec-WebSocket-Version") != "13" {
		t.Errorf("request: %s %v", s.request.URL.Path, h)
	}
	if h.Get("Sec-WebSocket-Extensions") != "" {
		t.Error("an extension was offered; compression must stay off")
	}
	if s.hello["type"] != "hello" || s.hello["api_revision"] != float64(31) || s.hello["api_min_revision"] != float64(31) {
		t.Errorf("hello = %v", s.hello)
	}
	if s.helloN >= 512 {
		t.Errorf("hello is %d bytes; the server allows under 512", s.helloN)
	}
	if c := s.hello["client"].(map[string]any); c["kind"] != "cli" || c["name"] != "rex-restore" {
		t.Errorf("client = %v", c)
	}
}

func TestCall(t *testing.T) {
	c, _ := pipe(t, Options{}, goodWelcome, func(m string, p json.RawMessage) (any, *Error) {
		if m == "fails" {
			return nil, &Error{Code: "not_found", Message: "block not found", Status: 404}
		}
		return echo(m, p)
	})
	if c.Welcome.APIRevision != 31 || c.Welcome.APIServerRevision != 31 || c.Welcome.Limits.MaxMessageBytes != 1<<20 {
		t.Errorf("welcome = %+v", c.Welcome)
	}
	var out struct {
		Method  string
		Payload map[string]string
	}
	if err := c.Call(context.Background(), "session.view", map[string]string{"session_id": "s"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.Method != "session.view" || out.Payload["session_id"] != "s" {
		t.Errorf("out = %+v", out)
	}
	// A refused request is an *Error and leaves the connection up.
	var re *Error
	if err := c.Call(context.Background(), "fails", nil, nil); !errors.As(err, &re) || re.Code != "not_found" || re.Status != 404 {
		t.Errorf("err = %v", err)
	}
	if err := c.Call(context.Background(), "again", nil, nil); err != nil {
		t.Errorf("the connection did not survive a refused request: %v", err)
	}
	// A request over the server's limit is not sent.
	if err := c.Call(context.Background(), "big", strings.Repeat("x", 1<<20), nil); err == nil {
		t.Error("an oversized request was sent")
	}
	if c.Err() != nil {
		t.Errorf("connection ended: %v", c.Err())
	}
}

// Responses come back in any order and reach the call they answer.
func TestConcurrentCalls(t *testing.T) {
	c, _ := pipe(t, Options{}, goodWelcome, func(m string, _ json.RawMessage) (any, *Error) {
		if m == "slow" {
			time.Sleep(50 * time.Millisecond)
		}
		return m, nil
	})
	var wg sync.WaitGroup
	for _, m := range []string{"slow", "a", "b", "c", "slow", "d"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var got string
			if err := c.Call(context.Background(), m, nil, &got); err != nil || got != m {
				t.Errorf("%s: got %q, %v", m, got, err)
			}
		}()
	}
	wg.Wait()
}

// Events arrive in order, and a reader that stops reading them does not stop
// responses from being delivered.
func TestEventsDoNotBlockResponses(t *testing.T) {
	c, s := pipe(t, Options{Events: true}, goodWelcome, echo)
	const n = 2000
	for i := range n {
		s.event(fmt.Sprintf(`{"type":"session_event","n":%d}`, i))
	}
	// Nobody is reading events yet.
	if err := c.Call(context.Background(), "after", nil, nil); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		select {
		case ev := <-c.Events():
			var e struct{ N int }
			if json.Unmarshal(ev, &e) != nil || e.N != i {
				t.Fatalf("event %d: %s", i, ev)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("event %d did not arrive", i)
		}
	}
}

func TestEventsDiscardedUnlessAsked(t *testing.T) {
	c, s := pipe(t, Options{}, goodWelcome, echo)
	for range maxQueuedEvents + 10 {
		s.event(`{}`)
	}
	if err := c.Call(context.Background(), "after", nil, nil); err != nil {
		t.Fatalf("events ended a connection that does not keep them: %v", err)
	}
}

// A reader too far behind: the connection ends, so the caller lists again.
// What had arrived is still delivered, in order, before the channel closes.
func TestEventBacklog(t *testing.T) {
	c, s := pipe(t, Options{Events: true}, goodWelcome, echo)
	go func() {
		for i := range maxQueuedEvents + 2 {
			if s.send(opText, fmt.Appendf(nil, `{"type":"event","payload":{"n":%d}}`, i)) != nil {
				return
			}
		}
	}()
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the connection outlived its backlog")
	}
	if !errors.Is(c.Err(), ErrBacklog) {
		t.Errorf("Err = %v", c.Err())
	}
	got := 0
	for ev := range c.Events() {
		var e struct{ N int }
		if json.Unmarshal(ev, &e) != nil || e.N != got {
			t.Fatalf("event %d: %s", got, ev)
		}
		got++
	}
	if got < maxQueuedEvents {
		t.Errorf("%d events delivered, want at least %d", got, maxQueuedEvents)
	}
	if err := c.Call(context.Background(), "x", nil, nil); err == nil {
		t.Error("a call on an ended connection succeeded")
	}
}

func TestPingIsAnswered(t *testing.T) {
	_, s := pipe(t, Options{}, goodWelcome, echo)
	if err := s.send(opPing, []byte("abc")); err != nil {
		t.Fatal(err)
	}
	if f := s.control(opPong); string(f.data) != "abc" {
		t.Errorf("pong carries %q", f.data)
	}
}

func TestFragmentsAndLongFrames(t *testing.T) {
	c, s := pipe(t, Options{Events: true}, goodWelcome, func(string, json.RawMessage) (any, *Error) {
		return strings.Repeat("x", 100_000), nil // needs a 64-bit length
	})
	var long string
	if err := c.Call(context.Background(), "long", nil, &long); err != nil || len(long) != 100_000 {
		t.Fatalf("%d bytes, %v", len(long), err)
	}
	// One message in three frames, with a ping in the middle.
	msg := `{"type":"event","payload":{"text":"` + strings.Repeat("y", 300) + `"}}`
	_ = s.raw(opText, []byte(msg[:10]))
	_ = s.raw(opContinuation, []byte(msg[10:200]))
	_ = s.send(opPing, nil)
	_ = s.raw(0x80|opContinuation, []byte(msg[200:]))
	select {
	case ev := <-c.Events():
		if string(ev) != msg[len(`{"type":"event","payload":`):len(msg)-1] {
			t.Errorf("event = %.60s", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the fragmented message did not arrive")
	}
	s.control(opPong)
}

// A request without a response in time ends the connection, with a close
// frame, and every other waiting call with it.
func TestTimeoutClosesTheConnection(t *testing.T) {
	c, s := pipe(t, Options{}, goodWelcome, func(m string, _ json.RawMessage) (any, *Error) {
		return nil, nil // never answers
	})
	other := make(chan error, 1)
	go func() { other <- c.Call(context.Background(), "other", nil, nil) }()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := c.Call(ctx, "slow", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
	select {
	case <-c.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the connection is still up")
	}
	select {
	case err := <-other:
		if err == nil {
			t.Error("a call without a response returned no error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the other call is still waiting")
	}
	if f := s.control(opClose); len(f.data) != 2 || f.data[0] != 0x03 || f.data[1] != 0xE8 {
		t.Errorf("close frame = %v", f.data)
	}
	if err := c.Call(context.Background(), "later", nil, nil); err == nil {
		t.Error("a call on a closed connection succeeded")
	}
}

func TestCloseSendsACloseFrame(t *testing.T) {
	c, s := pipe(t, Options{Events: true}, goodWelcome, echo)
	c.Close()
	c.Close() // twice is fine
	s.control(opClose)
	if _, open := <-c.Events(); open {
		t.Error("the events channel is still open")
	}
}

func TestServerCloses(t *testing.T) {
	c, s := pipe(t, Options{Events: true}, goodWelcome, func(string, json.RawMessage) (any, *Error) { return nil, nil })
	waiting := make(chan error, 1)
	go func() { waiting <- c.Call(context.Background(), "x", nil, nil) }()
	time.Sleep(20 * time.Millisecond)
	_ = s.send(opClose, append([]byte{0x03, 0xF0}, "event backlog exceeded"...)) // 1008
	var ce *CloseError
	if err := <-waiting; !errors.As(err, &ce) || ce.Code != 1008 || ce.Reason != "event backlog exceeded" {
		t.Errorf("err = %v", err)
	}
	if _, open := <-c.Events(); open {
		t.Error("the events channel is still open")
	}
}

func TestBadFramesEndTheConnection(t *testing.T) {
	for name, send := range map[string]func(s *server){
		"masked frame":       func(s *server) { _, _ = s.nc.Write([]byte{0x81, 0x80, 1, 2, 3, 4}) },
		"reserved bit":       func(s *server) { _ = s.raw(0xC0|opText, []byte("{}")) },
		"stray continuation": func(s *server) { _ = s.raw(0x80|opContinuation, []byte("{}")) },
		"not JSON":           func(s *server) { _ = s.send(opText, []byte("hello")) },
		"oversized message":  func(s *server) { _, _ = s.nc.Write([]byte{0x81, 127, 0, 0, 0, 1, 0, 0, 0, 0}) },
		"fragmented control": func(s *server) { _ = s.raw(opPing, nil) },
		"connection dropped": func(s *server) { s.nc.Close() },
		"unknown opcode":     func(s *server) { _ = s.raw(0x83, nil) },
		"message in message": func(s *server) { _ = s.raw(opText, []byte("{")); _ = s.raw(0x80|opText, []byte("}")) },
		"long control frame": func(s *server) { _ = s.raw(0x80|opPing, make([]byte, 126)) },
	} {
		t.Run(name, func(t *testing.T) {
			c, s := pipe(t, Options{}, goodWelcome, echo)
			send(s)
			select {
			case <-c.Done():
			case <-time.After(3 * time.Second):
				t.Fatal("the connection is still up")
			}
		})
	}
}

// Messages of a type this client does not know, and binary ones, are skipped.
func TestUnknownMessagesAreSkipped(t *testing.T) {
	c, s := pipe(t, Options{}, goodWelcome, echo)
	_ = s.send(opText, []byte(`{"type":"something_new","payload":1}`))
	// Fields that mean something else in a type this client does not know.
	_ = s.send(opText, []byte(`{"type":"something_new","id":7,"error":"text"}`))
	_ = s.send(opText, []byte(`{"type":7}`))
	// An event is read for its payload alone.
	_ = s.send(opText, []byte(`{"type":"event","id":7,"error":"text","payload":{}}`))
	_ = s.send(opText, []byte(`[1,2]`))
	_ = s.send(opBinary, []byte{1, 2, 3})
	_ = s.send(opText, []byte(`{"type":"response","id":"999","payload":1}`)) // answers nothing
	if err := c.Call(context.Background(), "after", nil, nil); err != nil {
		t.Fatal(err)
	}
}

func startErr(t *testing.T, play func(s *server) error) error {
	t.Helper()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	s := &server{t: t, nc: b, br: bufio.NewReader(b)}
	go func() { _ = play(s) }()
	_, err := start(a, time.Now().Add(300*time.Millisecond), Options{})
	return err
}

func TestCallAfterTheContextEnded(t *testing.T) {
	var calls atomic.Int32
	c, _ := pipe(t, Options{}, goodWelcome, func(m string, p json.RawMessage) (any, *Error) {
		calls.Add(1)
		return echo(m, p)
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Call(ctx, "late", nil, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	// Nothing was sent, so nothing is out of step: the connection stays.
	if err := c.Call(context.Background(), "after", nil, nil); err != nil {
		t.Fatalf("the connection did not survive: %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("the server saw %d requests, want 1", n)
	}
}

// A server that has stopped reading must not hold a caller, or the end of
// the connection, for longer than the caller was willing to wait.
func TestStuckWriteIsBoundedByTheCall(t *testing.T) {
	a, b := net.Pipe()
	s := &server{t: t, nc: b, br: bufio.NewReader(b), done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() { ready <- s.accept(goodWelcome) }()
	c, err := start(a, time.Now().Add(HandshakeTimeout), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-ready; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(); b.Close() })
	// Nobody reads b from here on: on a pipe every write now waits.
	began := time.Now()
	errs := make(chan error, 3)
	for i := 0; i < 3; i++ {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			errs <- c.Call(ctx, "stuck", nil, nil)
		}()
	}
	for i := 0; i < 3; i++ {
		select {
		case err := <-errs:
			if err == nil {
				t.Error("a call that could not be sent returned no error")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("a call is still waiting on a server that does not read")
		}
	}
	select {
	case <-c.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the connection is still up")
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("giving up took %v", took)
	}
	// The frame that timed out may have gone out in part; nothing may
	// follow it, not even a close frame.
	b.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	rest, _ := io.ReadAll(b)
	if n := bytes.Count(rest, []byte{0x88, 0x82}); n != 0 {
		t.Errorf("a close frame followed a broken write: % x", rest)
	}
}

func TestHandshakeFailures(t *testing.T) {
	for name, play := range map[string]func(s *server) error{
		"wrong accept key": func(s *server) error { return s.upgrade(func(string) string { return "bm9wZQ==" }) },
		"not an upgrade": func(s *server) error {
			_, err := s.nc.Write([]byte("HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n"))
			return err
		},
		"silent server": func(s *server) error { time.Sleep(time.Second); return nil },
		"no welcome":    func(s *server) error { return s.upgrade(acceptKey) },
		"wrong protocol in welcome": func(s *server) error {
			return s.accept(`{"type":"welcome","protocol":"rex.control.v2","limits":{"max_message_bytes":1048576}}`)
		},
		"first message is not a welcome": func(s *server) error {
			return s.accept(`{"type":"event","payload":{}}`)
		},
		"no common revision": func(s *server) error {
			if err := s.upgrade(acceptKey); err != nil {
				return err
			}
			if _, err := s.readFrame(); err != nil {
				return err
			}
			return s.send(opClose, append([]byte{0x03, 0xF0}, "no common API revision: update the server"...))
		},
	} {
		t.Run(name, func(t *testing.T) {
			began := time.Now()
			err := startErr(t, play)
			if err == nil {
				t.Fatal("the connection was accepted")
			}
			if time.Since(began) > 2*time.Second {
				t.Errorf("took %v", time.Since(began))
			}
			if name == "no common revision" {
				var ce *CloseError
				if !errors.As(err, &ce) || ce.Code != 1008 {
					t.Errorf("err = %v", err)
				}
			}
		})
	}
}

// sockDir is a short directory: a unix socket's path has room for about a
// hundred bytes, and the test's own temporary directory is longer.
func sockDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "rk-ws-")
	if err != nil {
		return t.TempDir() // no /tmp to write to, as in some build sandboxes
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestNoServer(t *testing.T) {
	dir := sockDir(t)
	_, err := Open(context.Background(), filepath.Join(dir, "none.sock"), Options{})
	if !NoServer(err) {
		t.Errorf("missing socket: %v", err)
	}
	// A socket file nobody listens on, as a killed server leaves it.
	path := filepath.Join(dir, "stale.sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	l.Close()
	if _, err := Open(context.Background(), path, Options{}); !NoServer(err) {
		t.Errorf("stale socket: %v", err)
	}
	if NoServer(errors.New("something else")) || NoServer(&CloseError{Code: 1008}) {
		t.Error("NoServer is true for an error from a live server")
	}
}

// listen serves one test server per connection on a unix socket.
func listen(t *testing.T, welcome string, handle func(*server, string, json.RawMessage) (any, *Error)) (path string, conns chan *server) {
	t.Helper()
	path = filepath.Join(sockDir(t), "s.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	conns = make(chan *server, 8)
	go func() {
		for {
			nc, err := l.Accept()
			if err != nil {
				return
			}
			s := &server{t: t, nc: nc, br: bufio.NewReader(nc), done: make(chan struct{})}
			s.handle = func(m string, p json.RawMessage) (any, *Error) { return handle(s, m, p) }
			if err := s.accept(welcome); err != nil {
				nc.Close()
				continue
			}
			conns <- s
			go s.serve()
		}
	}()
	return path, conns
}

type call struct {
	Method  string
	Session string `json:"session_id"`
	Block   string `json:"block_id"`
	Args    json.RawMessage
	Scope   string   `json:"event_scope"`
	Queries []string `json:"queries"`
}

// rexServer plays a server with blocks in sessions, and records the calls.
type rexServer struct {
	mu    sync.Mutex
	where map[string]string // block -> session
	calls []call
}

func (rs *rexServer) handle(_ *server, method string, payload json.RawMessage) (any, *Error) {
	c := call{Method: method}
	_ = json.Unmarshal(payload, &c)
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.calls = append(rs.calls, c)
	switch method {
	case "session.attach_all":
		return map[string]any{"sessions": []any{}}, nil
	case "server.status":
		return map[string]any{"instance_id": "run-1", "started_at": "2026-12-14T02:51:47.558279Z", "api_revision": 31}, nil
	case "session.list":
		return map[string]any{"sessions": []map[string]string{{"session_id": "session:a"}}}, nil
	case "session.list_blocks":
		var blocks []map[string]string
		for b, s := range rs.where {
			if s == c.Session {
				blocks = append(blocks, map[string]string{"block_id": b, "creator_name": terminal, "placement": "detached"})
			}
		}
		return map[string]any{"blocks": blocks}, nil
	case "target.resolve":
		s, ok := rs.where[c.Queries[0]]
		if !ok {
			return map[string]any{"results": []map[string]any{{"query": c.Queries[0], "status": "not_found", "reason": "no open block has that ID"}}}, nil
		}
		return map[string]any{"results": []map[string]any{{"query": c.Queries[0], "status": "resolved", "target": map[string]string{"kind": "session", "session_id": s}}}}, nil
	}
	if strings.HasPrefix(method, terminal+".") {
		switch s, ok := rs.where[c.Block]; {
		case !ok:
			return nil, &Error{Code: "not_found", Message: "block not found", Status: 404}
		case s != c.Session:
			return nil, &Error{Code: "session_not_found", Message: "session not found", Status: 404}
		case method == terminal+".blob_read":
			return nil, &Error{Code: "not_found", Message: "not found: result 7", Status: 404}
		}
		return map[string]any{"screen": "primary", "in": c.Session}, nil
	}
	return nil, &Error{Code: "bad_request", Message: "unknown method " + method, Status: 400}
}

func (rs *rexServer) methods() []string {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	var m []string
	for _, c := range rs.calls {
		m = append(m, strings.TrimPrefix(c.Method, terminal+"."))
	}
	return m
}

func (rs *rexServer) move(block, session string) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if session == "" {
		delete(rs.where, block)
	} else {
		rs.where[block] = session
	}
}

func openRex(t *testing.T, events bool, rs *rexServer) (*Rex, *server) {
	t.Helper()
	path, conns := listen(t, goodWelcome, rs.handle)
	r, err := Open(context.Background(), path, Options{Name: "rex-restore", Events: events})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r, <-conns
}

func TestRexCommands(t *testing.T) {
	rs := &rexServer{where: map[string]string{"block:1": "session:a", "block:2": "session:a", "block:3": "session:b"}}
	r, _ := openRex(t, true, rs)
	if rs.calls[0].Method != "session.attach_all" || rs.calls[0].Scope != "all" {
		t.Errorf("first call = %+v", rs.calls[0])
	}
	if r.ServerRevision() != 31 {
		t.Errorf("ServerRevision = %d", r.ServerRevision())
	}
	ctx := context.Background()
	var who struct {
		InstanceID string    `json:"instance_id"`
		StartedAt  time.Time `json:"started_at"`
	}
	if err := r.JSON(ctx, &who, "whoami", "--json"); err != nil || who.InstanceID != "run-1" || who.StartedAt.IsZero() {
		t.Errorf("whoami: %+v %v", who, err)
	}
	var ls struct {
		Sessions []struct {
			SessionID string `json:"session_id"`
		} `json:"sessions"`
	}
	if err := r.JSON(ctx, &ls, "ls", "--json"); err != nil || len(ls.Sessions) != 1 {
		t.Errorf("ls: %+v %v", ls, err)
	}
	// The listing has the shape of a session view and includes blocks that
	// are in no window.
	var view struct {
		Windows []struct {
			Layers []struct {
				Blocks []struct {
					BlockID     string `json:"block_id"`
					CreatorName string `json:"creator_name"`
				} `json:"blocks"`
			} `json:"layers"`
		} `json:"windows"`
	}
	if err := r.JSON(ctx, &view, "session", "inspect", "session:a", "--json"); err != nil {
		t.Fatal(err)
	}
	if len(view.Windows) != 1 || len(view.Windows[0].Layers) != 1 || len(view.Windows[0].Layers[0].Blocks) != 2 ||
		view.Windows[0].Layers[0].Blocks[0].CreatorName != terminal {
		t.Errorf("view = %+v", view)
	}
	if err := r.JSON(ctx, nil, "server", "stop"); err == nil {
		t.Error("a command without a method was accepted")
	}

	// The listing told where blocks 1 and 2 are: no question is asked.
	before := len(rs.methods())
	var m struct{ In string }
	if err := r.BlockCall(ctx, "block:1", "modes", struct{}{}, &m); err != nil || m.In != "session:a" {
		t.Errorf("modes: %+v %v", m, err)
	}
	if got := rs.methods()[before:]; len(got) != 1 || got[0] != "modes" {
		t.Errorf("calls = %v", got)
	}
}

func TestRexScopeWithoutEvents(t *testing.T) {
	rs := &rexServer{}
	openRex(t, false, rs)
	if rs.calls[0].Scope != "session" {
		t.Errorf("scope = %q", rs.calls[0].Scope)
	}
}

func TestBlockCallFindsTheSession(t *testing.T) {
	rs := &rexServer{where: map[string]string{"block:1": "session:a"}}
	r, s := openRex(t, true, rs)
	ctx := context.Background()
	events, _ := r.Events(ctx)
	var m struct{ In string }

	// Unknown block: one target.resolve, then the call. The ID may come
	// without its prefix, as $REX_BLOCK does not promise one.
	if err := r.BlockCall(ctx, "1", "modes", struct{}{}, &m); err != nil || m.In != "session:a" {
		t.Fatalf("%+v %v", m, err)
	}
	if got := strings.Join(rs.methods()[1:], " "); got != "target.resolve modes" {
		t.Errorf("calls = %s", got)
	}

	// An event says where a new block is: no question.
	rs.move("block:2", "session:b")
	created := `{"type":"session_event","payload":{"session_id":"session:b","event":{"type":"block_created","payload":{"block_id":"block:2"}}}}`
	s.event(created)
	if got := <-events; string(got) != created {
		t.Errorf("event forwarded as %s", got)
	}
	n := len(rs.methods())
	if err := r.BlockCall(ctx, "block:2", "modes", struct{}{}, &m); err != nil || m.In != "session:b" {
		t.Fatalf("%+v %v", m, err)
	}
	if got := rs.methods()[n:]; len(got) != 1 {
		t.Errorf("calls = %v", got)
	}

	// The block moved and no event has said so yet: the refused call is
	// made again where the server says the block is now.
	rs.move("block:1", "session:c")
	n = len(rs.methods())
	if err := r.BlockCall(ctx, "block:1", "modes", struct{}{}, &m); err != nil || m.In != "session:c" {
		t.Fatalf("%+v %v", m, err)
	}
	if got := strings.Join(rs.methods()[n:], " "); got != "modes target.resolve modes" {
		t.Errorf("calls = %s", got)
	}

	// Closed in the old session after it was created in the new one: the
	// newer place is kept.
	s.event(`{"type":"session_event","payload":{"session_id":"session:a","event":{"type":"block_closed","payload":{"block_id":"block:1"}}}}`)
	<-events
	n = len(rs.methods())
	if err := r.BlockCall(ctx, "block:1", "modes", struct{}{}, &m); err != nil || len(rs.methods()[n:]) != 1 {
		t.Errorf("a close in the old session forgot the new one: %v %v", err, rs.methods()[n:])
	}

	// A stored result that is gone is not_found too. The block has not
	// moved, so the call is not repeated and the error stands.
	n = len(rs.methods())
	var re *Error
	if err := r.BlockCall(ctx, "block:1", "blob_read", map[string]int{"id": 7}, nil); !errors.As(err, &re) || re.Code != "not_found" {
		t.Errorf("err = %v", err)
	}
	if got := strings.Join(rs.methods()[n:], " "); got != "blob_read target.resolve" {
		t.Errorf("calls = %s", got)
	}

	// A block that is gone.
	rs.move("block:1", "")
	if err := r.BlockCall(ctx, "block:1", "modes", struct{}{}, &m); err == nil {
		t.Error("a call to a closed block succeeded")
	}
	if err := r.BlockCall(ctx, "block:9", "modes", struct{}{}, &m); err == nil || !strings.Contains(err.Error(), "no open block") {
		t.Errorf("err = %v", err)
	}
}

func TestRexEventsEndWithTheConnection(t *testing.T) {
	rs := &rexServer{}
	r, s := openRex(t, true, rs)
	events, _ := r.Events(context.Background())
	s.event(`{"type":"session_event","payload":{}}`)
	s.nc.Close()
	n := 0
	for range events {
		n++
	}
	if n != 1 {
		t.Errorf("%d events before the end, want 1", n)
	}
	// And with the context.
	r2, _ := openRex(t, true, rs)
	ctx, cancel := context.WithCancel(context.Background())
	events, _ = r2.Events(ctx)
	cancel()
	select {
	case _, open := <-events:
		if open {
			t.Error("an event after cancel")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the channel outlived its context")
	}
}

func TestOpenRefusesAnotherRevision(t *testing.T) {
	path, _ := listen(t, `{"type":"welcome","protocol":"rex.control.v1","limits":{"max_message_bytes":65536},"api_revision":30,"api_server_revision":30}`,
		func(*server, string, json.RawMessage) (any, *Error) { return nil, nil })
	if _, err := Open(context.Background(), path, Options{}); err == nil || NoServer(err) {
		t.Errorf("err = %v", err)
	}
}
