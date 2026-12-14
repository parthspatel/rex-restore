// Package install sets rex-restore up for one user and removes it again.
//
// It touches three things: the shell hooks (copied to a data directory), a
// marked block in each shell rc file that sources them, and a launchd agent
// that runs the daemon. Uninstall removes exactly what install added.
package install

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"rex-restore/shell"
)

const (
	// Label names the launchd agent.
	Label = "io.rex-restore.daemon"

	begin = "# >>> rex-restore >>>"
	end   = "# <<< rex-restore <<<"
)

// Options select what Install and Uninstall do.
type Options struct {
	Home     string    // the user's home directory
	Bin      string    // absolute path of the rex-restore binary
	NoDaemon bool      // do not load or unload the launchd agent
	Purge    bool      // Uninstall: also delete saved state
	StateDir string    // for Purge
	Out      io.Writer // progress and instructions
}

// DataDir is where the hooks are copied to.
func DataDir(home string) string {
	if d := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "rex-restore")
	}
	return filepath.Join(home, ".local", "share", "rex-restore")
}

// PlistPath is the launchd agent's file.
func PlistPath(home string) string {
	return filepath.Join(home, "Library", "LaunchAgents", Label+".plist")
}

// LogPath is where the daemon's output goes.
func LogPath(home string) string {
	return filepath.Join(home, "Library", "Logs", "rex-restore", "daemon.log")
}

type rc struct{ file, hook, content string }

func rcs(o Options) []rc {
	data := DataDir(o.Home)
	// zsh reads $ZDOTDIR/.zshrc when ZDOTDIR is set.
	zdir := o.Home
	if d := os.Getenv("ZDOTDIR"); filepath.IsAbs(d) {
		zdir = d
	}
	return []rc{
		{filepath.Join(zdir, ".zshrc"), filepath.Join(data, "rex-restore.zsh"), shell.Zsh},
		{filepath.Join(o.Home, ".bashrc"), filepath.Join(data, "rex-restore.bash"), shell.Bash},
	}
}

// Block returns the lines install adds to an rc file.
func Block(bin, hook string) string {
	return begin + "\n" +
		"export REXRESTORE_BIN=" + shQuote(bin) + "\n" +
		"[ -r " + shQuote(hook) + " ] && . " + shQuote(hook) + "\n" +
		end + "\n"
}

// Install copies the hooks, adds the rc blocks and loads the daemon.
func Install(o Options) error {
	for _, r := range rcs(o) {
		if err := os.MkdirAll(filepath.Dir(r.hook), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(r.hook, []byte(r.content), 0o644); err != nil {
			return err
		}
		if err := addBlock(o, r); err != nil {
			return err
		}
	}
	if runtime.GOOS != "darwin" {
		fmt.Fprintf(o.Out, "daemon: not installed. Only launchd is supported so far; run %q yourself, for example from a systemd user service.\n", o.Bin+" daemon")
		return nil
	}
	plist := PlistPath(o.Home)
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(LogPath(o.Home)), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(plist, []byte(Plist(o.Bin, LogPath(o.Home))), 0o644); err != nil {
		return err
	}
	fmt.Fprintln(o.Out, "daemon: wrote", plist)
	if o.NoDaemon {
		return nil
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	_ = exec.Command("launchctl", "bootout", domain+"/"+Label).Run() // replace a loaded one
	// bootout returns before launchd has finished removing the old agent, and
	// a bootstrap in that window fails. Try for a few seconds.
	var out []byte
	var err error
	for try := 0; try < 10; try++ {
		if out, err = exec.Command("launchctl", "bootstrap", domain, plist).CombinedOutput(); err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err != nil {
		return fmt.Errorf("launchctl bootstrap: %w: %s", err, bytes.TrimSpace(out))
	}
	fmt.Fprintln(o.Out, "daemon: loaded", Label)
	return nil
}

// addBlock puts the block at the top of an rc file, where its output comes
// before anything the rest of the file prints. A file managed by something
// else (a symlink, as home-manager makes) is left alone and the lines to add
// are printed instead.
func addBlock(o Options, r rc) error {
	block := Block(o.Bin, r.hook)
	info, err := os.Lstat(r.file)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if filepath.Base(r.file) != ".zshrc" {
			return nil // do not create rc files for shells the user may not use
		}
		fmt.Fprintln(o.Out, "shell: created", r.file)
		return os.WriteFile(r.file, []byte(block), 0o644)
	case err != nil:
		return err
	case info.Mode()&os.ModeSymlink != 0:
		fmt.Fprintf(o.Out, "shell: %s is a symlink, so something else manages it. Add these lines near its top yourself:\n\n%s\n", r.file, indent(block))
		return nil
	}
	old, err := os.ReadFile(r.file)
	if err != nil {
		return err
	}
	stripped, had := strip(string(old))
	if had && string(old) == block+stripped {
		return nil // already installed, unchanged
	}
	if err := writeKeepingMode(r.file, []byte(block+stripped), info.Mode().Perm()); err != nil {
		return err
	}
	fmt.Fprintln(o.Out, "shell: added the rex-restore block to", r.file)
	return nil
}

// Uninstall removes the rc blocks, the hooks and the daemon.
func Uninstall(o Options) error {
	if runtime.GOOS == "darwin" {
		if !o.NoDaemon {
			_ = exec.Command("launchctl", "bootout", fmt.Sprintf("gui/%d/%s", os.Getuid(), Label)).Run()
		}
		if err := os.Remove(PlistPath(o.Home)); err == nil {
			fmt.Fprintln(o.Out, "daemon: removed", PlistPath(o.Home))
		}
	}
	for _, r := range rcs(o) {
		info, err := os.Lstat(r.file)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		old, err := os.ReadFile(r.file)
		if err != nil {
			return err
		}
		if stripped, had := strip(string(old)); had {
			if stripped == "" {
				// The block was the whole file, so install created it.
				err = os.Remove(r.file)
			} else {
				err = writeKeepingMode(r.file, []byte(stripped), info.Mode().Perm())
			}
			if err != nil {
				return err
			}
			fmt.Fprintln(o.Out, "shell: removed the rex-restore block from", r.file)
		}
	}
	if err := os.RemoveAll(DataDir(o.Home)); err != nil {
		return err
	}
	if o.Purge && o.StateDir != "" {
		_ = os.RemoveAll(filepath.Dir(LogPath(o.Home)))
		if err := os.RemoveAll(o.StateDir); err != nil {
			return err
		}
		fmt.Fprintln(o.Out, "state: deleted", o.StateDir)
	}
	return nil
}

// strip removes the marked block, markers included, and reports whether there
// was one. Everything outside the block is returned byte for byte.
func strip(s string) (string, bool) {
	i := strings.Index(s, begin+"\n")
	if i < 0 || (i > 0 && s[i-1] != '\n') {
		return s, false
	}
	j := strings.Index(s[i:], end+"\n")
	if j < 0 {
		return s, false
	}
	return s[:i] + s[i+j+len(end)+1:], true
}

func writeKeepingMode(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".rex-restore-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Plist returns the launchd agent definition. launchd starts the daemon at
// login and again whenever it exits.
func Plist(bin, log string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + Label + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + xmlEscape(bin) + `</string>
		<string>daemon</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ThrottleInterval</key>
	<integer>10</integer>
	<key>ProcessType</key>
	<string>Background</string>
	<key>StandardOutPath</key>
	<string>` + xmlEscape(log) + `</string>
	<key>StandardErrorPath</key>
	<string>` + xmlEscape(log) + `</string>
</dict>
</plist>
`
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func indent(s string) string {
	return "    " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n    ") + "\n"
}
