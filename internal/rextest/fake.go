// Package rextest is a stand-in for the Rex server in unit tests.
package rextest

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// Call is one block call the code under test made.
type Call struct {
	Block, Method string
	Args          json.RawMessage
}

// Fake answers block calls and CLI commands from tables. The zero value is
// ready to use.
type Fake struct {
	ran     map[string]int // rex commands run, by their arguments
	mu      sync.Mutex
	block   map[string]func(args json.RawMessage) (any, error) // "method" or "<block> method"
	command map[string]any                                     // joined CLI args -> reply
	calls   []Call
	events  chan []byte
}

// On sets the reply to a block method. key is "method" for every block, or
// "<block> method" for one.
func (f *Fake) On(key string, reply any) {
	f.OnFunc(key, func(json.RawMessage) (any, error) { return reply, nil })
}

// OnFunc is On with a function, which may look at the arguments or fail.
func (f *Fake) OnFunc(key string, fn func(args json.RawMessage) (any, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.block == nil {
		f.block = map[string]func(json.RawMessage) (any, error){}
	}
	f.block[key] = fn
}

// OnCommand sets the reply to a CLI command such as "ls --json".
func (f *Fake) OnCommand(args string, reply any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.command == nil {
		f.command = map[string]any{}
	}
	f.command[args] = reply
}

// Screen makes every block show text on the primary screen.
func (f *Fake) Screen(text string) {
	f.On("modes", map[string]string{"screen": "primary"})
	f.On("format", map[string]any{"content": text})
}

// Calls returns the block calls made so far.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

// Count returns how many times method was called on any block.
// Ran returns how often a rex command was run, answered or not.
func (f *Fake) Ran(command string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ran[command]
}

func (f *Fake) Count(method string) int {
	n := 0
	for _, c := range f.Calls() {
		if c.Method == method {
			n++
		}
	}
	return n
}

func (f *Fake) BlockCall(_ context.Context, block, method string, args, out any) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.calls = append(f.calls, Call{block, method, raw})
	fn := f.block[block+" "+method]
	if fn == nil {
		fn = f.block[method]
	}
	f.mu.Unlock()
	if fn == nil {
		return fmt.Errorf("rextest: no reply for %s on %s", method, block)
	}
	reply, err := fn(raw)
	if err != nil {
		return err
	}
	return decode(reply, out)
}

func (f *Fake) JSON(_ context.Context, out any, args ...string) error {
	f.mu.Lock()
	if f.ran == nil {
		f.ran = map[string]int{}
	}
	f.ran[strings.Join(args, " ")]++
	reply, ok := f.command[strings.Join(args, " ")]
	f.mu.Unlock()
	if !ok {
		return fmt.Errorf("rextest: no reply for rex %s", strings.Join(args, " "))
	}
	return decode(reply, out)
}

// Events returns a channel the test feeds with Send.
func (f *Fake) Events(context.Context) (<-chan []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.events == nil {
		f.events = make(chan []byte, 64)
	}
	return f.events, nil
}

// End closes the event channel, as the end of a connection does.
func (f *Fake) End() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.events == nil {
		f.events = make(chan []byte, 64)
	}
	close(f.events)
}

func decode(reply, out any) error {
	if out == nil {
		return nil
	}
	raw, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// The event lines below have the shape "rex events --all --json" prints at
// API revision 31.

func sessionEvent(session, typ string, payload any) []byte {
	line, _ := json.Marshal(map[string]any{
		"type": "session_event",
		"payload": map[string]any{
			"session_id": session,
			"event":      map[string]any{"type": typ, "payload": payload},
		},
	})
	return line
}

// ProcessChanged is the event for a new foreground program. An empty name
// means no foreground process.
func ProcessChanged(session, block, creator, name, argv0 string, pid int) []byte {
	inner := map[string]any{}
	if name != "" || argv0 != "" {
		inner["foreground"] = map[string]any{"pid": pid, "name": name, "argv0": argv0}
	}
	return sessionEvent(session, "block_event", map[string]any{
		"block_id": block, "creator_name": creator, "name": "process_changed", "payload": inner,
	})
}

// BlockCreated is the event for a new block.
func BlockCreated(session, block string) []byte {
	return sessionEvent(session, "block_created", map[string]any{"block_id": block})
}

// BlockClosed is the event for a closed block.
func BlockClosed(session, block string) []byte {
	return sessionEvent(session, "block_closed", map[string]any{"block_id": block})
}
