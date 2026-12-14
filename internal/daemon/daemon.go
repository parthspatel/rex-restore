// Package daemon keeps saved scrollback fresh for panes the shell hook cannot
// cover: a pane whose command is still running, a pane inside a nested shell,
// and a pane whose shell has no hook. It follows the Rex event stream and
// never changes anything in Rex.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"rex-restore/internal/replay"
	"rex-restore/internal/rexcli"
	"rex-restore/internal/save"
	"rex-restore/internal/state"
	"rex-restore/internal/transport"
)

// Config holds the daemon's timings.
type Config struct {
	BusyInterval  time.Duration // how often a pane with a running command is saved
	BackoffFactor int           // a pane is not saved more often than this many times its last capture's duration
	IdleSweep     time.Duration // how often a pane that does not save itself is saved
	Concurrency   int           // captures running at once
	ClaimTimeout  time.Duration // how long to wait for a restored pane's shell to replay
	Retry         time.Duration // how often to look for the server when it is gone
	Retention     time.Duration // how long the state of a vanished block is kept
	CloseGrace    time.Duration // how long after a pane closes its state is deleted
}

// Defaults are the timings from the plan.
var Defaults = Config{
	BusyInterval: time.Second, BackoffFactor: 4, IdleSweep: 15 * time.Second,
	Concurrency: 2, ClaimTimeout: 2 * time.Minute, Retry: 500 * time.Millisecond,
	Retention: 7 * 24 * time.Hour, CloseGrace: 10 * time.Second,
}

// TestedAPI is the newest Rex API revision rex-restore has been tested with.
const TestedAPI = 31

// shells are foreground programs that mean "at a prompt".
var shells = map[string]bool{"zsh": true, "bash": true, "fish": true, "sh": true, "dash": true, "ksh": true, "nu": true, "login": true}

// agents redraw their own transcript when Rex resumes them, so their screen is
// not saved. The names are those Rex ships resume rules for.
var agents = map[string]bool{"claude": true, "codex": true, "gemini": true, "opencode": true, "pi": true, "copilot": true, "crush": true, "vibe": true}

const terminalCreator = "com.superlogical.terminal"

type block struct {
	busy     bool      // a program other than a shell is in the foreground
	program  string    // the foreground program's name
	pid      int       // the foreground program's pid
	due      time.Time // next capture while busy; kept across short gaps
	lastBusy time.Time // when the pane was last seen busy
	swept    time.Time // last capture attempt
	inflight bool
}

// Rex is what the daemon needs from the server.
type Rex = transport.Rex

type daemon struct {
	cfg  Config
	cli  Rex // the server run being followed; set by use
	root string
	log  *slog.Logger
	now  func() time.Time
	// reach asks, on a connection of its own, which server run answers now;
	// none means that nothing listens at all. Without it the end of the
	// event stream is taken for the end of the server.
	reach func(ctx context.Context) (instance string, none bool)

	mu        sync.Mutex
	blocks    map[string]*block
	closed    map[string]time.Time // panes that closed, and when
	recheck   map[string]bool      // closed panes that have shown signs of life since
	askAfter  time.Time            // no question about closed panes before this
	srv       replay.Server
	seen      time.Time // when this daemon first saw the current server run
	collected bool
	running   int
}

type whoami struct {
	InstanceID  string    `json:"instance_id"`
	StartedAt   time.Time `json:"started_at"`
	APIRevision int       `json:"api_revision"`
}

// Run follows the server until ctx is cancelled. When the server stops, it
// waits for the next one; it never starts a server itself.
func Run(ctx context.Context, cfg Config, log *slog.Logger) error {
	root, err := state.Dir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	unlock, err := singleton(root)
	if err != nil {
		return err
	}
	defer unlock()
	cli, err := rexcli.New()
	if err != nil {
		return err
	}
	d := newDaemon(cfg, cli, root, log, time.Now)
	log.Info("daemon started", "state", root, "rex", cli.Bin, "server", cli.Server)

	// gone reports whether the server is known not to be there: nothing
	// listens on its socket. A question that merely got no answer does not
	// say so. A socket file that is missing says so only where one is known
	// to belong: at a path the environment names, or one this daemon has
	// talked over.
	socketSeen := false
	// canTell: there is a socket whose absence means something.
	canTell := func() bool {
		path, named := cli.SocketPath()
		return path != "" && (named || socketSeen)
	}
	gone := func() bool {
		path, named := cli.SocketPath()
		if path == "" {
			return false
		}
		nc, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			nc.Close()
			return false
		}
		return errors.Is(err, syscall.ECONNREFUSED) || (errors.Is(err, fs.ErrNotExist) && (named || socketSeen))
	}
	d.reach = func(ctx context.Context) (string, bool) {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		rex, _, done, _, err := transport.Open(ctx, cli, false)
		if err != nil {
			return "", gone()
		}
		defer done()
		var who whoami
		if rex.JSON(ctx, &who, "whoami", "--json") != nil {
			return "", gone()
		}
		return who.InstanceID, false
	}

	waiting := false
	pause := cfg.Retry
	said := "" // the last transport, or reason for not using the socket, that was logged
	// A run whose event stream ended while the server still seemed to be
	// there, and when. Its end is noted once the server is seen to be gone.
	var lost whoami
	var lostAt time.Time
	note := func() {
		if lost.InstanceID != "" {
			_ = replay.NoteServerEnd(root, lost.InstanceID, lost.StartedAt, lostAt)
			lost = whoami{}
		}
	}
	socketWait := 5 * time.Second // until the next try of a socket that could not be used
	soon := 0                     // short pauses taken in a row while a run's fate was open
	for ctx.Err() == nil {
		// One connection per server run, for its events and its captures.
		// Without a socket to use, every question starts a rex process.
		rex, kind, done, why, err := transport.Open(ctx, cli, true)
		var who whoami
		if err == nil {
			if err = rex.JSON(ctx, &who, "whoami", "--json"); err != nil || who.InstanceID == "" {
				done()
			}
		}
		if err != nil || who.InstanceID == "" {
			// No answer is not an end: a server that hangs, or a daemon
			// that is being stopped, gives none either.
			// Where no socket can be asked, the command's failing to
			// reach the server is all there is to go by, as before.
			if ctx.Err() == nil && (gone() || !canTell()) {
				note()
			}
			if !waiting {
				log.Info("no server; waiting")
				waiting = true
			}
			sleep(ctx, cfg.Retry)
			continue
		}
		waiting = false
		if note := kind + ": " + fmt.Sprint(why); note != said {
			said = note
			if why != nil {
				log.Warn("the server's socket cannot be used; running rex for every question", "err", why)
			} else {
				log.Info("talking to the server", "by", kind)
			}
		}
		if who.InstanceID != lost.InstanceID {
			note()
		}
		lost = whoami{}
		began := d.now()
		d.use(rex)
		fctx, stop := context.WithCancel(ctx)
		if kind == transport.Socket {
			socketSeen = true
			socketWait = 5 * time.Second
		} else if why != nil {
			socketSeen = true // there, though it could not be used
		}
		if why != nil {
			// The socket is there and could not be used. Whatever was in
			// the way may pass, so it is tried again now and then; once
			// it works, this run is followed over it. Each run that ends
			// up on the command again waits longer before the next try.
			go retrySocket(fctx, cli, socketWait, stop, log)
			socketWait = min(2*socketWait, 10*time.Minute)
		}
		at := d.follow(fctx, who)
		if at.IsZero() && fctx.Err() != nil && ctx.Err() == nil {
			// Ended here, to move to the socket. Whether the server is
			// still there shows when it is asked again.
			at = d.now()
		}
		if !at.IsZero() {
			lost, lostAt = who, at
		}
		stop()
		done()
		// A stream that ends at once while the server still answers would
		// otherwise make this loop spin, starting processes each time round.
		if d.now().Sub(began) < 5*time.Second {
			if lost.InstanceID != "" && soon < 2 {
				// What became of the run is not known yet, and the panes
				// of a next run consult the note of its end: ask soon.
				// Twice only: a stream that keeps ending at once on a
				// server that answers gets the full pause.
				soon++
				sleep(ctx, min(pause, 2*time.Second))
			} else {
				sleep(ctx, pause)
			}
			pause = min(2*pause, 30*time.Second)
		} else {
			pause, soon = cfg.Retry, 0
		}
	}
	return nil
}

// retrySocket ends a run that is followed through the rex command, by calling
// stop, as soon as the server's socket can be used after all.
func retrySocket(ctx context.Context, cli *rexcli.Client, wait time.Duration, stop func(), log *slog.Logger) {
	for ; ; wait = min(2*wait, 10*time.Minute) {
		sleep(ctx, wait)
		if ctx.Err() != nil {
			return
		}
		// Opened the way the daemon opens it, events and all.
		_, kind, done, _, err := transport.Open(ctx, cli, true)
		if err != nil {
			continue
		}
		done()
		if kind == transport.Socket {
			log.Info("the server's socket can be used now")
			stop()
			return
		}
	}
}

func newDaemon(cfg Config, rex Rex, root string, log *slog.Logger, now func() time.Time) *daemon {
	return &daemon{
		cfg: cfg, cli: rex, root: root, log: log, now: now,
		blocks: map[string]*block{}, closed: map[string]time.Time{}, recheck: map[string]bool{},
	}
}

func singleton(root string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(root, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another rex-restore daemon is already running")
	}
	return func() { f.Close() }, nil
}

// use sets how the server is reached from here on. Captures already under
// way keep the connection they were started with.
func (d *daemon) use(rex Rex) {
	d.mu.Lock()
	d.cli = rex
	d.mu.Unlock()
}

// begin resets the daemon's view for a new server run. For the run it was
// already following, on a new connection, only the panes are looked up again:
// what it knows of closed panes and of the run's age still holds.
func (d *daemon) begin(who whoami) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.blocks = map[string]*block{}
	if d.srv.Instance == who.InstanceID && who.InstanceID != "" {
		return
	}
	d.closed = map[string]time.Time{}
	d.recheck = map[string]bool{}
	d.srv = replay.Server{Instance: who.InstanceID, Started: who.StartedAt, APIOK: who.APIRevision <= TestedAPI}
	d.seen = d.now()
	d.collected = false
}

// follow serves one server run, until its event stream ends. It returns when
// that was if the server may still be there: the stream of a connection also
// ends when a request on it timed out, or when its events were not read fast
// enough. The zero time means the end needs no further thought: the server
// is gone and that is noted, or ctx was cancelled.
func (d *daemon) follow(ctx context.Context, who whoami) (lost time.Time) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	d.begin(who)
	d.log.Info("following server", "instance", who.InstanceID, "started", who.StartedAt, "api", who.APIRevision)
	if who.APIRevision > TestedAPI {
		d.log.Warn("Rex API is newer than rex-restore was tested with; replay is off", "api", who.APIRevision, "tested", TestedAPI)
	}

	// Subscribe before listing, so a block created in between is not missed.
	events, err := d.cli.Events(ctx)
	if err != nil {
		d.log.Error("cannot follow events", "err", err)
		return time.Time{}
	}
	if present, ok := d.list(ctx); ok {
		for id := range present {
			d.probe(ctx, "block:"+id)
		}
	}

	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case line, ok := <-events:
			if !ok {
				if ctx.Err() != nil {
					return time.Time{} // the daemon is stopping, not the server
				}
				at := d.now()
				d.log.Info("event stream ended", "instance", who.InstanceID)
				if d.reach != nil {
					switch id, none := d.reach(ctx); {
					case none:
					case id == who.InstanceID:
						// The same run answers: it lived until now at least.
						return d.now()
					case id == "":
						return at // nothing is known yet
					}
				}
				// The moment the server went away, as closely as anyone
				// sees it. The guard on auto-run uses it: a pane's own
				// note of its end can be late by as long as its program
				// took to exit.
				_ = replay.NoteServerEnd(d.root, who.InstanceID, who.StartedAt, at)
				return time.Time{}
			}
			d.handle(line)
		case <-tick.C:
			for _, j := range d.schedule() {
				go d.capture(ctx, j)
			}
			d.housekeep(ctx)
		case <-ctx.Done():
			return time.Time{}
		}
	}
}

type sessionList struct {
	Sessions []struct {
		SessionID string `json:"session_id"`
	} `json:"sessions"`
}

type sessionView struct {
	Windows []struct {
		Layers []struct {
			Blocks []struct {
				BlockID     string `json:"block_id"`
				CreatorName string `json:"creator_name"`
			} `json:"blocks"`
		} `json:"layers"`
	} `json:"windows"`
}

type process struct {
	Foreground *struct {
		PID   int    `json:"pid"`
		Name  string `json:"name"`
		Argv0 string `json:"argv0"`
	} `json:"foreground"`
}

// list returns the IDs (without the "block:" prefix) of the terminal blocks
// that exist now, and whether every session could be read.
func (d *daemon) list(ctx context.Context) (map[string]bool, bool) {
	var sl sessionList
	if err := d.cli.JSON(ctx, &sl, "ls", "--json"); err != nil {
		d.log.Warn("cannot list sessions", "err", err)
		return nil, false
	}
	present := map[string]bool{}
	for _, s := range sl.Sessions {
		var v sessionView
		if err := d.cli.JSON(ctx, &v, "session", "inspect", s.SessionID, "--json"); err != nil {
			d.log.Warn("cannot inspect session", "session", s.SessionID, "err", err)
			return nil, false
		}
		for _, w := range v.Windows {
			for _, l := range w.Layers {
				for _, b := range l.Blocks {
					if b.CreatorName == terminalCreator {
						present[strings.TrimPrefix(b.BlockID, "block:")] = true
					}
				}
			}
		}
	}
	return present, true
}

// housekeep deletes the state of panes that closed a while ago and, once per
// server run, of blocks that no longer exist.
func (d *daemon) housekeep(ctx context.Context) {
	now := d.now()
	var gone, look []string
	d.mu.Lock()
	for id, at := range d.closed {
		switch {
		case now.Sub(at) >= d.cfg.CloseGrace:
			gone = append(gone, id)
		case d.recheck[id]:
			look = append(look, id)
		}
	}
	if !now.Before(d.askAfter) {
		d.recheck = map[string]bool{}
	}
	collect := !d.collected && now.Sub(d.seen) >= d.cfg.ClaimTimeout
	if collect {
		d.collected = true
	}
	d.mu.Unlock()

	// Still following the same server run after the grace period, so the
	// server is not on its way down. Ask it before deleting anything: a pane
	// that moved to another session was closed in the old one and is still
	// there. Without an answer, nothing is deleted and nothing forgotten:
	// the block stays on the list and is asked about again.
	if len(gone)+len(look) > 0 && !now.Before(d.askAfter) {
		present, ok := d.list(ctx)
		if !ok {
			// Not on every tick: each question starts several rex
			// processes and holds up the event loop.
			d.askAfter = now.Add(d.cfg.CloseGrace)
		}
		if ok {
			for _, id := range append(gone, look...) {
				if present[strings.TrimPrefix(id, "block:")] {
					d.mu.Lock()
					delete(d.closed, id)
					d.mu.Unlock()
					d.probe(ctx, id) // still open: track it again
				}
			}
			for _, id := range gone {
				d.mu.Lock()
				_, still := d.closed[id]
				delete(d.closed, id)
				d.mu.Unlock()
				if !still {
					continue
				}
				if dir, err := state.BlockDir(d.root, id); err == nil && os.RemoveAll(dir) == nil {
					d.log.Debug("removed state of closed block", "block", short(id))
				}
			}
		}
	}
	if collect {
		// Listed now, not when the server first answered: by now it has
		// restored every session it is going to.
		if present, ok := d.list(ctx); ok {
			d.collect(present)
		}
	}
}

// collect deletes the state of blocks that are in no session and have not
// been written for Retention. The age test matters: a server started without
// its sessions (--restore=false, or a damaged snapshot) lists no blocks, and
// the state must still be there for the next normal start.
func (d *daemon) collect(present map[string]bool) {
	entries, err := os.ReadDir(filepath.Join(d.root, "blocks"))
	if err != nil {
		return
	}
	for _, e := range entries {
		if present[e.Name()] {
			continue
		}
		dir := filepath.Join(d.root, "blocks", e.Name())
		if newest(dir).After(d.now().Add(-d.cfg.Retention)) {
			continue
		}
		if err := os.RemoveAll(dir); err == nil {
			d.log.Info("removed state of a block that no longer exists", "block", short(e.Name()))
		}
	}
}

// newest returns the latest modification time of anything below dir.
func newest(dir string) time.Time {
	var t time.Time
	_ = filepath.WalkDir(dir, func(_ string, e os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := e.Info(); err == nil && info.ModTime().After(t) {
			t = info.ModTime()
		}
		return nil
	})
	return t
}

// probe asks a block what it is running and records it.
func (d *daemon) probe(ctx context.Context, id string) {
	var p process
	if err := d.cli.BlockCall(ctx, id, "process", struct{}{}, &p); err != nil {
		d.log.Debug("cannot read process", "block", short(id), "err", err)
	}
	d.setForeground(id, p, false)
}

// programName picks the name the user would recognise. argv0 comes first:
// multi-call binaries such as coreutils report one name for every tool.
func programName(p process) string {
	if p.Foreground == nil {
		return ""
	}
	name := p.Foreground.Argv0
	if name == "" {
		name = p.Foreground.Name
	}
	return strings.TrimPrefix(filepath.Base(name), "-")
}

// setForeground records what a block is running. An event (fromEvent) for a
// block that has just closed is ignored: closing a pane ends its program,
// and that last change must not bring the block back. housekeep decides
// whether the block is really gone.
func (d *daemon) setForeground(id string, p process, fromEvent bool) {
	name := programName(p)
	busy := name != "" && !shells[name]
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, closed := d.closed[id]; closed && fromEvent {
		// A program starting in a block that closed means the block is
		// still open somewhere (it moved). Ask the server at the next
		// housekeeping instead of waiting out the grace period.
		if p.Foreground != nil && p.Foreground.PID != 0 {
			d.recheck[id] = true
		}
		return
	}
	b := d.blocks[id]
	if b == nil {
		b = &block{}
		d.blocks[id] = b
	}
	delete(d.closed, id)
	wasBusy := b.busy
	b.busy, b.program, b.pid = busy, name, 0
	if p.Foreground != nil {
		b.pid = p.Foreground.PID
	}
	switch {
	case busy:
		b.lastBusy = now
		// Keep a deadline that is still ahead. A loop that starts a new
		// program several times a second would otherwise push it out forever.
		if !wasBusy && !b.due.After(now) {
			b.due = now.Add(d.cfg.BusyInterval)
		}
	case wasBusy:
		b.lastBusy = now
		b.swept = time.Time{} // look at the pane once now that the command ended
	}
}

type envelope struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

func (d *daemon) handle(line []byte) {
	var top envelope
	if json.Unmarshal(line, &top) != nil || top.Type != "session_event" {
		return
	}
	var se struct {
		Event envelope `json:"event"`
	}
	if json.Unmarshal(top.Payload, &se) != nil {
		return
	}
	switch se.Event.Type {
	case "block_created":
		var p struct {
			BlockID     string `json:"block_id"`
			CreatorName string `json:"creator_name"`
		}
		if json.Unmarshal(se.Event.Payload, &p) == nil && p.BlockID != "" &&
			(p.CreatorName == "" || p.CreatorName == terminalCreator) {
			// A new block, or one arriving from another session.
			d.setForeground(p.BlockID, process{}, false)
		}
	case "block_closed":
		var p struct {
			BlockID string `json:"block_id"`
		}
		if json.Unmarshal(se.Event.Payload, &p) == nil && p.BlockID != "" {
			d.blockClosed(p.BlockID)
		}
	case "block_event":
		var be struct {
			BlockID     string          `json:"block_id"`
			CreatorName string          `json:"creator_name"`
			Name        string          `json:"name"`
			Payload     json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(se.Event.Payload, &be) != nil || be.CreatorName != terminalCreator {
			return
		}
		if be.Name == "process_changed" {
			var p process
			if json.Unmarshal(be.Payload, &p) == nil {
				d.setForeground(be.BlockID, p, true)
			}
		}
	}
}

// blockClosed forgets a block. Its state is not deleted here: if the server
// is on its way down, that state is exactly what the next start needs.
// housekeep deletes it after CloseGrace, if the same server run is still
// being followed then. A block that moves to another session is closed in the
// old one; housekeep asks the server before deleting, and finds it there.
//
// The event carries only the block ID at API revision 31, so every close is
// treated alike.
func (d *daemon) blockClosed(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.blocks, id)
	d.closed[id] = d.now()
}

// job is one capture that schedule decided to start.
type job struct {
	id      string
	active  bool // the pane is running a command
	program string
	pid     int
	srv     replay.Server
	seen    time.Time
	rex     Rex // the connection of the server run the capture is for
}

// schedule picks the captures that are due, oldest first, within the
// concurrency limit, and marks them as running. The caller starts them.
func (d *daemon) schedule() []job {
	now := d.now()
	var jobs []job
	d.mu.Lock()
	defer d.mu.Unlock()
	for d.running < d.cfg.Concurrency {
		var pick string
		var pickDue time.Time
		for id, b := range d.blocks {
			if b.inflight {
				continue
			}
			due := b.swept.Add(d.cfg.IdleSweep)
			if d.active(b, now) && b.due.Before(due) {
				due = b.due
			}
			if due.After(now) {
				continue
			}
			if pick == "" || due.Before(pickDue) {
				pick, pickDue = id, due
			}
		}
		if pick == "" {
			break
		}
		b := d.blocks[pick]
		b.inflight = true
		d.running++
		jobs = append(jobs, job{pick, d.active(b, now), b.program, b.pid, d.srv, d.seen, d.cli})
	}
	return jobs
}

// active reports whether a pane is running a command, counting the short gaps
// in which a shell loop holds the terminal between two programs.
func (d *daemon) active(b *block, now time.Time) bool {
	return b.busy || (!b.lastBusy.IsZero() && now.Sub(b.lastBusy) < 2*d.cfg.BusyInterval)
}

func (d *daemon) capture(ctx context.Context, j job) {
	id, active, program, srv := j.id, j.active, j.program, j.srv
	start := d.now()
	outcome, reason, err := d.captureOnce(ctx, j)
	dur := d.now().Sub(start)

	d.mu.Lock()
	d.running--
	// Only touch the block if it still belongs to the server run this
	// capture was started for.
	if b := d.blocks[id]; b != nil && d.srv.Instance == srv.Instance {
		b.inflight = false
		now := d.now()
		b.swept = now
		if active {
			b.due = now.Add(max(d.cfg.BusyInterval, time.Duration(d.cfg.BackoffFactor)*dur))
		}
	}
	d.mu.Unlock()

	switch {
	case err != nil && ctx.Err() == nil:
		d.log.Warn("capture failed", "block", short(id), "err", err)
	case reason != "":
		d.log.Debug("capture skipped", "block", short(id), "reason", reason)
	case outcome == save.Written:
		d.log.Debug("captured", "block", short(id), "program", program, "ms", dur.Milliseconds())
	}
}

// captureOnce decides whether this block may be saved now, and saves it.
func (d *daemon) captureOnce(ctx context.Context, j job) (save.Outcome, string, error) {
	id, active, program, pid, srv, seen := j.id, j.active, j.program, j.pid, j.srv, j.seen
	dir, err := state.BlockDir(d.root, id)
	if err != nil {
		return 0, "", err
	}
	hookPID, hooked := state.Hook(dir, srv.Started)

	// A restored pane's saved state must be replayed by its shell before
	// anything new is written. A hook that started in this run has done that.
	if !hooked && replay.Pending(dir, srv) {
		if d.now().Sub(seen) < d.cfg.ClaimTimeout {
			return 0, "waiting for the pane's shell to replay", nil
		}
		// No hook is going to print it. Set it aside for a later start and
		// begin saving this run.
		if _, err := replay.Settle(dir, srv.Started); err != nil {
			return 0, "", err
		}
	}
	if agents[program] {
		return 0, "agent in the foreground", nil
	}
	// A pane saves itself only while its hooked shell is the one at the
	// prompt. A nested shell (nix develop, sudo -s) has no hook of its own.
	if !active && hooked && pid == hookPID {
		return 0, "", nil
	}
	source := "daemon-idle"
	if active {
		source = "daemon-busy"
	}
	outcome, err := save.Block(ctx, j.rex, d.root, id, source, true)
	if outcome == save.Written && err == nil {
		_ = save.NoteRun(d.root, id, j.srv.Instance)
	}
	if outcome == save.Skipped {
		return outcome, "full-screen program", err
	}
	return outcome, "", err
}

func short(id string) string {
	if len(id) > 6 {
		return id[len(id)-6:]
	}
	return id
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}
