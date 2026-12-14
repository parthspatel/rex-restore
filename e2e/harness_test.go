//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"rex-restore/internal/daemon"
	"rex-restore/internal/rexcli"
)

const prompt = "e2e% "

// harness owns one throwaway Rex server and everything it needs. Nothing in
// it can reach another server: every client call names the harness socket
// and never starts a server, and the only process ever signalled is one the
// harness started.
type harness struct {
	t       *testing.T
	dir     string
	sock    string
	rexBin  string
	keepBin string
	env     []string
	server  *exec.Cmd
	daemon  *exec.Cmd
	tmux    string // socket of the private tmux server, if one was started
	shell   string // the panes' shell when it is not zsh; see useBash
}

// passEnv are the only variables of the caller that reach the server, its
// panes and the client calls. In particular nothing that names another Rex
// server or changes rex-restore's behaviour gets through. SHELL is not passed: the
// panes always run zsh, whatever the caller's login shell is.
var passEnv = []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "TERM", "TMPDIR", "__NIX_DARWIN_SET_ENVIRONMENT_DONE"}

func newHarness(t *testing.T) *harness {
	t.Helper()
	var rexBin string
	if p := os.Getenv("REXRESTORE_E2E_REX"); p != "" {
		rexBin = p
	} else if c, err := rexcli.New(); err == nil {
		rexBin = c.Bin
	}
	if st, err := os.Stat(rexBin); err != nil || st.IsDir() {
		t.Skip("SKIP: no rex binary found; set REXRESTORE_E2E_REX")
	}
	// Not t.TempDir(): macOS temp paths are too long for a socket address.
	dir, err := os.MkdirTemp("/tmp", "rk-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, dir: dir, sock: filepath.Join(dir, "s.sock"), rexBin: rexBin}
	t.Cleanup(h.cleanup)
	for _, d := range []string{"state", "zdot", "zdot-plain", "rk", "bin", "work/sub", "gocache"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	h.write("init.lua", "")
	h.write("ran.log", "")
	h.write("policy", "auto e2e-auto\n")

	for _, name := range passEnv {
		if v, ok := os.LookupEnv(name); ok {
			h.env = append(h.env, name+"="+v)
		}
	}
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("SKIP: zsh not found")
	}
	h.env = append(h.env,
		"SHELL="+zsh,
		"ZDOTDIR="+filepath.Join(dir, "zdot"),
		"REXRESTORE_SERVER="+h.addr(),
		"REXRESTORE_STATE_DIR="+filepath.Join(dir, "rk"),
		"REXRESTORE_REX="+rexBin,
		"REXRESTORE_POLICY="+filepath.Join(dir, "policy"),
		"E2E_DIR="+dir,
		// "cli" makes rex-restore run rex for every question, as it does when
		// the server has no local socket; otherwise it uses the socket.
		"REXRESTORE_TRANSPORT="+os.Getenv("REXRESTORE_E2E_TRANSPORT"),
	)

	h.keepBin = os.Getenv("REXRESTORE_E2E_BIN")
	if h.keepBin == "" {
		h.keepBin = filepath.Join(dir, "bin", "rex-restore")
		build := exec.Command("go", "build", "-o", h.keepBin, "rex-restore/cmd/rex-restore")
		build.Env = append(os.Environ(), "GOCACHE="+filepath.Join(dir, "gocache"), "GOFLAGS=-modcacherw")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("building rex-restore: %v\n%s", err, out)
		}
	}
	hook, err := exec.Command(h.keepBin, "hook", "zsh").Output()
	if err != nil {
		t.Fatalf("rex-restore hook zsh: %v", err)
	}
	h.write("zdot/rex-restore.zsh", string(hook))

	// The first line matters: /etc/zshrc points HISTFILE at the real history
	// file even with a ZDOTDIR of our own.
	common := "unset HISTFILE; SAVEHIST=0\n" +
		fmt.Sprintf("export REX_SERVER=%q REXRESTORE_SERVER=%q E2E_DIR=%q\n", h.addr(), h.addr(), dir) +
		fmt.Sprintf("export REXRESTORE_TRANSPORT=%q\n", os.Getenv("REXRESTORE_E2E_TRANSPORT")) +
		fmt.Sprintf("path=(%q $path)\n", filepath.Join(dir, "bin"))
	h.write("zdot/.zshrc", common+
		fmt.Sprintf("export REXRESTORE_STATE_DIR=%q REXRESTORE_BIN=%q REXRESTORE_REX=%q REXRESTORE_POLICY=%q\n",
			filepath.Join(dir, "rk"), h.keepBin, rexBin, filepath.Join(dir, "policy"))+
		"[[ -r $E2E_DIR/rc-extra.zsh ]] && source $E2E_DIR/rc-extra.zsh\n"+
		fmt.Sprintf("source %q\n", filepath.Join(dir, "zdot", "rex-restore.zsh"))+
		// What a .zshrc does after the hook line.
		"[[ -r $E2E_DIR/rc-after.zsh ]] && source $E2E_DIR/rc-after.zsh\n"+
		"PS1='e2e%# '\n")
	h.write("zdot-plain/.zshrc", common+"PS1='e2e%# '\n")

	// Stand-ins for long-running programs. Each notes that it ran, then
	// becomes a sleep, so Rex reports a non-shell program in the foreground.
	for _, name := range []string{"e2e-auto", "e2e-hold"} {
		h.write("bin/"+name, "#!/bin/sh\necho \""+name+" $*\" >> \"$E2E_DIR/ran.log\"\nexec sleep 600\n")
		if err := os.Chmod(filepath.Join(dir, "bin", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Notes the variables it was started with, then stays in the foreground.
	h.write("bin/e2e-env", "#!/bin/sh\n"+
		"echo \"$1 profile=[${AWS_PROFILE-}] region=[${AWS_REGION-}] kube=[${KUBECONFIG-}]\" >> \"$E2E_DIR/env.log\"\nexec sleep 600\n")
	if err := os.Chmod(filepath.Join(dir, "bin", "e2e-env"), 0o755); err != nil {
		t.Fatal(err)
	}
	return h
}

// lines returns the lines of a file in the work directory.
func (h *harness) lines(name string) []string {
	data, _ := os.ReadFile(filepath.Join(h.dir, name))
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func (h *harness) addr() string { return "unix://" + h.sock }

// in makes the helpers report to a subtest until the returned function runs,
// so a failed wait ends that subtest and not its parent from the wrong
// goroutine's point of view. Use as: defer h.in(t)()
func (h *harness) in(t *testing.T) func() {
	prev := h.t
	h.t = t
	return func() { h.t = prev }
}

// startTmux starts a tmux server of its own for the test: socket in the work
// directory, no configuration file, the harness environment, and a shell
// that reads no rc file. It returns false when tmux is not installed.
func (h *harness) startTmux(session string) bool {
	h.t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		return false
	}
	h.tmux = filepath.Join(h.dir, "tmux.sock")
	cmd := exec.Command("tmux", "-S", h.tmux, "-f", "/dev/null", "new-session", "-d", "-s", session, "zsh -f")
	cmd.Env = h.env
	cmd.Dir = h.dir
	if out, err := cmd.CombinedOutput(); err != nil {
		h.t.Fatalf("starting a private tmux server: %v: %s", err, out)
	}
	return true
}

func (h *harness) write(name, data string) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.dir, name), []byte(data), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// rex runs one client command against the harness server.
func (h *harness) rex(args ...string) (string, error) {
	if !strings.HasPrefix(h.sock, h.dir+"/") {
		h.t.Fatalf("socket %s is outside the work directory", h.sock)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	full := append([]string{"--autostart=false", "-S", h.addr()}, args...)
	cmd := exec.CommandContext(ctx, h.rexBin, full...)
	cmd.Env = h.env
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("rex %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

func (h *harness) mustRex(args ...string) string {
	h.t.Helper()
	out, err := h.rex(args...)
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

// start runs the server and waits until it answers.
func (h *harness) start() {
	h.t.Helper()
	log, err := os.OpenFile(filepath.Join(h.dir, "server.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		h.t.Fatal(err)
	}
	defer log.Close()
	h.server = exec.Command(h.rexBin, "server", "run",
		"--listen", h.addr(), "--state-dir", filepath.Join(h.dir, "state"), "--config", filepath.Join(h.dir, "init.lua"))
	h.server.Env = h.env
	h.server.Stdout, h.server.Stderr = log, log
	if err := h.server.Start(); err != nil {
		h.t.Fatal(err)
	}
	h.waitFor("the server to answer", 20*time.Second, func() bool {
		_, err := h.rex("server", "status")
		return err == nil
	})
	var who struct {
		APIRevision int `json:"api_revision"`
	}
	if json.Unmarshal([]byte(h.mustRex("whoami", "--json")), &who) == nil && who.APIRevision > daemon.TestedAPI {
		h.t.Skipf("SKIP: Rex API revision %d is newer than the tested %d", who.APIRevision, daemon.TestedAPI)
	}
}

// crash kills the server the way a crash would: no chance to save.
func (h *harness) crash() time.Time {
	h.t.Helper()
	at := time.Now()
	if err := h.server.Process.Kill(); err != nil {
		h.t.Fatal(err)
	}
	_ = h.server.Wait()
	h.server = nil
	return at
}

// stop ends the server cleanly.
func (h *harness) stop() {
	h.t.Helper()
	if h.server == nil {
		return
	}
	if _, err := h.rex("server", "stop"); err != nil {
		_ = h.server.Process.Signal(syscall.SIGTERM)
	}
	done := make(chan struct{})
	go func() { _ = h.server.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		_ = h.server.Process.Kill()
		<-done
	}
	h.server = nil
}

func (h *harness) startDaemon() {
	h.t.Helper()
	log, err := os.Create(filepath.Join(h.dir, "daemon.log"))
	if err != nil {
		h.t.Fatal(err)
	}
	defer log.Close()
	h.daemon = exec.Command(h.keepBin, "daemon")
	h.daemon.Env = append(append([]string{}, h.env...), "REXRESTORE_LOG=debug")
	h.daemon.Stdout, h.daemon.Stderr = log, log
	if err := h.daemon.Start(); err != nil {
		h.t.Fatal(err)
	}
}

// checkTransport fails the test if the daemon did not reach the server the
// way this run asks for. On the socket it must not have started rex at all.
func (h *harness) checkTransport() {
	if h.daemon == nil || h.t.Failed() || h.t.Skipped() {
		return
	}
	log, _ := os.ReadFile(filepath.Join(h.dir, "daemon.log"))
	if !strings.Contains(string(log), "following server") {
		return // it never met a server
	}
	want := "by=socket"
	if strings.EqualFold(os.Getenv("REXRESTORE_E2E_TRANSPORT"), "cli") {
		want = "by=cli"
	}
	if !strings.Contains(string(log), want) || strings.Contains(string(log), "socket cannot be used") {
		h.t.Errorf("the daemon did not talk to the server %s", want)
	}
	if want == "by=socket" {
		// pgrep exits 1 when it finds nothing.
		if out, err := exec.Command("pgrep", "-P", strconv.Itoa(h.daemon.Process.Pid)).Output(); err == nil {
			h.t.Errorf("the daemon has child processes on the socket transport: %s", out)
		}
	}
}

func (h *harness) cleanup() {
	h.checkTransport()
	if h.daemon != nil {
		_ = h.daemon.Process.Signal(os.Interrupt)
		_ = h.daemon.Wait()
	}
	if h.server != nil {
		h.stop()
	}
	if h.tmux != "" {
		kill := exec.Command("tmux", "-S", h.tmux, "kill-server")
		kill.Env = h.env
		_ = kill.Run()
	}
	if h.t.Failed() {
		for _, name := range []string{"daemon.log", "server.log"} {
			if data, err := os.ReadFile(filepath.Join(h.dir, name)); err == nil {
				lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
				h.t.Logf("last lines of %s:\n%s", name, strings.Join(lines[max(0, len(lines)-25):], "\n"))
			}
		}
	}
	if os.Getenv("REXRESTORE_E2E_KEEP") != "" {
		h.t.Logf("work directory kept: %s", h.dir)
		return
	}
	_ = os.RemoveAll(h.dir)
}

// waitFor polls until ok returns true.
func (h *harness) waitFor(what string, limit time.Duration, ok func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(limit)
	for !ok() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out after %v waiting for %s", limit, what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (h *harness) ranLog() []string {
	data, _ := os.ReadFile(filepath.Join(h.dir, "ran.log"))
	return strings.Fields(strings.ReplaceAll(strings.TrimSpace(string(data)), " ", "_"))
}

// pane is one terminal block in its own session.
type pane struct {
	h     *harness
	name  string
	block string
	shell string // the program at its prompt
}

var (
	sessionID = regexp.MustCompile(`session:[0-9a-f-]{36}`)
	blockID   = regexp.MustCompile(`block:[0-9a-f-]{36}`)
)

// newPane opens a session with one pane. zdot picks the rc file: "zdot" has
// the rex-restore hook, "zdot-plain" does not.
func (h *harness) newPane(name, zdot string) *pane {
	h.t.Helper()
	shell := "zsh"
	if h.shell != "" {
		shell, zdot = h.shell, "zdot-"+h.shell
	}
	// Always a ZDOTDIR of the test's: without one the pane would read the
	// real startup files of the account.
	out := h.mustRex("new", name, "--json", "--cwd", filepath.Join(h.dir, "work"), "--env", "ZDOTDIR="+filepath.Join(h.dir, zdot))
	session := sessionID.FindString(out)
	if session == "" {
		h.t.Fatalf("rex new printed no session ID: %s", out)
	}
	block := blockID.FindString(h.mustRex("session", "inspect", session, "--json"))
	if block == "" {
		h.t.Fatalf("session %s has no block", session)
	}
	p := &pane{h, name, block, shell}
	p.waitPrompt()
	return p
}

// useBash makes bash the shell of every pane of this harness, with the
// rex-restore hook in its startup file. Call it before the first pane.
//
// Rex starts the account's login shell whatever SHELL says, and with the
// account's real home directory. So the panes start zsh as always, with a
// startup file of the test's that does one thing: replace itself by bash.
// That is also what people who use bash under a zsh login do.
func (h *harness) useBash(bash string) {
	h.t.Helper()
	hook, err := exec.Command(h.keepBin, "hook", "bash").Output()
	if err != nil {
		h.t.Fatalf("rex-restore hook bash: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(h.dir, "zdot-bash"), 0o700); err != nil {
		h.t.Fatal(err)
	}
	h.write("rex-restore.bash", string(hook))
	h.write("bashrc", "unset HISTFILE\n"+
		fmt.Sprintf("export REX_SERVER=%q REXRESTORE_SERVER=%q E2E_DIR=%q\n", h.addr(), h.addr(), h.dir)+
		fmt.Sprintf("export REXRESTORE_TRANSPORT=%q\n", os.Getenv("REXRESTORE_E2E_TRANSPORT"))+
		fmt.Sprintf("PATH=%q:$PATH\n", filepath.Join(h.dir, "bin"))+
		fmt.Sprintf("export REXRESTORE_STATE_DIR=%q REXRESTORE_BIN=%q REXRESTORE_REX=%q REXRESTORE_POLICY=%q\n",
			filepath.Join(h.dir, "rk"), h.keepBin, h.rexBin, filepath.Join(h.dir, "policy"))+
		"[ -r \"$E2E_DIR/rc-extra.zsh\" ] && . \"$E2E_DIR/rc-extra.zsh\"\n"+
		fmt.Sprintf(". %q\n", filepath.Join(h.dir, "rex-restore.bash"))+
		"PS1='e2e% '\n")
	h.write("zdot-bash/.zshrc", "unset HISTFILE; SAVEHIST=0\n"+
		fmt.Sprintf("exec %q --noprofile --rcfile %q -i\n", bash, filepath.Join(h.dir, "bashrc")))
	h.shell = "bash"
}

func (p *pane) dir() string {
	return filepath.Join(p.h.dir, "rk", "blocks", strings.TrimPrefix(p.block, "block:"))
}

func (p *pane) screen() string {
	out, _ := p.h.rex("capture", "-b", p.block, "--trim")
	return out
}

// lastLine returns the prompt line the pane ends with, or its last line if
// there is none. A message from the line editor sits under the prompt, so
// the prompt is looked for in the last few lines.
func (p *pane) lastLine() string {
	lines := strings.Split(strings.TrimRight(p.screen(), "\n "), "\n")
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-3; i-- {
		if strings.HasPrefix(lines[i], strings.TrimSpace(prompt)) {
			return lines[i]
		}
	}
	return lines[len(lines)-1]
}

type foreground struct {
	Name, Argv0, Cwd string
	PID              int
}

func (p *pane) foreground() foreground {
	var r struct {
		Foreground *foreground `json:"foreground"`
	}
	out, err := p.h.rex("block", "call", "-b", p.block, "process", "{}")
	if err != nil || json.Unmarshal([]byte(out), &r) != nil || r.Foreground == nil {
		return foreground{}
	}
	return *r.Foreground
}

// program is the foreground program's name as the user knows it.
func (p *pane) program() string {
	f := p.foreground()
	name := f.Argv0
	if name == "" {
		name = f.Name
	}
	return strings.TrimPrefix(filepath.Base(name), "-")
}

// waitPrompt waits until the pane's shell is at its prompt.
func (p *pane) waitPrompt() {
	p.h.t.Helper()
	var prog, line string
	deadline := time.Now().Add(30 * time.Second)
	for {
		prog, line = p.program(), p.lastLine()
		if prog == p.shell && strings.HasPrefix(line, strings.TrimSpace(prompt)) {
			return
		}
		if time.Now().After(deadline) {
			p.h.t.Fatalf("%s did not reach its prompt: foreground %q, last line %q, screen:\n%s", p.name, prog, line, p.screen())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (p *pane) waitProgram(want string) {
	p.h.t.Helper()
	p.h.waitFor(p.name+" to run "+want, 30*time.Second, func() bool { return p.program() == want })
}

// run types a command and presses Enter.
func (p *pane) run(cmd string) {
	p.h.t.Helper()
	p.h.mustRex("send", "-b", p.block, cmd)
	p.h.mustRex("send-key", "-b", p.block, "enter")
}

func (p *pane) key(k string) {
	p.h.t.Helper()
	p.h.mustRex("send-key", "-b", p.block, k)
}

func (p *pane) waitScreen(want string) {
	p.h.t.Helper()
	p.h.waitFor(p.name+" to show "+want, 30*time.Second, func() bool { return strings.Contains(p.screen(), want) })
}

// saved reports whether the pane's saved scrollback contains want.
func (p *pane) saved(want string) bool {
	data, _ := os.ReadFile(filepath.Join(p.dir(), "live", "scrollback.vt"))
	return bytes.Contains(data, []byte(want))
}
