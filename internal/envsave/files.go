package envsave

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Files of a pane, in its block directory:
//
//	live/env_base  the allowed variables at the shell's first prompt
//	live/env       the allowed variables whose value differs from the baseline
//	env_applied    names a restore gave the shell before that first prompt
//
// The two files in live/ move to restored/ with the rest of the generation.

// Save records the pane's variables. environ is the environment of the
// pane's shell. With base set, it first takes the baseline: this is done once
// per shell, at its first prompt.
//
// A variable a restore set before that prompt is not part of the baseline
// just because it is there: it keeps the baseline value it had before the
// restart, so it goes on counting as changed by the pane.
func Save(blockDir string, environ, user []string, base bool) error {
	live := filepath.Join(blockDir, "live")
	if err := os.MkdirAll(live, 0o700); err != nil {
		return err
	}
	cur := Pick(environ, user)
	if base {
		baseline := map[string]string{}
		for n, v := range cur {
			baseline[n] = v
		}
		applied := filepath.Join(blockDir, "env_applied")
		if data, err := os.ReadFile(applied); err == nil {
			old := map[string]string{}
			if b, err := os.ReadFile(filepath.Join(blockDir, "restored", "env_base")); err == nil {
				old = Decode(b)
			}
			for _, n := range strings.Fields(string(data)) {
				if v, ok := old[n]; ok {
					baseline[n] = v
				} else {
					delete(baseline, n)
				}
			}
		}
		// The baseline first: once it is there, the list of applied names
		// has done its work, and a crash in between repeats this step.
		if err := write(filepath.Join(live, "env_base"), Encode(baseline)); err != nil {
			return err
		}
		_ = os.Remove(applied)
	}
	data, err := os.ReadFile(filepath.Join(live, "env_base"))
	if err != nil {
		return nil // no baseline yet: nothing can be told apart
	}
	baseline := Decode(data)
	changed := map[string]string{}
	for n, v := range cur {
		if baseline[n] != v {
			changed[n] = v
		}
	}
	path := filepath.Join(live, "env")
	if len(changed) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return write(path, Encode(changed))
}

// Var is one variable to set in a restored pane.
type Var struct{ Name, Value string }

// Restored is what a restored pane gets back.
type Restored struct {
	Vars []Var
	// Venv is a Python environment to activate, or empty.
	Venv string
	// Dropped are saved variables that are not set again, each with the
	// reason. A command must not run by itself in a pane that has lost one:
	// it could reach a different cluster or account than before.
	Dropped []string
}

// Restore reads the variables saved in blockDir/restored and decides which
// are set again. activateVenv says whether a saved Python environment is
// activated; without it VIRTUAL_ENV is dropped, because the variable alone,
// without the PATH that goes with it, would only mislead.
//
// It also notes the names it gives back, for the next baseline.
func Restore(blockDir string, user []string, activateVenv bool) (Restored, error) {
	var res Restored
	applied := filepath.Join(blockDir, "env_applied")
	data, err := os.ReadFile(filepath.Join(blockDir, "restored", "env"))
	if err != nil {
		_ = os.Remove(applied)
		return res, nil
	}
	saved := Decode(data)
	names := make([]string, 0, len(saved))
	for n := range saved {
		names = append(names, n)
	}
	sort.Strings(names)
	var given []string
	for _, n := range names {
		v := saved[n]
		switch {
		case !Allowed(n, user):
			res.Dropped = append(res.Dropped, n+" is no longer on the list of saved variables")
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
