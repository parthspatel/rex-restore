// Package capture reads a block's scrollback from Rex.
package capture

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"rexkeep/internal/sanitize"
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
		res, err = scrollback(ctx, c, block, lim)
	}
	return res, err
}

// errBlob marks a failed blob_read.
var errBlob = errors.New("reading the rest of the capture failed")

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
	raw := *first.Content
	total := len(raw)
	cutHead := false

	// An id means the reply held only the head; the rest is in a stored result.
	if first.ID != nil {
		// Where the wanted tail starts. Without a total, or without a limit,
		// that is the beginning.
		from := 0
		if first.Total != nil && lim.Bytes > 0 {
			total = int(*first.Total)
			from = max(0, total-tailBytes(lim))
		}
		next := len(raw)
		if from >= len(raw) {
			raw, next = "", from
		} else {
			raw = raw[from:]
		}
		cutHead = from > 0
		var rest strings.Builder
		for part := 0; ; part++ {
			if part == maxParts {
				return Result{}, fmt.Errorf("capture did not end after %d parts", maxParts)
			}
			var b blobReply
			err := c.BlockCall(ctx, block, "blob_read", map[string]any{
				"id": *first.ID, "offset": next + rest.Len(), "max_bytes": replyBytes,
			}, &b)
			if err != nil {
				return Result{}, fmt.Errorf("%w: %w", errBlob, err)
			}
			if b.Data == nil {
				return Result{}, errors.New("blob_read reply has no data")
			}
			rest.WriteString(*b.Data)
			if b.EOF || *b.Data == "" {
				break
			}
		}
		raw += rest.String()
		if first.Total == nil {
			total = len(raw)
		}
	}
	if cutHead {
		raw = dropPartialLine(raw)
	}

	text := sanitize.Clean(raw)
	text = strings.TrimRight(text, " \t\r\n")
	text, cut := sanitize.Tail(text, lim.Lines, lim.Bytes)
	if text != "" {
		text += "\r\n"
	}
	return Result{Text: text, Total: total, Truncated: cut || cutHead}, nil
}

// tailBytes is how much of the end of the output is read to be sure of
// lim.Bytes of it after cleaning, which only ever removes bytes.
func tailBytes(lim Limits) int {
	return max(lim.Bytes+lim.Bytes/2, 64<<10)
}

// dropPartialLine removes the start of s up to its first line break, if that
// is near, and otherwise only the bytes of a character cut in two.
func dropPartialLine(s string) string {
	if i := strings.IndexByte(s[:min(len(s), nearBreak)], '\n'); i >= 0 {
		return s[i+1:]
	}
	for len(s) > 0 && s[0]&0xC0 == 0x80 {
		s = s[1:]
	}
	return s
}
