// Package osc7577 builds Program Resume reports (OSC 7577): the escape
// sequence with which a program tells the terminal how to start it again
// after the terminal has restarted.
//
// It follows revision 0.6 of the protocol,
// https://www.superlogical.com/rex/docs/build/program-resume.md, and checks
// a report as strictly as a terminal would before building it: a report the
// terminal rejects removes the program's existing record.
package osc7577

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits every terminal accepts.
const (
	MaxBytes = 2048
	MaxArgs  = 64
)

// TokenEnv is the variable the terminal sets in the first process of a pane.
const TokenEnv = "OSC7577_TOKEN"

// Report returns the sequence that records argv as the command that brings
// the process pid back, to be started in cwd if that is not empty.
func Report(pid int, at time.Time, argv []string, cwd, token string) (string, error) {
	if len(argv) == 0 {
		return "", errors.New("no command")
	}
	if len(argv) > MaxArgs {
		return "", fmt.Errorf("%d arguments, at most %d", len(argv), MaxArgs)
	}
	first := argv[0]
	switch {
	case first == "":
		return "", errors.New("the program name is empty")
	case strings.HasPrefix(first, "/"):
	case strings.Contains(first, "/"):
		return "", fmt.Errorf("%q is a relative path; use a bare name or an absolute path", first)
	case strings.HasPrefix(first, "-"):
		return "", fmt.Errorf("the program name %q starts with -", first)
	}
	enc := make([]string, len(argv))
	for i, a := range argv {
		if err := plain(a); err != nil {
			return "", fmt.Errorf("argument %d: %w", i, err)
		}
		enc[i] = base64.StdEncoding.EncodeToString([]byte(a))
	}
	body := "argv=" + strings.Join(enc, ",")
	if cwd != "" {
		if !strings.HasPrefix(cwd, "/") {
			return "", fmt.Errorf("the directory %q is not absolute", cwd)
		}
		if err := plain(cwd); err != nil {
			return "", fmt.Errorf("directory: %w", err)
		}
		body += ":cwd=" + base64.StdEncoding.EncodeToString([]byte(cwd))
	}
	return seal(pid, at, body, token)
}

// Clear returns the sequence that removes the record of the process pid.
func Clear(pid int, at time.Time, token string) (string, error) {
	return seal(pid, at, "clear=1", token)
}

// seal puts pid and time in front of the keys, the mac behind them, and the
// escape sequence around it all.
func seal(pid int, at time.Time, keys, token string) (string, error) {
	if pid <= 0 {
		return "", fmt.Errorf("pid %d", pid)
	}
	if at.Unix() <= 0 {
		return "", errors.New("no time")
	}
	if err := checkToken(token); err != nil {
		return "", err
	}
	body := "pid=" + strconv.Itoa(pid) + ":time=" + strconv.FormatInt(at.Unix(), 10) + ":" + keys
	sum := sha256.Sum256([]byte(body + ":" + token))
	seq := "\x1b]7577;" + body + ":mac=" + hex.EncodeToString(sum[:]) + "\x1b\\"
	if len(seq) > MaxBytes {
		return "", fmt.Errorf("the report is %d bytes, at most %d", len(seq), MaxBytes)
	}
	return seq, nil
}

// checkToken accepts what the protocol allows as a token: 22 to 64
// characters of [A-Za-z0-9_-].
func checkToken(token string) error {
	if len(token) < 22 || len(token) > 64 {
		return errors.New("the token is not 22 to 64 characters long")
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if !(c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return errors.New("the token has a character outside A-Z a-z 0-9 _ -")
		}
	}
	return nil
}

// plain reports text the protocol cannot carry: bytes that are not UTF-8,
// and control characters.
func plain(s string) error {
	if !utf8.ValidString(s) {
		return errors.New("not valid UTF-8")
	}
	for _, r := range s {
		if r < 0x20 || r >= 0x7f && r <= 0x9f {
			return errors.New("contains a control character")
		}
	}
	return nil
}
