//go:build e2e

package e2e

import (
	_ "embed"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"rexkeep/shell"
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
	hook := filepath.Join(dir, "rexkeep.zsh")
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
