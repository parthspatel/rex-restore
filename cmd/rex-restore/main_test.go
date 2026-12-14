package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func policyWith(t *testing.T, text string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "policy")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REXRESTORE_POLICY", p)
}

func TestDecide(t *testing.T) {
	policyWith(t, "auto just dev\nprefill k9s\nnone kubectl get\n")
	for cmd, want := range map[string]string{
		"just dev":           "auto",
		"k9s -n prod":        "prefill", // the user's rule beats the built-in auto
		"stern api":          "auto",
		"kubectl get pods":   "none",
		"vim notes.md":       "prefill",
		"zed .":              "none",
		"cd app && just dev": "prefill",
	} {
		if got, _, _ := decide(cmd, ""); got != want {
			t.Errorf("decide(%q) = %s, want %s", cmd, got, want)
		}
	}
}

// With a rules file that cannot be parsed, the user's overrides are unknown,
// so nothing may run by itself.
func TestDecideBrokenPolicyNeverRuns(t *testing.T) {
	sessionExists = func(string, []string, string) bool { return true }
	t.Cleanup(func() { sessionExists = sessionExistsReal })
	want := map[string]string{
		"k9s -n prod":         "prefill",
		"stern api":           "prefill",
		"tmux attach -t work": "prefill", // the session is there, and still nothing runs
		"zed .":               "none",
		"vim notes.md":        "prefill",
	}
	check := func(t *testing.T) {
		t.Helper()
		for cmd, want := range want {
			if got, _, _ := decide(cmd, ""); got != want {
				t.Errorf("decide(%q) = %s, want %s", cmd, got, want)
			}
		}
	}
	t.Run("does not parse", func(t *testing.T) {
		policyWith(t, "prefill k9s\nglobals helm -n:\n")
		check(t)
	})
	t.Run("cannot be read", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root reads everything")
		}
		policyWith(t, "none stern\n")
		if err := os.Chmod(os.Getenv("REXRESTORE_POLICY"), 0); err != nil {
			t.Fatal(err)
		}
		check(t)
	})
	t.Run("a session that is there is attached with a good file", func(t *testing.T) {
		policyWith(t, "prefill k9s\n")
		if got, cmd, _ := decide("tmux attach -t work", ""); got != "attach" || cmd != "tmux attach -t work" {
			t.Errorf("decide = %s %q", got, cmd)
		}
	})
}

func TestDecideWithExpandedForm(t *testing.T) {
	sessionExists = func(string, []string, string) bool { return true }
	t.Cleanup(func() { sessionExists = sessionExistsReal })
	policyWith(t, "auto just dev\n")
	cases := []struct{ typed, expanded, action, cmd, expect string }{
		{"k logs -f x", "kubectl logs -f x", "auto", "k logs -f x", "kubectl logs -f x"},
		{"k9s", "k9s --readonly", "auto", "k9s", "k9s --readonly"},
		{"kubectl logs x", "", "auto", "kubectl logs x", "kubectl logs x"},
		{"gp", "git push", "none", "", ""},
		{"ta work", "tmux attach -t work", "attach", "tmux attach -t work", ""},
		{"v x", "nvim x", "prefill", "v x", ""},
		{"k logs x", "kubectl logs x | cat", "prefill", "k logs x", ""},
	}
	for _, c := range cases {
		action, cmd, expect := decide(c.typed, c.expanded)
		if action != c.action || cmd != c.cmd || expect != c.expect {
			t.Errorf("decide(%q, %q) = %q %q %q, want %q %q %q", c.typed, c.expanded, action, cmd, expect, c.action, c.cmd, c.expect)
		}
	}
}

func TestDecideOffersAnAgentsOwnWayBack(t *testing.T) {
	policyWith(t, "resume nvim\n")
	cases := []struct{ typed, expanded, action, cmd string }{
		{"claude", "", "prefill", "claude --continue"},
		{"claude --dangerously-skip-permissions", "", "prefill", "claude --continue"}, // flags are not carried over
		{"cc", "claude --model opus", "prefill", "claude --continue"},
		{"codex", "", "prefill", "codex resume --last"},
		{"opencode .", "", "prefill", "opencode --continue"},
		{"gemini", "", "none", ""}, // no known way to continue
		{"nvim notes.md", "", "none", ""},
		// More than the agent: Rex does not resume these, and the line is
		// the only way back.
		{"cd app && claude", "", "prefill", "cd app && claude"},
		{"git diff | claude -p review", "", "prefill", "git diff | claude -p review"},
		{"codex exec fix", "", "prefill", "codex exec fix"},
		// The same behind an alias: what ran decides, the typed line is
		// what comes back.
		{"work", "cd ~/proj && claude", "prefill", "work"},
		{"cx foo", "codex exec foo", "prefill", "cx foo"},
	}
	for _, c := range cases {
		action, cmd, expect := decide(c.typed, c.expanded)
		if action != c.action || cmd != c.cmd || expect != "" {
			t.Errorf("decide(%q, %q) = %q %q %q, want %q %q", c.typed, c.expanded, action, cmd, expect, c.action, c.cmd)
		}
	}
}

func TestOwnerIsTheNearestProgramOfThatName(t *testing.T) {
	// this process <- sh (hook runner) <- codex <- zsh <- codex (an outer one)
	tree := map[int]proc{
		os.Getppid(): {pid: os.Getppid(), ppid: 500, name: "sh"},
		500:          {pid: 500, ppid: 400, name: "codex", tty: "ttys009"},
		400:          {pid: 400, ppid: 300, name: "zsh", tty: "ttys009"},
		300:          {pid: 300, ppid: 1, name: "codex"},
	}
	lookup = func(pid int) (proc, error) {
		p, ok := tree[pid]
		if !ok {
			return proc{}, os.ErrNotExist
		}
		return p, nil
	}
	t.Cleanup(func() { lookup = lookupPS })
	if p, err := owner("codex"); err != nil || p.pid != 500 || p.tty != "ttys009" {
		t.Errorf("owner(codex) = %+v, %v", p, err)
	}
	if _, err := owner("claude"); err == nil {
		t.Error("found an owner that is not there")
	}
	for _, sh := range []string{"zsh", "sh", "bash", "zsh-5.9", "bash5", "elvish", "xonsh", "pwsh"} {
		if _, err := owner(sh); err == nil {
			t.Errorf("a shell (%s) was accepted as the owner of a record", sh)
		}
	}
}

func TestReportDoesNothingOutsideASupportingTerminal(t *testing.T) {
	t.Setenv("OSC7577_TOKEN", "")
	lookup = func(int) (proc, error) { t.Error("looked at processes without a token"); return proc{}, os.ErrNotExist }
	t.Cleanup(func() { lookup = lookupPS })
	if err := runReport([]string{"--owner", "codex", "--", "codex", "resume", "x"}); err != nil {
		t.Errorf("without a token: %v", err)
	}
}

func TestReportRefusesBadInput(t *testing.T) {
	t.Setenv("OSC7577_TOKEN", "dummy-token-replace-me")
	lookup = func(int) (proc, error) { return proc{}, os.ErrNotExist }
	t.Cleanup(func() { lookup = lookupPS })
	for _, args := range [][]string{
		{"--owner", "codex"},                           // neither a command nor --clear
		{"--owner", "codex", "--clear", "--", "codex"}, // both
		{"--", "codex", "resume", "x"},                 // no owner
		{"--owner", "zsh", "--", "vim"},                // a shell as owner
		{"--agent", "nosuch"},                          // unknown agent
		{"--owner", "codex", "--", "codex", "resume"},  // owner not found above us
		{"--bogus"},
	} {
		if err := runReport(args); err == nil {
			t.Errorf("runReport(%v) succeeded", args)
		}
	}
}

func TestTheLoginShellIsAShellWhateverItsName(t *testing.T) {
	t.Setenv("SHELL", "/opt/bin/myshell")
	if !isShell("myshell") || isShell("codex") || isShell("nvim") {
		t.Error("isShell is wrong about the login shell or about a program")
	}
}

func TestTerminalNames(t *testing.T) {
	for name, want := range map[string]bool{"ttys003": true, "pts/3": true, "tty1": true, "": false, "../x": false, "pts/../x": false, "console.1": false} {
		if got := ttyForm.MatchString(name); got != want {
			t.Errorf("ttyForm(%q) = %v", name, got)
		}
	}
}

// From a review: the hooks file is global, so the hook also fires for Codex
// processes that are not a conversation in the pane.
func TestOnlyAConversationInTheForegroundIsReported(t *testing.T) {
	t.Cleanup(func() { foreground = foregroundPS })
	for _, c := range []struct {
		pgid, tpgid int
		args        string
		want        bool
	}{
		{10, 10, "codex", true},
		{10, 10, "codex --model x resume abc", true},
		{10, 10, "node /x/codex.js", true},
		{10, 10, "codex exec fix", false},
		{10, 10, "codex -c x=y mcp-server", false},
		{10, 11, "codex", false}, // in the background of its terminal
		// From a review: the words of a first prompt and the values of
		// options are not subcommands.
		{10, 10, "codex review the login flow and debug the failing test", false}, // "review" stands where a subcommand does
		{10, 10, "codex fix the review comments and debug the test", true},
		{10, 10, "codex --profile cloud", true},
		{10, 10, "codex -m gpt-5 --sandbox workspace-write explain exec to me", true},
		{10, 10, "codex --model=x exec fix", false},
		{10, 10, "codex --full-auto exec fix", false},
		// An option this does not know may take a value.
		{10, 10, "codex --new-option exec", false},
		{10, 10, "codex --new-option value exec fix", false},
		{10, 10, "codex --new-option value fix the exec path", true},
	} {
		foreground = func(int) (int, int, []string, error) { return c.pgid, c.tpgid, strings.Fields(c.args), nil }
		if got := interactive(1); got != c.want {
			t.Errorf("interactive(%+v) = %v", c, got)
		}
	}
	foreground = func(int) (int, int, []string, error) { return 0, 0, nil, os.ErrNotExist }
	if interactive(1) {
		t.Error("a process that cannot be looked at was taken for a conversation")
	}
}
