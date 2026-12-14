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

// wrappers are words in front of a command that do not name the program.
var wrappers = map[string]bool{
	"command": true, "exec": true, "builtin": true, "noglob": true, "nocorrect": true,
	"time": true, "nohup": true, "nice": true, "env": true, "sudo": true, "doas": true,
}

// Words splits a command line into the program's base name and the words
// after it, skipping leading VAR=value assignments and wrappers such as
// "command", "sudo" or "time". Of a list such as "cd app && npm run dev" it
// looks at the last command. It is not a shell parser: quoting is ignored, which is
// enough to recognise a program and its subcommand.
func Words(cmdline string) []string {
	fields := strings.Fields(lastCommand(cmdline))
	wrapped := false
	for len(fields) > 0 {
		w := fields[0]
		// A flag right after a wrapper belongs to the wrapper: sudo -E, env -i.
		if wrappers[w] || isAssignment(w) || wrapped && strings.HasPrefix(w, "-") {
			wrapped = wrapped || wrappers[w]
			fields = fields[1:]
			continue
		}
		break
	}
	if len(fields) == 0 {
		return nil
	}
	out := append([]string{filepath.Base(fields[0])}, fields[1:]...)
	return out
}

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
// or empty when that is not known. byExpanded reports that only the expanded
// form matched a rule, so the class holds only while the alias still means
// what it meant.
//
// User rules win over built-in ones; within a set, the rule with the most
// words wins. A rule that says "none" or "resume" wins for either form: an
// alias must not hide "git push" from its rule, and a program must not hide
// behind the name of a harmless one. Otherwise the typed form decides if a
// rule matches it, and the expanded form if not.
func Decide(typed, expanded string, user []Rule) (class Class, byExpanded bool) {
	typed, expanded = strings.TrimSpace(typed), strings.TrimSpace(expanded)
	if expanded == typed {
		expanded = ""
	}
	ct, mt := classify(typed, user)
	ce, me := Default, false
	if expanded != "" {
		ce, me = classify(expanded, user)
	}
	switch {
	case ct == None || ct == Resume:
		return ct, false
	case ce == None || ce == Resume:
		return ce, false
	case mt:
		class = ct
	case me:
		class, byExpanded = ce, true
	default:
		return Default, false
	}
	// Auto and Reattach run something without asking, and what runs is the
	// whole line. That is only acceptable when the whole line, in both
	// forms, is the one command the rule names.
	if (class == Auto || class == Reattach) && !(Simple(typed) && (expanded == "" || Simple(expanded))) {
		return Prefill, false
	}
	return class, byExpanded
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

// classify returns the class the rules give cmdline, and whether a rule
// matched. An empty line has class None.
func classify(cmdline string, user []Rule) (Class, bool) {
	words := normalize(Words(cmdline))
	if len(words) == 0 {
		return None, false
	}
	for _, set := range [][]Rule{user, Builtin} {
		best := -1
		var class Class
		for _, r := range set {
			if len(r.Words) > best && hasPrefix(words, r.Words) {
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
