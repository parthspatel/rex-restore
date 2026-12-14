package osc7577

import (
	"strings"
	"testing"
	"time"
)

// The examples of the specification, revision 0.6, section "Valid reports".
const specToken = "dummy-token-replace-me"

var specTime = time.Unix(1795543200, 0)

func TestSpecVectors(t *testing.T) {
	cases := []struct {
		name string
		pid  int
		argv []string
		cwd  string
		want string
	}{
		{"nvim with a session file", 74877, []string{"nvim", "-S", "/home/user/.local/state/nvim/sessions/8f2c1d.vim"}, "",
			"pid=74877:time=1795543200:argv=bnZpbQ==,LVM=,L2hvbWUvdXNlci8ubG9jYWwvc3RhdGUvbnZpbS9zZXNzaW9ucy84ZjJjMWQudmlt:mac=9dbb99bfb856749a87563839d7ce9062818d78cf25909db93f309e0cd3b1909b"},
		{"lazygit in a directory", 74877, []string{"lazygit"}, "/home/user/src/project",
			"pid=74877:time=1795543200:argv=bGF6eWdpdA==:cwd=L2hvbWUvdXNlci9zcmMvcHJvamVjdA==:mac=35cb909805c380336efd3689a125acc774a9dec8422a1d21492ebec06ca758e1"},
		{"a wrapper", 90412, []string{"resume-wrap", "ssh", "devbox"}, "",
			"pid=90412:time=1795543200:argv=cmVzdW1lLXdyYXA=,c3No,ZGV2Ym94:mac=e76149d0ba54a83570ffab0583867dacdfa23928ba9d18604f0badea88b62b65"},
	}
	for _, c := range cases {
		got, err := Report(c.pid, specTime, c.argv, c.cwd, specToken)
		if err != nil || got != "\x1b]7577;"+c.want+"\x1b\\" {
			t.Errorf("%s:\n got %q (%v)\nwant %q", c.name, got, err, c.want)
		}
	}
	got, err := Clear(74877, specTime, specToken)
	want := "\x1b]7577;pid=74877:time=1795543200:clear=1:mac=c30603369f98fef581a4098be889175b0c74f0641e49f8b25f4326cb38f97c93\x1b\\"
	if err != nil || got != want {
		t.Errorf("clear:\n got %q (%v)\nwant %q", got, err, want)
	}
}

// What a terminal would reject is not built: a rejected report removes the
// record the program already has.
func TestRefusesWhatATerminalRejects(t *testing.T) {
	long := make([]string, MaxArgs+1)
	for i := range long {
		long[i] = "a"
	}
	bad := []struct {
		name  string
		pid   int
		argv  []string
		cwd   string
		token string
	}{
		{"no command", 1, nil, "", specToken},
		{"empty program", 1, []string{"", "x"}, "", specToken},
		{"relative path", 1, []string{"./run.sh"}, "", specToken},
		{"relative path with a directory", 1, []string{"bin/run"}, "", specToken},
		{"name starting with -", 1, []string{"-sh"}, "", specToken},
		{"newline in an argument", 1, []string{"vim", "a\nb"}, "", specToken},
		{"escape in an argument", 1, []string{"vim", "a\x1b[31m"}, "", specToken},
		{"C1 control", 1, []string{"vim", "a\u0085b"}, "", specToken},
		{"not UTF-8", 1, []string{"vim", "a\xffb"}, "", specToken},
		{"relative directory", 1, []string{"vim"}, "project", specToken},
		{"control character in the directory", 1, []string{"vim"}, "/a\tb", specToken},
		{"too many arguments", 1, long, "", specToken},
		{"too long", 1, []string{"vim", strings.Repeat("x", MaxBytes)}, "", specToken},
		{"pid 0", 0, []string{"vim"}, "", specToken},
		{"short token", 1, []string{"vim"}, "", "short"},
		{"token with a colon", 1, []string{"vim"}, "", "dummy-token:replace-me"},
		{"no token", 1, []string{"vim"}, "", ""},
	}
	for _, c := range bad {
		if got, err := Report(c.pid, specTime, c.argv, c.cwd, c.token); err == nil {
			t.Errorf("%s: built %q", c.name, got)
		}
	}
	if _, err := Report(1, time.Time{}, []string{"vim"}, "", specToken); err == nil {
		t.Error("built a report without a time")
	}
	// Allowed: an empty argument after the first, spaces, non-ASCII text.
	if _, err := Report(1, specTime, []string{"/usr/bin/vim", "", "a b", "héllo ✓"}, "/tmp/a b", specToken); err != nil {
		t.Errorf("a valid report was refused: %v", err)
	}
}

// The token never appears in what is sent.
func TestTokenIsNotSent(t *testing.T) {
	seq, _ := Report(1, specTime, []string{"vim"}, "", specToken)
	if strings.Contains(seq, specToken) {
		t.Error("the report contains the token")
	}
}
