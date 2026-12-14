//go:build e2e

package e2e

import (
	_ "embed"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"rex-restore/shell"
)

//go:embed testdata/countdown.zsh
var countdownScript string

// TestCountdownKeys checks, in a pseudo-terminal and without Rex, what each
// key does while a command waits to run by itself.
func TestCountdownKeys(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("SKIP: zsh not found")
	}
	dir := t.TempDir()
	hook := filepath.Join(dir, "rex-restore.zsh")
	script := filepath.Join(dir, "countdown.zsh")
	if err := os.WriteFile(hook, []byte(shell.Zsh), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte(countdownScript), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(zsh, "-f", script, hook)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "TERM=xterm-256color"}
	out, err := cmd.CombinedOutput()
	t.Logf("\n%s", out)
	if err != nil || strings.Contains(string(out), "FAIL") || !strings.Contains(string(out), "ok ") {
		t.Errorf("countdown checks failed: %v", err)
	}
}

//go:embed testdata/prompt.bash.zsh
var bashPromptScript string

// bashes returns the bash programs to test with: the /bin/bash of macOS is
// 3.2, and a newer one may be first on PATH.
func bashes() []string {
	var out []string
	seen := map[string]bool{}
	for _, name := range []string{"/bin/bash", "bash"} {
		bash, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		if real, err := filepath.EvalSymlinks(bash); err == nil {
			if seen[real] {
				continue
			}
			seen[real] = true
		}
		out = append(out, bash)
	}
	return out
}

// TestBashPrompt checks, in a pseudo-terminal and without Rex, what the bash
// hook puts at the first prompt, what each key does while a command waits
// to run by itself, and which commands it records as running.
func TestBashPrompt(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("SKIP: zsh (which drives the pseudo-terminal) not found")
	}
	for _, bash := range bashes() {
		t.Run(bash, func(t *testing.T) {
			dir := t.TempDir()
			hook := filepath.Join(dir, "rex-restore.bash")
			script := filepath.Join(dir, "prompt.bash.zsh")
			if err := os.WriteFile(hook, []byte(shell.Bash), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(script, []byte(bashPromptScript), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(zsh, "-f", script, hook, bash)
			cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "TERM=xterm-256color"}
			out, err := cmd.CombinedOutput()
			t.Logf("\n%s", out)
			if err != nil || strings.Contains(string(out), "FAIL") || !strings.Contains(string(out), "ok ") {
				t.Errorf("checks failed: %v", err)
			}
		})
	}
}

//go:embed testdata/setenv.zsh
var setenvZsh string

//go:embed testdata/setenv.bash
var setenvBash string

// TestSetenv checks, without Rex, that both hooks export a saved variable
// without running anything in its value, and refuse names that would break
// the shell.
func TestSetenv(t *testing.T) {
	run := func(t *testing.T, script, hook string, argv ...string) {
		t.Helper()
		dir := t.TempDir()
		hookPath, scriptPath := filepath.Join(dir, "hook"), filepath.Join(dir, "script")
		if err := os.WriteFile(hookPath, []byte(hook), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(argv[0], append(argv[1:], scriptPath, hookPath)...)
		// A UTF-8 locale on purpose: letter ranges in patterns depend on it.
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8", "MANPATH=/usr/share/man"}
		out, err := cmd.CombinedOutput()
		t.Logf("\n%s", out)
		if err != nil || strings.Contains(string(out), "FAIL") || !strings.Contains(string(out), "ok ") {
			t.Errorf("checks failed: %v", err)
		}
	}
	t.Run("zsh", func(t *testing.T) {
		zsh, err := exec.LookPath("zsh")
		if err != nil {
			t.Skip("SKIP: zsh not found")
		}
		run(t, setenvZsh, shell.Zsh, zsh, "-f")
	})
	// macOS ships bash 3.2 as /bin/bash; a newer one may be first on PATH.
	seen := map[string]bool{}
	for _, name := range []string{"/bin/bash", "bash"} {
		bash, err := exec.LookPath(name)
		if err != nil || seen[bash] {
			continue
		}
		seen[bash] = true
		t.Run("bash at "+bash, func(t *testing.T) {
			run(t, setenvBash, shell.Bash, bash, "--norc", "--noprofile")
		})
	}
}
