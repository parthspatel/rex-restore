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
	ok, why := DefaultGuard.Allow(dir, ranFor("k9s", run1.Started, 2*time.Hour), run2, 1)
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

func TestGuardWithoutAStampUsesTheNextStart(t *testing.T) {
	g := DefaultGuard
	// Started 20 s before the next server start: it cannot have lived longer.
	quick := ranFor("k9s", run2.Started.Add(-20*time.Second), 0)
	if ok, _ := g.Allow(t.TempDir(), quick, run2, 1); ok {
		t.Error("a command started 20 s before the restart was not held")
	}
	// Started an hour before: nothing says it died quickly.
	slow := ranFor("k9s", run2.Started.Add(-time.Hour), 0)
	if ok, why := g.Allow(t.TempDir(), slow, run2, 1); !ok {
		t.Errorf("held without evidence: %s", why)
	}
	// A stamp older than the command belongs to an earlier command.
	stale := ranFor("k9s", run2.Started.Add(-time.Hour), 0)
	stale.EndedAt = stale.RunningAt.Add(-time.Minute)
	if ok, why := g.Allow(t.TempDir(), stale, run2, 1); !ok {
		t.Errorf("a stale stamp held the command: %s", why)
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
	dir := filepath.Join(t.TempDir(), "gone")
	if ok, _ := DefaultGuard.Allow(dir, ranFor("k9s", run1.Started, time.Hour), run2, 1); ok {
		t.Fatal("allowed without being able to record it")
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
	// "rexkeep replay" notes what it offered.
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
