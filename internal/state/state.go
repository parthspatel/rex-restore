// Package state owns rex-restore's files on disk.
//
// Layout, one directory per block (the block ID without its "block:" prefix):
//
//	blocks/<uuid>/live/      written while the block runs
//	blocks/<uuid>/restored/  the generation last replayed into the pane
//
// Package replay moves live/ to restored/ when a restored pane starts, so a
// new server run never overwrites what the previous one saved.
package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Dir returns the state directory. The shell hook computes the same path.
func Dir() (string, error) {
	if d := os.Getenv("REXRESTORE_STATE_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "rex-restore"), nil
	}
	if d := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "rex-restore"), nil
	}
	return filepath.Join(home, ".local", "state", "rex-restore"), nil
}

var blockUUID = regexp.MustCompile(`^[0-9a-fA-F-]{8,64}$`)

// BlockDir returns the directory for a block ID such as "block:01a2...".
// It rejects anything that is not a plain UUID, so an ID can never escape the
// state directory.
func BlockDir(root, blockID string) (string, error) {
	id := strings.TrimPrefix(blockID, "block:")
	if !blockUUID.MatchString(id) {
		return "", fmt.Errorf("not a block ID: %q", blockID)
	}
	return filepath.Join(root, "blocks", id), nil
}

// WriteAtomic writes data to path through a temporary file and a rename, so a
// reader sees either the old content or the new, never a partial file.
func WriteAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no effect after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ErrBusy means another capture of the same block is already waiting its turn.
var ErrBusy = errors.New("a capture of this block is already queued")

// Queue serialises captures of one block and keeps at most one waiting.
//
// A capture that arrives while one runs waits and then runs, so the output of
// the newest command is never skipped. A third arrival returns ErrBusy: the
// one already waiting will see everything it would have seen.
func Queue(blockDir string) (release func(), err error) {
	if err := os.MkdirAll(blockDir, 0o700); err != nil {
		return nil, err
	}
	wait, err := lock(filepath.Join(blockDir, "wait.lock"), false)
	if err != nil {
		return nil, err
	}
	run, err := lock(filepath.Join(blockDir, "run.lock"), true)
	wait.Close() // let the next arrival queue behind us
	if err != nil {
		return nil, err
	}
	return func() { run.Close() }, nil
}

func lock(path string, block bool) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if !block {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return f, nil
}

// Hook returns the pid of the pane's hooked shell. ok is true when the hook
// started after since and that shell is still running. The hook writes its
// shell's pid to "hook".
func Hook(blockDir string, since time.Time) (pid int, ok bool) {
	p := filepath.Join(blockDir, "hook")
	st, err := os.Stat(p)
	if err != nil || st.ModTime().Before(since) {
		return 0, false
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return 0, false
	}
	pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return 0, false
	}
	return pid, syscall.Kill(pid, 0) == nil
}
