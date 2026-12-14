package daemon

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"rexkeep/internal/replay"
	"rexkeep/internal/rextest"
	"rexkeep/internal/save"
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
	// A block that moves to another session closes and then shows up again.
	d.handle(rextest.ProcessChanged(sess, blockB, terminalCreator, "zsh", "-zsh", 9))
	if _, ok := d.closed[blockB]; ok {
		t.Error("a block seen again is still scheduled for deletion")
	}
}

func TestScheduleBusyAndIdle(t *testing.T) {
	f := newFixture(t)
	d, clk := f.d, f.clk

	d.handle(rextest.ProcessChanged(sess, blockA, terminalCreator, "sleep", "sleep", 42))
	// The first look at a pane is immediate (it has never been swept).
	if got := ids(d.schedule()); len(got) != 1 || got[0] != blockA {
		t.Fatalf("first schedule = %v", got)
	}
	if got := d.schedule(); len(got) != 0 {
		t.Fatalf("a capture in flight was scheduled again: %v", ids(got))
	}
	d.finish(blockA, clk.t)

	clk.advance(d.cfg.BusyInterval / 2)
	if got := d.schedule(); len(got) != 0 {
		t.Fatalf("scheduled before the busy interval: %v", ids(got))
	}
	clk.advance(d.cfg.BusyInterval)
	jobs := d.schedule()
	if len(jobs) != 1 || !jobs[0].active || jobs[0].program != "sleep" || jobs[0].pid != 42 {
		t.Fatalf("busy pane not scheduled after the interval: %+v", jobs)
	}
	d.finish(blockA, clk.t)

	// Back at the prompt: one look at once, then only the idle sweep.
	d.handle(rextest.ProcessChanged(sess, blockA, terminalCreator, "zsh", "-zsh", 7))
	if got := d.schedule(); len(got) != 1 {
		t.Fatalf("no capture when the command ended: %v", ids(got))
	}
	d.finish(blockA, clk.t)
	clk.advance(3 * d.cfg.BusyInterval)
	if got := d.schedule(); len(got) != 0 {
		t.Fatalf("idle pane scheduled before the sweep: %v", ids(got))
	}
	clk.advance(d.cfg.IdleSweep)
	if got := d.schedule(); len(got) != 1 || got[0].active {
		t.Fatalf("idle sweep: %+v", got)
	}
}

// finish does what capture does when it ends, without capturing.
func (d *daemon) finish(id string, at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.running--
	b := d.blocks[id]
	b.inflight = false
	b.swept = at
	if d.active(b, at) {
		b.due = at.Add(d.cfg.BusyInterval)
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
}

func TestCaptureOnceWaitsForReplay(t *testing.T) {
	f := newFixture(t)
	d := f.d
	f.rex.Screen("new run\n")
	dir := f.dir(blockA)
	// State from before this server started, not replayed yet, and no hook.
	write(t, filepath.Join(dir, "live", "scrollback.vt"), "old run\n", f.who.StartedAt.Add(-time.Hour))

	j := job{id: blockA, active: true, program: "sleep", pid: 42, srv: d.srv, seen: d.seen}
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
			j.id, j.srv, j.seen = blockA, f.d.srv, f.d.seen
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

func TestHousekeepDeletesClosedBlocksAfterGrace(t *testing.T) {
	f := newFixture(t)
	d, clk := f.d, f.clk
	for _, id := range []string{blockA, blockB} {
		write(t, filepath.Join(f.dir(id), "live", "cwd"), "/tmp\n", time.Time{})
		d.handle(rextest.BlockCreated(sess, id))
		d.handle(rextest.BlockClosed(sess, id))
	}
	d.collected = true // not under test here

	clk.advance(d.cfg.CloseGrace / 2)
	d.housekeep(context.Background())
	if _, err := os.Stat(f.dir(blockA)); err != nil {
		t.Fatal("state deleted before the grace period ended")
	}
	// B turns out to have moved, not closed.
	d.handle(rextest.ProcessChanged(sess, blockB, terminalCreator, "zsh", "-zsh", 5))

	clk.advance(d.cfg.CloseGrace)
	d.housekeep(context.Background())
	if _, err := os.Stat(f.dir(blockA)); !os.IsNotExist(err) {
		t.Error("state of a closed block was kept")
	}
	if _, err := os.Stat(f.dir(blockB)); err != nil {
		t.Error("state of a block that came back was deleted")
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
	f.rex.OnCommand("ls --json", map[string]any{"sessions": []map[string]string{{"session_id": sess}}})
	f.rex.OnCommand("session inspect "+sess+" --json", map[string]any{"windows": []any{map[string]any{
		"layers": []any{map[string]any{"blocks": []any{
			map[string]string{"block_id": blockB, "creator_name": terminalCreator},
		}}},
	}}})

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
