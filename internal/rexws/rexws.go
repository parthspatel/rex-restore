package rexws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"
)

// Revision is the control API revision this client was written for. The hello
// asks for exactly this one: a server that speaks a newer one translates, and
// a server that cannot speak it closes the connection.
const Revision = 31

// HandshakeTimeout bounds connecting, the WebSocket upgrade and the welcome.
const HandshakeTimeout = 2 * time.Second

// maxMessage bounds one message from the server, whatever limit it announces.
const maxMessage = 16 << 20

// Limits on events that have arrived and are waiting to be read. A reader
// that falls this far behind has lost track of the server; the connection is
// closed so that it starts again from a fresh listing, rather than dropping
// events from the middle of the stream.
const (
	maxQueuedEvents = 8192
	maxQueuedBytes  = 8 << 20
)

// ErrBacklog ends a connection whose events were not read fast enough.
var ErrBacklog = errors.New("rexws: event backlog exceeded")

// Error is a failed request.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Status  int    `json:"status"`
}

func (e *Error) Error() string { return "rex: " + e.Code + ": " + e.Message }

// Welcome is the server's first message.
type Welcome struct {
	Type     string `json:"type"`
	Protocol string `json:"protocol"`
	Limits   struct {
		MaxMessageBytes int `json:"max_message_bytes"`
	} `json:"limits"`
	APIRevision       int `json:"api_revision"`        // the revision this connection uses
	APIServerRevision int `json:"api_server_revision"` // the newest the server speaks
}

// Options describe the client to the server.
type Options struct {
	Name    string // shown in the server's client list
	Version string
	Events  bool // keep events for Events(); otherwise they are discarded on arrival
}

type reply struct {
	payload json.RawMessage
	err     *Error
}

// Client is one control connection. Its methods may be called from several
// goroutines.
type Client struct {
	c       *conn
	Welcome Welcome
	keep    bool

	mu      sync.Mutex
	cond    *sync.Cond // signals a change of queue or err
	next    uint64
	waiting map[string]chan reply
	err     error // why the connection ended; nil while it is up
	queue   [][]byte
	queued  int // bytes in queue

	done   chan struct{} // closed when the connection has ended
	stop   chan struct{} // closed by Close
	once   sync.Once
	events chan []byte
}

// Dial connects to the server on the unix socket at path and exchanges hello
// and welcome.
func Dial(ctx context.Context, path string, o Options) (*Client, error) {
	deadline := time.Now().Add(HandshakeTimeout)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var d net.Dialer
	nc, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	c, err := start(nc, deadline, o)
	if err != nil {
		nc.Close()
		return nil, err
	}
	return c, nil
}

func start(nc net.Conn, deadline time.Time, o Options) (*Client, error) {
	if err := nc.SetDeadline(deadline); err != nil {
		return nil, err
	}
	ws, err := handshake(nc, deadline)
	if err != nil {
		return nil, err
	}
	hello, err := json.Marshal(map[string]any{
		"type": "hello", "api_revision": Revision, "api_min_revision": Revision,
		"client": map[string]string{"kind": "cli", "name": clip(o.Name), "version": clip(o.Version)},
	})
	if err != nil {
		return nil, err
	}
	if err := ws.write(opText, hello, time.Time{}); err != nil {
		return nil, err
	}
	// The welcome is always the server's first message.
	_, raw, err := ws.read(maxMessage)
	if err != nil {
		return nil, fmt.Errorf("no welcome: %w", err)
	}
	var w Welcome
	if err := json.Unmarshal(raw, &w); err != nil || w.Type != "welcome" || w.Protocol != subprotocol {
		return nil, errors.New("the server's first message is not a rex.control.v1 welcome")
	}
	if err := nc.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	ws.until = time.Time{}
	c := &Client{
		c: ws, Welcome: w, keep: o.Events,
		waiting: map[string]chan reply{},
		done:    make(chan struct{}), stop: make(chan struct{}),
		events: make(chan []byte),
	}
	c.cond = sync.NewCond(&c.mu)
	go c.readLoop()
	go c.pump()
	return c, nil
}

// clip keeps the hello well under its 512-byte limit.
func clip(s string) string {
	if len(s) > 64 {
		return s[:64]
	}
	return s
}

// fail ends the connection, once, with the reason err.
func (c *Client) fail(err error) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return
	}
	c.err = err
	waiting := c.waiting
	c.waiting = nil
	close(c.done)
	c.cond.Broadcast()
	c.mu.Unlock()
	for _, ch := range waiting {
		close(ch)
	}
	_ = c.c.close()
}

func (c *Client) readLoop() {
	for {
		op, raw, err := c.c.read(maxMessage)
		if err != nil {
			c.fail(err)
			return
		}
		if op != opText {
			continue
		}
		if !json.Valid(raw) {
			c.fail(errors.New("rexws: message is not JSON"))
			return
		}
		// The type is read by itself first: a message of a type this client
		// does not know is from a newer server and is skipped, whatever
		// shape its other fields have.
		var kind struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &kind) != nil || (kind.Type != "response" && kind.Type != "event") {
			continue
		}
		// Of each type only the fields it is known to have are read.
		var m struct {
			ID      string          `json:"id"`
			Payload json.RawMessage `json:"payload"`
			Error   *Error          `json:"error"`
		}
		if kind.Type == "event" {
			var ev struct {
				Payload json.RawMessage `json:"payload"`
			}
			err = json.Unmarshal(raw, &ev)
			m.Payload = ev.Payload
		} else {
			err = json.Unmarshal(raw, &m)
		}
		if err != nil {
			c.fail(fmt.Errorf("rexws: unexpected %s message: %w", kind.Type, err))
			return
		}
		switch kind.Type {
		case "response":
			c.mu.Lock()
			ch := c.waiting[m.ID]
			delete(c.waiting, m.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- reply{m.Payload, m.Error}
			}
		case "event":
			if !c.keep {
				continue
			}
			c.mu.Lock()
			over := len(c.queue) >= maxQueuedEvents || c.queued+len(m.Payload) > maxQueuedBytes
			if !over {
				c.queue = append(c.queue, m.Payload)
				c.queued += len(m.Payload)
				c.cond.Signal()
			}
			c.mu.Unlock()
			if over {
				c.fail(ErrBacklog)
				return
			}
		}
	}
}

// pump moves queued events to the events channel. The read loop must never
// wait for whoever reads events: that reader may itself be waiting for a
// response, which only the read loop can deliver.
func (c *Client) pump() {
	defer close(c.events)
	for {
		c.mu.Lock()
		for len(c.queue) == 0 && c.err == nil {
			c.cond.Wait()
		}
		if len(c.queue) == 0 {
			c.mu.Unlock()
			return
		}
		ev := c.queue[0]
		c.queue[0] = nil
		c.queue = c.queue[1:]
		c.queued -= len(ev)
		c.mu.Unlock()
		select {
		case c.events <- ev:
		case <-c.stop:
			return
		}
	}
}

// Events returns the payload of each event message, in order. The channel is
// closed when the connection has ended and what had arrived has been read.
// Nothing is sent unless Options.Events was set.
func (c *Client) Events() <-chan []byte { return c.events }

// Done is closed when the connection has ended.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err returns why the connection ended, or nil while it is up.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Call sends a request and decodes the result into out, which may be nil. A
// request the server refuses returns an *Error and leaves the connection up.
// A request that gets no response before ctx ends closes the connection: its
// response would otherwise arrive later, into a client that may by then have
// sent the same question again. A ctx that has ended before anything is sent
// returns its error and leaves the connection up.
func (c *Client) Call(ctx context.Context, method string, payload, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return err
	}
	c.next++
	id := strconv.FormatUint(c.next, 10)
	ch := make(chan reply, 1)
	c.waiting[id] = ch
	c.mu.Unlock()

	req := map[string]any{"type": "request", "id": id, "method": method}
	if payload != nil {
		req["payload"] = payload
	}
	raw, err := json.Marshal(req)
	if err == nil {
		if limit := c.Welcome.Limits.MaxMessageBytes; limit > 0 && len(raw) > limit {
			err = fmt.Errorf("rexws: request of %d bytes is over the server's limit of %d", len(raw), limit)
		}
	}
	if err != nil {
		// Nothing was sent; the connection is as it was.
		c.mu.Lock()
		delete(c.waiting, id)
		c.mu.Unlock()
		return err
	}
	by, _ := ctx.Deadline()
	// A ctx that is cancelled ends the write too. The connection is closed
	// for it in any case, below.
	unwatch := context.AfterFunc(ctx, func() { _ = c.c.nc.SetWriteDeadline(time.Now()) })
	err = c.c.write(opText, raw, by)
	unwatch()
	if err != nil {
		// The watch above may have cut the write short, this call's or one
		// that held the connection at that moment. Either way the caller
		// gave up: say so, not that the write timed out.
		if cause := ctx.Err(); cause != nil {
			err = cause
		}
		c.fail(fmt.Errorf("rex %s: not sent: %w", method, err))
		return c.Err()
	}
	select {
	case r, ok := <-ch:
		if !ok {
			return c.Err()
		}
		if r.err != nil {
			return r.err
		}
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(r.payload, out); err != nil {
			return fmt.Errorf("rex %s: unexpected reply: %w", method, err)
		}
		return nil
	case <-ctx.Done():
		c.fail(fmt.Errorf("rex %s: no response: %w", method, ctx.Err()))
		return ctx.Err()
	}
}

// Close ends the connection with a close frame. Events not yet read are
// dropped.
func (c *Client) Close() error {
	c.once.Do(func() { close(c.stop) })
	c.fail(net.ErrClosed)
	return nil
}
