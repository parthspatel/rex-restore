// Package save captures one block and writes it to the state directory.
// The shell hook (through "rex-restore snap") and the daemon both use it.
package save

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"rex-restore/internal/capture"
	"rex-restore/internal/replay"
	"rex-restore/internal/state"
)

// Limits are cmux's caps for saved scrollback.
var Limits = capture.Limits{Lines: 4000, Bytes: 400_000}

// Outcome says what a call to Block did.
type Outcome int

const (
	Nothing   Outcome = iota // no capture was made
	Written                  // new content was saved
	Unchanged                // the screen equals what is already saved
	Queued                   // another capture of this block is already waiting
	Skipped                  // the block shows a full-screen program
)

type meta struct {
	Version    int       `json:"version"`
	BlockID    string    `json:"block_id"`
	CapturedAt time.Time `json:"captured_at"`
	Bytes      int       `json:"bytes"`
	Total      int       `json:"total"`
	Truncated  bool      `json:"truncated"`
	Source     string    `json:"source"`
}

type modesReply struct {
	Screen string `json:"screen"`
}

// NoteRun records which server run block's saved state belongs to, so that a
// later start can tell whose end says how long the pane's command lived. It
// is for the caller that has just saved the block and knows the run; it never
// creates the state it describes.
func NoteRun(root, block, run string) error {
	dir, err := state.BlockDir(root, block)
	if err != nil || run == "" {
		return err
	}
	file := filepath.Join(dir, "live", "run")
	if old, err := os.ReadFile(file); err == nil && strings.TrimSpace(string(old)) == run {
		return nil
	}
	// Not through a temporary file and a rename: that would bring back a
	// directory another start has just moved away.
	return os.WriteFile(file, []byte(run+"\n"), 0o600)
}

// Block captures block and saves it under root. With checkScreen it first asks
// whether the pane shows the alternate screen and skips it if so: a capture of
// a full-screen program holds one screenful and would replace real history.
func Block(ctx context.Context, c capture.Caller, root, block, source string, checkScreen bool) (Outcome, error) {
	dir, err := state.BlockDir(root, block)
	if err != nil {
		return 0, err
	}
	release, err := state.Queue(dir)
	if errors.Is(err, state.ErrBusy) {
		return Queued, nil
	}
	if err != nil {
		return 0, err
	}
	defer release()

	if checkScreen {
		var m modesReply
		if err := c.BlockCall(ctx, block, "modes", struct{}{}, &m); err != nil {
			return 0, err
		}
		if m.Screen != "primary" {
			return Skipped, nil
		}
	}
	res, err := capture.Scrollback(ctx, c, block, Limits)
	if err != nil {
		return 0, err
	}
	text := dropDividers(res.Text)

	live := filepath.Join(dir, "live")
	file := filepath.Join(live, "scrollback.vt")
	if old, err := os.ReadFile(file); err == nil && bytes.Equal(old, []byte(text)) {
		return Unchanged, nil
	}
	now := time.Now()
	m, err := json.Marshal(meta{
		Version: 1, BlockID: block, CapturedAt: now.UTC(), Bytes: len(text),
		Total: res.Total, Truncated: res.Truncated, Source: source,
	})
	if err != nil {
		return 0, err
	}
	// The scrollback goes last, so the files read alongside it already exist.
	if err := state.WriteAtomic(filepath.Join(live, "meta.json"), m); err != nil {
		return 0, err
	}
	if err := state.WriteAtomic(filepath.Join(live, "stamp"), []byte(now.Format("2006-01-02 15:04:05")+"\n")); err != nil {
		return 0, err
	}
	return Written, state.WriteAtomic(file, []byte(text))
}

// dropDividers removes the divider lines of earlier restores, so a pane that
// has been restored many times shows only the newest one.
func dropDividers(text string) string {
	if !strings.Contains(text, replay.Divider) {
		return text
	}
	lines := strings.SplitAfter(text, "\n")
	out := lines[:0]
	for _, l := range lines {
		if !strings.Contains(l, replay.Divider) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "")
}
