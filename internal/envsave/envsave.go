// Package envsave saves the few environment variables that say which
// cluster, account or project a pane works on, and decides which of them a
// restored pane gets back.
//
// Only what the pane itself changed is saved: a baseline is taken at the
// shell's first prompt, and a variable is saved while its value differs from
// the baseline. A value that comes from a startup file is therefore not
// pinned in restored panes when the startup file later changes.
package envsave

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// MaxValue is the longest value that is saved.
const MaxValue = 4096

// Builtin are the variables saved without configuration. Each selects a
// target (a cluster, an account, a project, a Python environment) and none
// holds a credential.
var Builtin = []string{
	"KUBECONFIG", "HELM_KUBECONTEXT", "HELM_NAMESPACE",
	"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_REGION", "AWS_DEFAULT_REGION",
	"CLOUDSDK_ACTIVE_CONFIG_NAME", "CLOUDSDK_CONFIG", "CLOUDSDK_CORE_ACCOUNT",
	"CLOUDSDK_CORE_PROJECT", "CLOUDSDK_COMPUTE_REGION", "CLOUDSDK_COMPUTE_ZONE",
	"DOCKER_CONTEXT", "VIRTUAL_ENV",
}

// never are names that are not saved whatever the user's file says: setting
// them in a new shell changes how the shell itself or every program in it
// behaves.
var never = map[string]bool{
	"PATH": true, "HOME": true, "PWD": true, "OLDPWD": true, "SHELL": true, "USER": true,
	"LOGNAME": true, "TERM": true, "IFS": true, "ENV": true, "BASH_ENV": true, "ZDOTDIR": true,
	"PS1": true, "PS2": true, "PS4": true, "PROMPT": true, "PROMPT_COMMAND": true,
	"HISTFILE": true, "TMPDIR": true, "SHLVL": true, "CDPATH": true, "FPATH": true,
	"MANPATH": true, "EDITOR": true, "VISUAL": true, "PAGER": true, "DISPLAY": true,
	"SSH_AUTH_SOCK": true, "TMUX": true, "STY": true, "ZELLIJ": true, "_": true,
}

var neverPrefix = []string{"LD_", "DYLD_", "REX", "DIRENV_", "BASH_", "ZSH_", "NIX_", "__"}

// secretWords mark names that usually hold a credential. Saved state is a
// plain file, which is no place for one.
var secretWords = []string{"SECRET", "TOKEN", "PASSWORD", "PASSWD", "CREDENTIAL", "PRIVATE"}

// ValidName reports whether name looks like an exported variable this package
// deals with: upper-case letters, digits and underscores.
func ValidName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c == '_' || c >= 'A' && c <= 'Z' || i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// Never reports whether name is never saved.
func Never(name string) bool {
	if !ValidName(name) || never[name] {
		return true
	}
	for _, p := range neverPrefix {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	for _, w := range secretWords {
		if strings.Contains(name, w) {
			return true
		}
	}
	return strings.HasSuffix(name, "_KEY")
}

// Allowed reports whether name is saved: it is built in or in the user's
// list, and not on the never-list.
func Allowed(name string, user []string) bool {
	if Never(name) {
		return false
	}
	for _, set := range [][]string{Builtin, user} {
		for _, n := range set {
			if n == name {
				return true
			}
		}
	}
	return false
}

// ValidValue reports whether a value can be saved and set again: no control
// characters (so it stays one line, and one word of a hook line), and not
// longer than MaxValue.
func ValidValue(v string) bool {
	if len(v) > MaxValue {
		return false
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// UserFile is the file with the user's extra names, one per line.
func UserFile() string {
	if p := os.Getenv("REXKEEP_ENV_FILE"); p != "" {
		return p
	}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(dir) {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "rexkeep", "env")
}

// ParseUser reads extra names, one per line. Blank lines and lines starting
// with # are ignored. Patterns are not accepted: every saved variable is
// named. A name on the never-list is an error, so that the file does not
// promise what will not happen.
func ParseUser(r io.Reader) ([]string, error) {
	var names []string
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		switch {
		case strings.ContainsAny(line, "*?["):
			return nil, fmt.Errorf("line %d: %q: patterns are not accepted, name each variable", n, line)
		case !ValidName(line):
			return nil, fmt.Errorf("line %d: %q is not a variable name (upper-case letters, digits, _)", n, line)
		case Never(line):
			return nil, fmt.Errorf("line %d: %s is never saved", n, line)
		}
		names = append(names, line)
	}
	return names, sc.Err()
}

// LoadUser reads the user's file. A missing file is no names and no error.
func LoadUser() ([]string, error) {
	f, err := os.Open(UserFile())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	return ParseUser(f)
}

// Pick returns the allowed variables of an environment ("NAME=value" items)
// that the pane set itself: those direnv manages are left out, because
// direnv sets them again on entering the directory and puts the earlier
// value back on leaving it.
func Pick(environ, user []string) map[string]string {
	out := map[string]string{}
	var diff string
	for _, kv := range environ {
		name, value, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if name == "DIRENV_DIFF" {
			diff = value
		}
		if Allowed(name, user) && value != "" && ValidValue(value) {
			out[name] = value
		}
	}
	for name, value := range DirenvSet(diff) {
		if out[name] == value {
			delete(out, name)
		}
	}
	return out
}

// DirenvSet decodes direnv's DIRENV_DIFF and returns the variables direnv
// has set in this shell, with the values it gave them. Anything it cannot
// decode gives nothing.
func DirenvSet(diff string) map[string]string {
	if diff == "" {
		return nil
	}
	raw, err := base64.URLEncoding.DecodeString(diff)
	if err != nil {
		if raw, err = base64.RawURLEncoding.DecodeString(strings.TrimRight(diff, "=")); err != nil {
			return nil
		}
	}
	zr, err := zlib.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	defer zr.Close()
	var d struct {
		N map[string]string `json:"n"`
	}
	if err := json.NewDecoder(io.LimitReader(zr, 4<<20)).Decode(&d); err != nil {
		return nil
	}
	return d.N
}

// Encode writes variables as "NAME=value" lines, sorted by name.
func Encode(vars map[string]string) []byte {
	names := make([]string, 0, len(vars))
	for n := range vars {
		names = append(names, n)
	}
	sort.Strings(names)
	var b bytes.Buffer
	for _, n := range names {
		fmt.Fprintf(&b, "%s=%s\n", n, vars[n])
	}
	return b.Bytes()
}

// Decode reads what Encode wrote. Lines that are not "NAME=value" with a
// valid name and value are skipped.
func Decode(data []byte) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		name, value, ok := strings.Cut(line, "=")
		if ok && ValidName(name) && ValidValue(value) {
			out[name] = value
		}
	}
	return out
}
