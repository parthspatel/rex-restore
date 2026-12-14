package rexws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"syscall"
	"time"
)

const terminal = "com.superlogical.terminal"

// Rex answers, over one control connection, the questions rex-restore otherwise
// asks by running the rex command. It has the methods of rexcli.Client, with
// the same replies, so the callers do not know which one they have.
type Rex struct {
	c       *Client
	Timeout time.Duration // per request

	mu      sync.Mutex
	session map[string]string // block ID -> ID of the session that holds it
}

// Open connects to the server on the unix socket at path and makes every
// session usable on the connection. With events, the connection also receives
// every event of the server, block events included.
func Open(ctx context.Context, path string, o Options) (*Rex, error) {
	c, err := Dial(ctx, path, o)
	if err != nil {
		return nil, err
	}
	// The hello asked for exactly this revision, so anything else means the
	// server did not understand the question.
	if c.Welcome.APIRevision != Revision {
		c.Close()
		return nil, fmt.Errorf("server chose API revision %d, not %d", c.Welcome.APIRevision, Revision)
	}
	r := &Rex{c: c, Timeout: 5 * time.Second, session: map[string]string{}}
	// Block calls are refused on a connection that is attached to nothing.
	// attach_all attaches to no session in particular: the connection does
	// not count as a viewer of any, and takes no part in sizing a window.
	scope := "session"
	if o.Events {
		scope = "all"
	}
	if err := r.call(ctx, "session.attach_all", map[string]string{"event_scope": scope}, nil); err != nil {
		c.Close()
		return nil, err
	}
	return r, nil
}

// NoServer reports whether err, from Open, means that nothing is listening on
// the socket: the file is not there, or no process has it open.
func NoServer(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

// Close ends the connection.
func (r *Rex) Close() error { return r.c.Close() }

// ServerRevision is the newest API revision the server speaks.
func (r *Rex) ServerRevision() int { return r.c.Welcome.APIServerRevision }

func (r *Rex) call(ctx context.Context, method string, payload, out any) error {
	ctx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()
	return r.c.Call(ctx, method, payload, out)
}

// JSON answers the rex commands rex-restore uses, from the method each of them
// calls. The replies have the fields the commands print.
func (r *Rex) JSON(ctx context.Context, out any, args ...string) error {
	switch {
	case len(args) == 2 && args[0] == "whoami" && args[1] == "--json":
		return r.call(ctx, "server.status", nil, out)
	case len(args) == 2 && args[0] == "ls" && args[1] == "--json":
		return r.call(ctx, "session.list", nil, out)
	case len(args) == 4 && args[0] == "session" && args[1] == "inspect" && args[3] == "--json":
		return r.inspect(ctx, args[2], out)
	}
	return fmt.Errorf("rexws: no method for rex %s", strings.Join(args, " "))
}

type blockInfo struct {
	BlockID     string `json:"block_id"`
	CreatorName string `json:"creator_name"`
}

// inspect answers "session inspect" in the shape of a session view, as far as
// rex-restore reads one: the blocks. It lists them with session.list_blocks, which
// unlike the view includes detached blocks: those placed in no window, whose
// programs run on all the same.
func (r *Rex) inspect(ctx context.Context, session string, out any) error {
	var lb struct {
		Blocks []blockInfo `json:"blocks"`
	}
	if err := r.call(ctx, "session.list_blocks", map[string]string{"session_id": session}, &lb); err != nil {
		return err
	}
	r.mu.Lock()
	for _, b := range lb.Blocks {
		r.session[b.BlockID] = session
	}
	r.mu.Unlock()
	if out == nil {
		return nil
	}
	type layer struct {
		Blocks []blockInfo `json:"blocks"`
	}
	type window struct {
		Layers []layer `json:"layers"`
	}
	raw, err := json.Marshal(map[string]any{
		"session_id": session,
		"windows":    []window{{Layers: []layer{{Blocks: lb.Blocks}}}},
	})
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// BlockCall calls a method of a terminal block.
func (r *Rex) BlockCall(ctx context.Context, block, method string, args, out any) error {
	if !strings.HasPrefix(block, "block:") {
		block = "block:" + block
	}
	r.mu.Lock()
	session := r.session[block]
	r.mu.Unlock()
	fresh := false
	if session == "" {
		var err error
		if session, err = r.resolve(ctx, block); err != nil {
			return err
		}
		fresh = true
	}
	err := r.blockCall(ctx, session, block, method, args, out)
	var re *Error
	if fresh || !errors.As(err, &re) || (re.Code != "not_found" && re.Code != "session_not_found" && re.Code != "conflict") {
		return err
	}
	// The block may have moved to another session since it was last seen.
	// (not_found is also the answer for a stored result that is gone; then
	// the block is where it was, and the first error stands.)
	now, rerr := r.resolve(ctx, block)
	if rerr != nil || now == session {
		return err
	}
	return r.blockCall(ctx, now, block, method, args, out)
}

func (r *Rex) blockCall(ctx context.Context, session, block, method string, args, out any) error {
	return r.call(ctx, terminal+"."+method, map[string]any{
		"session_id": session, "block_id": block, "args": args,
	}, out)
}

// resolve asks the server which session holds block, and remembers it.
func (r *Rex) resolve(ctx context.Context, block string) (string, error) {
	r.mu.Lock()
	delete(r.session, block)
	r.mu.Unlock()
	var res struct {
		Results []struct {
			Status string `json:"status"`
			Reason string `json:"reason"`
			Target struct {
				SessionID string `json:"session_id"`
			} `json:"target"`
		} `json:"results"`
	}
	err := r.call(ctx, "target.resolve", map[string]any{
		"kinds": []string{"session"}, "queries": []string{block},
	}, &res)
	if err != nil {
		return "", err
	}
	if len(res.Results) != 1 || res.Results[0].Status != "resolved" || res.Results[0].Target.SessionID == "" {
		reason := "no session holds it"
		if len(res.Results) == 1 && res.Results[0].Reason != "" {
			reason = res.Results[0].Reason
		}
		return "", fmt.Errorf("rex: block %s: %s", block, reason)
	}
	session := res.Results[0].Target.SessionID
	r.mu.Lock()
	r.session[block] = session
	r.mu.Unlock()
	return session, nil
}

// Events returns the server's events, each in the form "rex events --all
// --json" prints one. The channel closes when the connection ends or ctx is
// cancelled. It is meant to be called once.
func (r *Rex) Events(ctx context.Context) (<-chan []byte, error) {
	out := make(chan []byte, 256)
	go func() {
		defer close(out)
		for {
			select {
			case ev, ok := <-r.c.Events():
				if !ok {
					return
				}
				r.learn(ev)
				select {
				case out <- ev:
				case <-ctx.Done():
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

// learn keeps the block -> session map current from the events that say where
// a block is.
func (r *Rex) learn(ev []byte) {
	// Most events are neither; look before decoding.
	if !strings.Contains(string(ev), `"block_c`) {
		return
	}
	var m struct {
		Type    string `json:"type"`
		Payload struct {
			SessionID string `json:"session_id"`
			Event     struct {
				Type    string `json:"type"`
				Payload struct {
					BlockID string `json:"block_id"`
				} `json:"payload"`
			} `json:"event"`
		} `json:"payload"`
	}
	if json.Unmarshal(ev, &m) != nil || m.Type != "session_event" {
		return
	}
	block, session := m.Payload.Event.Payload.BlockID, m.Payload.SessionID
	if block == "" || session == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch m.Payload.Event.Type {
	case "block_created":
		r.session[block] = session
	case "block_closed":
		// A block that moves is closed in one session and created in the
		// other, in either order.
		if r.session[block] == session {
			delete(r.session, block)
		}
	}
}
