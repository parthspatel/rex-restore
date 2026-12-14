package main

import (
	"os"
	"path/filepath"
	"testing"
)

func policyWith(t *testing.T, text string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "policy")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REXKEEP_POLICY", p)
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
		if err := os.Chmod(os.Getenv("REXKEEP_POLICY"), 0); err != nil {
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
	for _, sh := range []string{"zsh", "sh", "bash"} {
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
