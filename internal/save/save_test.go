package save

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"rexkeep/internal/replay"
	"rexkeep/internal/rextest"
)

const block = "block:01a26eda-6ec8-794e-b735-089f34e191d4"

func live(root, name string) string {
	return filepath.Join(root, "blocks", block[len("block:"):], "live", name)
}

func TestBlockWritesThenSeesNoChange(t *testing.T) {
	root := t.TempDir()
	rex := &rextest.Fake{}
	rex.Screen("one\ntwo\n")

	out, err := Block(context.Background(), rex, root, block, "test", true)
	if err != nil || out != Written {
		t.Fatalf("first save: %v %v", out, err)
	}
	if got, _ := os.ReadFile(live(root, "scrollback.vt")); string(got) != "one\ntwo\r\n" {
		t.Errorf("scrollback = %q", got)
	}
	var m meta
	data, _ := os.ReadFile(live(root, "meta.json"))
	if json.Unmarshal(data, &m) != nil || m.BlockID != block || m.Source != "test" || m.Bytes != len("one\ntwo\r\n") {
		t.Errorf("meta = %s", data)
	}
	for _, name := range []string{"scrollback.vt", "meta.json", "stamp"} {
		if st, err := os.Stat(live(root, name)); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, want mode 0600", name, err)
		}
	}

	stamp, _ := os.Stat(live(root, "stamp"))
	out, err = Block(context.Background(), rex, root, block, "test", true)
	if err != nil || out != Unchanged {
		t.Fatalf("second save: %v %v", out, err)
	}
	if again, _ := os.Stat(live(root, "stamp")); !again.ModTime().Equal(stamp.ModTime()) {
		t.Error("an unchanged screen rewrote the files")
	}
}

func TestBlockSkipsAlternateScreen(t *testing.T) {
	root := t.TempDir()
	rex := &rextest.Fake{}
	rex.On("modes", map[string]string{"screen": "alternate"})
	rex.On("format", map[string]any{"content": "one screenful\n"})

	out, err := Block(context.Background(), rex, root, block, "test", true)
	if err != nil || out != Skipped {
		t.Fatalf("%v %v", out, err)
	}
	if rex.Count("format") != 0 {
		t.Error("a full-screen program was captured")
	}
	// The shell hook saves at a prompt and does not ask.
	out, err = Block(context.Background(), rex, root, block, "test", false)
	if err != nil || out != Written || rex.Count("modes") != 1 {
		t.Fatalf("without the screen check: %v %v", out, err)
	}
}

func TestBlockDropsEarlierDividers(t *testing.T) {
	root := t.TempDir()
	rex := &rextest.Fake{}
	rex.Screen("old\n" + replay.Divider + " · saved 2026-12-13 17:25:56 ──\nnew\n")
	if _, err := Block(context.Background(), rex, root, block, "test", false); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(live(root, "scrollback.vt")); string(got) != "old\nnew\r\n" {
		t.Errorf("scrollback = %q", got)
	}
}

func TestBlockRejectsBadID(t *testing.T) {
	if _, err := Block(context.Background(), &rextest.Fake{}, t.TempDir(), "block:../../etc", "test", false); err == nil {
		t.Error("a block ID with a path in it was accepted")
	}
}
