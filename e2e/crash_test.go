//go:build e2e

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const divider = "restored by rexkeep"

var tick = regexp.MustCompile(`TICK-(\d+)`)

func count(list []string, want string) int {
	n := 0
	for _, s := range list {
		if s == want {
			n++
		}
	}
	return n
}

// TestCrashRestore sets up panes in different states, kills the server and
// checks each pane after the restart. The cases share one server because a
// restart restores every pane at once.
func TestCrashRestore(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.startDaemon()

	hold := h.newPane("hold", "zdot")
	auto := h.newPane("auto", "zdot")
	loop := h.newPane("loop", "zdot")
	plain := h.newPane("plain", "zdot-plain")

	hold.run("cd sub")
	hold.run("seq 1 300; echo MARK-$((40+2))")
	hold.waitScreen("MARK-42")
	hold.run("e2e-hold a")
	auto.run("e2e-auto b")
	loop.run("while :; do date +TICK-%s; sleep 0.2; done")
	plain.run("echo PLAIN-$((50+5))")

	var mux *pane
	if _, err := exec.LookPath("tmux"); err == nil {
		h.tmux = "rk-e2e-" + strconv.Itoa(os.Getpid())
		if out, err := exec.Command("tmux", "-L", h.tmux, "-f", "/dev/null", "new-session", "-d", "-s", "e2e").CombinedOutput(); err != nil {
			t.Fatalf("starting a private tmux server: %v: %s", err, out)
		}
		mux = h.newPane("mux", "zdot")
		mux.run("tmux -L " + h.tmux + " attach -t e2e")
		mux.waitProgram("tmux")
	}

	hold.waitProgram("sleep")
	auto.waitProgram("sleep")
	h.waitFor("the first runs to be noted", 10*time.Second, func() bool { return len(h.ranLog()) == 2 })
	h.waitFor("the hold pane's output to be saved", 20*time.Second, func() bool { return hold.saved("MARK-42") })
	h.waitFor("the loop pane to be saved by the daemon", 20*time.Second, func() bool { return loop.saved("TICK-") })
	// A pane without a hook is saved by the daemon's sweep alone.
	h.waitFor("the pane without a hook to be saved", 40*time.Second, func() bool { return plain.saved("PLAIN-55") })
	// Let the loop pane be captured a few more times, so the last capture is
	// a steady-state one.
	time.Sleep(3 * time.Second)

	killed := h.crash()
	h.start()

	t.Run("output and directory come back, once", func(t *testing.T) {
		hold.waitPrompt()
		screen := hold.screen()
		if !strings.Contains(screen, "MARK-42") {
			t.Errorf("earlier output is missing:\n%s", tail(screen))
		}
		if n := strings.Count(screen, divider); n != 1 {
			t.Errorf("%d dividers, want 1", n)
		}
		if cwd, want := hold.foreground().Cwd, filepath.Join(h.dir, "work", "sub"); !sameDir(cwd, want) {
			t.Errorf("directory = %s, want %s", cwd, want)
		}
	})

	t.Run("a running command is put at the prompt, not run", func(t *testing.T) {
		hold.waitPrompt()
		h.waitFor("the command to appear at the prompt", 10*time.Second, func() bool {
			return strings.TrimSpace(hold.lastLine()) == strings.TrimSpace(prompt)+" e2e-hold a"
		})
		time.Sleep(time.Second)
		if n := count(h.ranLog(), "e2e-hold_a"); n != 1 {
			t.Errorf("e2e-hold ran %d times, want 1 (before the crash only)", n)
		}
		if got := hold.program(); got != "zsh" {
			t.Errorf("foreground = %s, want the shell", got)
		}
	})

	t.Run("an auto command runs again by itself", func(t *testing.T) {
		h.waitFor("e2e-auto to run again", 30*time.Second, func() bool { return count(h.ranLog(), "e2e-auto_b") == 2 })
		auto.waitProgram("sleep")
		if n := strings.Count(auto.screen(), divider); n != 1 {
			t.Errorf("%d dividers, want 1", n)
		}
	})

	t.Run("a busy pane loses little", func(t *testing.T) {
		loop.waitPrompt()
		screen := loop.screen()
		at := strings.Index(screen, divider)
		if at < 0 {
			t.Fatalf("nothing replayed:\n%s", tail(screen))
		}
		ticks := tick.FindAllStringSubmatch(screen[:at], -1)
		if len(ticks) == 0 {
			t.Fatal("no output above the divider")
		}
		last, _ := strconv.ParseInt(ticks[len(ticks)-1][1], 10, 64)
		lost := killed.Sub(time.Unix(last, 0))
		t.Logf("lost about %.1f s of output (the stamp has one-second resolution)", lost.Seconds())
		if lost > 4*time.Second {
			t.Errorf("lost %v of output, want under 4 s", lost)
		}
		if !strings.HasPrefix(strings.TrimSpace(loop.lastLine()), strings.TrimSpace(prompt)+" while") {
			t.Errorf("the loop was not put back at the prompt: %q", loop.lastLine())
		}
	})

	t.Run("a pane without a hook is left alone", func(t *testing.T) {
		plain.waitPrompt()
		if strings.Contains(plain.screen(), divider) {
			t.Error("something was replayed into a pane that has no hook")
		}
		data, _ := os.ReadFile(filepath.Join(plain.dir(), "live", "scrollback.vt"))
		data2, _ := os.ReadFile(filepath.Join(plain.dir(), "restored", "scrollback.vt"))
		if !strings.Contains(string(data)+string(data2), "PLAIN-55") {
			t.Error("its saved output is gone")
		}
	})

	if mux != nil {
		t.Run("a tmux session is attached again", func(t *testing.T) {
			mux.waitProgram("tmux")
		})
	}

	t.Run("a shell that replaces itself does not replay again", func(t *testing.T) {
		hold.key("ctrl+u")
		hold.run(" print REPLACED-$((60+6)); exec zsh")
		hold.waitScreen("REPLACED-66")
		hold.waitPrompt()
		if n := strings.Count(hold.screen(), divider); n != 1 {
			t.Errorf("%d dividers after exec zsh, want 1", n)
		}
	})

	t.Run("a clean restart replays too, with one divider", func(t *testing.T) {
		hold.run("echo CLEAN-$((70+7))")
		h.waitFor("the new output to be saved", 20*time.Second, func() bool { return hold.saved("CLEAN-77") })
		h.stop()
		h.start()
		hold.waitPrompt()
		screen := hold.screen()
		if !strings.Contains(screen, "CLEAN-77") || !strings.Contains(screen, "MARK-42") {
			t.Errorf("output is missing after a clean restart:\n%s", tail(screen))
		}
		if n := strings.Count(screen, divider); n != 1 {
			t.Errorf("%d dividers, want 1", n)
		}
		if strings.TrimSpace(hold.lastLine()) != strings.TrimSpace(prompt) {
			t.Errorf("something is at the prompt though nothing was running: %q", hold.lastLine())
		}
	})
}

func tail(screen string) string {
	lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-8):], "\n")
}

// sameDir compares two paths after resolving symlinks (/tmp is one on macOS).
func sameDir(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 != nil || err2 != nil {
		return a == b
	}
	return ra == rb
}
