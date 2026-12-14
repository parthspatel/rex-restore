package sanitize

import (
	"strings"
	"testing"
)

func TestClean(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"plain", "hello\r\nworld\r\n", "hello\r\nworld\r\n"},
		{"sgr kept", "\x1b[0m\x1b[38;5;1mRED\x1b[0m", "\x1b[0m\x1b[38;5;1mRED\x1b[0m"},
		{"truecolor kept", "\x1b[1m\x1b[38;2;10;200;30mX\x1b[0m", "\x1b[1m\x1b[38;2;10;200;30mX\x1b[0m"},
		{"colon sgr kept", "\x1b[4:3mU\x1b[m", "\x1b[4:3mU\x1b[m"},
		{"cursor forward to spaces", "bin\x1b[5Cdev\x1b[Cx", "bin     dev x"},
		{"forward capped", "a\x1b[999999Cb", "a" + strings.Repeat(" ", maxForward) + "b"},
		{"cursor movement dropped", "a\x1b[2Jb\x1b[10;5Hc\x1b[Kd", "abcd"},
		{"private mode dropped", "a\x1b[?1049hb\x1b[?25lc", "abc"},
		{"private sgr-like dropped", "a\x1b[>4;2mb", "ab"},
		{"osc bel dropped", "a\x1b]0;title\x07b", "ab"},
		{"osc st dropped", "a\x1b]52;c;ZXZpbA==\x1b\\b", "ab"},
		{"osc 8 link dropped, text kept", "\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\", "link"},
		{"dcs dropped", "a\x1bP1$r0m\x1b\\b", "ab"},
		{"unterminated osc swallows rest", "a\x1b]0;never ends", "a"},
		{"osc cut short by new escape", "a\x1b]0;t\x1b[31mb", "a\x1b[31mb"},
		{"incomplete csi at end", "a\x1b[38;5", "a"},
		{"lone esc at end", "a\x1b", "a"},
		{"charset select dropped", "a\x1b(Bb", "ab"},
		{"two byte escape dropped", "a\x1bcb\x1b7c", "abc"},
		{"c0 controls dropped", "a\x07b\x08c\x00d\x0ee\x7ff", "abcdef"},
		{"tab kept", "a\tb", "a\tb"},
		{"utf8 kept", "naïve ── ✓", "naïve ── ✓"},
		{"c1 csi dropped", "a\u009b31mb", "a31mb"},
		{"invalid utf8 dropped", "a\xffb", "ab"},
	}
	for _, c := range cases {
		if got := Clean(c.in); got != c.want {
			t.Errorf("%s: Clean(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestCleanNeverEmitsNonSGREscape(t *testing.T) {
	in := "x\x1b[31mok\x1b]7;file://h/p\x07\x1b[6n\x1b[c\x1b[?u\x1bP+q\x1b\\\x1b[5n y"
	out := Clean(in)
	for i := 0; i < len(out); i++ {
		if out[i] != 0x1b {
			continue
		}
		j := strings.IndexByte(out[i:], 'm')
		if j < 0 || !strings.HasPrefix(out[i:], "\x1b[") || !sgrParams(out[i+2:i+j]) {
			t.Fatalf("non-SGR escape survived at %d in %q", i, out)
		}
	}
}

func TestTail(t *testing.T) {
	cases := []struct {
		name         string
		in           string
		lines, bytes int
		want         string
		cut          bool
	}{
		{"fits", "a\nb\n", 10, 100, "a\nb\n", false},
		{"last two lines", "a\nb\nc\n", 2, 0, "b\nc\n", true},
		{"last two, no final newline", "a\nb\nc", 2, 0, "b\nc", true},
		{"exact line count", "a\nb\n", 2, 0, "a\nb\n", false},
		{"byte cap lands mid line", "aaaa\nbbbb\ncccc\n", 0, 7, "cccc\n", true},
		{"byte cap lands on line start", "aaaa\nbbbb\ncccc\n", 0, 10, "bbbb\ncccc\n", true},
		{"one huge line", "aaaaaaaaaa", 0, 4, "aaaa", true},
		{"huge line cut inside utf8", "aaaa\u2500\u2500", 0, 4, "\u2500", true},
		{"huge line cut inside colour", "aaaa\x1b[38;5;1mRED", 0, 8, "RED", true},
		{"both caps", "1\n2\n3\n4\n5\n", 3, 4, "4\n5\n", true},
		{"no caps", "a\nb\n", 0, 0, "a\nb\n", false},
	}
	for _, c := range cases {
		got, cut := Tail(c.in, c.lines, c.bytes)
		if got != c.want || cut != c.cut {
			t.Errorf("%s: Tail = (%q, %v), want (%q, %v)", c.name, got, cut, c.want, c.cut)
		}
	}
}
