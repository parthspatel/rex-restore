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

// maxParts bounds the blob_read loop. Rex's scrollback has been seen at up to
// 6.6 MB, which is seven parts. The original note read: under 1 MB, so two
// parts is the normal worst case.
const maxParts = 16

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
func Scrollback(ctx context.Context, c Caller, block string, lim Limits) (Result, error) {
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
	var raw strings.Builder
	raw.WriteString(*first.Content)

	// An id means the reply held only the head; read the rest of that result.
	if first.ID != nil {
		for part := 0; ; part++ {
			if part == maxParts {
				return Result{}, fmt.Errorf("capture did not end after %d parts", maxParts)
			}
			var b blobReply
			err := c.BlockCall(ctx, block, "blob_read", map[string]any{
				"id": *first.ID, "offset": raw.Len(), "max_bytes": replyBytes,
			}, &b)
			if err != nil {
				return Result{}, err
			}
			if b.Data == nil {
				return Result{}, errors.New("blob_read reply has no data")
			}
			raw.WriteString(*b.Data)
			if b.EOF || *b.Data == "" {
				break
			}
		}
	}

	text := sanitize.Clean(raw.String())
	text = strings.TrimRight(text, " \t\r\n")
	text, cut := sanitize.Tail(text, lim.Lines, lim.Bytes)
	if text != "" {
		text += "\r\n"
	}
	return Result{Text: text, Total: raw.Len(), Truncated: cut}, nil
}
