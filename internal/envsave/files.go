package envsave

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Files of a pane, in its block directory:
//
//	live/env_base  the allowed variables at the shell's first prompt
//	live/env       the allowed variables whose value differs from the baseline
//	live/env_over  those of them that were showing over a value of direnv's
//	live/env_base_over  names showing over a value of direnv's at that first prompt
//	env_applied    names a restore gave the shell before that first prompt
//	env.seq        which prompt's save was written last
//
// In env_base and env, a name alone on a line is a variable with a value
// that is not saved. In env it means the pane gave it that value: it cannot
// be put back, and the pane is then not as it was. In env_base a mark of the
// value follows the name ("NAME:1f3a"), by which a later change is seen.
//
// The files in live/ move to restored/ with the rest of the generation.

// Save records the pane's variables. environ is the environment of the
// pane's shell. With base set, it first takes the baseline: this is done once
// per shell, at its first prompt.
//
// A variable a restore set before that prompt is not part of the baseline
// just because it is there: it keeps the baseline value it had before the
// restart, so it goes on counting as changed by the pane.
//
// Each prompt starts a Save of its own in the background. They take turns,
// and one that finds no baseline yet waits a moment for the one that takes
// it, so that a quick second prompt is not lost. seq, "<shell pid>:<prompt
// number>" or empty, puts them in order: a Save from an earlier prompt of
// the same shell than the last one written does nothing, or, if it is the
// one that takes the baseline, only that.
func Save(blockDir string, environ, user []string, base bool, seq string) error {
	live := filepath.Join(blockDir, "live")
	if err := os.MkdirAll(live, 0o700); err != nil {
		return err
	}
	for try := 0; ; try++ {
		done, err := save(blockDir, live, environ, user, base, seq)
		if done || err != nil || try >= 10 {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// older reports whether seq is from an earlier prompt of the same shell
// than last.
func older(seq, last string) bool {
	pid, n, ok := strings.Cut(seq, ":")
	lastPid, lastN, lastOK := strings.Cut(last, ":")
	if !ok || !lastOK || pid != lastPid {
		return false
	}
	a, err1 := strconv.Atoi(n)
	b, err2 := strconv.Atoi(lastN)
	return err1 == nil && err2 == nil && a < b
}

func save(blockDir, live string, environ, user []string, base bool, seq string) (done bool, err error) {
	lock, err := os.OpenFile(filepath.Join(blockDir, "env.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return false, err
	}
	seqPath := filepath.Join(blockDir, "env.seq")
	late := false
	if last, err := os.ReadFile(seqPath); seq != "" && err == nil {
		late = older(seq, strings.TrimSpace(string(last)))
	}
	if late && !base {
		return true, nil
	}
	p := pick(environ, user)
	cur, unknown := p.own, p.unknown
	if base {
		baseline := map[string]string{}
		for n, v := range cur {
			baseline[n] = v
		}
		odd, marks := map[string]bool{}, map[string]string{}
		for n := range unknown {
			odd[n], marks[n] = true, p.marks[n]
		}
		// What shows over direnv's value before the pane has done anything
		// is a startup file's doing (one that loads direnv early and sets
		// the variable later), unless rex-restore has just put it back.
		//
		// Only a shell that starts a pane says so (REXRESTORE_FRESH, from the
		// hook, at its first prompt). One that replaced another, or took
		// its baseline late, carries what the pane itself has set.
		startOver := map[string]bool{}
		for _, kv := range environ {
			if kv == "REXRESTORE_FRESH=1" {
				for n := range p.over {
					startOver[n] = true
				}
			}
		}
		applied := filepath.Join(blockDir, "env_applied")
		if data, err := os.ReadFile(applied); err == nil {
			for _, n := range strings.Fields(string(data)) {
				delete(startOver, n)
			}
			old, oldOdd := map[string]string{}, map[string]string{}
			if b, err := os.ReadFile(filepath.Join(blockDir, "restored", "env_base")); err == nil {
				old, oldOdd = Decode(b), oddMarks(b)
				for n, v := range refused(b) {
					oldOdd[n] = mark(n, v) // written as a value under earlier rules
				}
			}
			for _, n := range strings.Fields(string(data)) {
				delete(baseline, n)
				delete(odd, n)
				delete(marks, n)
				if v, ok := old[n]; ok {
					baseline[n] = v
				} else if m, was := oldOdd[n]; was {
					// A value that was not saved at the old baseline:
					// carried as that, mark and all, so that an unset of
					// it in the pane is still one after this restart.
					odd[n], marks[n] = true, m
				}
			}
		}
		// The baseline first: once it is there, the list of applied names
		// has done its work, and a crash in between repeats this step.
		// With the names whose value at this point is not one to save:
		// such a value seen later is then nothing the pane did.
		if err := write(filepath.Join(live, "env_base"), append(Encode(baseline), encodeMarked(odd, marks)...)); err != nil {
			return false, err
		}
		if err := write(filepath.Join(live, "env_base_over"), encodeOdd(startOver)); err != nil {
			return false, err
		}
		_ = os.Remove(applied)
		if late {
			// A later prompt of this shell has saved already. What it
			// wrote stays: this environment is older than that one.
			return true, nil
		}
	}
	data, err := os.ReadFile(filepath.Join(live, "env_base"))
	if err != nil {
		return false, nil // no baseline yet: nothing can be told apart
	}
	baseline := Decode(data)
	changed := map[string]string{}
	for n, v := range cur {
		if baseline[n] != v {
			changed[n] = v
		}
	}
	// Set by a startup file and unset in the pane: saved as empty.
	for n, v := range baseline {
		if _, has := cur[n]; !has && v != "" && !unknown[n] && Allowed(n, user) {
			changed[n] = ""
		}
	}
	// Given a value in the pane that is not saved. It cannot be put back,
	// and that has to be known at the restart.
	//
	// A value that was not saved at the baseline either is the pane's doing
	// only if it is another one now, which its mark shows. A baseline from
	// before marks were written has none: nothing is concluded then.
	lost := map[string]bool{}
	wasOdd := oddMarks(data)
	for n, v := range refused(data) {
		wasOdd[n] = mark(n, v) // written as a value under earlier rules
	}
	for n := range unknown {
		if m, was := wasOdd[n]; !was || m != "" && m != p.marks[n] {
			lost[n] = true
		}
	}
	// Had such a value at the baseline and has none now: unset in the pane.
	for n := range wasOdd {
		if _, has := cur[n]; !has && !unknown[n] && Allowed(n, user) {
			changed[n] = ""
		}
	}
	// Before env, which is what a reader looks for first.
	// What the pane set over direnv's value is the pane's doing whatever
	// the baseline says: after a restart direnv's value would show.
	//
	// Except what showed over direnv's at the baseline already and has not
	// changed since: that is a startup file's doing, and comes back with
	// the startup file, as whatever it says then.
	startOver := map[string]bool{}
	if b, err := os.ReadFile(filepath.Join(live, "env_base_over")); err == nil {
		for _, n := range strings.Fields(string(b)) {
			startOver[n] = true
		}
	}
	over := map[string]bool{}
	for n := range p.over {
		if !Allowed(n, user) {
			continue
		}
		if was, had := baseline[n]; startOver[n] && !unknown[n] {
			if now, has := cur[n]; has == had && now == was {
				continue
			}
		}
		if unknown[n] {
			// Not one to save, and direnv's would show instead. Unless it
			// showed at the baseline already, the same value: a startup
			// file's doing, which comes back with the startup file.
			if m, was := wasOdd[n]; !startOver[n] || !was || m != "" && m != p.marks[n] {
				lost[n] = true
			}
			continue
		}
		changed[n] = cur[n] // empty for a variable the pane unset
		over[n] = true
	}
	overPath := filepath.Join(live, "env_over")
	if len(over) == 0 {
		if err := os.Remove(overPath); err != nil && !os.IsNotExist(err) {
			return false, err
		}
	} else if err := write(overPath, encodeOdd(over)); err != nil {
		return false, err
	}
	path := filepath.Join(live, "env")
	if len(changed) == 0 && len(lost) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return false, err
		}
	} else if err := write(path, append(Encode(changed), encodeOdd(lost)...)); err != nil {
		return false, err
	}
	if seq != "" {
		_ = write(seqPath, []byte(seq+"\n"))
	}
	return true, nil
}

// Var is one variable to set in a restored pane.
type Var struct{ Name, Value string }

// Restored is what a restored pane gets back.
type Restored struct {
	Vars []Var
	// Unset are variables the pane had unset although a startup file sets
	// them.
	Unset []string
	// Venv is a Python environment to activate, or empty.
	Venv string
	// Over are the names in Vars whose value the pane had set over one
	// that direnv gives the directory. Such a value is set again over
	// direnv's; any other gives way to it.
	Over []string
	// Dropped are saved variables that are not set again, each with the
	// reason. A command must not run by itself in a pane that has lost one:
	// it could reach a different cluster or account than before.
	Dropped []string
}

// Restore reads the variables saved in blockDir/restored and decides which
// are set again. activateVenv says whether a saved Python environment is
// activated; without it VIRTUAL_ENV is dropped, because the variable alone,
// without the PATH that goes with it, would only mislead. userKnown is false
// when the user's list of names could not be read: a saved name is then not
// dropped for being absent from it.
//
// It also notes the names it gives back, for the next baseline.
func Restore(blockDir string, user []string, userKnown, activateVenv bool) (Restored, error) {
	var res Restored
	applied := filepath.Join(blockDir, "env_applied")
	data, err := os.ReadFile(filepath.Join(blockDir, "restored", "env"))
	if err != nil {
		_ = os.Remove(applied)
		return res, nil
	}
	saved := Decode(data)
	for _, n := range Odd(data) {
		if _, has := saved[n]; !has {
			res.Dropped = append(res.Dropped, n+" had a value that is not saved")
		}
	}
	// Saved by an earlier rex-restore, whose rules let the value through.
	old := refused(data)
	for _, n := range sortedKeys(old) {
		res.Dropped = append(res.Dropped, n+" had a value that is no longer saved")
	}
	names := make([]string, 0, len(saved))
	for n := range saved {
		names = append(names, n)
	}
	sort.Strings(names)
	var given []string
	for _, n := range names {
		v := saved[n]
		switch {
		case Never(n) || userKnown && !Allowed(n, user):
			res.Dropped = append(res.Dropped, n+" is no longer on the list of saved variables")
		case v == "":
			res.Unset = append(res.Unset, n)
			given = append(given, n)
		case n == "KUBECONFIG" && !anyFile(v):
			res.Dropped = append(res.Dropped, "KUBECONFIG names no file that exists")
		case n == "VIRTUAL_ENV" && !activateVenv:
			res.Dropped = append(res.Dropped, "the Python environment is not activated again (activateVenv is off)")
		case n == "VIRTUAL_ENV" && !isFile(filepath.Join(v, "bin", "activate")):
			res.Dropped = append(res.Dropped, "the Python environment is gone")
		case n == "VIRTUAL_ENV":
			res.Venv = v
			given = append(given, n)
		default:
			res.Vars = append(res.Vars, Var{n, v})
			given = append(given, n)
		}
	}
	if data, err := os.ReadFile(filepath.Join(blockDir, "restored", "env_over")); err == nil {
		over := map[string]bool{}
		for _, n := range Odd(data) {
			over[n] = true
		}
		for _, v := range res.Vars {
			if over[v.Name] {
				res.Over = append(res.Over, v.Name)
			}
		}
		for _, n := range res.Unset {
			if over[n] {
				res.Over = append(res.Over, n)
			}
		}
	}
	if len(given) == 0 {
		_ = os.Remove(applied)
		return res, nil
	}
	// If the names cannot be noted, the next baseline would swallow the
	// values, and they would be gone after one more restart. Say so by
	// failing: the caller then gives nothing back and keeps the saved state.
	if err := write(applied, []byte(strings.Join(given, "\n")+"\n")); err != nil {
		return Restored{}, fmt.Errorf("noting restored variables: %w", err)
	}
	return res, nil
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// anyFile reports whether a path list such as KUBECONFIG names at least one
// existing file.
func anyFile(list string) bool {
	for _, p := range filepath.SplitList(list) {
		if p != "" && isFile(p) {
			return true
		}
	}
	return false
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func write(path string, data []byte) error {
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
