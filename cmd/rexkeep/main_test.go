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
		{"k9s", "k9s --readonly", "auto", "k9s", ""},
		{"kubectl logs x", "", "auto", "kubectl logs x", ""},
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
