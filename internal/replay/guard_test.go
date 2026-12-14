package replay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ranFor describes a command that started at start and whose pane lost its
// terminal life later. A zero life means no stamp was left.
func ranFor(cmd string, start time.Time, life time.Duration) Result {
	res := Result{Replayed: true, Running: cmd, RunningAt: start}
	if life > 0 {
		res.EndedAt = start.Add(life)
	}
	return res
}

func TestGuardAllowsACommandThatLived(t *testing.T) {
	dir := t.TempDir()
	ok, why := DefaultGuard.Allow(dir, ranFor("k9s", run1.Started, 30*time.Minute), run2, 1)
	if !ok {
		t.Fatalf("held: %s", why)
	}
}

func TestGuardHoldsACommandWhoseServerDiedQuickly(t *testing.T) {
	dir := t.TempDir()
	ok, why := DefaultGuard.Allow(dir, ranFor("k9s", run1.Started, 5*time.Second), run2, 1)
	if ok || !strings.Contains(why, "5 s") {
		t.Fatalf("ok=%v why=%q", ok, why)
	}
	// The user did not press Enter, and the server restarts again: the
	// command comes from "pending" and never ran. It stays held.
	ok, _ = DefaultGuard.Allow(dir, Result{Replayed: true, Running: "k9s"}, run3, 1)
	if ok {
		t.Fatal("a held command was released without having run again")
	}
}

// The sequence a review found: auto-run, quick death, held; the user presses
// Enter and the server dies quickly again. It must not alternate between
// running and holding.
func TestGuardHoldIsStickyUntilARunSurvives(t *testing.T) {
	dir := t.TempDir()
	g := DefaultGuard
	if ok, _ := g.Allow(dir, ranFor("crasher", run1.Started, 5*time.Second), run2, 1); ok {
		t.Fatal("first quick death not held")
	}
	if ok, _ := g.Allow(dir, ranFor("crasher", run2.Started.Add(90*time.Second), 5*time.Second), run3, 1); ok {
		t.Fatal("second quick death not held")
	}
	// A run that outlives the threshold clears the hold.
	later := Server{Instance: "run-4", Started: run3.Started.Add(time.Hour), APIOK: true}
	if ok, why := g.Allow(dir, ranFor("crasher", run3.Started, 10*time.Minute), later, 1); !ok {
		t.Fatalf("a run that lived ten minutes is still held: %s", why)
	}
}

func TestGuardNeedsASignOfLife(t *testing.T) {
	g := DefaultGuard
	// No stamp and no capture: a power loss or a killed shell. Whether the
	// command ran for a second or a day, nothing shows it.
	for _, ago := range []time.Duration{20 * time.Second, 125 * time.Second, time.Hour} {
		res := ranFor("k9s", run2.Started.Add(-ago), 0)
		if ok, why := g.Allow(t.TempDir(), res, run2, 1); ok || !strings.Contains(why, "nothing shows") {
			t.Errorf("started %v before the restart, no sign of life: ok=%v why=%q", ago, ok, why)
		}
	}
	// A stamp older than the command belongs to an earlier command.
	stale := ranFor("k9s", run2.Started.Add(-time.Hour), 0)
	stale.EndedAt = stale.RunningAt.Add(-time.Minute)
	if ok, _ := g.Allow(t.TempDir(), stale, run2, 1); ok {
		t.Error("a stamp older than the command counted as a sign of life")
	}
	// A capture of the pane long after the command started is one.
	seen := ranFor("k9s", run2.Started.Add(-time.Hour), 0)
	seen.SeenAt = seen.RunningAt.Add(10 * time.Minute)
	if ok, why := g.Allow(t.TempDir(), seen, run2, 1); !ok {
		t.Errorf("held although the pane was captured 10 min in: %s", why)
	}
	// A capture soon after the start is not enough.
	early := ranFor("k9s", run2.Started.Add(-time.Hour), 0)
	early.SeenAt = early.RunningAt.Add(5 * time.Second)
	if ok, _ := g.Allow(t.TempDir(), early, run2, 1); ok {
		t.Error("a capture 5 s in counted as a long life")
	}
	// A stamp written after this server started says nothing about how long
	// the old one lived: the old shell wrote it late.
	late := ranFor("k9s", run2.Started.Add(-10*time.Second), 0)
	late.EndedAt = run2.Started.Add(time.Hour)
	if ok, _ := g.Allow(t.TempDir(), late, run2, 1); ok {
		t.Error("a stamp from after the restart made a 10 s life look long")
	}
}

// A command the user stopped during the wait is offered again at the next
// restart, and not started.
func TestGuardRemembersADeclinedCommand(t *testing.T) {
	dir := t.TempDir()
	g := DefaultGuard
	if ok, why := g.Allow(dir, ranFor("k9s", run1.Started, time.Hour), run2, 1); !ok {
		t.Fatalf("first restart: %s", why)
	}
	// The hook notes the key press; nothing is run before the next restart.
	if err := os.WriteFile(filepath.Join(dir, "declined"), []byte("k9s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, why := g.Allow(dir, Result{Running: "k9s"}, run3, 1); ok || !strings.Contains(why, "not run since") {
		t.Fatalf("second restart: ok=%v why=%q", ok, why)
	}
	// Another command in the pane is not affected.
	if ok, why := g.Allow(dir, ranFor("stern api", run2.Started, time.Hour), run3, 1); !ok {
		t.Errorf("another command inherited the refusal: %s", why)
	}
	Forget(dir)
	if _, err := os.Stat(filepath.Join(dir, "declined")); !os.IsNotExist(err) {
		t.Error("Forget left the refusal")
	}
}

func TestGuardHoldBelongsToOneCommand(t *testing.T) {
	dir := t.TempDir()
	g := DefaultGuard
	g.Allow(dir, ranFor("crasher", run1.Started, time.Second), run2, 1)
	if ok, why := g.Allow(dir, ranFor("stern api", run2.Started, time.Hour), run3, 1); !ok {
		t.Fatalf("another command inherited the hold: %s", why)
	}
}

func TestGuardBreakerStopsEverything(t *testing.T) {
	ok, why := DefaultGuard.Allow(t.TempDir(), ranFor("k9s", run1.Started, time.Hour), run2, 3)
	if ok || !strings.Contains(why, "3 times") {
		t.Fatalf("ok=%v why=%q", ok, why)
	}
}

func TestGuardNeverRunsWhatItCannotRecord(t *testing.T) {
	good := ranFor("k9s", run1.Started, time.Hour)
	// The pane's directory is not there: no lock.
	if ok, why := DefaultGuard.Allow(filepath.Join(t.TempDir(), "gone"), good, run2, 1); ok || !strings.Contains(why, "lock") {
		t.Errorf("no directory: ok=%v why=%q", ok, why)
	}
	// The lock works, the ledger cannot be written.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "autorun.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if ok, why := DefaultGuard.Allow(dir, good, run2, 1); ok || !strings.Contains(why, "record") {
		t.Errorf("unwritable ledger: ok=%v why=%q", ok, why)
	}
}

func TestNoteStartFailsClosed(t *testing.T) {
	// Runs dated after this one (the clock was set back) still count.
	root := t.TempDir()
	a := Server{Instance: "a", Started: t0}
	b := Server{Instance: "b", Started: t0.Add(time.Minute)}
	c := Server{Instance: "c", Started: t0.Add(-30 * time.Second)}
	NoteStart(root, a, 5*time.Minute)
	NoteStart(root, b, 5*time.Minute)
	if n := NoteStart(root, c, 5*time.Minute); n != 3 {
		t.Errorf("after the clock went back: %d starts, want 3", n)
	}
	// A count that cannot be kept stops everything.
	bad := t.TempDir()
	if err := os.Mkdir(filepath.Join(bad, "starts"), 0o700); err != nil {
		t.Fatal(err)
	}
	n := NoteStart(bad, a, 5*time.Minute)
	if ok, why := DefaultGuard.Allow(t.TempDir(), ranFor("k9s", run1.Started, time.Hour), run2, n); ok || !strings.Contains(why, "could not count") {
		t.Errorf("unreadable count: n=%d ok=%v why=%q", n, ok, why)
	}
	if n := NoteStart(filepath.Join(bad, "missing"), a, 5*time.Minute); n < DefaultGuard.MaxStarts {
		t.Errorf("no state directory: %d", n)
	}
}

func TestNoteStartCountsRunsInTheWindow(t *testing.T) {
	root := t.TempDir()
	at := func(id string, after time.Duration) Server {
		return Server{Instance: id, Started: t0.Add(after)}
	}
	w := 5 * time.Minute
	for i, c := range []struct {
		srv  Server
		want int
	}{
		{at("a", 0), 1},
		{at("a", 0), 1}, // every pane of a run reports it
		{at("b", time.Minute), 2},
		{at("c", 2*time.Minute), 3},
		{at("c", 2*time.Minute), 3},
		{at("d", 30*time.Minute), 1}, // the earlier ones have aged out
	} {
		if got := NoteStart(root, c.srv, w); got != c.want {
			t.Errorf("step %d: %d starts, want %d", i, got, c.want)
		}
	}
}

func TestPendingCommandSurvivesASecondRestart(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "live", "scrollback.vt", "out\r\n", run1)
	put(t, dir, "live", "running", "k9s -n prod\n", run1)
	put(t, dir, "live", "ended", "0\n", run1)

	res, _ := run(t, dir, run2)
	if !res.Replayed || res.Running != "k9s -n prod" || res.RunningAt.IsZero() || res.EndedAt.IsZero() {
		t.Fatalf("first restart: %+v", res)
	}
	// "rex-restore replay" notes what it offered.
	if err := os.WriteFile(filepath.Join(dir, "pending"), []byte("k9s -n prod\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The new shell reaches its prompt and saves; the user runs nothing.
	put(t, dir, "live", "scrollback.vt", "out\r\nprompt\r\n", run2)
	put(t, dir, "live", "cwd", dir+"\n", run2)

	res, _ = run(t, dir, run3)
	if res.Running != "k9s -n prod" || !res.RunningAt.IsZero() {
		t.Fatalf("second restart lost the command: %+v", res)
	}

	Forget(dir)
	if _, err := os.Stat(filepath.Join(dir, "pending")); !os.IsNotExist(err) {
		t.Error("Forget left the pending command")
	}
}

func TestSettleCarriesTheEndStamp(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "restored", "scrollback.vt", "older\r\n", run1)
	put(t, dir, "restored", "ended", "0\n", run1)
	// The next run ended before its first capture landed.
	put(t, dir, "live", "running", "sleep 600\n", run2)
	put(t, dir, "live", "ended", "0\n", run2)
	if _, err := Settle(dir, run3.Started); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(dir, "restored", "ended")); err != nil || st.ModTime().Before(run2.Started) {
		t.Errorf("the newer stamp was not carried over: %v", err)
	}
	// And with no command in flight, an older stamp must not linger.
	put(t, dir, "live", "cwd", "/tmp\n", run3)
	later := Server{Instance: "run-4", Started: run3.Started.Add(time.Hour), APIOK: true}
	if _, err := Settle(dir, later.Started); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "restored", "ended")); !os.IsNotExist(err) {
		t.Error("a stamp from an earlier command was kept")
	}
}

// The expanded form of a command travels with it: from "running" to the
// result, and through "pending" to the restart after.
func TestExpandedFormIsCarried(t *testing.T) {
	dir := t.TempDir()
	first, second, third := run1, run2, run3
	put(t, dir, "live", "running", "k logs x\nkubectl logs x\n", first)

	res, _ := run(t, dir, second)
	if res.Running != "k logs x" || res.Expanded != "kubectl logs x" {
		t.Fatalf("result = %q, %q", res.Running, res.Expanded)
	}
	if err := WritePending(dir, res.Running, res.Expanded); err != nil {
		t.Fatal(err)
	}
	// The pane's shell wrote its state for the second run; the user ran nothing.
	put(t, dir, "live", "cwd", "/tmp\n", second)
	res, _ = run(t, dir, third)
	if res.Running != "k logs x" || res.Expanded != "kubectl logs x" || !res.RunningAt.IsZero() {
		t.Errorf("after a second restart: %q, %q, started %v", res.Running, res.Expanded, res.RunningAt)
	}

	// A file from an earlier version has one line.
	old := t.TempDir()
	put(t, old, "live", "running", "k9s\n", first)
	if res, _ := run(t, old, second); res.Running != "k9s" || res.Expanded != "" {
		t.Errorf("one-line file: %q, %q", res.Running, res.Expanded)
	}
}

// The old shell notes the end of its command as it loses the terminal. If
// that lands after the next server has started, the saved state still
// belongs to the old run and is replayed.
func TestALateEndStampDoesNotHideTheSavedState(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "live", "scrollback.vt", "out\r\n", run1)
	put(t, dir, "live", "running", "npm run dev\n", run1)
	put(t, dir, "live", "ended", "0\n", run2)
	put(t, dir, "live", ".ended.123", "0\n", run2)
	res, out := run(t, dir, run2)
	if !res.Replayed || res.Running != "npm run dev" || !strings.Contains(out, "out") {
		t.Fatalf("result %+v, printed %q", res, out)
	}
	// The stamp says nothing about the old server's life, so nothing runs.
	if ok, _ := DefaultGuard.Allow(dir, res, run2, 1); ok {
		t.Error("a late stamp let the command start by itself")
	}
}

// A hold set for another reason (a variable the pane lost) lasts like any
// other: through restarts in which the command did not run.
func TestHoldLastsUntilTheCommandRunsLong(t *testing.T) {
	dir := t.TempDir()
	if err := Hold(dir, "k9s"); err != nil {
		t.Fatal(err)
	}
	if ok, why := DefaultGuard.Allow(dir, Result{Running: "k9s"}, run2, 1); ok || why == "" {
		t.Fatalf("a held command was allowed: %q", why)
	}
	if ok, _ := DefaultGuard.Allow(dir, Result{Running: "k9s"}, run3, 1); ok {
		t.Fatal("the hold did not last a second restart")
	}
	// The user ran it, and it lived.
	if ok, why := DefaultGuard.Allow(dir, ranFor("k9s", run2.Started, 30*time.Minute), run3, 1); !ok {
		t.Errorf("still held after a long run: %s", why)
	}
	if err := Hold(filepath.Join(dir, "gone"), "k9s"); err == nil {
		t.Error("Hold reported success without a directory")
	}
}

// The line as recorded may end in a space; the hook's note of a refusal is
// written without it.
func TestDeclinedMatchesWhateverTheSpacing(t *testing.T) {
	dir := t.TempDir()
	if err := WritePending(dir, "npm run dev ", ""); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "declined"), []byte("npm run dev\n"), 0o600)
	os.MkdirAll(filepath.Join(dir, "restored"), 0o700)
	os.WriteFile(filepath.Join(dir, "restored", "scrollback.vt"), []byte("x\r\n"), 0o600)
	res, _ := run(t, dir, run2)
	if res.Running != "npm run dev" {
		t.Fatalf("Running = %q", res.Running)
	}
	if ok, _ := DefaultGuard.Allow(dir, res, run2, 1); ok {
		t.Error("a command the user stopped was started because of a trailing space")
	}
}

// A program that takes long to exit after the hangup notes its end late.
// Where the daemon saw the server go away, that time counts instead.
func TestGuardUsesTheServersEndOverALateStamp(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "blocks", "b")
	os.MkdirAll(dir, 0o700)
	start := run2.Started.Add(-10 * time.Minute)
	res := ranFor("crasher", start, 95*time.Second) // the stamp says 95 s
	if ok, _ := DefaultGuard.Allow(dir, res, run2, 1); !ok {
		t.Fatal("setup: without a note of the server's end the stamp is believed")
	}
	if err := NoteServerEnd(root, run1.Instance, time.Time{}, start.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if ok, why := DefaultGuard.Allow(dir, res, run2, 1); ok || !strings.Contains(why, "5 s") {
		t.Errorf("the server died 5 s in, the stamp said 95 s: ok=%v why=%q", ok, why)
	}
	// A note about an older run (before the command started) or about this
	// very run says nothing.
	NoteServerEnd(root, "run-0", time.Time{}, start.Add(-time.Hour))
	if ok, why := DefaultGuard.Allow(dir, res, run2, 1); !ok {
		t.Errorf("an older server end shortened the life: %s", why)
	}
	NoteServerEnd(root, run2.Instance, time.Time{}, start.Add(5*time.Second))
	if ok, why := DefaultGuard.Allow(dir, res, run2, 1); !ok {
		t.Errorf("a note about the current run was used: %s", why)
	}
}

// From a review: a command that was only ever offered (the rules file was
// broken at that restart, or its rule was added since) is not started by
// itself from "pending": nothing has shown how long it lives.
func TestGuardDoesNotStartWhatWasOnlyOffered(t *testing.T) {
	dir := t.TempDir()
	if ok, _ := DefaultGuard.Allow(dir, Result{Replayed: true, Running: "stern api"}, run2, 1); ok {
		t.Fatal("a command that never ran under the guard was started")
	}
	// And it stays that way until it has run.
	if ok, _ := DefaultGuard.Allow(dir, Result{Replayed: true, Running: "stern api"}, run3, 1); ok {
		t.Fatal("released without having run")
	}
	// One the guard had let run, and that did not get to start before the
	// server went away again, is still let run.
	dir = t.TempDir()
	if ok, why := DefaultGuard.Allow(dir, ranFor("k9s", run1.Started, 30*time.Minute), run2, 1); !ok {
		t.Fatal(why)
	}
	if ok, why := DefaultGuard.Allow(dir, Result{Replayed: true, Running: "k9s"}, run3, 1); !ok {
		t.Fatalf("a command allowed at the last restart is held: %s", why)
	}
}

// From a review: allowed once; then, after a short run, only offered (a
// rules file that could not be read just then), which the guard is not asked
// about. The note of the earlier start must not let it run from "pending".
func TestGuardForgetsAnAllowanceAfterAnUnjudgedOffer(t *testing.T) {
	dir := t.TempDir()
	if ok, why := DefaultGuard.Allow(dir, ranFor("kubectl logs -f x", run1.Started, time.Hour), run2, 1); !ok {
		t.Fatal(why)
	}
	Unjudged(dir) // the restart at which it was only offered
	if ok, _ := DefaultGuard.Allow(dir, Result{Replayed: true, Running: "kubectl logs -f x"}, run3, 1); ok {
		t.Fatal("a command that was only offered at the last restart was started")
	}
}

// From the end-to-end suite: a server that is back within a tenth of a second
// is up before the old shell has noted its end, and that note does not count.
// The daemon's note of when the server went away then says how long the
// command ran.
func TestGuardUsesTheServersEndWhenThePaneLeftNothing(t *testing.T) {
	for name, stamp := range map[string]time.Duration{"no stamp": 0, "late stamp": time.Hour} {
		root := t.TempDir()
		dir := filepath.Join(root, "blocks", "b")
		os.MkdirAll(dir, 0o700)
		start := run2.Started.Add(-10 * time.Minute)
		res := ranFor("k9s", start, stamp)
		res.SeenAt = start.Add(-time.Second) // captured at the prompt, before it started
		if ok, _ := DefaultGuard.Allow(dir, res, run2, 1); ok {
			t.Fatalf("%s: setup: started without any sign of life", name)
		}
		os.Remove(ledgerPath(dir))
		began := start.Add(-time.Hour) // the run the command started in
		NoteServerEnd(root, run1.Instance, began, start.Add(9*time.Minute))
		if ok, why := DefaultGuard.Allow(dir, res, run2, 1); !ok {
			t.Errorf("%s: held although the server lived 9 min after the start: %s", name, why)
		}
		// From a review: the note may be of a later run, one the pane sat
		// through without being replayed. That run's long life says nothing
		// about a command that brought down the run before it. Neither does
		// a note that does not say when its run started.
		for _, began := range []time.Time{start.Add(time.Minute), {}} {
			os.Remove(ledgerPath(dir))
			NoteServerEnd(root, run1.Instance, began, start.Add(9*time.Minute))
			if ok, _ := DefaultGuard.Allow(dir, res, run2, 1); ok {
				t.Errorf("%s: started on the strength of a run that began at %v, after the command", name, began)
			}
		}
		// A server that went away soon after is still a reason to hold.
		os.Remove(ledgerPath(dir))
		NoteServerEnd(root, run1.Instance, began, start.Add(5*time.Second))
		if ok, why := DefaultGuard.Allow(dir, res, run2, 1); ok || !strings.Contains(why, "5 s") {
			t.Errorf("%s: the server died 5 s in: ok=%v why=%q", name, ok, why)
		}
	}
}

// From a review: the note is of the last run the daemon saw end. Where the
// saved state names its run, only that run's end counts, whatever the times
// say: two servers may share one state directory.
func TestGuardMatchesTheNoteToTheRunOfTheState(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "blocks", "b")
	os.MkdirAll(dir, 0o700)
	start := run2.Started.Add(-10 * time.Minute)
	res := ranFor("k9s", start, 0)
	began := start.Add(-time.Hour)
	NoteServerEnd(root, "another", began, start.Add(9*time.Minute))
	res.Run = run1.Instance
	if ok, _ := DefaultGuard.Allow(dir, res, run2, 1); ok {
		t.Error("started on the strength of another server's life")
	}
	os.Remove(ledgerPath(dir))
	res.Run = "another"
	if ok, why := DefaultGuard.Allow(dir, res, run2, 1); !ok {
		t.Errorf("held although its own run lived 9 min: %s", why)
	}
	// Its own run, known by name, needs no start time in the note.
	os.Remove(ledgerPath(dir))
	NoteServerEnd(root, "another", time.Time{}, start.Add(9*time.Minute))
	if ok, why := DefaultGuard.Allow(dir, res, run2, 1); !ok {
		t.Errorf("held although its own run lived 9 min: %s", why)
	}
}

// A pane that sat through a later run noted its end late, in that run. The
// daemon's note is of that later run: the command's own had ended by the time
// the later one began, and the stamp counts for no more than that.
func TestGuardCutsALateStampAtTheNextRun(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "blocks", "b")
	os.MkdirAll(dir, 0o700)
	start := run2.Started.Add(-time.Hour)
	res := ranFor("k9s", start, 30*time.Minute) // stamped half an hour on
	NoteServerEnd(root, run1.Instance, start.Add(10*time.Second), start.Add(40*time.Minute))
	if ok, why := DefaultGuard.Allow(dir, res, run2, 1); ok || !strings.Contains(why, "10 s") {
		t.Errorf("the next run began 10 s in: ok=%v why=%q", ok, why)
	}
}

// The daemon may see the old server gone only after the new one is up. Such
// a note vouches for no life: when the old server went is not known.
func TestGuardDoesNotVouchOnANoteDatedAfterTheNewStart(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "blocks", "b")
	os.MkdirAll(dir, 0o700)
	start := run2.Started.Add(-10 * time.Minute)
	res := ranFor("k9s", start, 0)
	NoteServerEnd(root, run1.Instance, start.Add(-time.Hour), run2.Started.Add(3*time.Second))
	// Where the state does not name its run, the note may be of a server
	// beside this one, which is still up: it vouches for nothing.
	if ok, _ := DefaultGuard.Allow(dir, res, run2, 1); ok {
		t.Error("started on a late note that may be of another server")
	}
	// Nor where it does: the end it gives is this run's start, and nobody
	// saw the old server alive then.
	os.Remove(ledgerPath(dir))
	res.Run = run1.Instance
	if ok, _ := DefaultGuard.Allow(dir, res, run2, 1); ok {
		t.Error("started on a late note: the time it vouches for was not witnessed")
	}
	// A pane stamp from before the new start still counts, with the note.
	os.Remove(ledgerPath(dir))
	stamped := res
	stamped.EndedAt = start.Add(9 * time.Minute)
	if ok, why := DefaultGuard.Allow(dir, stamped, run2, 1); !ok {
		t.Errorf("held although the pane's own stamp shows 9 min: %s", why)
	}
	os.Remove(ledgerPath(dir))
	res.Run = ""
	NoteServerEnd(root, run1.Instance, time.Time{}, run2.Started.Add(3*time.Second))
	if ok, _ := DefaultGuard.Allow(dir, res, run2, 1); ok {
		t.Error("started on a note that does not say when its run began")
	}
}

// From a review: state that names its run, and a note of a later run. The
// note vouches for nothing, but the later run's start still cuts a late
// stamp: the command's own run had ended by then.
func TestGuardCutsALateStampAtTheNextRunAlsoWhenTheRunIsNamed(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "blocks", "b")
	os.MkdirAll(dir, 0o700)
	start := run2.Started.Add(-time.Hour)
	res := ranFor("crasher", start, 5*time.Minute)
	res.Run = "run-0"
	NoteServerEnd(root, run1.Instance, start.Add(12*time.Second), start.Add(20*time.Second))
	if ok, why := DefaultGuard.Allow(dir, res, run2, 1); ok || !strings.Contains(why, "12 s") {
		t.Errorf("the next run began 12 s in: ok=%v why=%q", ok, why)
	}
}

// From a review: a run that ended before its first capture leaves a live/
// without scrollback. Its command is carried over; the name of the run must
// go with it, and an older generation's must not stay in its place.
func TestSettleCarriesTheRunOfTheCommand(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "restored", "scrollback.vt", "older\r\n", run1)
	put(t, dir, "restored", "run", "run-1\n", run1)
	put(t, dir, "live", "running", "sleep 600\n", run2)
	if _, err := Settle(dir, run3.Started); err != nil {
		t.Fatal(err)
	}
	if got := readLine(filepath.Join(dir, "restored", "run")); got != "" {
		t.Errorf("the older generation's run was kept for a newer command: %q", got)
	}
	put(t, dir, "live", "running", "sleep 600\n", run3)
	put(t, dir, "live", "run", "run-3\n", run3)
	if _, err := Settle(dir, run3.Started.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := readLine(filepath.Join(dir, "restored", "run")); got != "run-3" {
		t.Errorf("restored/run = %q", got)
	}
}

// The same for a late note that does not say when its run began.
func TestGuardLateNoteWithoutAStartVouchesForNothing(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "blocks", "b")
	os.MkdirAll(dir, 0o700)
	res := ranFor("k9s", run2.Started.Add(-3*time.Hour), 0)
	res.Run = run1.Instance
	NoteServerEnd(root, run1.Instance, time.Time{}, run2.Started.Add(50*time.Millisecond))
	if ok, _ := DefaultGuard.Allow(dir, res, run2, 1); ok {
		t.Error("a named state was vouched for by a late note")
	}
	os.Remove(ledgerPath(dir))
	res.Run = ""
	if ok, _ := DefaultGuard.Allow(dir, res, run2, 1); ok {
		t.Error("an unnamed state was vouched for by a late note without a start")
	}
}
