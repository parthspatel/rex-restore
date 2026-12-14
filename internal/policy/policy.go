// Package policy decides what to do, after a restart, with the command that
// was running in a pane when the server stopped.
package policy

import (
	"bufio"
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

// Class is what happens to a command on restore.
type Class string

const (
	// Prefill puts the command at the prompt. The user presses Enter to run it.
	Prefill Class = "prefill"
	// Auto runs the command without asking, and only for a line that is one
	// plain command. The built-in rules use it for Kubernetes tools that only
	// watch or forward; the user's own rules can add more.
	Auto Class = "auto"
	// Reattach attaches to the multiplexer session the command was using, if
	// it is still there, and otherwise prefills the command.
	Reattach Class = "reattach"
	// Resume leaves the pane to Rex's Program Resume.
	Resume Class = "resume"
	// None does nothing: the pane gets its scrollback back and no command.
	None Class = "none"
)

// Rule maps the leading words of a command to a class.
type Rule struct {
	Class Class
	Words []string // program name, then any words that must follow it
}

// Default is the class of a command no rule matches. A command that was still
// running when the server stopped is, by that fact, long-running, and putting
// it back at the prompt costs nothing.
const Default = Prefill

// Builtin are the rules that apply when the user's file has no match.
var Builtin = mustParse(`
# Agents: Rex resumes these itself, on their own conversation.
resume claude
resume codex
resume opencode
resume pi
resume gemini
resume copilot
resume crush

# Multiplexers keep running without Rex; attach to them again.
reattach tmux
reattach zellij

# Kubernetes tools that watch or forward and change nothing in the cluster.
# Start them again without asking. (kubefwd under sudo asks for the password.)
auto k9s
auto kubefwd
auto stern
auto kubectl port-forward
auto kubectl logs
auto kubectl proxy

# Programs that open a window elsewhere and return. Running them again would
# only open another window.
none zed
none code
none cursor
none idea
none pycharm
none rustrover
none goland
none webstorm
none clion
none open

# Commands that change the system. Never offer them again.
none darwin-rebuild
none home-manager switch
none nixos-rebuild
none rm
none git push
`)

// wrapper describes a word in front of a command that does not name the
// program: which of its options take a value, which are known to take none,
// and how many arguments of its own come before the command.
type wrapper struct {
	values map[string]bool
	plain  map[string]bool
	args   int
}

func set(words ...string) map[string]bool {
	m := map[string]bool{}
	for _, w := range words {
		m[w] = true
	}
	return m
}

var wrappers = map[string]wrapper{
	"command": {plain: set("-p")}, "builtin": {}, "noglob": {}, "nocorrect": {},
	"exec":       {values: set("-a"), plain: set("-c", "-l")},
	"time":       {values: set("-o", "-f"), plain: set("-p", "-l")},
	"nohup":      {},
	"nice":       {values: set("-n")},
	"env":        {values: set("-u", "-C", "-S", "-P"), plain: set("-i", "-")},
	"sudo":       {values: set("-u", "-g", "-h", "-p", "-C", "-D", "-R", "-T", "-U", "-r", "-t"), plain: set("-E", "-H", "-n", "-S", "-k", "-b", "-A")},
	"doas":       {values: set("-u", "-C"), plain: set("-n")},
	"caffeinate": {values: set("-t", "-w"), plain: set("-d", "-i", "-m", "-s", "-u")},
	"timeout":    {values: set("-k", "-s"), plain: set("--foreground", "--preserve-status", "-v"), args: 1},
}

// Words splits a command line into the program's base name and the words
// after it, skipping leading VAR=value assignments and wrappers such as
// "command", "sudo -u root" or "time". Of a list such as
// "cd app && npm run dev" it looks at the last command. It is not a shell
// parser: quoting is ignored apart from a backslash or quotes on the program
// word itself (\rm, 'rm'), which is enough to recognise a program and its
// subcommand.
func Words(cmdline string) []string {
	w, _ := words(lastCommand(cmdline))
	return w
}

// words does the work of Words for one command. sure is false when a wrapper
// had an option this package does not know: the option may take a value, in
// which case the word taken for the program is not the program.
func words(command string) (out []string, sure bool) {
	fields := strings.Fields(command)
	sure = true
	for len(fields) > 0 {
		w := unquote(fields[0])
		if isAssignment(fields[0]) {
			fields = fields[1:]
			continue
		}
		wr, ok := wrappers[filepath.Base(w)]
		if !ok {
			break
		}
		fields = fields[1:]
		for len(fields) > 0 && strings.HasPrefix(fields[0], "-") {
			flag, _, joined := strings.Cut(fields[0], "=")
			switch {
			case wr.values[flag] && !joined && len(fields) > 1:
				fields = fields[2:]
				continue
			case wr.values[flag] || wr.plain[flag]:
			case len(flag) > 2 && !strings.HasPrefix(flag, "--") && wr.values[flag[:2]]: // -uroot
			default:
				sure = false
			}
			fields = fields[1:]
		}
		for n := 0; n < wr.args && len(fields) > 0; n++ {
			fields = fields[1:]
		}
	}
	if len(fields) == 0 {
		return nil, sure
	}
	out = append([]string{filepath.Base(unquote(fields[0]))}, fields[1:]...)
	return out, sure
}

// unquote removes what people put on a program name to get past an alias or
// out of habit: a leading backslash, or quotes around the whole word.
func unquote(w string) string {
	w = strings.TrimPrefix(w, "\\")
	if len(w) >= 2 && (w[0] == '\'' || w[0] == '"') && w[len(w)-1] == w[0] {
		w = w[1 : len(w)-1]
	}
	return w
}

// parts splits a command line into the commands of its lists and pipelines.
// Quoting is ignored, so text inside quotes is split too; this is used only
// to look for commands that must never be offered again, where finding one
// too many is the safe mistake.
func parts(cmdline string) []string {
	rest := strings.NewReplacer("&&", "\n", "||", "\n", ";", "\n", "|", "\n", "&", "\n", "(", "\n", ")", "\n", "{", "\n", "}", "\n").Replace(cmdline)
	var out []string
	for _, p := range strings.Split(rest, "\n") {
		f := strings.Fields(p)
		// Words of a loop or a condition that stand before a command.
		for len(f) > 0 && leaders[f[0]] {
			f = f[1:]
		}
		if len(f) > 0 {
			out = append(out, strings.Join(f, " "))
		}
	}
	return out
}

var leaders = map[string]bool{"do": true, "then": true, "else": true, "elif": true, "if": true, "while": true, "until": true, "!": true}

// keywords start a compound shell construct, which is judged as a whole.
var keywords = map[string]bool{
	"while": true, "until": true, "for": true, "if": true, "case": true, "repeat": true,
	"select": true, "function": true, "{": true, "(": true, "((": true, "[[": true, "!": true,
}

// lastCommand returns the part of a command line that was most likely still
// running: the last command of a list such as "cd app && npm run dev". Every
// earlier part of the list had already finished. Quoting is ignored, so a
// separator inside quotes also splits; the worst outcome is a wrong class for
// an unusual line, and no class runs anything the user did not type.
func lastCommand(cmdline string) string {
	line := strings.TrimSpace(cmdline)
	if first, _, _ := strings.Cut(line, " "); keywords[first] {
		return line
	}
	for _, sep := range []string{"&&", "||", ";"} {
		if i := strings.LastIndex(line, sep); i >= 0 {
			if rest := strings.TrimSpace(line[i+len(sep):]); rest != "" {
				line = rest
			}
		}
	}
	return line
}

func isAssignment(w string) bool {
	i := strings.IndexByte(w, '=')
	if i <= 0 {
		return false
	}
	for k := 0; k < i; k++ {
		c := w[k]
		if !(c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || k > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// Classify returns the class for a command of which only the typed form is
// known. See Decide.
func Classify(cmdline string, user []Rule) Class {
	c, _ := Decide(cmdline, "", user)
	return c
}

// Decide returns the class for a command. typed is the line as the user
// entered it; expanded is the same line after the shell expanded its aliases,
// or empty when that is not known. check reports that the class lets the
// line run by itself and that an expansion was recorded: the shell that runs
// it must make sure the line still expands to exactly that.
//
// User rules win over built-in ones; within a set, the rule with the most
// words wins.
//
//   - "none" and "resume" win if they match any command in either form, also
//     one in the middle of a list or a pipeline: an alias must not hide
//     "git push" from its rule.
//   - Otherwise the typed form decides if a rule matches it, and the expanded
//     form if not.
//   - "auto" and "reattach" hold only if the form that really ran says so
//     too (the expanded one, when it is known), if both forms are one plain
//     command, and if every wrapper option in them is understood.
func Decide(typed, expanded string, user []Rule) (class Class, check bool) {
	typed, expanded = strings.TrimSpace(typed), strings.TrimSpace(expanded)
	if expanded == typed {
		expanded = ""
	}
	for _, form := range []string{typed, expanded} {
		for _, part := range parts(form) {
			w, _ := words(part)
			if c, matched := match(w, user); matched && (c == None || c == Resume) {
				return c, false
			}
		}
	}
	tw, tsure := words(lastCommand(typed))
	ct, mt := match(tw, user)
	if len(tw) == 0 {
		return None, false
	}
	ce, me, esure := Default, false, true
	if expanded != "" {
		var ew []string
		ew, esure = words(lastCommand(expanded))
		ce, me = match(ew, user)
	}
	switch {
	case mt:
		class = ct
	case me:
		class = ce
	default:
		return Default, false
	}
	if class == Auto || class == Reattach {
		// What runs is the whole line, without anyone looking at it first.
		ok := Simple(typed) && tsure
		if expanded != "" {
			ok = ok && Simple(expanded) && esure && me && ce == class
		}
		if !ok {
			return Prefill, false
		}
	}
	return class, class == Auto && expanded != ""
}

// Simple reports whether cmdline is a single plain command: no lists, pipes,
// redirections, substitutions, quoting or line breaks.
func Simple(cmdline string) bool {
	line := strings.TrimSpace(cmdline)
	if line == "" || strings.ContainsAny(line, ";&|<>`$\\\"'(){}\n\r") {
		return false
	}
	first, _, _ := strings.Cut(line, " ")
	return !keywords[first]
}

// match returns the class the rules give a command's words, and whether a
// rule matched.
func match(w []string, user []Rule) (Class, bool) {
	w = normalize(w)
	if len(w) == 0 {
		return Default, false
	}
	for _, set := range [][]Rule{user, Builtin} {
		best := -1
		var class Class
		for _, r := range set {
			if len(r.Words) > best && hasPrefix(w, r.Words) {
				best, class = len(r.Words), r.Class
			}
		}
		if best >= 0 {
			return class, true
		}
	}
	return Default, false
}

func hasPrefix(words, prefix []string) bool {
	if len(prefix) > len(words) {
		return false
	}
	for i, p := range prefix {
		if words[i] != p {
			return false
		}
	}
	return true
}

// Parse reads rules, one per line: a class, then the program and any words
// that must follow it. Blank lines and lines starting with # are ignored.
func Parse(r io.Reader) ([]Rule, error) {
	var rules []Rule
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		c := Class(f[0])
		switch c {
		case Prefill, Auto, Reattach, Resume, None:
		default:
			return nil, fmt.Errorf("line %d: unknown class %q", n, f[0])
		}
		if len(f) < 2 {
			return nil, fmt.Errorf("line %d: no program after %q", n, f[0])
		}
		rules = append(rules, Rule{Class: c, Words: f[1:]})
	}
	return rules, sc.Err()
}

func mustParse(s string) []Rule {
	rules, err := Parse(strings.NewReader(s))
	if err != nil {
		panic(err)
	}
	return rules
}

// fallbacks are what to offer when Rex was expected to resume an agent and
// did not: the agent's own way to continue its last conversation in the
// directory. Each is a fixed command with no flags from the original line.
var fallbacks = map[string]string{
	"claude":   "claude --continue",
	"codex":    "codex resume --last",
	"opencode": "opencode --continue",
}

// Fallback returns the command to put at the prompt for a command of class
// Resume, or "" if there is none for its program. It is only ever put at the
// prompt: continuing a conversation is the user's call.
func Fallback(typed, expanded string) string {
	for _, form := range []string{typed, expanded} {
		if w := Words(form); len(w) > 0 && fallbacks[w[0]] != "" {
			return fallbacks[w[0]]
		}
	}
	return ""
}
