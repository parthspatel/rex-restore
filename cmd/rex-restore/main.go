// Command rex-restore saves what Rex does not restore after a server restart.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"os/exec"

	"rex-restore/internal/daemon"
	"rex-restore/internal/envsave"
	"rex-restore/internal/install"
	"rex-restore/internal/policy"
	"rex-restore/internal/replay"
	"rex-restore/internal/rexcli"
	"rex-restore/internal/save"
	"rex-restore/internal/state"
	"rex-restore/internal/transport"
	"rex-restore/shell"
)

const usage = `usage: rex-restore <command>

  snap [BLOCK]   save the scrollback of BLOCK (default: $REX_BLOCK)
  daemon         keep panes with a running command saved; runs until stopped
  replay [BLOCK] print what an earlier server run saved (the shell hook runs this)
  status         show what is saved for each pane
  policy [--expanded TEXT] CMD
                 print what a restore does with CMD: a class, then the command
  doctor         check the setup and say what is wrong
  install        install the shell hooks and the background daemon;
                 "install --codex-hook" only adds the hook that lets Rex
                 resume Codex (see the README)
  uninstall      remove them; --purge also deletes saved state;
                 "uninstall --codex-hook" only removes that hook
  hook SHELL     print the hook for zsh or bash
  report         tell Rex how to bring a program back (see the README, "Agents")
  state-dir      print the directory rex-restore keeps its state in

environment:
  REXRESTORE_DISABLE=1    do nothing
  REXRESTORE_STATE_DIR    state directory
  REXRESTORE_REX          path of the rex binary
  REXRESTORE_SERVER       server address, passed to rex as -S
  REXRESTORE_LOG=debug    daemon log level
  REXRESTORE_AUTO_DELAY   seconds a command waits before it runs by itself (2)
  REXRESTORE_ACTIVATE_VENV=1
                          activate a pane's Python environment again
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "snap":
		err = snap(os.Args[2:])
	case "daemon":
		err = runDaemon()
	case "replay":
		err = runReplay(os.Args[2:])
	case "status":
		err = status()
	case "policy":
		err = runPolicy(os.Args[2:])
	case "doctor":
		err = doctor()
	case "install", "uninstall":
		err = runInstall(os.Args[1], os.Args[2:])
	case "hook":
		err = printHook(os.Args[2:])
	case "direnv-names":
		err = direnvNames()
	case "report":
		err = runReport(os.Args[2:])
	case "state-dir":
		var d string
		if d, err = state.Dir(); err == nil {
			fmt.Println(d)
		}
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "rex-restore:", err)
		os.Exit(1)
	}
}

func snap(args []string) error {
	if os.Getenv("REXRESTORE_DISABLE") != "" {
		return nil
	}
	// --env: also save the environment variables this process inherited from
	// the pane's shell. --env-base: take their baseline first; the hook asks
	// for this at the shell's first prompt.
	env, base, seq := false, false, ""
	for len(args) > 0 && strings.HasPrefix(args[0], "--") {
		switch args[0] {
		case "--env":
			env = true
		case "--env-base":
			env, base = true, true
		case "--seq":
			// "<shell pid>:<prompt number>": prompts start their saves in
			// the background, and an older one must not write last.
			if len(args) < 2 {
				return errors.New("snap: --seq needs a value")
			}
			seq, args = args[1], args[1:]
		default:
			return fmt.Errorf("snap: unknown option %s", args[0])
		}
		args = args[1:]
	}
	block := os.Getenv("REX_BLOCK")
	if len(args) > 0 {
		block = args[0]
	}
	if block == "" {
		return errors.New("no block: pass one or run inside a Rex pane")
	}
	root, err := state.Dir()
	if err != nil {
		return err
	}
	if env {
		// Before the capture, which may be skipped when one is under way.
		// Bad lines in the names file are passed over (doctor reports them).
		// If the file cannot be read at all, nothing is saved this time:
		// saving with the built-in names alone would erase the others.
		if dir, err := state.BlockDir(root, block); err == nil {
			if user, known, _ := envsave.LoadUser(); known {
				if err := envsave.Save(dir, os.Environ(), user, base, seq); err != nil {
					fmt.Fprintln(os.Stderr, "rex-restore: saving the environment:", err)
				}
			}
		}
	}
	rex, done, err := reach(context.Background())
	if err != nil {
		return err
	}
	defer done()
	// Called from a prompt, so the pane is not showing a full-screen program.
	_, err = save.Block(context.Background(), rex, root, block, "prompt", false)
	return err
}

// reach returns a way to ask the server, and a function to call afterwards.
// It is the server's socket where there is one: a question then costs well
// under a millisecond, against the 40 to 100 ms of starting rex for it.
func reach(ctx context.Context) (transport.Rex, func(), error) {
	cli, err := rexcli.New()
	if err != nil {
		return nil, nil, err
	}
	rex, _, done, _, err := transport.Open(ctx, cli, false)
	return rex, done, err
}

// direnvNames prints the variables direnv has set in the calling shell and
// that still have direnv's value, one per line. The hook asks before it sets
// a saved variable again at the first prompt.
//
// Each line is NAME=VALUE, the value the variable had before direnv set
// its own, or NAME alone for a variable that was not set before. That is
// what a restore has put there, if it went right: then direnv's value
// showing over it is the pane as it was.
func direnvNames() error {
	prev, set := envsave.Direnv(os.Getenv("DIRENV_DIFF"))
	for name, value := range set {
		if !envsave.ValidName(name) || os.Getenv(name) != value {
			continue
		}
		before, had := prev[name]
		switch {
		case !had || before == "":
			fmt.Println(name)
		case strings.ContainsAny(before, "\n\r"):
			fmt.Println(name + "=\x01") // equal to nothing that is ever saved
		default:
			fmt.Println(name + "=" + before)
		}
	}
	return nil
}

func runDaemon() error {
	if os.Getenv("REXRESTORE_DISABLE") != "" {
		return errors.New("REXRESTORE_DISABLE is set")
	}
	level := slog.LevelInfo
	if strings.EqualFold(os.Getenv("REXRESTORE_LOG"), "debug") {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return daemon.Run(ctx, daemon.Defaults, log)
}

func status() error {
	root, err := state.Dir()
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Join(root, "blocks"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	fmt.Println("state:", root)
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "BLOCK\tHOOK\tSAVED\tAGE\tSIZE\tSOURCE\tRUNNING\tDIRECTORY")
	for _, e := range entries {
		dir := filepath.Join(root, "blocks", e.Name())
		gen := "live"
		if _, err := os.Stat(filepath.Join(dir, gen)); err != nil {
			gen = "restored"
		}
		var m struct {
			CapturedAt time.Time `json:"captured_at"`
			Bytes      int       `json:"bytes"`
			Source     string    `json:"source"`
		}
		age, size := "-", "-"
		if data, err := os.ReadFile(filepath.Join(dir, gen, "meta.json")); err == nil && json.Unmarshal(data, &m) == nil {
			age = time.Since(m.CapturedAt).Round(time.Second).String()
			size = fmt.Sprintf("%.1f kB", float64(m.Bytes)/1024)
		}
		hook := "no"
		if _, ok := state.Hook(dir, time.Time{}); ok {
			hook = "yes"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", e.Name(), hook, gen, age, size, m.Source,
			line(filepath.Join(dir, gen, "running")), line(filepath.Join(dir, gen, "cwd")))
	}
	return w.Flush()
}

// line returns the first line of a small state file, or "-".
func line(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "-"
	}
	s, _, _ := strings.Cut(string(data), "\n")
	if len(s) > 40 {
		s = s[:37] + "..."
	}
	if s == "" {
		return "-"
	}
	return s
}

// policyFile returns the user's rules file.
func policyFile() string {
	if p := os.Getenv("REXRESTORE_POLICY"); p != "" {
		return p
	}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(dir) {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "rex-restore", "policy")
}

// decide returns what a restore does with a command that was running:
// "prefill", "auto", "attach" or "none", and the command to do it with.
// cmdline is the line as typed and expanded the same line after alias
// expansion, if known. expect is set for "auto": the line as it must read
// after alias expansion in the shell that is about to run it. If an alias has
// appeared, gone or changed since, the line would do something else.
func decide(cmdline, expanded string) (action, command, expect string) {
	cmdline, expanded = strings.TrimSpace(cmdline), strings.TrimSpace(expanded)
	var user []policy.Rule
	broken := false
	f, err := os.Open(policyFile())
	if err == nil {
		user, err = policy.Parse(f)
		f.Close()
	}
	// No file is fine. One that is there but cannot be read or parsed is not.
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "rex-restore: %s: %v\n", policyFile(), err)
		user, broken = nil, true
	}
	class, _ := policy.Decide(cmdline, expanded, user)
	// With a rules file that cannot be read, the user's own "prefill" and
	// "none" lines are unknown. Nothing may run by itself then.
	if broken && (class == policy.Auto || class == policy.Reattach) {
		class = policy.Prefill
	}
	switch class {
	case policy.Prefill:
		return "prefill", cmdline, ""
	case policy.Auto:
		if expect = expanded; expect == "" {
			expect = cmdline
		}
		return "auto", cmdline, expect
	case policy.Reattach:
		// What runs here is an attach command built from the session's
		// name, not the alias, so there is nothing to check again.
		for _, form := range []string{cmdline, expanded} {
			if attach, ok := policy.Attach(form, sessionExists); ok {
				return "attach", attach, ""
			}
		}
		return "prefill", cmdline, ""
	case policy.Resume:
		// Rex resumes these itself. If it does, the hook sees a program
		// start before the first prompt and drops this; if it does not, the
		// user gets the agent's own way back to the last conversation.
		if fb := policy.Fallback(cmdline, expanded); fb != "" {
			return "prefill", fb, ""
		}
		// A line with more to it than the agent: Rex does not resume
		// that, and there is no shorter way back than the line itself.
		// Judged by what really ran: an alias may stand for
		// "cd proj && claude".
		ran := expanded
		if ran == "" {
			ran = cmdline
		}
		if !policy.AgentAlone(ran) {
			return "prefill", cmdline, ""
		}
	}
	return "none", "", ""
}

// runPolicy prints the decision for a command, on two lines. With
// "--expanded TEXT" before the command, TEXT is taken as the command after
// alias expansion, and a third line says what the shell would check.
func runPolicy(args []string) error {
	expanded := ""
	if len(args) > 1 && args[0] == "--expanded" {
		expanded, args = args[1], args[2:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	action, out, expect := decide(strings.Join(args, " "), expanded)
	fmt.Println(action)
	fmt.Println(out)
	if expect != "" && expect != out {
		fmt.Println("if the line still expands to: " + expect)
	}
	return nil
}

// runReplay prints the scrollback an earlier server run saved for a pane to
// the terminal, and prints on stdout, for the shell hook, one "verb<TAB>text"
// line per thing left to restore: the directory and the running command.
//
// A failure exits non-zero with the saved state untouched; the hook then
// neither replays nor saves, and the daemon looks after the pane.
func runReplay(args []string) error {
	if os.Getenv("REXRESTORE_DISABLE") != "" {
		return nil
	}
	block := os.Getenv("REX_BLOCK")
	if len(args) > 0 {
		block = args[0]
	}
	root, err := state.Dir()
	if err != nil {
		return err
	}
	dir, err := state.BlockDir(root, block)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); err != nil {
		return nil // nothing saved for this pane
	}
	var who struct {
		InstanceID  string    `json:"instance_id"`
		StartedAt   time.Time `json:"started_at"`
		APIRevision int       `json:"api_revision"`
	}
	// One limit for finding the server and asking it, by whichever way: a
	// shell that is starting waits for this.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	rex, done, err := reach(ctx)
	if err != nil {
		cancel()
		return err
	}
	err = rex.JSON(ctx, &who, "whoami", "--json")
	done()
	cancel()
	if err != nil {
		return err
	}
	if who.InstanceID == "" || who.StartedAt.IsZero() {
		return errors.New("the server did not say which run this is")
	}
	tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer tty.Close()
	srv := replay.Server{
		Instance: who.InstanceID, Started: who.StartedAt,
		APIOK: who.APIRevision <= daemon.TestedAPI || os.Getenv("REXRESTORE_ALLOW_UNTESTED_API") != "",
	}
	if !srv.APIOK && replay.Pending(dir, srv) {
		// Rex is newer than rex-restore was tested with. Failing here makes the
		// hook stand aside in this pane, so that nothing it would save at
		// the next prompt replaces the state that is being kept for a run
		// that allows the replay.
		return fmt.Errorf("Rex API revision %d is newer than the tested %d; the saved state is kept, not replayed", who.APIRevision, daemon.TestedAPI)
	}
	res, err := replay.Run(dir, srv, tty)
	if err != nil {
		return err
	}
	if res.Cwd != "" && !strings.ContainsAny(res.Cwd, "\t\n") {
		fmt.Printf("cd\t%s\n", res.Cwd)
	} else if res.Cwd != "" {
		res.Cwd, res.CwdLost = "", "(a name with a line break or a tab)"
	}
	if res.CwdLost != "" {
		fmt.Fprintf(tty, "\x1b[2mrex-restore: not restored: the directory %s is not there\x1b[0m\r\n", res.CwdLost)
	}
	if !res.Replayed {
		return nil
	}
	// The variables the pane had set itself. They are printed before the
	// command, and the hook sets them before anything else it does.
	user, userKnown, _ := envsave.LoadUser()
	back, err := envsave.Restore(dir, user, userKnown, os.Getenv("REXRESTORE_ACTIVATE_VENV") == "1")
	if err != nil {
		return err
	}
	// Said in the pane whatever happens to the command: the user is about
	// to work in a pane that looks as before and is not.
	for _, why := range back.Dropped {
		fmt.Fprintf(tty, "\x1b[2mrex-restore: not restored: %s\x1b[0m\r\n", why)
	}
	// Before the values: one that goes over direnv's is not set until
	// direnv has set its own, or direnv would take it for the value to put
	// back on leaving the directory.
	for _, name := range back.Over {
		fmt.Printf("over\t%s\n", name)
	}
	for _, v := range back.Vars {
		fmt.Printf("env\t%s=%s\n", v.Name, v.Value)
	}
	for _, name := range back.Unset {
		fmt.Printf("unset\t%s\n", name)
	}
	if back.Venv != "" && envsave.ValidValue(back.Venv) {
		fmt.Printf("venv\t%s\n", back.Venv)
	}
	guard := replay.DefaultGuard
	if s, err := strconv.Atoi(os.Getenv("REXRESTORE_MIN_UPTIME")); err == nil && s >= 0 {
		guard.MinUptime = time.Duration(s) * time.Second
	}
	if n, err := strconv.Atoi(os.Getenv("REXRESTORE_MAX_STARTS")); err == nil && n > 0 {
		guard.MaxStarts = n
	}
	starts := replay.NoteStart(root, srv, guard.Window)
	action, cmd, expect, remember := "none", "", "", true
	// judged: the guard has looked at this start, or the command is held.
	judged := false
	if res.Running != "" && !strings.ContainsAny(res.Running, "\t\n\r") {
		action, cmd, expect = decide(res.Running, res.Expanded)
	}
	if action == "none" || cmd == "" || strings.ContainsAny(cmd, "\t\n\r") {
		replay.Forget(dir)
		return nil
	}
	if action == "prefill" && cmd != res.Running {
		fmt.Println("note\tRex did not resume this program; Enter continues its last conversation")
	}
	lost := back.Dropped
	if res.CwdLost != "" {
		lost = append([]string{"its directory " + res.CwdLost + " is not there"}, lost...)
	}
	if (action == "auto" || action == "attach") && len(lost) > 0 {
		// The command would run in other surroundings than it was started
		// in: another directory, possibly another cluster or account.
		// Remembered: at the next restart nothing says any more that
		// something is missing, and the command must still not run.
		action, cmd, expect = "prefill", res.Running, ""
		fmt.Printf("note\tnot started automatically: %s\n", lost[0])
		judged = true
		if err := replay.Hold(dir, res.Running); err != nil {
			// What cannot be held is not kept for the next restart.
			fmt.Fprintln(os.Stderr, "rex-restore:", err)
			remember = false
		}
	}
	if (action == "auto" || action == "attach") && os.Getenv("REXRESTORE_PREFILL_ONLY") == "1" {
		// The shell cannot show a command before it runs (bash 3.2), so it
		// only ever offers one. Nothing is noted as started.
		action, expect = "prefill", ""
	}
	if action == "auto" || action == "attach" {
		judged = true
		if ok, why := guard.Allow(dir, res, srv, starts); !ok {
			action, cmd, expect = "prefill", res.Running, ""
			fmt.Printf("note\t%s\n", why)
		}
	}
	if !judged {
		// Only offered, for a reason the guard has no part in: a rule, a
		// rules file that cannot be read, a shell that cannot show a
		// command first. How long the command lived this time has not been
		// looked at, so what an earlier start noted about it says nothing
		// now: at the next restart it counts as never judged.
		replay.Unjudged(dir)
	}
	// Remembered until the user runs or replaces it, so that a second restart
	// before then offers it again.
	if !remember {
		_ = os.Remove(filepath.Join(dir, "pending"))
	} else if err := replay.WritePending(dir, res.Running, res.Expanded); err != nil {
		// The pane's state is already marked as replayed, so failing here
		// would lose the command for good. Show it; it is not remembered
		// past this run, so it does not run by itself either.
		fmt.Fprintln(os.Stderr, "rex-restore:", err)
		action, cmd, expect = "prefill", res.Running, ""
	}
	if expect != "" && !strings.ContainsAny(expect, "\t\n\r") {
		fmt.Printf("expect\t%s\n", expect)
	} else if expect != "" {
		action = "prefill"
	}
	fmt.Printf("%s\t%s\n", action, cmd)
	return nil
}

// sessionExists asks tmux or zellij whether a session is still running.
// It is a variable so that tests can answer without either program.
var sessionExists = sessionExistsReal

func sessionExistsReal(program string, global []string, name string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	switch program {
	case "tmux":
		args := append(append([]string{}, global...), "has-session")
		if name != "" {
			args = append(args, "-t", "="+name)
		}
		return exec.CommandContext(ctx, "tmux", args...).Run() == nil
	case "zellij":
		// Not --short: the full listing marks sessions that have exited and
		// could only be resurrected, which is not the same as still running.
		out, err := exec.CommandContext(ctx, "zellij", "list-sessions", "--no-formatting").Output()
		if err != nil {
			return false
		}
		for _, l := range strings.Split(string(out), "\n") {
			f := strings.Fields(l)
			if len(f) > 0 && f[0] == name && !strings.Contains(l, "EXITED") {
				return true
			}
		}
	}
	return false
}

func printHook(args []string) error {
	if len(args) == 1 {
		switch args[0] {
		case "zsh":
			fmt.Print(shell.Zsh)
			return nil
		case "bash":
			fmt.Print(shell.Bash)
			return nil
		}
	}
	return errors.New("usage: rex-restore hook zsh|bash")
}

func runInstall(verb string, args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(bin); err == nil {
		bin = resolved
	}
	root, err := state.Dir()
	if err != nil {
		return err
	}
	o := install.Options{Home: home, Bin: bin, StateDir: root, Out: os.Stdout}
	// --codex-hook is a step of its own: it adds (or, with uninstall,
	// removes) the Codex hook and does nothing else.
	if len(args) == 1 && args[0] == "--codex-hook" {
		// The hook is written into a file that outlives this build. Where
		// a name on PATH leads here (a Nix profile, /usr/local/bin), write
		// that: the place this binary really is in changes with every
		// upgrade.
		hookBin := bin
		if p, err := exec.LookPath("rex-restore"); err == nil && filepath.IsAbs(p) {
			if r, err := filepath.EvalSymlinks(p); err == nil && r == bin {
				hookBin = p
			}
		}
		if verb == "install" && strings.HasPrefix(hookBin, "/nix/store/") {
			fmt.Println("note: this rex-restore is not on PATH; the hook will name its place in the Nix store,")
			fmt.Println("      which changes with every upgrade. Run this again after one.")
		}
		return install.CodexHook(home, hookBin, verb == "uninstall", os.Stdout)
	}
	for _, a := range args {
		switch a {
		case "--no-daemon":
			o.NoDaemon = true
		case "--purge":
			o.Purge = true
		default:
			return fmt.Errorf("unknown option %q", a)
		}
	}
	if verb == "uninstall" {
		// The Codex hook too, if "install --codex-hook" had added it.
		if err := install.CodexHook(home, bin, true, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "rex-restore:", err)
		}
		return install.Uninstall(o)
	}
	if err := install.Install(o); err != nil {
		return err
	}
	fmt.Println("done. Panes pick the hook up when their shell next starts; run \"rex-restore doctor\" to check.")
	return nil
}

// doctor prints one line per check. It changes nothing.
func doctor() error {
	ok := func(good bool, what, detail string) {
		mark := "ok  "
		if !good {
			mark = "FAIL"
		}
		fmt.Printf("%s  %-28s %s\n", mark, what, detail)
	}
	root, err := state.Dir()
	if err != nil {
		return err
	}
	fmt.Println("state:", root)
	if _, err := os.Stat(filepath.Join(root, "disabled")); err == nil {
		ok(false, "enabled", "the file \"disabled\" is present; nothing is saved or replayed")
	}

	cli, err := rexcli.New()
	if err != nil {
		ok(false, "rex binary", err.Error())
		return nil
	}
	ok(true, "rex binary", cli.Bin)

	if home, err := os.UserHomeDir(); err == nil {
		if bin, found := install.CodexHookBinary(home); found {
			if st, err := os.Stat(bin); err != nil || st.IsDir() {
				ok(false, "codex hook", bin+" is not there (moved by an upgrade?); run \"rex-restore install --codex-hook\" again")
			} else {
				ok(true, "codex hook", bin)
			}
		}
	}

	// Rex's agent hooks run "rex" through /bin/sh with the agent's PATH. The
	// test here uses this process's PATH, which is the pane's.
	shErr := exec.Command("/bin/sh", "-c", "command -v rex >/dev/null").Run()
	ok(shErr == nil, "rex on PATH", "needed by Rex's own agent hooks; without it Claude Code is not resumed. An agent started before PATH was fixed keeps its old PATH: restart it")

	ctx := context.Background()
	var who struct {
		InstanceID  string `json:"instance_id"`
		APIRevision int    `json:"api_revision"`
		RexVersion  string `json:"rex_version"`
	}
	if err := cli.JSON(ctx, &who, "whoami", "--json"); err != nil {
		ok(false, "server", "not reachable: "+err.Error())
		return nil
	}
	ok(true, "server", fmt.Sprintf("Rex %s, API revision %d", who.RexVersion, who.APIRevision))
	if rex, kind, done, why, err := transport.Open(ctx, cli, false); err != nil {
		ok(false, "transport", err.Error())
	} else {
		done()
		_ = rex
		switch {
		case why != nil:
			ok(false, "transport", "the server's socket cannot be used ("+why.Error()+"); every question starts a rex process")
		case kind == transport.Socket:
			path, _ := cli.Socket()
			ok(true, "transport", "socket "+path)
		case strings.EqualFold(os.Getenv("REXRESTORE_TRANSPORT"), "cli"):
			fmt.Printf("info  %-28s %s\n", "transport", "the rex command, as REXRESTORE_TRANSPORT asks")
		default:
			fmt.Printf("info  %-28s %s\n", "transport", "the rex command: the server is not on a local unix socket rex-restore knows")
		}
	}
	ok(who.APIRevision <= daemon.TestedAPI, "API revision tested", fmt.Sprintf("rex-restore was tested up to revision %d; above it, replay turns itself off", daemon.TestedAPI))

	ok(daemonRunning(root), "daemon running", "covers panes with a running command; start it with \"rex-restore install\" or \"rex-restore daemon\"")

	if b := os.Getenv("REX_BLOCK"); b != "" {
		dir, err := state.BlockDir(root, b)
		_, hooked := state.Hook(dir, time.Time{})
		ok(err == nil && hooked, "hook in this pane", "the shell hook is loaded in the pane running this command (with ZDOTDIR set, zsh reads $ZDOTDIR/.zshrc)")
		if os.Getenv("TMUX")+os.Getenv("ZELLIJ")+os.Getenv("STY") != "" {
			fmt.Println("info  this shell is inside tmux, zellij or screen, where the hook stays off")
		}

		var rec struct {
			Records []map[string]any `json:"records"`
		}
		if err := cli.BlockCall(ctx, b, "program_resume_records", struct{}{}, &rec); err == nil {
			fmt.Printf("info  %-28s %d (an agent running in this pane should have one)\n", "resume records, this pane", len(rec.Records))
			for _, r := range rec.Records {
				fmt.Println("      " + describeRecord(r))
			}
			if len(rec.Records) == 0 {
				fmt.Println("      Rex 1.0.1 has a rule for Codex and OpenCode but neither reports itself;")
				fmt.Println("      for Codex see \"rex-restore install --codex-hook\" in the README.")
			}
		}
	} else {
		fmt.Println("info  not inside a Rex pane; pane checks skipped")
	}
	p := policyFile()
	if f, err := os.Open(p); err == nil {
		_, perr := policy.Parse(f)
		f.Close()
		ok(perr == nil, "policy file", fmt.Sprintf("%s %v", p, errText(perr)))
	} else if !errors.Is(err, fs.ErrNotExist) {
		ok(false, "policy file", fmt.Sprintf("%s %v; nothing runs by itself until it can be read", p, err))
	}
	if _, known, err := envsave.LoadUser(); err != nil {
		detail := envsave.UserFile() + ": " + err.Error()
		if !known {
			detail += "; no variables are saved until it can be read"
		}
		ok(false, "variable names file", detail)
	}
	// Asks the kubectl binary for its option list. This does not contact a
	// cluster.
	if kubectl, err := exec.LookPath("kubectl"); err == nil {
		kctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		out, err := exec.CommandContext(kctx, kubectl, "options").Output()
		cancel()
		if err == nil {
			missing := policy.MissingGlobals("kubectl", string(out))
			ok(len(missing) == 0, "kubectl options known", "options before the subcommand that rex-restore does not know make a line a prefill: "+strings.Join(missing, " "))
		}
	}
	return nil
}

// describeRecord puts one of Rex's resume records on a line: the command,
// whether Rex trusts it, and Rex's reason if it does not. The field names
// are Rex's; fields it does not send are left out.
func describeRecord(r map[string]any) string {
	var parts []string
	for _, key := range []string{"argv", "command", "cwd", "rule"} {
		switch v := r[key].(type) {
		case string:
			if v != "" {
				parts = append(parts, key+"="+strconv.Quote(v))
			}
		case []any:
			words := make([]string, len(v))
			for i, w := range v {
				words[i] = fmt.Sprint(w)
			}
			parts = append(parts, key+"="+strconv.Quote(strings.Join(words, " ")))
		}
	}
	if t, ok := r["trusted"].(bool); ok {
		if t {
			parts = append(parts, "trusted: Rex will run it after a restart")
		} else {
			parts = append(parts, fmt.Sprintf("NOT trusted (%v): Rex will not run it", r["untrusted_reason"]))
		}
	}
	if len(parts) == 0 {
		data, _ := json.Marshal(r)
		return string(data)
	}
	return strings.Join(parts, ", ")
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return "- " + err.Error()
}

// daemonRunning reports whether a daemon holds the state directory's lock.
func daemonRunning(root string) bool {
	f, err := os.OpenFile(filepath.Join(root, "daemon.lock"), os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}
