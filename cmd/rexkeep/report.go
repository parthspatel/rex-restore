package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"rexkeep/internal/osc7577"
)

// Shells never own a resume record. A report with a shell's pid would make
// Rex start the command in place of the pane's shell prompt for as long as
// that shell lives, whatever the user has done in the pane since.
var shellNames = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "fish": true, "dash": true, "ksh": true,
	"nu": true, "ash": true, "mksh": true, "oksh": true, "pdksh": true, "yash": true,
	"tcsh": true, "csh": true, "login": true, "elvish": true, "xonsh": true,
	"pwsh": true, "powershell": true, "rc": true, "es": true, "ion": true, "osh": true,
	"ysh": true, "oil": true, "murex": true, "nushell": true, "ksh93": true,
}

var versionSuffix = regexp.MustCompile(`-?[0-9][0-9.]*$`)

// isShell reports whether name is a shell: one of the known names, also
// with a version on it (zsh-5.9, bash5), or the user's login shell.
func isShell(name string) bool {
	if shellNames[name] || shellNames[versionSuffix.ReplaceAllString(name, "")] {
		return true
	}
	return name != "" && name == filepath.Base(os.Getenv("SHELL"))
}

// ttyForm is a terminal as ps names it: ttys003 on macOS, pts/3 on Linux.
var ttyForm = regexp.MustCompile(`^(tty[0-9A-Za-z]+|pts/[0-9]+)$`)

// commLimit is where Linux cuts the names ps reports.
const commLimit = 15

var sessionIDForm = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{7,127}$`)

// proc is one process as far as report needs to know it.
type proc struct {
	pid, ppid int
	name      string // base name of the executable
	tty       string // device under /dev, or empty
}

// lookup reads one process. It is a variable so tests can supply a process
// tree.
var lookup = lookupPS

func lookupPS(pid int) (proc, error) {
	out, err := exec.Command("ps", "-o", "ppid=,tty=,comm=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return proc{}, err
	}
	f := strings.Fields(strings.TrimSpace(string(out)))
	if len(f) < 3 {
		return proc{}, fmt.Errorf("unexpected ps output for pid %d", pid)
	}
	ppid, err := strconv.Atoi(f[0])
	if err != nil {
		return proc{}, err
	}
	p := proc{pid: pid, ppid: ppid, name: filepath.Base(strings.TrimPrefix(strings.Join(f[2:], " "), "-"))}
	if f[1] != "??" && f[1] != "?" && f[1] != "-" {
		p.tty = f[1]
	}
	return p, nil
}

// owner finds the nearest ancestor of this process that is the program
// called name: the process a resume record belongs to.
func owner(name string) (proc, error) {
	if isShell(name) {
		return proc{}, fmt.Errorf("%s is a shell; a shell cannot own a resume record", name)
	}
	pid := os.Getppid()
	for depth := 0; depth < 32 && pid > 1; depth++ {
		p, err := lookup(pid)
		if err != nil {
			return proc{}, err
		}
		if p.name == name || len(p.name) == commLimit && strings.HasPrefix(name, p.name) {
			return p, nil
		}
		pid = p.ppid
	}
	return proc{}, fmt.Errorf("no process named %s above this one", name)
}

// runReport tells Rex how to bring a program back after a restart, for
// programs that do not say so themselves.
//
//	rexkeep report --owner NAME [--cwd DIR] -- COMMAND [ARG...]
//	rexkeep report --owner NAME --clear
//	rexkeep report --agent codex        (as a Codex SessionStart hook)
//
// The record belongs to the nearest process above this one that is called
// NAME; it goes away when that process exits. Outside a terminal that
// supports Program Resume this does nothing and succeeds, so it is safe as a
// hook everywhere.
func runReport(args []string) error {
	var ownerName, agent, cwd string
	clear := false
	var argv []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			argv = args[i+1:]
			i = len(args)
		case a == "--clear":
			clear = true
		case (a == "--owner" || a == "--agent" || a == "--cwd") && i+1 < len(args):
			i++
			switch a {
			case "--owner":
				ownerName = args[i]
			case "--agent":
				agent = args[i]
			default:
				cwd = args[i]
			}
		default:
			return fmt.Errorf("report: unexpected %q", a)
		}
	}
	token := os.Getenv(osc7577.TokenEnv)
	if token == "" {
		return nil // not in a terminal that resumes programs
	}
	switch agent {
	case "":
	case "codex":
		// Codex passes the hook a JSON object on standard input. Rex's rule
		// for Codex trusts exactly "codex resume <session id>".
		var in struct {
			SessionID string `json:"session_id"`
			Cwd       string `json:"cwd"`
		}
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &in); err != nil {
			return fmt.Errorf("report: the hook input is not JSON: %w", err)
		}
		if !sessionIDForm.MatchString(in.SessionID) {
			return errors.New("report: the hook input has no usable session_id")
		}
		ownerName, argv = "codex", []string{"codex", "resume", in.SessionID}
		if cwd == "" {
			cwd = in.Cwd
		}
	default:
		return fmt.Errorf("report: no reporter for agent %q", agent)
	}
	if ownerName == "" {
		return errors.New("report: --owner NAME or --agent codex is required")
	}
	if clear == (len(argv) > 0) {
		return errors.New("report: give either a command after -- or --clear")
	}
	own, err := owner(ownerName)
	if err != nil {
		return fmt.Errorf("report: %w", err)
	}
	if agent != "" && !interactive(own.pid) {
		// The hooks file is global: it also fires for "codex exec" in a
		// script and for the servers an editor starts. Reporting those
		// would make Rex open a conversation in their place.
		return nil
	}
	if cwd == "" && !clear {
		cwd, _ = os.Getwd()
	}
	var seq string
	if clear {
		seq, err = osc7577.Clear(own.pid, time.Now(), token)
	} else {
		seq, err = osc7577.Report(own.pid, time.Now(), argv, cwd, token)
	}
	if err != nil {
		if !clear {
			// What cannot be reported must not leave the command reported
			// before it to be resumed in its place.
			if seq, cerr := osc7577.Clear(own.pid, time.Now(), token); cerr == nil {
				_ = writeTTY(own, seq)
			}
		}
		return fmt.Errorf("report: %w", err)
	}
	return writeTTY(own, seq)
}

// background are the ways to start an agent that are not a conversation in
// the pane.
var background = map[string]bool{
	"exec": true, "e": true, "mcp": true, "mcp-server": true, "app-server": true,
	"login": true, "logout": true, "completion": true, "proto": true, "review": true,
	"apply": true, "cloud": true, "sandbox": true, "debug": true,
}

// foreground reads what interactive needs about a process: its process
// group, the group in the foreground of its terminal, and its arguments. It
// is a variable so tests can answer for a process that is not there.
var foreground = foregroundPS

func foregroundPS(pid int) (pgid, tpgid int, args []string, err error) {
	out, err := exec.Command("ps", "-o", "pgid=,tpgid=,args=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, 0, nil, err
	}
	f := strings.Fields(string(out))
	if len(f) < 3 {
		return 0, 0, nil, fmt.Errorf("unexpected ps output for pid %d", pid)
	}
	if pgid, err = strconv.Atoi(f[0]); err != nil {
		return 0, 0, nil, err
	}
	if tpgid, err = strconv.Atoi(f[1]); err != nil {
		return 0, 0, nil, err
	}
	return pgid, tpgid, f[2:], nil
}

// interactive reports whether the agent process is the program the user is
// talking to in its terminal. When that cannot be found out, it is not.
func interactive(pid int) bool {
	pgid, tpgid, args, err := foreground(pid)
	if err != nil || pgid != tpgid {
		return false
	}
	// Any word, not the first one that is no option: an option's value
	// may stand before the subcommand.
	for _, a := range args[1:] {
		if background[a] {
			return false
		}
	}
	return true
}

// writeTTY sends seq to the terminal the owner runs in. A hook may have no
// controlling terminal of its own, so the owner's device is tried first.
func writeTTY(own proc, seq string) error {
	var paths []string
	if ttyForm.MatchString(own.tty) {
		paths = append(paths, "/dev/"+own.tty)
	}
	paths = append(paths, "/dev/tty")
	var last error
	for _, p := range paths {
		f, err := os.OpenFile(p, os.O_WRONLY, 0)
		if err != nil {
			last = err
			continue
		}
		_, err = f.WriteString(seq)
		f.Close()
		if err == nil {
			return nil
		}
		last = err
	}
	return fmt.Errorf("report: no terminal to write to: %w", last)
}
