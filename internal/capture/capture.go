// Package capture reads a block's scrollback from Rex.
package capture

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"rex-restore/internal/sanitize"
)

// replyBytes is the most Rex returns in one reply (960 KiB once JSON-encoded).
const replyBytes = 983040

// maxParts bounds the blob_read loop. One part is the normal case: the tail
// that is kept fits in one reply. More are needed only when the text is so full
// of control characters that its JSON form is several times its size, or when
// a server does not say how long the whole output is.
const maxParts = 16

// nearBreak is how far into a tail a line break is looked for. A tail starts
// at a byte offset, which can be inside a line, an escape sequence or a
// character; everything up to the first line break is dropped when there is
// one this close. A longer first line is kept as it is.
const nearBreak = 8192

// Caller is the part of rexcli.Client that capture needs.
type Caller interface {
	BlockCall(ctx context.Context, block, method string, args, out any) error
}

type formatReply struct {
	Content *string `json:"content"`
	ID      *int64  `json:"id"`
	Total   *int64  `json:"total"`
}

type blobReply struct {
	Data *string `json:"data"`
	EOF  bool    `json:"eof"`
}

// Limits caps what is kept of a capture.
type Limits struct {
	Lines int
	Bytes int
}

// Result is one sanitised capture.
type Result struct {
	Text      string // safe to print: text and colour only, ends with a line break
	Total     int    // bytes Rex reported or returned, before sanitising
	Truncated bool   // the head was cut to fit Limits
}

// Scrollback captures the screen and scrollback of block with colours.
//
// Only the end of a long scrollback is read. Rex has been seen to hold 6.6 MB
// for one pane, of which lim keeps a small part; the first reply says how long
// the whole output is, and the rest is read from just far enough back.
func Scrollback(ctx context.Context, c Caller, block string, lim Limits) (Result, error) {
	res, err := scrollback(ctx, c, block, lim)
	if errors.Is(err, errBlob) && ctx.Err() == nil {
		// The stored result went away between the two calls (the server keeps
		// one for a few minutes, and a pane has room for only so many). A
		// fresh format call makes a new one.
		again, err2 := scrollback(ctx, c, block, lim)
		if err2 == nil || again.Text != "" {
			res = again
		}
		err = err2
	}
	if err != nil && res.Text != "" {
		// Reading further back failed. The shorter read is still the end
		// of the output, and a capture; an empty one is not, and must not
		// replace what is saved.
		return res, nil
	}
	if err != nil {
		return Result{}, err
	}
	return res, nil
}

// errBlob marks a capture whose stored result could not be read whole.
var errBlob = errors.New("reading the rest of the capture failed")

// scrollback makes one attempt. With an error it may still return what a
// shorter read gave, when only the reading further back failed.
func scrollback(ctx context.Context, c Caller, block string, lim Limits) (Result, error) {
	var first formatReply
	err := c.BlockCall(ctx, block, "format", map[string]any{
		"format": "vt", "unwrap": true, "trim": true, "max_bytes": replyBytes,
	}, &first)
	if err != nil {
		return Result{}, err
	}
	if first.Content == nil {
		return Result{}, errors.New("format reply has no content")
	}
	head := *first.Content
	if first.ID == nil {
		text, cut := finish(head, lim)
		return Result{Text: text, Total: len(head), Truncated: cut}, nil
	}

	// An id means the reply held only the head; the rest is in a stored result.
	b := blob{ctx: ctx, c: c, block: block, id: *first.ID, head: head, total: -1}
	if first.Total != nil {
		b.total = int(*first.Total)
	}
	if b.total < 0 || lim.Bytes <= 0 {
		// No length to work from, or no limit: all of it.
		raw, err := b.from(0)
		if err != nil {
			return Result{}, err
		}
		text, cut := finish(raw, lim)
		return Result{Text: text, Total: max(b.total, len(raw)), Truncated: cut}, nil
	}

	// Only the end is read. How much of it is left after cleaning is not
	// known beforehand: output full of links or cursor movement shrinks to
	// a fraction. If what was read turns out to hold less than lim allows,
	// more is read, from further back.
	var res Result
	for size, round := tailBytes(lim), 0; ; size, round = 4*size, round+1 {
		from := max(0, b.total-size)
		raw, err := b.from(from)
		if err != nil {
			return res, err // res: what the round before gave, if there was one
		}
		if from > 0 {
			raw = dropPartialLine(raw)
		}
		text, cut := finish(raw, lim)
		res = Result{Text: text, Total: b.total, Truncated: cut || from > 0}
		if cut || from == 0 {
			return res, nil
		}
	}
}

// finish cleans raw output and keeps the end of it that lim allows.
func finish(raw string, lim Limits) (text string, cut bool) {
	text = sanitize.Clean(raw)
	text = strings.TrimRight(text, " \t\r\n")
	text, cut = sanitize.Tail(text, lim.Lines, lim.Bytes)
	if text != "" {
		text += "\r\n"
	}
	return text, cut
}

// blob is the stored result of one format call: the whole output, of which
// the reply held the head.
type blob struct {
	ctx   context.Context
	c     Caller
	block string
	id    int64
	head  string
	total int // bytes in all, or -1 when the server did not say
}

// stray is what the server puts in place of each byte of a character whose
// beginning lies before the offset a read started at.
const stray = "\uFFFD"

// maxShift bounds the search for a character boundary. One is never more
// than three bytes away; the rest is for output that itself holds U+FFFD
// there (binary data shown in a terminal), which looks the same.
const maxShift = 32

// probeBytes is the size of the replies asked for during that search.
const probeBytes = 8192

func (b *blob) part(offset, limit int) (data string, eof bool, err error) {
	var r blobReply
	err = b.c.BlockCall(b.ctx, b.block, "blob_read", map[string]any{
		"id": b.id, "offset": offset, "max_bytes": limit,
	}, &r)
	if err != nil {
		return "", false, fmt.Errorf("%w: %w", errBlob, err)
	}
	if r.Data == nil {
		return "", false, errors.New("blob_read reply has no data")
	}
	return *r.Data, r.EOF, nil
}

// from returns the output from byte offset from to its end. An offset inside
// a character is moved to the next one.
//
// Offsets count bytes of the output, and all that is known of a reply is its
// text. The two agree as long as a read starts between characters: a reply
// always ends between two. A read that starts inside one gets U+FFFD, three
// bytes, for each byte left of it, and every later offset worked out from
// that text would be wrong. So such a start is moved forward first, and at
// the end the lengths are checked against the length the server gave.
func (b *blob) from(from int) (string, error) {
	if from < len(b.head) {
		rest, err := b.read(len(b.head))
		if err != nil {
			return "", err
		}
		return b.head[from:] + rest, nil
	}
	data, eof, err := b.part(from, replyBytes)
	probed := false
	for shift := 0; err == nil && strings.HasPrefix(data, stray); shift++ {
		if shift == maxShift {
			return "", fmt.Errorf("%w: no character boundary near byte %d", errBlob, from)
		}
		// Of the U+FFFD the reply begins with, at most three stand for
		// stray bytes. The others are characters of the output, three
		// bytes each, and can be passed over in one step.
		n := 0
		for strings.HasPrefix(data[n*len(stray):], stray) {
			n++
		}
		from += max(1, 3*(n-3))
		// A reply that was U+FFFD from end to end says the run goes on:
		// the next one is asked for in full, to pass as much again.
		limit := probeBytes
		if n > 3 && n*len(stray) == len(data) {
			limit = replyBytes
		}
		data, eof, err = b.part(from, limit)
		probed = limit != replyBytes
	}
	if err == nil && probed {
		data, eof, err = b.part(from, replyBytes)
	}
	if err != nil {
		return "", err
	}
	if eof || data == "" {
		return data, b.check(from, len(data))
	}
	rest, err := b.read(from + len(data))
	if err != nil {
		return "", err
	}
	return data + rest, nil
}

// read returns the output from offset, which is between two characters, to
// its end.
func (b *blob) read(offset int) (string, error) {
	var out strings.Builder
	for part := 0; ; part++ {
		if part == maxParts {
			return "", fmt.Errorf("capture did not end after %d parts", maxParts)
		}
		data, eof, err := b.part(offset+out.Len(), replyBytes)
		if err != nil {
			return "", err
		}
		out.WriteString(data)
		if eof || data == "" {
			return out.String(), b.check(offset, out.Len())
		}
	}
}

// check compares what was read, n bytes from offset to the end, with the
// length the server gave. Less means the stored result is not what the first
// reply described; an empty capture must not replace a saved one for that.
// More means an offset was wrong after all.
func (b *blob) check(offset, n int) error {
	if b.total >= 0 && offset+n != b.total {
		return fmt.Errorf("%w: read %d bytes from byte %d of %d", errBlob, n, offset, b.total)
	}
	return nil
}

// tailBytes is how much of the end of the output is read to be sure of
// lim.Bytes of it after cleaning, which only ever removes bytes.
func tailBytes(lim Limits) int {
	return max(lim.Bytes+lim.Bytes/2, 64<<10)
}

// dropPartialLine removes the start of s up to its first line break, if that
// is near. Otherwise it removes the bytes of a character cut in two and,
// since s may begin inside an escape sequence whose remains would show as
// text, what stands before the first escape sequence that begins in s.
func dropPartialLine(s string) string {
	near := s[:min(len(s), nearBreak)]
	if i := strings.IndexByte(near, '\n'); i >= 0 {
		return s[i+1:]
	}
	if i := strings.IndexByte(near, 0x1b); i >= 0 {
		return s[i:]
	}
	for len(s) > 0 && s[0]&0xC0 == 0x80 {
		s = s[1:]
	}
	return s
}
