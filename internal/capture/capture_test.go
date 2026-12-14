package capture

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"rexkeep/internal/rextest"
)

const block = "block:01a26eda-6ec8-794e-b735-089f34e191d4"

var limits = Limits{Lines: 4000, Bytes: 400_000}

func TestScrollbackOneReply(t *testing.T) {
	rex := &rextest.Fake{}
	rex.On("format", map[string]any{"content": "\x1b[31mred\x1b[0m\x1b]0;title\x07  \n\n"})
	res, err := Scrollback(context.Background(), rex, block, limits)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "\x1b[31mred\x1b[0m\r\n" || res.Truncated {
		t.Errorf("%+v", res)
	}
	var args map[string]any
	_ = json.Unmarshal(rex.Calls()[0].Args, &args)
	if args["format"] != "vt" || args["max_bytes"] != float64(replyBytes) {
		t.Errorf("format args = %v", args)
	}
}

func TestScrollbackEmptyScreen(t *testing.T) {
	rex := &rextest.Fake{}
	rex.On("format", map[string]any{"content": "  \n"})
	if res, err := Scrollback(context.Background(), rex, block, limits); err != nil || res.Text != "" {
		t.Errorf("%+v %v", res, err)
	}
}

// blobServer serves full through format and blob_read, head bytes at a time.
func blobServer(rex *rextest.Fake, full string, head int) {
	rex.On("format", map[string]any{"content": full[:head], "id": 7, "total": len(full)})
	rex.OnFunc("blob_read", func(raw json.RawMessage) (any, error) {
		var a struct {
			ID, Offset int
		}
		_ = json.Unmarshal(raw, &a)
		end := min(a.Offset+head, len(full))
		return map[string]any{"data": full[a.Offset:end], "eof": end == len(full)}, nil
	})
}

func TestScrollbackReadsTheRestFromTheBlob(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 300; i++ {
		b.WriteString("line of output\n")
	}
	full := b.String() + "the end\n"
	rex := &rextest.Fake{}
	blobServer(rex, full, 1000)
	res, err := Scrollback(context.Background(), rex, block, limits)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(res.Text, "the end\r\n") || strings.Count(res.Text, "\n") != 301 {
		t.Errorf("capture is not the whole output: %d lines", strings.Count(res.Text, "\n"))
	}
	if res.Total != len(full) {
		t.Errorf("Total = %d, want %d", res.Total, len(full))
	}
}

func TestScrollbackKeepsTheTail(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 50; i++ {
		b.WriteString("x\n")
	}
	rex := &rextest.Fake{}
	rex.On("format", map[string]any{"content": b.String() + "last\n"})
	res, err := Scrollback(context.Background(), rex, block, Limits{Lines: 10, Bytes: 400_000})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || strings.Count(res.Text, "\n") != 10 || !strings.HasSuffix(res.Text, "last\r\n") {
		t.Errorf("%+v", res)
	}
}

func TestScrollbackErrors(t *testing.T) {
	rex := &rextest.Fake{}
	rex.On("format", map[string]any{})
	if _, err := Scrollback(context.Background(), rex, block, limits); err == nil {
		t.Error("a reply without content was accepted")
	}
	// A blob that never ends must not loop for ever.
	rex.On("format", map[string]any{"content": "a", "id": 1})
	rex.On("blob_read", map[string]any{"data": "a", "eof": false})
	if _, err := Scrollback(context.Background(), rex, block, limits); err == nil {
		t.Error("an endless blob was accepted")
	}
}
