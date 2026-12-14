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
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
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
	"SSH_AUTH_SOCK": true, "TMUX": true, "STY": true, "ZELLIJ": true, "_": true, "LANG": true,
}

var neverPrefix = []string{"LD_", "DYLD_", "REX", "DIRENV_", "BASH_", "ZSH_", "NIX_", "LC_", "__"}

// Names that usually hold a credential. Saved state is a plain file, which
// is no place for one. secretParts are looked for anywhere in a name,
// secretWords as whole words between underscores.
var (
	secretParts = []string{"SECRET", "TOKEN", "PASSWORD", "PASSWD", "PASSPHRASE", "CREDENTIAL", "PRIVATE", "APIKEY", "COOKIE"}
	secretWords = map[string]bool{
		"KEY": true, "KEYS": true, "PASS": true, "PAT": true, "AUTH": true, "SESSION": true,
		"URL": true, "URI": true, "DSN": true, "PIN": true, "OTP": true,
		"PWD": true, "JWT": true, "BEARER": true, "SK": true, "CREDS": true,
		"CONN": true, "CONNECTION": true, "LOGIN": true,
	}
)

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
	return looksSecret(name)
}

// looksSecret reports names such as GITHUB_TOKEN, AWS_ACCESS_KEY_ID,
// DATABASE_URL or GH_PAT. Built-in names are not asked: none holds a secret.
func looksSecret(name string) bool {
	for _, b := range Builtin {
		if b == name {
			return false
		}
	}
	for _, w := range secretParts {
		if strings.Contains(name, w) {
			return true
		}
	}
	for _, w := range strings.Split(name, "_") {
		if secretWords[w] {
			return true
		}
	}
	return false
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
// characters (so it stays one line, and one word of a hook line), not longer
// than MaxValue, and not an address with a password in it.
func ValidValue(v string) bool {
	if len(v) > MaxValue || userinfo.MatchString(v) {
		return false
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// userinfo matches scheme://something@ in a value: a user with a password,
// a password alone (redis://:pw@host) or a token in the user's place
// (https://token@host).
var userinfo = regexp.MustCompile(`://[^/@\s]+@`)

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
// named. It returns the good names even when some lines are bad; the error
// then lists the bad lines, so that one slip does not switch off the rest
// of the file.
func ParseUser(r io.Reader) ([]string, error) {
	var names []string
	var bad []string
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		switch {
		case strings.ContainsAny(line, "*?["):
			bad = append(bad, fmt.Sprintf("line %d: %q: patterns are not accepted, name each variable", n, line))
		case !ValidName(line):
			bad = append(bad, fmt.Sprintf("line %d: %q is not a variable name (upper-case letters, digits, _)", n, line))
		case Never(line):
			bad = append(bad, fmt.Sprintf("line %d: %s is never saved (the shell depends on it, or its name suggests a credential)", n, line))
		default:
			names = append(names, line)
		}
	}
	if err := sc.Err(); err != nil {
		return names, err
	}
	if len(bad) > 0 {
		return names, errors.New(strings.Join(bad, "; "))
	}
	return names, nil
}

// LoadUser reads the user's file. A missing file is no names. known is false
// when the file is there and cannot be read: which names the user wants is
// then not known, and nothing should be decided on the strength of the
// built-in list alone. err reports that, or bad lines.
func LoadUser() (names []string, known bool, err error) {
	f, err := os.Open(UserFile())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, true, nil
		}
		return nil, false, err
	}
	defer f.Close()
	names, err = ParseUser(f)
	return names, true, err
}

// Pick returns the pane's own values of the allowed variables in an
// environment ("NAME=value" items): the environment as it is underneath
// what direnv has done for the current directory. A variable direnv has set
// counts with the value it had before; direnv sets its own again on entering
// the directory and puts the earlier one back on leaving it.
//
// unknown holds allowed names whose value cannot be saved (too long, a
// control character, a password in it). Nothing is concluded about them.
func Pick(environ, user []string) (own map[string]string, unknown map[string]bool) {
	env := map[string]string{}
	for _, kv := range environ {
		if name, value, ok := strings.Cut(kv, "="); ok {
			env[name] = value
		}
	}
	prev, next := Direnv(env["DIRENV_DIFF"])
	own, unknown = map[string]string{}, map[string]bool{}
	seen := map[string]bool{}
	for _, set := range [][]string{Builtin, user} {
		for _, name := range set {
			if seen[name] || !Allowed(name, user) {
				continue
			}
			seen[name] = true
			value, has := env[name]
			if now, managed := next[name]; managed && has && value == now {
				value, has = prev[name] // direnv's value is showing; this was under it
			} else if before, removed := prev[name]; removed && !managed && !has {
				value, has = before, true // direnv took it away for this directory
			}
			switch {
			case !has || value == "":
			case !ValidValue(value):
				unknown[name] = true
			default:
				own[name] = value
			}
		}
	}
	return own, unknown
}

// Direnv decodes direnv's DIRENV_DIFF: the variables direnv changed in this
// shell with the values they had before (prev) and the values it gave them
// (next). A variable it added is in next only; one it removed, in prev only.
// Anything that cannot be decoded gives nothing.
func Direnv(diff string) (prev, next map[string]string) {
	if diff == "" {
		return nil, nil
	}
	raw, err := base64.URLEncoding.DecodeString(diff)
	if err != nil {
		if raw, err = base64.RawURLEncoding.DecodeString(strings.TrimRight(diff, "=")); err != nil {
			return nil, nil
		}
	}
	zr, err := zlib.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, nil
	}
	defer zr.Close()
	var d struct {
		P map[string]string `json:"p"`
		N map[string]string `json:"n"`
	}
	if err := json.NewDecoder(io.LimitReader(zr, 4<<20)).Decode(&d); err != nil {
		return nil, nil
	}
	return d.P, d.N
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
// valid name and value are skipped. An empty value stands for a variable the
// pane had unset.
//
// A line that is a name alone stands for a variable that had a value which
// cannot be saved; see Odd.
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

// Odd reads the names that stand alone on a line in what Save wrote:
// variables that had a value which is not saved (too long, a control
// character, a password in it).
func Odd(data []byte) []string {
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" && !strings.Contains(line, "=") && ValidName(line) {
			out = append(out, line)
		}
	}
	sort.Strings(out)
	return out
}

func encodeOdd(names map[string]bool) []byte {
	list := make([]string, 0, len(names))
	for n := range names {
		list = append(list, n)
	}
	sort.Strings(list)
	var b bytes.Buffer
	for _, n := range list {
		b.WriteString(n + "\n")
	}
	return b.Bytes()
}
