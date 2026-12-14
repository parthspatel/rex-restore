package replay

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Guard decides whether a command may be started again without asking.
//
// Starting a command by itself is only safe when starting it does not bring
// the server down again, and when the user has not said no to it:
//
//   - A command is started only when something shows that the server lived at
//     least MinUptime after the command started: the time its pane lost the
//     terminal, or a capture of the pane. Otherwise it is held: put at the
//     prompt instead, until a run of it outlives MinUptime. A server death is
//     not traced to one pane, so every command started shortly before it is
//     held alike. With nothing to go by (power loss, a killed shell), the
//     command is held too: holding wrongly costs one Enter, starting wrongly
//     can cost a loop.
//   - A command the user stopped during the wait is not started again until
//     the user has run something in the pane.
//   - When the server has started MaxStarts times within Window, nothing is
//     started by itself in any pane.
type Guard struct {
	MinUptime time.Duration
	Window    time.Duration
	MaxStarts int
}

// DefaultGuard holds the thresholds from the plan.
var DefaultGuard = Guard{MinUptime: time.Minute, Window: 5 * time.Minute, MaxStarts: 3}

// unknownStarts is what NoteStart returns when it cannot count: more than
// any limit, so that nothing is started.
const unknownStarts = 1 << 30

type ledger struct {
	Cmd  string `json:"cmd"`
	Held bool   `json:"held"`
}

func ledgerPath(blockDir string) string   { return filepath.Join(blockDir, "autorun.json") }
func declinedPath(blockDir string) string { return filepath.Join(blockDir, "declined") }

// Allow reports whether the command in res may be run without asking, and if
// not, a sentence saying why. starts is the number of server starts within
// the window, from NoteStart.
func (g Guard) Allow(blockDir string, res Result, srv Server, starts int) (bool, string) {
	unlock, err := lockDir(blockDir)
	if err != nil {
		return false, "rex-restore could not lock its state; not started automatically"
	}
	defer unlock()

	var led ledger
	if data, err := os.ReadFile(ledgerPath(blockDir)); err == nil {
		_ = json.Unmarshal(data, &led)
	}
	known := led.Cmd == res.Running
	if !known {
		led = ledger{Cmd: res.Running}
	}
	why := ""
	switch {
	case !res.RunningAt.IsZero():
		// The command did run. What shows how long the server lived after
		// it started? Nothing dated after this server's start counts: the
		// old shell may have noted its end late.
		//
		// The pane's own note is written when its program has exited, which
		// a program that is slow to die delays. Where the daemon saw the
		// server go away, the life ends there at the latest.
		//
		// The note is of the last run the daemon saw end, which need not be
		// the one this command started in: the pane may have sat through a
		// later run without being replayed, and two servers may share one
		// state directory. Where the saved state names its run, only that
		// run's end counts. Where it does not, the note must at least be of
		// a run that had begun when the command started; one that does not
		// say when its run began can still shorten the life, never vouch
		// for it.
		//
		// A note of another run that began after the command started still
		// says one thing, whoever's it is: taken for a later run of this
		// pane's server, the command's own had ended by then. That can only
		// shorten the life.
		run, began, died, slow := serverEnd(filepath.Dir(filepath.Dir(blockDir)), srv)
		var later time.Time // a later run began here: this command's had ended
		sure := false       // the note is of the run the command started in
		switch {
		case res.Run != "" && res.Run == run:
			sure = true
		case res.Run != "" || began.After(res.RunningAt):
			if began.After(res.RunningAt) {
				later = began
			}
			died = time.Time{}
		case began.IsZero():
		default:
			sure = true
		}
		// A note written after this run had started gives this run's start
		// for the end: a time at which nobody saw the old server alive. It
		// may shorten a life; it vouches for none, named or not.
		sure = sure && !slow
		var end time.Time
		for _, at := range []time.Time{res.EndedAt, res.SeenAt} {
			if at.After(srv.Started) {
				continue
			}
			if !died.Before(res.RunningAt) && at.After(died) {
				at = died
			}
			if !later.IsZero() && at.After(later) {
				at = later
			}
			if at.After(end) {
				end = at
			}
		}
		// The pane left nothing usable: its shell noted its end only after
		// the next server was up (a restart within a tenth of a second
		// does that), or not at all. The command was still the pane's
		// running one, so it ran until the server went away, if the
		// daemon saw when that was.
		if sure && !end.After(res.RunningAt) && died.After(res.RunningAt) {
			end = died
		}
		switch life := end.Sub(res.RunningAt); {
		case end.IsZero() || life <= 0:
			led.Held = true
			why = "nothing shows how long this command ran before Rex stopped; not started automatically"
		case life < g.MinUptime:
			led.Held = true
			why = fmt.Sprintf("Rex stopped %d s into this command; not started automatically", int(life.Seconds()))
		default:
			led.Held = false
		}
	case strings.TrimSpace(readLine(declinedPath(blockDir))) == strings.TrimSpace(res.Running):
		// Offered at the last start, and the user stopped it, or the pane
		// could not be put back the way it was.
		why = "not started automatically last time, and not run since"
	case led.Held:
		// Held earlier, and not run since: nothing new is known about it.
		why = "not started automatically at the last restart, and not run since"
	case !known:
		// Offered at an earlier start, when no rule let it run by itself
		// (a rules file that could not be read, a rule added since), and
		// not run since. Nothing ever showed how long it lives.
		led.Held = true
		why = "only offered at the last restart, and not run since; not started automatically"
	}
	if why == "" && starts >= g.MaxStarts {
		if starts >= unknownStarts {
			why = "rex-restore could not count Rex's recent starts; nothing is started automatically"
		} else {
			why = fmt.Sprintf("Rex has started %d times in %s; nothing is started automatically", starts, g.Window)
		}
	}
	data, err := json.Marshal(led)
	if err == nil {
		err = writeFile(ledgerPath(blockDir), data)
	}
	if err != nil && why == "" {
		// Never run by itself what cannot be recorded.
		why = "rex-restore could not record this start; not started automatically"
	}
	return why == "", why
}

// NoteServerEnd records when the server run instance, which started at
// started, was seen to go away.
func NoteServerEnd(root, instance string, started, at time.Time) error {
	line := instance + "\t" + at.UTC().Format(time.RFC3339Nano)
	if !started.IsZero() {
		line += "\t" + started.UTC().Format(time.RFC3339Nano)
	}
	return writeFile(filepath.Join(root, "server-end"), []byte(line+"\n"))
}

// serverEnd returns which run before srv was seen to go away, when, and when
// it had started, as far as that was noted, and zero values otherwise. slow
// says the end was noted after srv had started, and is given as that start.
func serverEnd(root string, srv Server) (run string, began, end time.Time, slow bool) {
	f := strings.Split(readLine(filepath.Join(root, "server-end")), "\t")
	if len(f) < 2 || f[0] == "" || f[0] == srv.Instance {
		return "", time.Time{}, time.Time{}, false
	}
	end, err := time.Parse(time.RFC3339Nano, f[1])
	if err != nil {
		return "", time.Time{}, time.Time{}, false
	}
	if len(f) > 2 {
		if t, err := time.Parse(time.RFC3339Nano, f[2]); err == nil && !t.After(end) {
			began = t
		}
	}
	if end.After(srv.Started) {
		// The daemon was slow to see it: a run that had begun before this
		// one did was over by the time this one began. Without its start
		// there is no telling the note is not of a run beside this one.
		// (The caller vouches on such a note only for state that names
		// this very run; then no start is needed.)
		if !began.IsZero() && !began.Before(srv.Started) {
			return "", time.Time{}, time.Time{}, false
		}
		end, slow = srv.Started, true
	}
	return f[0], began, end, slow
}

// Hold records that cmd must not be started by itself in this pane, for a
// reason of the caller's. Like any hold it lasts until a run of the command
// outlives MinUptime, which only the user can start.
func Hold(blockDir, cmd string) error {
	unlock, err := lockDir(blockDir)
	if err != nil {
		return err
	}
	defer unlock()
	data, err := json.Marshal(ledger{Cmd: cmd, Held: true})
	if err != nil {
		return err
	}
	return writeFile(ledgerPath(blockDir), data)
}

// Unjudged removes what the guard noted about the pane's command at an
// earlier start. It is for a start at which the command was only offered and
// the guard was not asked: a later start then treats the command as one that
// was never allowed to run by itself.
func Unjudged(blockDir string) {
	_ = os.Remove(ledgerPath(blockDir))
}

// Forget drops what is remembered about the pane's command. Called when a
// pane comes back with nothing in flight.
func Forget(blockDir string) {
	_ = os.Remove(ledgerPath(blockDir))
	_ = os.Remove(declinedPath(blockDir))
	_ = os.Remove(filepath.Join(blockDir, "pending"))
}

// NoteStart records this server run in root and returns how many runs
// started within window of it, itself included. When it cannot read or
// record that, it returns a number above any limit.
//
// Runs dated after this one are counted as well: they are there because the
// clock was set back, and they are recent starts all the same.
func NoteStart(root string, srv Server, window time.Duration) int {
	lock, err := os.OpenFile(filepath.Join(root, "starts.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return unknownStarts
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) != nil {
		return unknownStarts
	}
	path := filepath.Join(root, "starts")
	var keep []string
	found := false
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return unknownStarts
	}
	for _, line := range strings.Split(string(data), "\n") {
		id, at, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, at)
		if err != nil || t.Before(srv.Started.Add(-window)) || t.After(srv.Started.Add(window)) {
			continue
		}
		if id == srv.Instance {
			found = true
		}
		keep = append(keep, line)
	}
	if !found {
		keep = append(keep, srv.Instance+"\t"+srv.Started.UTC().Format(time.RFC3339Nano))
		if writeFile(path, []byte(strings.Join(keep, "\n")+"\n")) != nil {
			return unknownStarts
		}
	}
	return len(keep)
}

// writeFile replaces path through a rename.
func writeFile(path string, data []byte) error {
	tmp := fmt.Sprintf("%s.tmp-%d", path, os.Getpid())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
