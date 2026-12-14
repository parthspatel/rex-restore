package replay

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	t0   = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	run1 = Server{Instance: "run-1", Started: t0, APIOK: true}
	run2 = Server{Instance: "run-2", Started: t0.Add(time.Hour), APIOK: true}
	run3 = Server{Instance: "run-3", Started: t0.Add(2 * time.Hour), APIOK: true}
)

// put writes blockDir/gen/name with a modification time during the given run.
func put(t *testing.T, dir, gen, name, content string, during Server) {
	t.Helper()
	p := filepath.Join(dir, gen, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	when := during.Started.Add(time.Minute)
	if err := os.Chtimes(p, when, when); err != nil {
		t.Fatal(err)
	}
}

func read(dir, gen, name string) string {
	data, _ := os.ReadFile(filepath.Join(dir, gen, name))
	return string(data)
}

func run(t *testing.T, dir string, srv Server) (Result, string) {
	t.Helper()
	var out bytes.Buffer
	res, err := Run(dir, srv, &out)
	if err != nil {
		t.Fatal(err)
	}
	return res, out.String()
}

func TestReplayPrintsEarlierRunOnce(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "live", "scrollback.vt", "old output\r\n", run1)
	put(t, dir, "live", "stamp", "2026-12-13 10:01:00\n", run1)
	put(t, dir, "live", "cwd", dir+"\n", run1)
	put(t, dir, "live", "running", "sleep 600\n", run1)

	res, out := run(t, dir, run2)
	if !res.Printed || !strings.Contains(out, "old output") || !strings.Contains(out, Divider+" · saved 2026-12-13 10:01:00") {
		t.Fatalf("first replay: %+v %q", res, out)
	}
	if res.Cwd != dir || res.Running != "sleep 600" {
		t.Errorf("result = %+v", res)
	}
	if exists(filepath.Join(dir, "live")) || read(dir, "restored", "scrollback.vt") != "old output\r\n" {
		t.Error("state not moved to restored/")
	}
	// A second shell start in the same run (exec zsh without the env guard).
	if res, out := run(t, dir, run2); res.Printed || out != "" || res.Running != "" {
		t.Errorf("printed twice in one run: %+v %q", res, out)
	}
}

func TestNoReplayIntoAPaneAlreadyRunning(t *testing.T) {
	// The daemon saved a hookless pane during this run; then a shell with the
	// hook starts in it. Its screen is still there: print nothing.
	dir := t.TempDir()
	put(t, dir, "live", "scrollback.vt", "on screen now\r\n", run2)
	if res, out := run(t, dir, run2); res.Printed || out != "" {
		t.Errorf("replayed the current run: %+v %q", res, out)
	}
	if read(dir, "live", "scrollback.vt") != "on screen now\r\n" {
		t.Error("live/ was disturbed")
	}
}

func TestSecondCrashBeforeAnyCaptureKeepsScrollback(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "live", "scrollback.vt", "precious\r\n", run1)
	put(t, dir, "live", "running", "make watch\n", run1)
	run(t, dir, run2)
	// Run 2: the first prompt wrote cwd, but no capture landed before the crash.
	put(t, dir, "live", "cwd", "/tmp\n", run2)

	res, out := run(t, dir, run3)
	if !res.Printed || !strings.Contains(out, "precious") {
		t.Fatalf("scrollback lost: %+v %q", res, out)
	}
	if res.Cwd != "/tmp" {
		t.Errorf("cwd = %q, want the newer one", res.Cwd)
	}
	if res.Running != "" {
		t.Errorf("running = %q, want none: nothing was in flight in run 2", res.Running)
	}
	if exists(filepath.Join(dir, "live")) {
		t.Error("stale live/ left behind")
	}
}

func TestCrashWhilePrintingKeepsStateForNextRun(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "live", "scrollback.vt", "precious\r\n", run1)
	if _, err := Run(dir, run2, failingWriter{}); err != nil {
		t.Fatal(err)
	}
	if _, out := run(t, dir, run2); out != "" {
		t.Error("printed again in the same run")
	}
	if res, out := run(t, dir, run3); !res.Printed || !strings.Contains(out, "precious") {
		t.Errorf("next run lost it: %q", out)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestUntestedAPIShelvesWithoutPrinting(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "live", "scrollback.vt", "precious\r\n", run1)
	untested := run2
	untested.APIOK = false
	if res, out := run(t, dir, untested); res.Printed || out != "" {
		t.Errorf("printed on an untested API: %q", out)
	}
	if exists(filepath.Join(dir, "live")) {
		t.Error("live/ left where the first prompt's capture would overwrite it")
	}
	// The user allows it and the shell starts again in the same run.
	if res, out := run(t, dir, run2); !res.Printed || !strings.Contains(out, "precious") {
		t.Errorf("not replayed once allowed: %q", out)
	}
}

func TestAdoptsOrphanedClaim(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "claimed.999999", "scrollback.vt", "orphan\r\n", run1) // no such pid
	if res, out := run(t, dir, run2); !res.Printed || !strings.Contains(out, "orphan") {
		t.Errorf("orphaned claim not adopted: %q", out)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "claimed.*")); len(m) != 0 {
		t.Error("claim left behind")
	}
}

func TestPending(t *testing.T) {
	dir := t.TempDir()
	if Pending(dir, run2) {
		t.Error("empty block is pending")
	}
	put(t, dir, "live", "scrollback.vt", "x\r\n", run1)
	if !Pending(dir, run2) {
		t.Error("stale live/ is not pending")
	}
	run(t, dir, run2)
	if Pending(dir, run2) {
		t.Error("still pending after the replay")
	}
	if !Pending(dir, run3) {
		t.Error("restored/ from an earlier run is not pending in the next")
	}
	put(t, dir, "live", "cwd", "/\n", run3)
	if !Pending(dir, run3) {
		t.Error("a fresh live/ without a replay hides the pending restored/")
	}
}

func TestNothingSaved(t *testing.T) {
	dir := t.TempDir()
	if res, out := run(t, dir, run2); res != (Result{}) || out != "" {
		t.Errorf("%+v %q", res, out)
	}
	// Only a directory and a command, no scrollback: still restore those.
	put(t, dir, "live", "cwd", dir+"\n", run1)
	put(t, dir, "live", "running", "k9s\n", run1)
	res, out := run(t, dir, run2)
	if res.Printed || out != "" || res.Cwd != dir || res.Running != "k9s" {
		t.Errorf("%+v %q", res, out)
	}
}

// From a review: a saved directory that is gone is reported, so that no
// command is started by itself somewhere else.
func TestALostDirectoryIsReported(t *testing.T) {
	dir := t.TempDir()
	gone := filepath.Join(t.TempDir(), "gone")
	put(t, dir, "live", "cwd", gone+"\n", run1)
	put(t, dir, "live", "running", "just dev\n", run1)
	res, _ := run(t, dir, run2)
	if res.Cwd != "" || res.CwdLost != gone {
		t.Errorf("Cwd=%q CwdLost=%q", res.Cwd, res.CwdLost)
	}
	dir = t.TempDir()
	here := t.TempDir()
	put(t, dir, "live", "cwd", here+"\n", run1)
	if res, _ := run(t, dir, run2); res.Cwd != here || res.CwdLost != "" {
		t.Errorf("Cwd=%q CwdLost=%q", res.Cwd, res.CwdLost)
	}
}
