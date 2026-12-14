// Package sanitize turns a Rex "vt" capture into text that is safe to print
// into a fresh terminal: plain text and colour only.
package sanitize

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	esc = 0x1b
	bel = 0x07
	// maxForward caps how many spaces one cursor-forward sequence may expand to.
	maxForward = 2000
)

// Clean keeps text, newlines, tabs and SGR colour sequences (ESC [ ... m).
// Cursor-forward (ESC [ n C), which Rex emits in place of runs of spaces, is
// expanded to spaces. Every other escape or control sequence is dropped,
// including OSC, DCS and incomplete sequences at the end of the input.
func Clean(in string) string {
	var out strings.Builder
	out.Grow(len(in))
	for i := 0; i < len(in); {
		c := in[i]
		switch {
		case c == esc:
			i = escape(in, i, &out)
		case c == '\n' || c == '\r' || c == '\t':
			out.WriteByte(c)
			i++
		case c < 0x20 || c == 0x7f:
			i++ // other C0 controls: bell, backspace, shift in/out, ...
		case c < utf8.RuneSelf:
			out.WriteByte(c)
			i++
		default:
			r, size := utf8.DecodeRuneInString(in[i:])
			// Drop invalid bytes and C1 controls (U+0080..U+009F); U+009B is a
			// one-character CSI on some terminals.
			if !(r == utf8.RuneError && size == 1) && !(r >= 0x80 && r <= 0x9f) {
				out.WriteString(in[i : i+size])
			}
			i += size
		}
	}
	return out.String()
}

// escape handles the sequence starting at in[i] == ESC and returns the index
// after it.
func escape(in string, i int, out *strings.Builder) int {
	if i+1 >= len(in) {
		return len(in)
	}
	switch in[i+1] {
	case '[':
		return csi(in, i, out)
	case ']', 'P', '_', '^', 'X':
		return skipString(in, i+2)
	case '(', ')', '*', '+', '#', ' ', '%':
		return min(i+3, len(in)) // charset selection and similar: one more byte
	default:
		return i + 2
	}
}

// csi handles ESC [ params intermediates final.
func csi(in string, i int, out *strings.Builder) int {
	j := i + 2
	for j < len(in) && in[j] >= 0x30 && in[j] <= 0x3f {
		j++
	}
	params := in[i+2 : j]
	for j < len(in) && in[j] >= 0x20 && in[j] <= 0x2f {
		j++
	}
	if j >= len(in) {
		return len(in) // incomplete
	}
	final := in[j]
	if final < 0x40 || final > 0x7e {
		return j // malformed: resume at the offending byte
	}
	plain := j == i+2+len(params) // no intermediate bytes
	switch {
	case final == 'm' && plain && sgrParams(params):
		out.WriteString(in[i : j+1])
	case final == 'C' && plain:
		n := 1
		if params != "" {
			v, err := strconv.Atoi(params)
			if err != nil {
				return j + 1
			}
			n = v
		}
		out.WriteString(strings.Repeat(" ", max(0, min(n, maxForward))))
	}
	return j + 1
}

// sgrParams reports whether params holds only digits and the separators SGR uses.
func sgrParams(p string) bool {
	for k := 0; k < len(p); k++ {
		if c := p[k]; !(c >= '0' && c <= '9') && c != ';' && c != ':' {
			return false
		}
	}
	return true
}

// skipString skips an OSC/DCS/APC/PM/SOS body up to BEL or ST (ESC \).
// An unterminated string swallows the rest of the input.
func skipString(in string, j int) int {
	for ; j < len(in); j++ {
		if in[j] == bel {
			return j + 1
		}
		if in[j] == esc {
			if j+1 < len(in) && in[j+1] == '\\' {
				return j + 2
			}
			return j // a new escape ends the string
		}
	}
	return len(in)
}

// Tail returns the last part of s: at most maxLines lines and maxBytes bytes,
// starting at the beginning of a line where there is one. It reports whether
// anything was cut.
func Tail(s string, maxLines, maxBytes int) (string, bool) {
	start := 0
	if maxBytes > 0 && len(s) > maxBytes {
		start = len(s) - maxBytes
	}
	if maxLines > 0 {
		// Walk back from the end; the final newline does not count as a line.
		end := len(s)
		if strings.HasSuffix(s, "\n") {
			end--
		}
		lines, k := 0, end
		for k > start {
			idx := strings.LastIndexByte(s[start:k], '\n')
			if idx < 0 {
				break
			}
			lines++
			k = start + idx
			if lines == maxLines {
				start = k + 1
				break
			}
		}
	}
	if start == 0 {
		return s, false
	}
	// Move forward to the next line start, unless we are already on one.
	if s[start-1] != '\n' {
		idx := strings.IndexByte(s[start:], '\n')
		if idx < 0 {
			// One line longer than the cap: keep its end.
			return midLine(s, start), true
		}
		start += idx + 1
	}
	return s[start:], true
}

// midLine returns s from about start, moved forward so that it begins on a
// character boundary and not inside a colour sequence.
func midLine(s string, start int) string {
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	// If an escape began shortly before start and has not ended, skip past it.
	from := max(0, start-64)
	if i := strings.LastIndexByte(s[from:start], esc); i >= 0 {
		if !strings.ContainsRune(s[from+i:start], 'm') {
			if j := strings.IndexByte(s[start:], 'm'); j >= 0 && j < 64 {
				start += j + 1
			}
		}
	}
	return s[start:]
}
