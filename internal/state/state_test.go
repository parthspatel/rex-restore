package state

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestBlockDir(t *testing.T) {
	root := "/state"
	got, err := BlockDir(root, "block:01a26eda-6ec8-794e-b735-089f34e191d4")
	if err != nil || got != "/state/blocks/01a26eda-6ec8-794e-b735-089f34e191d4" {
		t.Errorf("%q %v", got, err)
	}
	for _, bad := range []string{"", "block:", "block:../../etc/passwd", "../x", "block:01a2/6eda", "short", "block:zzzzzzzz-zzzz"} {
		if _, err := BlockDir(root, bad); err == nil {
			t.Errorf("BlockDir accepted %q", bad)
		}
	}
}

func TestWriteAtomic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "file")
	for _, data := range []string{"first", "second"} {
		if err := WriteAtomic(path, []byte(data)); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(path); string(got) != data {
			t.Errorf("content = %q, want %q", got, data)
		}
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %v", st.Mode().Perm())
	}
	if st, _ := os.Stat(filepath.Dir(path)); st.Mode().Perm() != 0o700 {
		t.Errorf("directory mode = %v", st.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".file.tmp-*")); len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
}

func TestQueueKeepsOneWaiting(t *testing.T) {
	dir := t.TempDir()
	release, err := Queue(dir)
	if err != nil {
		t.Fatal(err)
	}
	second := make(chan func(), 1)
	go func() {
		for {
			r, err := Queue(dir) // waits for the first
			if errors.Is(err, ErrBusy) {
				// The probe below held the waiting place for a moment.
				time.Sleep(time.Millisecond)
				continue
			}
			if err != nil {
				t.Error(err)
			}
			second <- r
			return
		}
	}()
	// Wait until the second arrival holds the waiting place. Asking through
	// Queue itself would take that place and then block behind the first.
	deadline := time.Now().Add(5 * time.Second)
	for {
		probe, err := lock(filepath.Join(dir, "wait.lock"), false)
		if errors.Is(err, ErrBusy) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		probe.Close()
		if time.Now().After(deadline) {
			t.Fatal("the second capture never queued")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if _, err := Queue(dir); !errors.Is(err, ErrBusy) {
		t.Fatalf("third arrival: %v, want ErrBusy", err)
	}
	release()
	select {
	case r := <-second:
		r()
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting capture never ran")
	}
}

func TestHook(t *testing.T) {
	dir := t.TempDir()
	since := time.Now().Add(-time.Minute)
	if _, ok := Hook(dir, since); ok {
		t.Error("no hook file, but hooked")
	}
	file := filepath.Join(dir, "hook")
	put := func(s string, mod time.Time) {
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	me := strconv.Itoa(os.Getpid())
	put(me+"\n", time.Now())
	if pid, ok := Hook(dir, since); !ok || pid != os.Getpid() {
		t.Errorf("live hook: %d %v", pid, ok)
	}
	put(me+"\n", since.Add(-time.Hour))
	if _, ok := Hook(dir, since); ok {
		t.Error("a hook from before this server run counts")
	}
	for _, bad := range []string{"", "abc\n", "0\n", "1\n", "-5\n"} {
		put(bad, time.Now())
		if _, ok := Hook(dir, since); ok {
			t.Errorf("hook file %q counts", bad)
		}
	}
}
