//go:build e2e

package e2e

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const divider = "restored by rex-restore"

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
	// The commands here run for seconds, not minutes, before the server is
	// killed. Lower the bar for "the server outlived the command's start".
	// The wait before an auto-run is long enough for the test to press a key
	// in it.
	h.write("rc-extra.zsh", "export REXRESTORE_MIN_UPTIME=2 REXRESTORE_AUTO_DELAY=8\n")
	h.start()
	h.startDaemon()

	hold := h.newPane("hold", "zdot")
	cancel := h.newPane("cancel", "zdot")
	auto := h.newPane("auto", "zdot")
	loop := h.newPane("loop", "zdot")
	plain := h.newPane("plain", "zdot-plain")

	hold.run("cd sub")
	hold.run("seq 1 300; echo MARK-$((40+2))")
	hold.waitScreen("MARK-42")
	hold.run("e2e-hold a")
	auto.run("e2e-auto b")
	cancel.run("e2e-auto c")
	loop.run("while :; do date +TICK-%s; sleep 0.2; done")
	plain.run("echo PLAIN-$((50+5))")

	var mux *pane
	if h.startTmux("e2e") {
		mux = h.newPane("mux", "zdot")
		mux.run("tmux -S " + h.tmux + " attach -t e2e")
		mux.waitProgram("tmux")
	}

	hold.waitProgram("sleep")
	auto.waitProgram("sleep")
	cancel.waitProgram("sleep")
	h.waitFor("the first runs to be noted", 10*time.Second, func() bool { return len(h.ranLog()) == 3 })
	h.waitFor("the hold pane's output to be saved", 20*time.Second, func() bool { return hold.saved("MARK-42") })
	h.waitFor("the loop pane to be saved by the daemon", 20*time.Second, func() bool { return loop.saved("TICK-") })
	// A pane without a hook is saved by the daemon's sweep alone.
	h.waitFor("the pane without a hook to be saved", 40*time.Second, func() bool { return plain.saved("PLAIN-55") })
	// Let the loop pane be captured a few more times, so the last capture is
	// a steady-state one.
	time.Sleep(3 * time.Second)

	killed := h.crash()
	h.start()

	t.Run("a key during the wait stops an auto command", func(t *testing.T) {
		defer h.in(t)()
		defer cancel.show(t)
		cancel.waitScreen("any key cancels")
		h.mustRex("send", "-b", cancel.block, "x")
		// A letter is the start of a line of the user's own: the command
		// makes room for it and waits in the history.
		h.waitFor("the key to start a line of its own", 10*time.Second, func() bool {
			screen := cancel.screen()
			if !strings.Contains(screen, "was running: e2e-auto c") {
				return false
			}
			for _, l := range strings.Split(screen, "\n") {
				if strings.TrimSpace(l) == strings.TrimSpace(prompt)+" x" {
					return true
				}
			}
			return false
		})
		time.Sleep(9 * time.Second) // longer than the wait
		if n := count(h.ranLog(), "e2e-auto_c"); n != 1 {
			t.Errorf("e2e-auto c ran %d times, want 1", n)
		}
		if data, _ := os.ReadFile(filepath.Join(cancel.dir(), "declined")); strings.TrimSpace(string(data)) != "e2e-auto c" {
			t.Errorf("the refusal was not noted: %q", data)
		}
	})

	t.Run("output and directory come back, once", func(t *testing.T) {
		defer h.in(t)()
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
		defer h.in(t)()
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
		defer h.in(t)()
		h.waitFor("e2e-auto to run again", 30*time.Second, func() bool { return count(h.ranLog(), "e2e-auto_b") == 2 })
		auto.waitProgram("sleep")
		if n := strings.Count(auto.screen(), divider); n != 1 {
			t.Errorf("%d dividers, want 1", n)
		}
	})

	t.Run("a busy pane loses little", func(t *testing.T) {
		defer h.in(t)()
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
		defer h.in(t)()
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
			defer h.in(t)()
			defer mux.show(t)
			mux.waitProgram("tmux")
		})
	}

	t.Run("a shell that replaces itself does not replay again", func(t *testing.T) {
		defer h.in(t)()
		hold.key("ctrl+u")
		hold.run(" print REPLACED-$((60+6)); exec zsh")
		hold.waitScreen("REPLACED-66")
		hold.waitPrompt()
		if n := strings.Count(hold.screen(), divider); n != 1 {
			t.Errorf("%d dividers after exec zsh, want 1", n)
		}
	})

	t.Run("a clean restart replays too, with one divider", func(t *testing.T) {
		defer h.in(t)()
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

// TestGuardHoldsQuickDeath: a command whose server died seconds after it
// started is not started again by itself, and the offer survives a second
// restart during which the user did nothing.
func TestGuardHoldsQuickDeath(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.startDaemon()
	p := h.newPane("guard", "zdot")
	p.run("e2e-auto g")
	p.waitProgram("sleep")
	h.waitFor("the first run to be noted", 10*time.Second, func() bool { return len(h.ranLog()) == 1 })

	offered := func(when string) {
		t.Helper()
		p.waitPrompt()
		h.waitFor("the command to be at the prompt "+when, 15*time.Second, func() bool {
			return strings.HasPrefix(strings.TrimSpace(p.lastLine()), strings.TrimSpace(prompt)+" e2e-auto g")
		})
		time.Sleep(3 * time.Second) // longer than the wait before an auto-run
		if n := count(h.ranLog(), "e2e-auto_g"); n != 1 {
			t.Fatalf("%s: e2e-auto g ran %d times, want 1", when, n)
		}
	}

	h.crash()
	h.start()
	offered("after the first restart")
	if !strings.Contains(p.screen(), "not started automatically") {
		t.Errorf("no reason shown:\n%s", tail(p.screen()))
	}

	// The user does nothing, and the server dies again.
	h.crash()
	h.start()
	offered("after the second restart")

	// Enter runs it, and the offer is then spent.
	p.key("enter")
	h.waitFor("the command to run on Enter", 10*time.Second, func() bool { return count(h.ranLog(), "e2e-auto_g") == 2 })
	if _, err := os.Stat(filepath.Join(p.dir(), "pending")); !os.IsNotExist(err) {
		t.Error("the offer was kept after the user ran it")
	}
}

// TestStandsBackWhenRexResumes: Rex itself starts a program again in a pane
// (here through a detect rule). The command rex-restore saved for that pane must
// not run a second time when the resumed program ends.
func TestStandsBackWhenRexResumes(t *testing.T) {
	h := newHarness(t)
	h.write("init.lua", `rex.set("resume.trust.sleeper", { command = { "sleep", "600" }, detect = true })`+"\n")
	h.write("policy", "auto sleep\n")
	// The wait before rex-restore's own run is far longer than the time Rex is
	// given to resume: a program in the foreground within that time was
	// started by Rex, not by rex-restore.
	h.write("rc-extra.zsh", "export REXRESTORE_MIN_UPTIME=2 REXRESTORE_AUTO_DELAY=40\n")
	h.start()
	h.startDaemon()
	p := h.newPane("resumed", "zdot")
	p.run("sleep 600")
	p.waitProgram("sleep")
	time.Sleep(4 * time.Second) // outlive REXRESTORE_MIN_UPTIME, and let Rex detect it

	h.crash()
	h.start()
	// Rex runs the program again by itself; the shell never shows a prompt.
	h.waitFor("Rex to resume the program", 15*time.Second, func() bool { return p.program() == "sleep" })
	if strings.Contains(p.screen(), "any key cancels") {
		t.Fatal("rex-restore started its own countdown in a pane Rex resumed")
	}
	time.Sleep(7 * time.Second) // long enough to count as a resume that worked
	p.key("ctrl+c")
	p.waitPrompt()
	time.Sleep(2 * time.Second)
	// With a wait this long, a command about to run by itself would be
	// showing its countdown now.
	if strings.Contains(p.screen(), "any key cancels") {
		t.Fatal("after the resumed program ended, the saved command is about to run again")
	}
	if got := p.program(); got != "zsh" {
		t.Errorf("after the resumed program ended, %s is running", got)
	}
	if line := strings.TrimSpace(p.lastLine()); line != strings.TrimSpace(prompt) {
		t.Errorf("something was put at the prompt: %q", line)
	}
}

// TestAliases: a command typed through an alias is matched by what the alias
// stood for, and runs by itself only while the alias still stands for it.
func TestAliases(t *testing.T) {
	h := newHarness(t)
	h.write("rc-extra.zsh", "export REXRESTORE_MIN_UPTIME=2 REXRESTORE_AUTO_DELAY=1\nalias eb='e2e-auto'\n")
	h.start()
	h.startDaemon()
	kept := h.newPane("kept", "zdot")
	gone := h.newPane("gone", "zdot")
	kept.run("eb y")
	gone.run("alias ea='e2e-auto'") // for this shell only
	gone.waitPrompt()
	gone.run("ea z")
	kept.waitProgram("sleep")
	gone.waitProgram("sleep")
	h.waitFor("the first runs to be noted", 10*time.Second, func() bool { return len(h.ranLog()) == 2 })
	if data, _ := os.ReadFile(filepath.Join(kept.dir(), "live", "running")); string(data) != "eb y\ne2e-auto y\n" {
		t.Fatalf("recorded command = %q", data)
	}
	time.Sleep(3 * time.Second) // outlive REXRESTORE_MIN_UPTIME

	h.crash()
	h.start()

	h.waitFor("the command behind a lasting alias to run again", 20*time.Second, func() bool {
		return count(h.ranLog(), "e2e-auto_y") == 2
	})
	gone.waitPrompt()
	h.waitFor("the other command to be at the prompt", 15*time.Second, func() bool {
		return strings.HasPrefix(strings.TrimSpace(gone.lastLine()), strings.TrimSpace(prompt)+" ea z")
	})
	if !strings.Contains(gone.screen(), "the alias in this line has changed") {
		t.Errorf("no reason shown:\n%s", tail(gone.screen()))
	}
	time.Sleep(3 * time.Second)
	if n := count(h.ranLog(), "e2e-auto_z"); n != 1 {
		t.Errorf("a command whose alias is gone ran %d times, want 1", n)
	}
}

// TestEnvironment: variables a pane set for itself are back before a command
// runs again, also where a startup file sets the same name, and also after a
// second restart. Nothing in a value is run. A pane that cannot get a
// variable back does not run its command by itself.
func TestEnvironment(t *testing.T) {
	h := newHarness(t)
	h.write("policy", "auto e2e-env\n")
	h.write("rc-extra.zsh", "export REXRESTORE_MIN_UPTIME=2 REXRESTORE_AUTO_DELAY=1\n")
	h.write("rc-after.zsh", "export AWS_REGION=from-zshrc\n")
	h.write("kube", "x\n")
	h.start()
	h.startDaemon()
	a := h.newPane("a", "zdot")
	b := h.newPane("b", "zdot")
	evil := "x $(touch $E2E_DIR/pwned) `touch $E2E_DIR/pwned`"
	a.run("export AWS_PROFILE='" + evil + "' AWS_REGION=mine")
	b.run("export KUBECONFIG=$E2E_DIR/kube")
	a.waitPrompt()
	b.waitPrompt()
	saved := func(p *pane, name string) func() bool {
		return func() bool {
			data, _ := os.ReadFile(filepath.Join(p.dir(), "live", "env"))
			return strings.Contains(string(data), name+"=")
		}
	}
	h.waitFor("pane a's variables to be saved", 10*time.Second, saved(a, "AWS_PROFILE"))
	h.waitFor("pane b's variable to be saved", 10*time.Second, saved(b, "KUBECONFIG"))
	if data, _ := os.ReadFile(filepath.Join(a.dir(), "live", "env")); strings.Contains(string(data), "from-zshrc") {
		t.Errorf("a value from the startup file was saved:\n%s", data)
	}
	// Pane c starts its command in a directory that will be gone.
	c := h.newPane("c", "zdot")
	c.run("mkdir $E2E_DIR/gone && cd $E2E_DIR/gone")
	c.waitPrompt()
	a.run("e2e-env a")
	b.run("e2e-env b")
	c.run("e2e-env c")
	a.waitProgram("sleep")
	b.waitProgram("sleep")
	c.waitProgram("sleep")
	time.Sleep(3 * time.Second) // outlive REXRESTORE_MIN_UPTIME
	if err := os.Remove(filepath.Join(h.dir, "kube")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(h.dir, "gone")); err != nil {
		t.Fatal(err)
	}
	want := "a profile=[" + evil + "] region=[mine] kube=[]"

	// Pane b lost its KUBECONFIG file. At the restart where that is found
	// the reason is shown; at the one after, nothing says so any more, and
	// the command is still not run.
	notes := map[int]string{2: "KUBECONFIG names no file", 3: "not run since"}
	bRan := "b profile=[] region=[from-zshrc] kube=[" + filepath.Join(h.dir, "kube") + "]"
	for n := 2; n <= 3; n++ {
		h.crash()
		h.start()
		h.waitFor(fmt.Sprintf("pane a's command to run again (start %d)", n), 25*time.Second, func() bool {
			return count(h.lines("env.log"), want) == n
		})
		a.waitProgram("sleep")
		b.waitPrompt()
		h.waitFor(fmt.Sprintf("pane b's command to be at the prompt (start %d)", n), 15*time.Second, func() bool {
			return strings.HasPrefix(strings.TrimSpace(b.lastLine()), strings.TrimSpace(prompt)+" e2e-env b")
		})
		h.waitFor(fmt.Sprintf("pane b's reason (start %d)", n), 10*time.Second, func() bool {
			return strings.Contains(b.screen(), notes[n])
		})
		c.waitPrompt()
		h.waitFor(fmt.Sprintf("pane c's command to be at the prompt (start %d)", n), 15*time.Second, func() bool {
			return strings.HasPrefix(strings.TrimSpace(c.lastLine()), strings.TrimSpace(prompt)+" e2e-env c")
		})
		h.waitFor(fmt.Sprintf("pane c's reason (start %d)", n), 10*time.Second, func() bool {
			return strings.Contains(c.screen(), "not started automatically: its directory")
		})
		time.Sleep(3 * time.Second)
		if c := count(h.lines("env.log"), bRan); c != 1 {
			t.Fatalf("start %d: pane b's command ran %d times, want 1:\n%s", n, c, strings.Join(h.lines("env.log"), "\n"))
		}
		if n := count(h.lines("env.log"), "c profile=[] region=[from-zshrc] kube=[]"); n != 1 {
			t.Fatalf("pane c's command ran %d times, want 1: it has lost its directory", n)
		}
	}
	if !strings.Contains(b.screen(), "rex-restore: not restored: KUBECONFIG names no file") {
		t.Errorf("the lost variable was not named in the pane:\n%s", tail(b.screen()))
	}
	if _, err := os.Stat(filepath.Join(h.dir, "pwned")); err == nil {
		t.Error("something in a saved value was run")
	}
}

//go:embed testdata/standin/main.go
var standinSource string

// TestReporterMakesRexResumeAnAgent: Rex 1.0.1 has a rule for Codex but
// Codex does not report itself. With "rex-restore report" as its hook, Rex holds
// a trusted record and runs "codex resume <id>" after a crash, and rex-restore
// stands back.
//
// The agent is a stand-in built from testdata/standin; the real Codex is not
// started by any test.
func TestReporterMakesRexResumeAnAgent(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("SKIP: building the stand-in agent needs go")
	}
	h := newHarness(t)
	src := filepath.Join(h.dir, "standin.go")
	h.write("standin.go", standinSource)
	build := exec.Command("go", "build", "-o", filepath.Join(h.dir, "bin", "codex"), src)
	build.Dir = h.dir
	build.Env = append(os.Environ(), "GOCACHE="+filepath.Join(h.dir, "gocache"), "GO111MODULE=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the stand-in: %v\n%s", err, out)
	}
	const session = "0199a1b2-c3d4-7e5f-8a6b-0123456789ab"
	h.write("rc-extra.zsh", "export E2E_SESSION="+session+" REXRESTORE_AUTO_DELAY=40\n")
	h.start()
	h.startDaemon()
	p := h.newPane("agent", "zdot")
	p.run("codex")
	p.waitScreen("STANDIN READY " + session)
	if strings.Contains(p.screen(), "HOOK FAILED") {
		t.Fatalf("the reporter failed:\n%s", tail(p.screen()))
	}

	var recs struct {
		Records []map[string]any `json:"records"`
	}
	h.waitFor("Rex to hold a resume record", 10*time.Second, func() bool {
		out, err := h.rex("block", "call", "-b", p.block, "program_resume_records", "{}")
		return err == nil && json.Unmarshal([]byte(out), &recs) == nil && len(recs.Records) > 0
	})
	rec, _ := json.Marshal(recs.Records)
	t.Logf("resume records: %s", rec)
	if len(recs.Records) != 1 || recs.Records[0]["trusted"] != true {
		t.Fatalf("want one trusted record, got %s", rec)
	}
	time.Sleep(3 * time.Second)

	h.crash()
	h.start()
	h.waitFor("Rex to run the resume command", 20*time.Second, func() bool {
		return count(h.lines("agent.log"), "codex resume "+session) == 1
	})
	p.waitScreen("STANDIN READY " + session)
	if strings.Contains(p.screen(), "any key cancels") {
		t.Error("rex-restore started a countdown in a pane Rex resumed")
	}
	// The resumed agent reports again, as the protocol asks.
	h.waitFor("the resumed agent to have a record again", 10*time.Second, func() bool {
		out, err := h.rex("block", "call", "-b", p.block, "program_resume_records", "{}")
		return err == nil && json.Unmarshal([]byte(out), &recs) == nil && len(recs.Records) == 1
	})

	// Once it has run for a while and ends, rex-restore offers nothing more.
	time.Sleep(7 * time.Second)
	p.key("ctrl+c")
	p.waitPrompt()
	if line := strings.TrimSpace(p.lastLine()); line != strings.TrimSpace(prompt) {
		t.Errorf("something was put at the prompt after the agent ended: %q", line)
	}
	if n := len(h.lines("agent.log")); n != 2 {
		t.Errorf("the agent started %d times, want 2:\n%s", n, strings.Join(h.lines("agent.log"), "\n"))
	}
}

// TestAgentRexDoesNotResume: an agent without a record (no reporter) is not
// brought back by Rex. rex-restore then puts the agent's own way to continue at
// the prompt, and does not run it.
func TestAgentRexDoesNotResume(t *testing.T) {
	h := newHarness(t)
	// A program called "opencode" that reports nothing.
	h.write("bin/opencode", "#!/bin/sh\necho \"opencode $*\" >> \"$E2E_DIR/agent.log\"\nexec sleep 600\n")
	if err := os.Chmod(filepath.Join(h.dir, "bin", "opencode"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.startDaemon()
	p := h.newPane("agent", "zdot")
	p.run("opencode .")
	p.waitProgram("sleep")
	time.Sleep(3 * time.Second)

	h.crash()
	h.start()
	p.waitPrompt()
	h.waitFor("the way back to be at the prompt", 15*time.Second, func() bool {
		return strings.TrimSpace(p.lastLine()) == strings.TrimSpace(prompt)+" opencode --continue"
	})
	if !strings.Contains(p.screen(), "Rex did not resume this program") {
		t.Errorf("no explanation shown:\n%s", tail(p.screen()))
	}
	time.Sleep(3 * time.Second)
	if n := len(h.lines("agent.log")); n != 1 {
		t.Errorf("the agent started %d times, want 1", n)
	}
}

// TestBash: a pane whose shell is bash gets its output, directory and
// variables back. Its command runs again by itself where bash can show it
// first (4.0 and later), and is offered again after a second crash, which
// shows that a command started that way is recorded like one the user
// typed. bash 3.2 puts it in the history, one Up arrow away, and never runs
// it.
func TestBash(t *testing.T) {
	for _, bash := range bashes() {
		t.Run(bash, func(t *testing.T) {
			major, err := exec.Command(bash, "-c", "echo ${BASH_VERSINFO[0]}").Output()
			if err != nil {
				t.Skip(err)
			}
			fills := strings.TrimSpace(string(major)) >= "4"
			h := newHarness(t)
			h.write("policy", "auto e2e-env\n")
			h.write("rc-extra.zsh", "export REXRESTORE_MIN_UPTIME=2 REXRESTORE_AUTO_DELAY=1 REXRESTORE_MAX_STARTS=9\n")
			h.useBash(bash)
			h.start()
			h.startDaemon()
			p := h.newPane("b", "")
			defer func() {
				if t.Failed() {
					t.Logf("the pane at the end:\n%s\nenv.log:\n%s", p.screen(), strings.Join(h.lines("env.log"), "\n"))
					ls, _ := exec.Command("/bin/ls", "-lTaR", p.dir(), filepath.Join(h.dir, "rk")).CombinedOutput()
					t.Logf("state:\n%s", ls)
				}
			}()
			p.run("cd sub && export AWS_PROFILE=dev && echo MARK-$((40+2))")
			p.waitPrompt()
			h.waitFor("the variable to be saved", 10*time.Second, func() bool {
				data, _ := os.ReadFile(filepath.Join(p.dir(), "live", "env"))
				return strings.Contains(string(data), "AWS_PROFILE=dev")
			})
			p.run("e2e-env b")
			p.waitProgram("sleep")
			h.waitFor("the command to be recorded", 5*time.Second, func() bool {
				data, _ := os.ReadFile(filepath.Join(p.dir(), "live", "running"))
				return strings.TrimSpace(string(data)) == "e2e-env b"
			})
			want := "b profile=[dev] region=[] kube=[]"
			time.Sleep(3 * time.Second) // outlive REXRESTORE_MIN_UPTIME

			h.crash()
			h.start()
			if !fills {
				p.waitPrompt()
				p.waitScreen("rex-restore: was running: e2e-env b (the Up arrow brings it back)")
				time.Sleep(3 * time.Second)
				if n := count(h.lines("env.log"), want); n != 1 {
					t.Fatalf("the command ran %d times before anyone asked, want 1", n)
				}
				p.key("up")
				p.key("enter")
			}
			h.waitFor("the command to run again", 25*time.Second, func() bool { return count(h.lines("env.log"), want) == 2 })
			p.waitProgram("sleep")
			if !strings.Contains(p.screen(), "MARK-42") {
				t.Errorf("the output from before the crash is not back:\n%s", tail(p.screen()))
			}
			if cwd := p.foreground().Cwd; !sameDir(cwd, filepath.Join(h.dir, "work", "sub")) {
				t.Errorf("the command runs in %s, want work/sub", cwd)
			}
			if !fills {
				return
			}
			// Again, without a key pressed in between: the command bash
			// started by itself was recorded like one the user typed. This
			// time with a long wait, and Ctrl-C during it: the command
			// stays at the prompt and does not run.
			time.Sleep(3 * time.Second)
			h.write("rc-extra.zsh", "export REXRESTORE_MIN_UPTIME=2 REXRESTORE_AUTO_DELAY=30 REXRESTORE_MAX_STARTS=9\n")
			h.crash()
			h.start()
			p.waitScreen("any key cancels")
			p.key("ctrl+c")
			p.waitPrompt()
			h.waitFor("the command to stay at the prompt", 10*time.Second, func() bool {
				return strings.HasPrefix(strings.TrimSpace(p.lastLine()), strings.TrimSpace(prompt)+" e2e-env b")
			})
			if n := count(h.lines("env.log"), want); n != 2 {
				t.Errorf("the command ran %d times, want 2: the wait was cancelled", n)
			}
		})
	}
}

// A pane that is in no window (detached) keeps running, and keeps being
// saved. Only the socket transport sees such a pane: the listing the rex
// command prints leaves it out.
func TestDetachedPaneIsSaved(t *testing.T) {
	if strings.EqualFold(os.Getenv("REXRESTORE_E2E_TRANSPORT"), "cli") {
		t.Skip("SKIP: detached panes are not listed through the rex command")
	}
	h := newHarness(t)
	h.start()
	p := h.newPane("away", "zdot-plain")
	p.run("i=0; while :; do echo TICK-$((i+=1))-; sleep 0.2; done")
	p.waitScreen("TICK-3-")

	var res struct {
		Results []struct {
			Target struct {
				SessionID string `json:"session_id"`
			} `json:"target"`
		} `json:"results"`
	}
	out := h.mustRex("api", "call", "target.resolve", `{"kinds":["session"],"queries":["`+p.block+`"]}`)
	if err := json.Unmarshal([]byte(out), &res); err != nil || len(res.Results) != 1 || res.Results[0].Target.SessionID == "" {
		t.Fatalf("target.resolve: %s", out)
	}
	h.mustRex("api", "call", "session.detach_block", `{"session_id":"`+res.Results[0].Target.SessionID+`","block_id":"`+p.block+`"}`)
	if view := h.mustRex("session", "inspect", res.Results[0].Target.SessionID, "--json"); strings.Contains(view, p.block) {
		t.Fatalf("the pane is still in a window: %s", view)
	}

	// The daemon starts only now, so that it meets the pane detached: it
	// must find it in its first listing, with no event to point at it.
	h.startDaemon()
	tick := regexp.MustCompile(`TICK-(\d+)-`)
	last := func() int {
		data, _ := os.ReadFile(filepath.Join(p.dir(), "live", "scrollback.vt"))
		all := tick.FindAllSubmatch(data, -1)
		if len(all) == 0 {
			return 0
		}
		n, _ := strconv.Atoi(string(all[len(all)-1][1]))
		return n
	}
	h.waitFor("the detached pane to be saved", 20*time.Second, func() bool { return last() > 0 })
	first := last()
	h.waitFor("the detached pane to be saved again", 20*time.Second, func() bool { return last() >= first+10 })
}

// show logs the end of the pane's screen if the test has failed.
func (p *pane) show(t *testing.T) {
	if t.Failed() {
		t.Logf("pane %s shows:\n%s", p.name, tail(p.screen()))
	}
}
