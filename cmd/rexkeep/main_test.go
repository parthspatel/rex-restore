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
		if got, _ := decide(cmd); got != want {
			t.Errorf("decide(%q) = %s, want %s", cmd, got, want)
		}
	}
}

// With a rules file that cannot be parsed, the user's overrides are unknown,
// so nothing may run by itself.
func TestDecideBrokenPolicyNeverRuns(t *testing.T) {
	policyWith(t, "prefill k9s\nglobals helm -n:\n")
	for cmd, want := range map[string]string{
		"k9s -n prod":  "prefill",
		"stern api":    "prefill",
		"zed .":        "none",
		"vim notes.md": "prefill",
	} {
		if got, _ := decide(cmd); got != want {
			t.Errorf("decide(%q) = %s, want %s", cmd, got, want)
		}
	}
}
