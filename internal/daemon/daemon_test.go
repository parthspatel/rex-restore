package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"rex-restore/internal/replay"
	"rex-restore/internal/rextest"
	"rex-restore/internal/save"
)

const (
	blockA = "block:01a26eda-6ec8-794e-b735-089f34e191d4"
	blockB = "block:01a26eda-6f5f-7d46-a55b-03c64b7d858d"
	blockC = "block:01a26edb-012b-7b2f-b753-e2fc45188c1a"
	sess   = "session:01a26eda-6ec8-73f3-a184-1e5070f2cae9"
)

// clock is a time source the test moves by hand.
type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

type fixture struct {
	d    *daemon
	rex  *rextest.Fake
	clk  *clock
	root string
	who  whoami
}

// newFixture returns a daemon following a server that started a minute ago
// and was first seen now.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	clk := &clock{t: time.Now()}
	rex := &rextest.Fake{}
	root := t.TempDir()
	d := newDaemon(Defaults, rex, root, slog.New(slog.NewTextHandler(io.Discard, nil)), clk.now)
	who := whoami{InstanceID: "run-1", StartedAt: clk.t.Add(-time.Minute), APIRevision: TestedAPI}
	d.begin(who)
	return &fixture{d, rex, clk, root, who}
}

func (f *fixture) dir(block string) string {
	return filepath.Join(f.root, "blocks", block[len("block:"):])
}

func write(t *testing.T, path, data string, mod time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if !mod.IsZero() {
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
}

func ids(jobs []job) []string {
	var out []string
	for _, j := range jobs {
		out = append(out, j.id)
	}
	return out
}

func TestHandleEvents(t *testing.T) {
	f := newFixture(t)
	d := f.d

	d.handle(rextest.ProcessChanged(sess, blockA, terminalCreator, "sleep", "sleep", 42))
	if b := d.blocks[blockA]; b == nil || !b.busy || b.program != "sleep" || b.pid != 42 {
		t.Fatalf("process_changed not recorded: %+v", b)
	}
	// nix coreutils reports one name for every tool; argv0 says which.
	d.handle(rextest.ProcessChanged(sess, blockA, terminalCreator, "coreutils", "/nix/store/x/bin/seq", 43))
	if got := d.blocks[blockA].program; got != "seq" {
		t.Errorf("program = %q, want seq", got)
	}
	// A login shell is "at a prompt".
	d.handle(rextest.ProcessChanged(sess, blockA, terminalCreator, "zsh", "-zsh", 7))
	if d.blocks[blockA].busy {
		t.Error("a shell in the foreground counts as busy")
	}

	d.handle(rextest.ProcessChanged(sess, blockB, "com.example.other", "sleep", "sleep", 1))
	if d.blocks[blockB] != nil {
		t.Error("an event from another block type was recorded")
	}
	d.handle(rextest.BlockCreated(sess, blockB))
	if d.blocks[blockB] == nil {
		t.Error("block_created not recorded")
	}
	d.handle([]byte("not json"))
	d.handle([]byte(`{"type":"client_joined","payload":{}}`))

	d.handle(rextest.BlockClosed(sess, blockB))
	if d.blocks[blockB] != nil {
		t.Error("closed block still tracked")
	}
	if _, ok := d.closed[blockB]; !ok {
		t.Error("a closed block is not scheduled for deletion")
	}
	// Closing a pane ends its program. That last change must not bring the
	// block back.
	d.handle(rextest.ProcessChanged(sess, blockB, terminalCreator, "", "", 0))
	if _, ok := d.closed[blockB]; !ok || d.blocks[blockB] != nil {
		t.Error("an event after the close brought the block back")
	}
	// A block arriving in another session does.
	d.handle(rextest.BlockCreated(sess, blockB))
	if _, ok := d.closed[blockB]; ok || d.blocks[blockB] == nil {
		t.Error("a block created again is still scheduled for deletion")
	}
}

// slowScreen makes every block show text, and each capture take took.
func (f *fixture) slowScreen(text string, took time.Duration) {
	f.rex.On("modes", map[string]string{"screen": "primary"})
	f.rex.OnFunc("format", func(json.RawMessage) (any, error) {
		f.clk.advance(took)
		return map[string]any{"content": text}, nil
	})
}

func TestScheduleBusyAndIdle(t *testing.T) {
	f := newFixture(t)
	d, clk := f.d, f.clk
	ctx := context.Background()
	f.slowScreen("out\n", 10*time.Millisecond)

	d.handle(rextest.ProcessChanged(sess, blockA, terminalCreator, "sleep", "sleep", 42))
	// The first look at a pane is immediate (it has never been swept).
	jobs := d.schedule()
	if got := ids(jobs); len(got) != 1 || got[0] != blockA {
		t.Fatalf("first schedule = %v", got)
	}
	if got := d.schedule(); len(got) != 0 {
		t.Fatalf("a capture in flight was scheduled again: %v", ids(got))
	}
	d.capture(ctx, jobs[0])
	if b := d.blocks[blockA]; b.inflight || d.running != 0 || !b.swept.Equal(clk.t) || !b.due.Equal(clk.t.Add(d.cfg.BusyInterval)) {
		t.Fatalf("after a capture: inflight=%v running=%d swept=%v due=%v now=%v", b.inflight, d.running, b.swept, b.due, clk.t)
	}

	clk.advance(d.cfg.BusyInterval / 2)
	if got := d.schedule(); len(got) != 0 {
		t.Fatalf("scheduled before the busy interval: %v", ids(got))
	}
	clk.advance(d.cfg.BusyInterval)
	jobs = d.schedule()
	if len(jobs) != 1 || !jobs[0].active || jobs[0].program != "sleep" || jobs[0].pid != 42 {
		t.Fatalf("busy pane not scheduled after the interval: %+v", jobs)
	}
	d.capture(ctx, jobs[0])

	// Back at the prompt: one look at once, then only the idle sweep.
	d.handle(rextest.ProcessChanged(sess, blockA, terminalCreator, "zsh", "-zsh", 7))
	jobs = d.schedule()
	if len(jobs) != 1 {
		t.Fatalf("no capture when the command ended: %v", ids(jobs))
	}
	d.capture(ctx, jobs[0])
	clk.advance(3 * d.cfg.BusyInterval)
	if got := d.schedule(); len(got) != 0 {
		t.Fatalf("idle pane scheduled before the sweep: %v", ids(got))
	}
	clk.advance(d.cfg.IdleSweep)
	if got := d.schedule(); len(got) != 1 || got[0].active {
		t.Fatalf("idle sweep: %+v", got)
	}
}

// A slow capture pushes the next one out, so a pane with a large scrollback
// is not captured back to back.
func TestCaptureBacksOffAfterASlowCapture(t *testing.T) {
	f := newFixture(t)
	d, clk := f.d, f.clk
	took := 800 * time.Millisecond
	f.slowScreen("out\n", took)
	d.handle(rextest.ProcessChanged(sess, blockA, terminalCreator, "sleep", "sleep", 42))
	jobs := d.schedule()
	d.capture(context.Background(), jobs[0])
	want := clk.t.Add(time.Duration(d.cfg.BackoffFactor) * took)
	if got := d.blocks[blockA].due; !got.Equal(want) {
		t.Errorf("next capture due %v after the capture ended, want %v", got.Sub(clk.t), want.Sub(clk.t))
	}
}

func TestScheduleConcurrencyAndOrder(t *testing.T) {
	f := newFixture(t)
	d, clk := f.d, f.clk
	for i, id := range []string{blockA, blockB, blockC} {
		d.handle(rextest.ProcessChanged(sess, id, terminalCreator, "sleep", "sleep", 40+i))
		d.blocks[id].swept = clk.t
	}
	d.blocks[blockA].due = clk.t.Add(300 * time.Millisecond)
	d.blocks[blockB].due = clk.t.Add(100 * time.Millisecond)
	d.blocks[blockC].due = clk.t.Add(200 * time.Millisecond)
	clk.advance(time.Second)

	got := ids(d.schedule())
	if len(got) != d.cfg.Concurrency || got[0] != blockB || got[1] != blockC {
		t.Fatalf("schedule = %v, want the two oldest: B then C", got)
	}
	if more := d.schedule(); len(more) != 0 {
		t.Fatalf("scheduled past the concurrency limit: %v", ids(more))
	}
}

func TestCaptureIgnoresResultFromEarlierRun(t *testing.T) {
	f := newFixture(t)
	d := f.d
	f.rex.Screen("hello\n")
	d.handle(rextest.ProcessChanged(sess, blockA, terminalCreator, "sleep", "sleep", 42))
	jobs := d.schedule()
	if len(jobs) != 1 {
		t.Fatal("no job")
	}

	// The server restarts while the capture is in flight.
	d.begin(whoami{InstanceID: "run-2", StartedAt: f.clk.t, APIRevision: TestedAPI})
	d.handle(rextest.ProcessChanged(sess, blockA, terminalCreator, "top", "top", 99))
	d.blocks[blockA].inflight = true // a capture of the new run
	d.running = 2

	d.capture(context.Background(), jobs[0])
	if b := d.blocks[blockA]; !b.inflight || !b.swept.IsZero() {
		t.Errorf("a capture started for an earlier server run changed the block: %+v", b)
	}
	if d.running != 1 {
		t.Errorf("running = %d, want 1: the earlier capture's slot was not given back", d.running)
	}
}

func TestCaptureOnceWaitsForReplay(t *testing.T) {
	f := newFixture(t)
	d := f.d
	f.rex.Screen("new run\n")
	dir := f.dir(blockA)
	// State from before this server started, not replayed yet, and no hook.
	write(t, filepath.Join(dir, "live", "scrollback.vt"), "old run\n", f.who.StartedAt.Add(-time.Hour))

	j := job{id: blockA, active: true, program: "sleep", pid: 42, srv: d.srv, seen: d.seen, rex: d.cli}
	_, reason, err := d.captureOnce(context.Background(), j)
	if err != nil || reason == "" {
		t.Fatalf("capture ran before the pane replayed: reason=%q err=%v", reason, err)
	}
	if n := len(f.rex.Calls()); n != 0 {
		t.Fatalf("%d Rex calls made while waiting", n)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "live", "scrollback.vt")); string(got) != "old run\n" {
		t.Fatalf("saved state was replaced: %q", got)
	}

	// Nobody replayed it. Set it aside and start saving.
	f.clk.advance(d.cfg.ClaimTimeout + time.Second)
	outcome, _, err := d.captureOnce(context.Background(), j)
	if err != nil || outcome != save.Written {
		t.Fatalf("after the claim timeout: outcome=%v err=%v", outcome, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "restored", "scrollback.vt")); string(got) != "old run\n" {
		t.Errorf("the earlier run's state was not kept: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "live", "scrollback.vt")); string(got) != "new run\r\n" {
		t.Errorf("live scrollback = %q", got)
	}
}

func TestCaptureOnceWhoSavesThePane(t *testing.T) {
	me := os.Getpid()
	cases := []struct {
		name    string
		hook    bool
		job     job
		screen  string
		want    save.Outcome
		calls   bool
		because string
	}{
		{"hooked shell at its prompt saves itself", true, job{program: "zsh", pid: me}, "primary", save.Nothing, false, ""},
		{"nested shell has no hook of its own", true, job{program: "zsh", pid: me + 1}, "primary", save.Written, true, ""},
		{"running command", true, job{active: true, program: "sleep", pid: me + 1}, "primary", save.Written, true, ""},
		{"pane without a hook", false, job{program: "fish", pid: me + 1}, "primary", save.Written, true, ""},
		{"agent redraws itself", true, job{active: true, program: "claude", pid: me + 1}, "primary", save.Nothing, false, "agent in the foreground"},
		{"full-screen program", true, job{active: true, program: "vim", pid: me + 1}, "alternate", save.Skipped, true, "full-screen program"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.rex.On("modes", map[string]string{"screen": c.screen})
			f.rex.On("format", map[string]any{"content": "out\n"})
			if c.hook {
				write(t, filepath.Join(f.dir(blockA), "hook"), strconv.Itoa(me)+"\n", f.clk.t)
			}
			j := c.job
			j.id, j.srv, j.seen, j.rex = blockA, f.d.srv, f.d.seen, f.d.cli
			outcome, reason, err := f.d.captureOnce(context.Background(), j)
			if err != nil {
				t.Fatal(err)
			}
			if outcome != c.want || reason != c.because {
				t.Errorf("outcome=%v reason=%q, want %v %q", outcome, reason, c.want, c.because)
			}
			if made := len(f.rex.Calls()) > 0; made != c.calls {
				t.Errorf("Rex calls made = %v, want %v", made, c.calls)
			}
		})
	}
}

// sessions makes the fake server list the given blocks in one session.
func (f *fixture) sessions(blocks ...string) {
	list := []any{}
	for _, id := range blocks {
		list = append(list, map[string]string{"block_id": id, "creator_name": terminalCreator})
	}
	f.rex.OnCommand("ls --json", map[string]any{"sessions": []map[string]string{{"session_id": sess}}})
	f.rex.OnCommand("session inspect "+sess+" --json", map[string]any{"windows": []any{map[string]any{
		"layers": []any{map[string]any{"blocks": list}},
	}}})
}

func TestHousekeepDeletesClosedBlocksAfterGrace(t *testing.T) {
	f := newFixture(t)
	d, clk := f.d, f.clk
	f.rex.On("process", map[string]any{"foreground": map[string]any{"pid": 5, "name": "zsh", "argv0": "-zsh"}})
	for _, id := range []string{blockA, blockB} {
		write(t, filepath.Join(f.dir(id), "live", "cwd"), "/tmp\n", time.Time{})
		d.handle(rextest.BlockCreated(sess, id))
		d.handle(rextest.BlockClosed(sess, id))
	}
	d.collected = true // not under test here
	// A closed. B moved to another session and has sent nothing since.
	f.sessions(blockB)

	clk.advance(d.cfg.CloseGrace / 2)
	d.housekeep(context.Background())
	if _, err := os.Stat(f.dir(blockA)); err != nil {
		t.Fatal("state deleted before the grace period ended")
	}

	clk.advance(d.cfg.CloseGrace)
	d.housekeep(context.Background())
	if _, err := os.Stat(f.dir(blockA)); !os.IsNotExist(err) {
		t.Error("state of a closed block was kept")
	}
	if _, err := os.Stat(f.dir(blockB)); err != nil {
		t.Error("state of a block that is still in a session was deleted")
	}
	if d.blocks[blockB] == nil {
		t.Error("a block that is still in a session is no longer tracked")
	}
}

func TestHousekeepDeletesNothingWithoutAnAnswer(t *testing.T) {
	f := newFixture(t)
	d, clk := f.d, f.clk
	write(t, filepath.Join(f.dir(blockA), "live", "cwd"), "/tmp\n", time.Time{})
	d.handle(rextest.BlockCreated(sess, blockA))
	d.handle(rextest.BlockClosed(sess, blockA))
	d.collected = true
	clk.advance(2 * d.cfg.CloseGrace)
	d.housekeep(context.Background()) // the fake has no reply for "ls --json"
	if _, err := os.Stat(f.dir(blockA)); err != nil {
		t.Error("state was deleted although the server could not be asked")
	}
}

func TestCollectRemovesOnlyOldAbsentBlocks(t *testing.T) {
	f := newFixture(t)
	d, clk := f.d, f.clk
	old := clk.t.Add(-d.cfg.Retention - time.Hour)
	write(t, filepath.Join(f.dir(blockA), "live", "cwd"), "/a\n", old) // gone and old
	write(t, filepath.Join(f.dir(blockB), "live", "cwd"), "/b\n", old) // old but present
	write(t, filepath.Join(f.dir(blockC), "live", "cwd"), "/c\n", clk.t.Add(-time.Hour))
	for _, id := range []string{blockA, blockB} {
		if err := os.Chtimes(filepath.Join(f.dir(id), "live"), old, old); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(f.dir(id), old, old); err != nil {
			t.Fatal(err)
		}
	}
	f.sessions(blockB)

	d.housekeep(context.Background())
	if _, err := os.Stat(f.dir(blockA)); err != nil {
		t.Fatal("collected before the claim timeout: a server may still be restoring sessions")
	}
	clk.advance(d.cfg.ClaimTimeout + time.Second)
	d.housekeep(context.Background())
	if _, err := os.Stat(f.dir(blockA)); !os.IsNotExist(err) {
		t.Error("old state of a block in no session was kept")
	}
	for name, id := range map[string]string{"present": blockB, "recent": blockC} {
		if _, err := os.Stat(f.dir(id)); err != nil {
			t.Errorf("state of a %s block was deleted", name)
		}
	}
}

func TestBeginResetsForANewRun(t *testing.T) {
	f := newFixture(t)
	d := f.d
	d.handle(rextest.ProcessChanged(sess, blockA, terminalCreator, "sleep", "sleep", 42))
	d.handle(rextest.BlockClosed(sess, blockB))
	d.begin(whoami{InstanceID: "run-2", StartedAt: f.clk.t, APIRevision: TestedAPI + 1})
	if len(d.blocks) != 0 || len(d.closed) != 0 {
		t.Error("blocks of the earlier run were kept")
	}
	if d.srv != (replay.Server{Instance: "run-2", Started: f.clk.t, APIOK: false}) {
		t.Errorf("srv = %+v", d.srv)
	}
}

// A failed question to the server must not make the daemon forget a closed
// block: it asks again, and then deletes or tracks it.
func TestHousekeepAsksAgainAfterAFailedList(t *testing.T) {
	f := newFixture(t)
	d, clk := f.d, f.clk
	f.rex.On("process", map[string]any{"foreground": map[string]any{"pid": 5, "name": "zsh", "argv0": "-zsh"}})
	for _, id := range []string{blockA, blockB} {
		write(t, filepath.Join(f.dir(id), "live", "cwd"), "/tmp\n", time.Time{})
		d.handle(rextest.BlockCreated(sess, id))
		d.handle(rextest.BlockClosed(sess, id))
	}
	d.collected = true
	clk.advance(2 * d.cfg.CloseGrace)
	d.housekeep(context.Background()) // no reply for "ls --json" yet
	if len(d.closed) != 2 {
		t.Fatalf("after a failed list, %d closed blocks are remembered, want 2", len(d.closed))
	}
	// It does not ask again at once: each question costs several processes.
	asked := f.rex.Ran("ls --json")
	f.sessions(blockB)
	d.housekeep(context.Background())
	if n := f.rex.Ran("ls --json"); asked != 1 || n != asked {
		t.Fatalf("asked again right after a failure (%d calls, was %d)", n, asked)
	}
	clk.advance(d.cfg.CloseGrace)
	d.housekeep(context.Background())
	if n := f.rex.Ran("ls --json"); n != asked+1 {
		t.Fatalf("did not ask again after the pause (%d calls)", n)
	}
	if _, err := os.Stat(f.dir(blockA)); !os.IsNotExist(err) {
		t.Error("the closed block's state was never deleted")
	}
	if d.blocks[blockB] == nil || len(d.closed) != 0 {
		t.Errorf("the moved block is not tracked again: blocks=%v closed=%v", d.blocks[blockB] != nil, d.closed)
	}
}

// A program starting in a block that closed means it moved. The daemon asks
// the server at once instead of leaving the pane unsaved for the grace period.
func TestProgramInAClosedBlockIsLookedAtAtOnce(t *testing.T) {
	f := newFixture(t)
	d := f.d
	f.rex.On("process", map[string]any{"foreground": map[string]any{"pid": 77, "name": "make", "argv0": "make"}})
	write(t, filepath.Join(f.dir(blockB), "live", "cwd"), "/tmp\n", time.Time{})
	d.handle(rextest.BlockCreated(sess, blockB))
	d.handle(rextest.BlockClosed(sess, blockB))
	d.collected = true
	f.sessions(blockB)

	d.housekeep(context.Background())
	if d.blocks[blockB] != nil {
		t.Fatal("a closed block with no sign of life was asked about before the grace period")
	}
	d.handle(rextest.ProcessChanged(sess, blockB, terminalCreator, "make", "make", 77))
	d.housekeep(context.Background())
	if b := d.blocks[blockB]; b == nil || !b.busy {
		t.Fatalf("the moved pane is not tracked: %+v", b)
	}
	if _, err := os.Stat(f.dir(blockB)); err != nil {
		t.Error("its state was deleted")
	}

	// A truly closed block whose last event names a program is not deleted
	// early either: the list says it is gone, the grace period still runs.
	write(t, filepath.Join(f.dir(blockA), "live", "cwd"), "/tmp\n", time.Time{})
	d.handle(rextest.BlockCreated(sess, blockA))
	d.handle(rextest.BlockClosed(sess, blockA))
	d.handle(rextest.ProcessChanged(sess, blockA, terminalCreator, "make", "make", 78))
	d.housekeep(context.Background())
	if _, err := os.Stat(f.dir(blockA)); err != nil {
		t.Error("state deleted before the grace period")
	}
	if _, ok := d.closed[blockA]; !ok {
		t.Error("the closed block is no longer due for deletion")
	}
}

// The end of the event stream is the end of the server only if the server
// does not answer any more.
func TestStreamEndIsNotAlwaysTheServersEnd(t *testing.T) {
	noted := func(f *fixture) bool {
		_, err := os.Stat(filepath.Join(f.root, "server-end"))
		return err == nil
	}
	cases := []struct {
		name   string
		reach  func(context.Context) (string, bool)
		cancel bool
		note   bool
		lost   bool
	}{
		{name: "nothing to ask", note: true},
		{name: "no server", reach: func(context.Context) (string, bool) { return "", true }, note: true},
		{name: "another run", reach: func(context.Context) (string, bool) { return "run-2", false }, note: true},
		{name: "the same run", reach: func(context.Context) (string, bool) { return "run-1", false }, lost: true},
		{name: "no answer", reach: func(context.Context) (string, bool) { return "", false }, lost: true},
		{name: "daemon stopping", cancel: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.d.reach = c.reach
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.cancel {
				cancel()
			}
			f.rex.End()
			at := f.d.follow(ctx, f.who)
			if got := noted(f); got != c.note {
				t.Errorf("server end noted = %v, want %v", got, c.note)
			}
			if got := !at.IsZero(); got != c.lost {
				t.Errorf("stream reported lost = %v, want %v", got, c.lost)
			}
		})
	}
}

// A new connection to the run already followed keeps what the daemon knows
// about it; a new run starts from nothing.
func TestBeginAgainForTheSameRun(t *testing.T) {
	f := newFixture(t)
	d := f.d
	seen := d.seen
	d.closed[blockA] = f.clk.t
	d.collected = true
	f.clk.t = f.clk.t.Add(time.Hour)

	d.begin(f.who)
	if _, ok := d.closed[blockA]; !ok || !d.collected || !d.seen.Equal(seen) {
		t.Errorf("same run: closed=%v collected=%v seen moved=%v", d.closed, d.collected, !d.seen.Equal(seen))
	}
	d.begin(whoami{InstanceID: "run-2", StartedAt: f.clk.t, APIRevision: TestedAPI})
	if len(d.closed) != 0 || d.collected || d.seen.Equal(seen) {
		t.Errorf("new run: closed=%v collected=%v seen moved=%v", d.closed, d.collected, !d.seen.Equal(seen))
	}
}
