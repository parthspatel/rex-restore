package capture

import (
	"context"
	"encoding/json"
	"errors"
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

// A long scrollback: only its end is fetched, in one further call, and the
// line the offset fell into is dropped.
func TestScrollbackReadsOnlyTheTail(t *testing.T) {
	var b strings.Builder
	for i := 0; b.Len() < 3_000_000; i++ {
		b.WriteString("\x1b[32mline\x1b[0m of output, héllo ✓\n")
	}
	full := b.String() + "the end\n"
	rex := &rextest.Fake{}
	rex.On("format", map[string]any{"content": full[:replyBytes/2], "id": 7, "total": len(full)})
	var offsets []int
	rex.OnFunc("blob_read", func(raw json.RawMessage) (any, error) {
		var a struct{ ID, Offset int }
		_ = json.Unmarshal(raw, &a)
		offsets = append(offsets, a.Offset)
		return map[string]any{"data": full[a.Offset:], "eof": true}, nil
	})
	small := Limits{Lines: 4000, Bytes: 100_000}
	res, err := Scrollback(context.Background(), rex, block, small)
	if err != nil {
		t.Fatal(err)
	}
	if len(offsets) != 1 || offsets[0] != len(full)-tailBytes(small) {
		t.Errorf("blob_read offsets = %v, want one read at %d", offsets, len(full)-tailBytes(small))
	}
	if res.Total != len(full) || !res.Truncated {
		t.Errorf("Total = %d Truncated = %v", res.Total, res.Truncated)
	}
	if !strings.HasSuffix(res.Text, "the end\r\n") {
		t.Error("the end of the output is missing")
	}
	for i, l := range strings.Split(strings.TrimSuffix(res.Text, "\r\n"), "\n") {
		if l != "\x1b[32mline\x1b[0m of output, héllo ✓" && l != "the end" {
			t.Fatalf("line %d is damaged: %.60q", i, l)
		}
	}
}

// The tail overlaps the head that format already returned: that part is not
// asked for again.
func TestScrollbackTailOverlapsTheHead(t *testing.T) {
	full := strings.Repeat("0123456789abcde\n", 20_000) + "the end\n" // 320 KB
	head := 300_000
	rex := &rextest.Fake{}
	rex.On("format", map[string]any{"content": full[:head], "id": 7, "total": len(full)})
	rex.OnFunc("blob_read", func(raw json.RawMessage) (any, error) {
		var a struct{ Offset int }
		_ = json.Unmarshal(raw, &a)
		if a.Offset != head {
			t.Errorf("blob_read at %d, want %d", a.Offset, head)
		}
		return map[string]any{"data": full[a.Offset:], "eof": true}, nil
	})
	res, err := Scrollback(context.Background(), rex, block, Limits{Lines: 100_000, Bytes: 100_000})
	if err != nil {
		t.Fatal(err)
	}
	want := full[len(full)-tailBytes(Limits{Bytes: 100_000}):]
	want = want[strings.IndexByte(want, '\n')+1:]
	if got := strings.ReplaceAll(res.Text, "\r\n", "\n"); !strings.HasSuffix(want, got) || len(got) < 90_000 {
		t.Errorf("got %d bytes, not the end of the output", len(got))
	}
}

// The server forgot the stored result: one fresh format call.
func TestScrollbackRetriesWhenTheBlobIsGone(t *testing.T) {
	full := strings.Repeat("line\n", 1000)
	rex := &rextest.Fake{}
	rex.On("format", map[string]any{"content": full[:100], "id": 7, "total": len(full)})
	reads := 0
	rex.OnFunc("blob_read", func(raw json.RawMessage) (any, error) {
		reads++
		if reads == 1 {
			return nil, errors.New("not_found: result 7")
		}
		var a struct{ Offset int }
		_ = json.Unmarshal(raw, &a)
		return map[string]any{"data": full[a.Offset:], "eof": true}, nil
	})
	res, err := Scrollback(context.Background(), rex, block, limits)
	if err != nil || strings.Count(res.Text, "\n") != 1000 {
		t.Errorf("%d lines, %v", strings.Count(res.Text, "\n"), err)
	}
	if rex.Count("format") != 2 {
		t.Errorf("format was called %d times, want 2", rex.Count("format"))
	}
	// Gone twice: the error is reported.
	rex.On("blob_read", nil)
	rex.OnFunc("blob_read", func(json.RawMessage) (any, error) { return nil, errors.New("not_found") })
	if _, err := Scrollback(context.Background(), rex, block, limits); err == nil {
		t.Error("a capture without its rest was accepted")
	}
	if rex.Count("format") != 4 {
		t.Errorf("format was called %d times, want 4", rex.Count("format"))
	}
}

func TestDropPartialLine(t *testing.T) {
	for in, want := range map[string]string{
		"[0mrest\nnext\n": "next\n",
		"\xa9llo\nnext":   "next",
		"\x9c\x93 " + strings.Repeat("x", nearBreak) + "\nnext": "\x9c\x93 "[2:] + strings.Repeat("x", nearBreak) + "\nnext",
		"": "",
	} {
		if got := dropPartialLine(in); got != want {
			t.Errorf("dropPartialLine(%.20q) = %.20q, want %.20q", in, got, want)
		}
	}
}
