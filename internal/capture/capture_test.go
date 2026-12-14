package capture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"rex-restore/internal/rextest"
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
		// No line break near: the remains of an escape sequence go.
		"8;5;196mred\x1b[0m rest":                  "\x1b[0m rest",
		"example.com/x\x1b\\link\x1b]8;;\x1b\\ on": "\x1b\\link\x1b]8;;\x1b\\ on",
		"\xa9 8;5;196mred\x1b[0m rest":             "\x1b[0m rest",
		"":                                         "",
	} {
		if got := dropPartialLine(in); got != want {
			t.Errorf("dropPartialLine(%.20q) = %.20q, want %.20q", in, got, want)
		}
	}
}

// store serves full the way the server was seen to (docs/spikes.md): a reply
// holds whole characters, as many as fit in limit bytes of JSON and at least
// one, and a read that starts inside a character gets U+FFFD for each byte
// that is left of it. It returns the offsets of the blob reads.
func store(rex *rextest.Fake, full string, total, limit int) *[]int {
	cut := func(s string) string {
		n, size := 0, 0
		for n < len(s) {
			r, w := utf8.DecodeRuneInString(s[n:])
			enc := w // bytes in JSON
			switch {
			case r < 0x20:
				enc = 6
			case r == '"' || r == '\\':
				enc = 2
			}
			if n > 0 && size+enc > limit {
				break
			}
			size += enc
			n += w
		}
		return s[:n]
	}
	rex.On("format", map[string]any{"content": cut(full), "id": 7, "total": total})
	var offsets []int
	rex.OnFunc("blob_read", func(raw json.RawMessage) (any, error) {
		var a struct{ Offset int }
		_ = json.Unmarshal(raw, &a)
		offsets = append(offsets, a.Offset)
		if a.Offset >= len(full) {
			return map[string]any{"data": "", "eof": true}, nil
		}
		at, lost := a.Offset, ""
		for at < len(full) && !utf8.RuneStart(full[at]) {
			at, lost = at+1, lost+"�"
		}
		data := cut(full[at:])
		return map[string]any{"data": lost + data, "eof": at+len(data) == len(full)}, nil
	})
	return &offsets
}

// numbered checks that text is the end of lines numbered without a gap, up
// to and including the last one.
func numbered(t *testing.T, text, format string, last int) (lines int) {
	t.Helper()
	got := strings.Split(strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
	for i, l := range got {
		if want := fmt.Sprintf(format, last-(len(got)-1-i)); l != want {
			t.Fatalf("line %d of %d is %.70q, want %.70q", i, len(got), l, want)
		}
	}
	return len(got)
}

// From a review: a tail may start inside a character. The text of that reply
// is then longer than the bytes it stands for, and the offsets of the reads
// after it, worked out from the text, lost or repeated output in the middle.
func TestScrollbackTailStartsInsideACharacter(t *testing.T) {
	const line = "line %07d héllo ✓ 日本語 🙂"
	for pad := 0; pad < 40; pad++ { // every position in a line's characters
		// The tail is counted from the end, so its length moves its start.
		lim := Limits{Lines: 100_000, Bytes: 100_000 + pad}
		var b strings.Builder
		n := 0
		for ; b.Len() < 400_000; n++ {
			fmt.Fprintf(&b, line+"\n", n)
		}
		full := b.String()
		rex := &rextest.Fake{}
		offsets := store(rex, full, len(full), 16_000)
		res, err := Scrollback(context.Background(), rex, block, lim)
		if err != nil {
			t.Fatalf("pad %d: %v", pad, err)
		}
		if len(*offsets) < 5 {
			t.Fatalf("pad %d: %d reads; the test wants a tail in several parts", pad, len(*offsets))
		}
		if got := numbered(t, res.Text, line, n-1); got < 2000 {
			t.Errorf("pad %d: only %d lines", pad, got)
		}
		if res.Total != len(full) || !res.Truncated {
			t.Errorf("pad %d: Total = %d Truncated = %v", pad, res.Total, res.Truncated)
		}
	}
}

// Output that itself has U+FFFD where the tail starts looks like a start
// inside a character. Nothing is lost for it.
func TestScrollbackTailStartsAtAReplacementCharacter(t *testing.T) {
	const line = "���� %07d"
	var b strings.Builder
	n := 0
	for ; b.Len() < 400_000; n++ {
		fmt.Fprintf(&b, line+"\n", n)
	}
	full := b.String()
	for pad := 0; pad < 22; pad++ {
		rex := &rextest.Fake{}
		store(rex, full, len(full), 16_000)
		res, err := Scrollback(context.Background(), rex, block, Limits{Lines: 100_000, Bytes: 100_000 + pad})
		if err != nil {
			t.Fatalf("pad %d: %v", pad, err)
		}
		numbered(t, res.Text, line, n-1)
	}
}

// From a review: cleaning can remove most of what was read (links, cursor
// movement). The tail is then read from further back until the limit is met.
func TestScrollbackReadsFurtherBackWhenCleaningRemovesMuch(t *testing.T) {
	const line = "link %07d"
	var b strings.Builder
	n := 0
	for ; b.Len() < 3_000_000; n++ {
		b.WriteString("\x1b]8;;https://example.com/a/rather/long/address/that/is/not/kept/" + strings.Repeat("z", 120) + "\x1b\\")
		fmt.Fprintf(&b, line, n)
		b.WriteString("\x1b]8;;\x1b\\\n")
	}
	full := b.String()
	lim := Limits{Lines: 100_000, Bytes: 100_000}
	rex := &rextest.Fake{}
	offsets := store(rex, full, len(full), replyBytes)
	res, err := Scrollback(context.Background(), rex, block, lim)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Text) < 90_000 || len(res.Text) > lim.Bytes+2 {
		t.Errorf("kept %d bytes, want close to %d", len(res.Text), lim.Bytes)
	}
	numbered(t, res.Text, line, n-1)
	if !res.Truncated {
		t.Error("not marked as cut")
	}
	if (*offsets)[0] != len(full)-tailBytes(lim) {
		t.Errorf("first read at %d, want the usual tail at %d", (*offsets)[0], len(full)-tailBytes(lim))
	}

	// Short output of the same kind: read whole, and that is the end of it.
	short := full[:200_000]
	short = short[:strings.LastIndexByte(short, '\n')+1]
	rex = &rextest.Fake{}
	store(rex, short, len(short), 50_000)
	res, err = Scrollback(context.Background(), rex, block, Limits{Lines: 100_000, Bytes: 20_000})
	if err != nil {
		t.Fatal(err)
	}
	if got := numbered(t, res.Text, line, strings.Count(short, "\n")-1); got != strings.Count(short, "\n") || res.Truncated {
		t.Errorf("%d of %d lines, Truncated = %v", got, strings.Count(short, "\n"), res.Truncated)
	}
}

// If reading further back fails, what the first read gave is the capture.
func TestScrollbackKeepsTheShortReadIfTheLongOneFails(t *testing.T) {
	full := strings.Repeat("\x1b]8;;https://example.com/"+strings.Repeat("z", 150)+"\x1b\\link\x1b]8;;\x1b\\\n", 15_000)
	lim := Limits{Lines: 100_000, Bytes: 100_000}
	rex := &rextest.Fake{}
	rex.On("format", map[string]any{"content": full[:1000], "id": 7, "total": len(full)})
	reads := 0
	rex.OnFunc("blob_read", func(raw json.RawMessage) (any, error) {
		var a struct{ Offset int }
		_ = json.Unmarshal(raw, &a)
		if reads++; reads > 1 {
			return nil, errors.New("not_found: result 7")
		}
		return map[string]any{"data": full[a.Offset:], "eof": true}, nil
	})
	res, err := Scrollback(context.Background(), rex, block, lim)
	if err != nil || !strings.HasSuffix(res.Text, "link\r\n") || !res.Truncated {
		t.Errorf("err = %v, %d bytes, Truncated = %v", err, len(res.Text), res.Truncated)
	}
}

// From a review: a tail that starts inside an escape sequence, in a line
// with no break near, left the sequence's remains as text.
func TestScrollbackTailStartsInsideAnEscapeSequence(t *testing.T) {
	unit := "\x1b[38;5;196mred\x1b[0m \x1b]8;;https://example.com/x\x1b\\link\x1b]8;;\x1b\\ "
	full := strings.Repeat(unit, 400_000/len(unit))
	for pad := 0; pad < len(unit); pad++ {
		rex := &rextest.Fake{}
		store(rex, full, len(full), 100_000)
		res, err := Scrollback(context.Background(), rex, block, Limits{Lines: 1000, Bytes: 100_000 + pad})
		if err != nil {
			t.Fatal(err)
		}
		plain := strings.NewReplacer("\x1b[38;5;196m", "", "\x1b[0m", "").Replace(res.Text)
		// What is kept of a line longer than the limit may begin inside a
		// word; nothing else may be left over.
		if got := strings.TrimSpace(plain) + " "; len(got) < 20_000 || !strings.HasSuffix(strings.Repeat("red link ", len(got)/9+2), got) {
			t.Fatalf("pad %d: %d bytes, beginning %.80q", pad, len(got), got)
		}
	}
}

// From a review: the length the server gave is reported also when nothing
// is cut.
func TestScrollbackTotalWithoutALimit(t *testing.T) {
	full := strings.Repeat("0123456789\n", 5000)
	rex := &rextest.Fake{}
	store(rex, full, len(full), 10_000)
	res, err := Scrollback(context.Background(), rex, block, Limits{})
	if err != nil || res.Total != len(full) || len(res.Text) != len(full)+1 || res.Truncated {
		t.Errorf("err = %v Total = %d (want %d), %d bytes, Truncated = %v", err, res.Total, len(full), len(res.Text), res.Truncated)
	}
}

// From a review: a stored result shorter than the first reply said gave an
// empty capture, which then replaced the saved one. It is an error.
func TestScrollbackRefusesAShortStoredResult(t *testing.T) {
	full := strings.Repeat("0123456789\n", 50_000)
	for _, lim := range []Limits{{Lines: 4000, Bytes: 100_000}, {}} {
		rex := &rextest.Fake{}
		store(rex, full[:200_000], len(full), 50_000) // 200 KB are there, 550 KB were promised
		res, err := Scrollback(context.Background(), rex, block, lim)
		if err == nil {
			t.Errorf("limits %+v: %d bytes accepted from a result that is too short", lim, len(res.Text))
		}
		if n := rex.Count("format"); n != 2 {
			t.Errorf("limits %+v: format called %d times, want a second try", lim, n)
		}
	}
}

// From a review: a long run of U+FFFD in the output itself, where the tail
// starts (binary data shown in a terminal), was walked a byte at a time and
// given up on. It is passed over in a few steps.
func TestScrollbackTailStartsInALongRunOfReplacementCharacters(t *testing.T) {
	lim := Limits{Lines: 100_000, Bytes: 400_000}
	body := strings.Repeat("line of text\n", 60_000)
	for _, run := range []int{11, 40, 5000} {
		for shift := 0; shift < 3; shift++ {
			at := len(body) - tailBytes(lim) - shift - 30 // the tail starts inside the run
			full := body[:at] + strings.Repeat("�", run) + body[at+3*run:]
			rex := &rextest.Fake{}
			offsets := store(rex, full, len(full), 100_000)
			res, err := Scrollback(context.Background(), rex, block, lim)
			if err != nil {
				t.Fatalf("run of %d, shift %d: %v", run, shift, err)
			}
			if len(*offsets) > 24 {
				t.Errorf("run of %d, shift %d: %d reads", run, shift, len(*offsets))
			}
			if !strings.HasSuffix(res.Text, "line of text\r\n") || len(res.Text) < 300_000 {
				t.Errorf("run of %d, shift %d: %d bytes", run, shift, len(res.Text))
			}
		}
	}
}

// From a review: when reading further back fails and the shorter read had
// cleaned to nothing, there is no capture. An empty one would replace what
// is saved.
func TestScrollbackAnEmptyShortReadIsNotACapture(t *testing.T) {
	empty := "\x1b]8;;https://example.com/" + strings.Repeat("z", 150) + "\x1b\\\x1b]8;;\x1b\\\n"
	full := strings.Repeat("real output\n", 50_000) + strings.Repeat(empty, 5000)
	rex := &rextest.Fake{}
	rex.On("format", map[string]any{"content": full[:1000], "id": 7, "total": len(full)})
	reads := 0
	rex.OnFunc("blob_read", func(raw json.RawMessage) (any, error) {
		var a struct{ Offset int }
		_ = json.Unmarshal(raw, &a)
		if reads++; reads%2 == 0 {
			return nil, errors.New("not_found: result 7")
		}
		return map[string]any{"data": full[a.Offset:], "eof": true}, nil
	})
	res, err := Scrollback(context.Background(), rex, block, Limits{Lines: 4000, Bytes: 400_000})
	if err == nil {
		t.Errorf("an empty capture was accepted: %d bytes", len(res.Text))
	}
	if n := rex.Count("format"); n != 2 {
		t.Errorf("format called %d times, want a second try", n)
	}
}
