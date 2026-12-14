// Package replay decides what a pane's shell prints and does when it starts,
// and moves saved state between its two generations.
//
// A pane's state lives in two directories:
//
//	live/      written during the current server run
//	restored/  the last generation carried over from an earlier run
//
// State is never held anywhere else, so a crash at any point leaves it in one
// of the two. "restored/replayed" names the server run that last printed the
// generation, which is what stops it being printed twice in one run.
package replay

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Divider is the start of the line printed under replayed output.
const Divider = "── restored by rex-restore"

// Server describes the server run the pane's shell started in.
type Server struct {
	Instance string    // changes with every server start
	Started  time.Time // when this run started
	APIOK    bool      // false when Rex's API is newer than rex-restore was tested with
}

// Result is what the shell hook should do after the output was printed.
type Result struct {
	Replayed bool   // this call claimed the saved state for the current run
	Printed  bool   // scrollback was printed
	Cwd      string // directory to change to, or empty
	// CwdLost is the saved directory when it is no longer there to change
	// to, and empty otherwise.
	CwdLost string
	// Running is the command to offer again: the one that was running when
	// the server stopped, or one offered at an earlier start that the user
	// has neither run nor replaced since.
	Running string
	// Expanded is Running after the shell expanded its aliases, or empty
	// when that was not recorded.
	Expanded  string
	RunningAt time.Time // when that command started; zero if it never ran
	EndedAt   time.Time // when the pane lost its terminal; zero if unknown
	SeenAt    time.Time // when the pane was last captured; zero if never
	// Run is the server run the saved state was captured in, or empty when
	// nobody who knew noted it.
	Run string
}

// Stale reports whether live/ holds state and all of it predates since: it
// was written by an earlier server run and nothing in this run has touched it.
func Stale(blockDir string, since time.Time) bool {
	entries, err := os.ReadDir(filepath.Join(blockDir, "live"))
	if err != nil || len(entries) == 0 {
		return false
	}
	for _, e := range entries {
		// "ended" is written by the old run's shell as it loses its
		// terminal. A program that is slow to exit delays it, possibly until
		// after the next server has started; it still belongs to the old
		// run. The same goes for a half-written file of that shell.
		if e.Name() == "ended" || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if info, err := e.Info(); err == nil && !info.ModTime().Before(since) {
			return false
		}
	}
	return true
}

// Pending reports whether the block has state from an earlier run that this
// run has not replayed yet. Capturing the pane now could replace it.
func Pending(blockDir string, srv Server) bool {
	if Stale(blockDir, srv.Started) {
		return true
	}
	if entries, _ := filepath.Glob(filepath.Join(blockDir, "claimed.*")); len(entries) > 0 {
		return true
	}
	if !nonEmpty(filepath.Join(blockDir, "restored", "scrollback.vt")) {
		return false
	}
	return readLine(filepath.Join(blockDir, "restored", "replayed")) != srv.Instance
}

// Settle folds an earlier run's live/ into restored/ and returns whether
// restored/ now exists. It prints nothing. After it, live/ is either absent or
// belongs to the current run.
//
// A live/ with a capture replaces restored/. A live/ without one (the run
// ended before its first capture landed) only contributes its directory and
// command, so the scrollback already in restored/ is kept.
func Settle(blockDir string, since time.Time) (bool, error) {
	live := filepath.Join(blockDir, "live")
	restored := filepath.Join(blockDir, "restored")
	adoptClaims(blockDir, restored)

	if Stale(blockDir, since) {
		switch {
		case nonEmpty(filepath.Join(live, "scrollback.vt")) || !exists(restored):
			// A run that ended before its shell took the baseline of its
			// environment knows nothing about it: what the generation before
			// had saved still holds.
			if !exists(filepath.Join(live, "env_base")) {
				for _, name := range []string{"env", "env_over", "env_base"} {
					_ = os.Rename(filepath.Join(restored, name), filepath.Join(live, name))
				}
			}
			if err := os.RemoveAll(restored); err != nil {
				return false, err
			}
			if err := os.Rename(live, restored); err != nil {
				return false, err
			}
		default:
			// "running" is authoritative in live/: without it, no command was
			// in flight, whatever the older generation says.
			_ = os.Remove(filepath.Join(restored, "running"))
			_ = os.Remove(filepath.Join(restored, "ended"))
			// And the run they are of: the older generation's is not it.
			_ = os.Remove(filepath.Join(restored, "run"))
			names := []string{"cwd", "last_cmd", "running", "ended", "run"}
			// The same goes for the saved environment, once the run's shell
			// had taken its baseline.
			if exists(filepath.Join(live, "env_base")) {
				_ = os.Remove(filepath.Join(restored, "env"))
				_ = os.Remove(filepath.Join(restored, "env_over"))
				names = append(names, "env", "env_over", "env_base")
			}
			for _, name := range names {
				if exists(filepath.Join(live, name)) {
					_ = os.Rename(filepath.Join(live, name), filepath.Join(restored, name))
				}
			}
			if err := os.RemoveAll(live); err != nil {
				return false, err
			}
		}
	}
	return exists(restored), nil
}

// adoptClaims deals with "claimed.<pid>" directories, which an earlier
// version of the shell hook used while printing. One that holds scrollback
// becomes restored/ if there is none; the rest are removed.
func adoptClaims(blockDir, restored string) {
	claims, _ := filepath.Glob(filepath.Join(blockDir, "claimed.*"))
	for _, c := range claims {
		pid, _ := strconv.Atoi(strings.TrimPrefix(filepath.Base(c), "claimed."))
		if pid > 1 && syscall.Kill(pid, 0) == nil {
			continue // its shell is still printing
		}
		if nonEmpty(filepath.Join(c, "scrollback.vt")) && !nonEmpty(filepath.Join(restored, "scrollback.vt")) {
			_ = os.RemoveAll(restored)
			if os.Rename(c, restored) == nil {
				continue
			}
		}
		_ = os.RemoveAll(c)
	}
}

// Run is called by the outermost shell of a pane when it starts. It prints
// the earlier run's scrollback to out, at most once per server run, and
// returns what else the shell should restore.
//
// It prints nothing when the pane's state belongs to the current run: the
// shell is then starting in a pane that was already running, and its screen
// is still there.
func Run(blockDir string, srv Server, out io.Writer) (Result, error) {
	unlock, err := lockDir(blockDir)
	if err != nil {
		return Result{}, err
	}
	defer unlock()

	have, err := Settle(blockDir, srv.Started)
	if err != nil || !have {
		return Result{}, err
	}
	if exists(filepath.Join(blockDir, "live")) {
		return Result{}, nil // the current run has already written state
	}
	restored := filepath.Join(blockDir, "restored")
	marker := filepath.Join(restored, "replayed")
	if readLine(marker) == srv.Instance {
		return Result{}, nil // already printed in this run
	}
	if !srv.APIOK {
		// Keep the state, unprinted and unmarked, for a run that allows it.
		return Result{}, nil
	}
	// Mark first: if this process dies while printing, the pane is not
	// printed twice in this run, and the next run still has the state.
	if err := os.WriteFile(marker, []byte(srv.Instance+"\n"), 0o600); err != nil {
		return Result{}, err
	}
	res := Result{Replayed: true}
	if data, err := os.ReadFile(filepath.Join(restored, "scrollback.vt")); err == nil && len(data) > 0 {
		stamp := ""
		if s := readLine(filepath.Join(restored, "stamp")); s != "" {
			stamp = " · saved " + s
		}
		fmt.Fprintf(out, "\x1b[0m%s\x1b[0m\x1b[2m%s%s ──\x1b[0m\r\n", data, Divider, stamp)
		res.Printed = true
	}
	if dir := readLine(filepath.Join(restored, "cwd")); dir != "" {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			res.Cwd = dir
		} else {
			res.CwdLost = dir
		}
	}
	if res.Running, res.Expanded = readCommand(filepath.Join(restored, "running")); res.Running != "" {
		res.RunningAt = modTime(filepath.Join(restored, "running"))
		res.EndedAt = modTime(filepath.Join(restored, "ended"))
		res.Run = readLine(filepath.Join(restored, "run"))
		for _, name := range []string{"scrollback.vt", "meta.json"} {
			if at := modTime(filepath.Join(restored, name)); at.After(res.SeenAt) {
				res.SeenAt = at
			}
		}
	} else {
		// Offered at an earlier start and never run: without this, a command
		// the user had not got round to would vanish at the next restart.
		res.Running, res.Expanded = readCommand(filepath.Join(blockDir, "pending"))
	}
	return res, nil
}

func lockDir(blockDir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(blockDir, "replay.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

func modTime(path string) time.Time {
	st, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return st.ModTime()
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func nonEmpty(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Size() > 0
}

// readCommand reads a recorded command: the line as typed and, on a second
// line, the same after alias expansion. Files written by an earlier version
// have one line.
func readCommand(path string) (typed, expanded string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", ""
	}
	typed, rest, _ := strings.Cut(string(data), "\n")
	expanded, _, _ = strings.Cut(rest, "\n")
	// One form everywhere: the hook's notes about a command (stopped by the
	// user, offered) are compared with it.
	return strings.TrimSpace(typed), strings.TrimSpace(expanded)
}

// WritePending records the command offered to the user, in the same two-line
// form, until the user runs or replaces it.
func WritePending(blockDir, typed, expanded string) error {
	text := typed + "\n"
	if expanded != "" && expanded != typed {
		text += expanded + "\n"
	}
	return writeFile(filepath.Join(blockDir, "pending"), []byte(text))
}

func readLine(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(data), "\n")
	return line
}
