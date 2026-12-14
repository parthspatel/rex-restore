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
	"exec":  {values: set("-a"), plain: set("-c", "-l")},
	"time":  {values: set("-o", "-f"), plain: set("-p", "-l")},
	"nohup": {},
	"nice":  {values: set("-n")},
	// Not -S: its value is itself a command line.
	"env":        {values: set("-u", "-C", "-P"), plain: set("-i", "-")},
	"sudo":       {values: set("-u", "-g", "-h", "-p", "-C", "-D", "-R", "-T", "-U", "-r", "-t"), plain: set("-E", "-H", "-n", "-S", "-k", "-b", "-A")},
	"doas":       {values: set("-u", "-C"), plain: set("-n")},
	"caffeinate": {values: set("-t", "-w"), plain: set("-d", "-i", "-m", "-s", "-u")},
	"timeout":    {values: set("-k", "-s"), plain: set("--foreground", "--preserve-status", "-v"), args: 1},
}

// Words splits a command line into the program's base name and the words
// after it, skipping leading VAR=value assignments and wrappers such as
// "command", "sudo -u root" or "time". Of a list such as
// "cd app && npm run dev" it looks at the last command. It is not a shell
// parser: quotes and backslashes are taken off the words (\rm, 'rm',
// MSG="a b"), nothing is expanded, and that is enough to recognise a program
// and its subcommand.
func Words(cmdline string) []string {
	w, _ := words(lastCommand(cmdline))
	return w
}

// words does the work of Words for one command. sure is false when a wrapper
// had an option this package does not know: the option may take a value, in
// which case the word taken for the program is not the program.
func words(command string) (out []string, sure bool) {
	out, _, sure = peel(command)
	return out, sure
}

// peel is words, and also returns the command as it reads from each wrapper
// on: the wrapper's name, then what follows its options. For
// "time sudo -E kubefwd svc" that is "time sudo -E kubefwd svc" and
// "sudo kubefwd svc". A rule of the user's that names a wrapper is matched
// against these.
func peel(command string) (out []string, wrapped [][]string, sure bool) {
	fields := fields(command)
	sure = true
	// add notes the view that starts at the wrapper last taken off.
	name := ""
	add := func() {
		if name != "" {
			wrapped = append(wrapped, append([]string{name}, fields...))
		}
	}
	for len(fields) > 0 {
		w := fields[0]
		if isAssignment(fields[0]) {
			fields = fields[1:]
			continue
		}
		wr, ok := wrappers[filepath.Base(w)]
		if !ok {
			break
		}
		add()
		name = filepath.Base(w)
		fields = fields[1:]
		for len(fields) > 0 && strings.HasPrefix(fields[0], "-") {
			flag, _, joined := strings.Cut(fields[0], "=")
			switch {
			case wr.values[flag] && !joined && len(fields) > 1:
				fields = fields[2:]
				continue
			case wr.values[flag] || wr.plain[flag]:
			case len(flag) > 2 && !strings.HasPrefix(flag, "--") && !joined:
				// Letters in one word: -En, -uroot, -Eu root.
				takesNext, known := bundle(wr, flag[1:])
				if !known {
					sure = false
				} else if takesNext && len(fields) > 1 {
					fields = fields[2:]
					continue
				}
			default:
				sure = false
			}
			fields = fields[1:]
		}
		for n := 0; n < wr.args && len(fields) > 0; n++ {
			fields = fields[1:]
		}
	}
	add()
	if len(fields) == 0 {
		return nil, wrapped, sure
	}
	out = append([]string{filepath.Base(fields[0])}, fields[1:]...)
	return out, wrapped, sure
}

// bundle reads short options written as one word. known is false when a
// letter is not an option of the wrapper. takesNext reports that the last
// letter takes a value, which is then the next word; a value-taking letter
// further in has the rest of the word as its value.
func bundle(wr wrapper, letters string) (takesNext, known bool) {
	for i, c := range letters {
		opt := "-" + string(c)
		switch {
		case wr.values[opt]:
			return i == len(letters)-1, true
		case wr.plain[opt]:
		default:
			return false, false
		}
	}
	return false, true
}

// fields splits a command into words the way a shell does, as far as
// quoting goes: what stands in quotes or after a backslash belongs to the
// word, and the quotes and backslashes themselves are taken off.
func fields(command string) []string {
	var out []string
	var b strings.Builder
	in, escaped := false, false
	quote := rune(0)
	for _, c := range command {
		switch {
		case escaped:
			b.WriteRune(c)
			escaped = false
		case c == '\\' && quote != '\'':
			escaped, in = true, true
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				b.WriteRune(c)
			}
		case c == '\'' || c == '"':
			quote, in = c, true
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if in {
				out = append(out, b.String())
				b.Reset()
				in = false
			}
		default:
			b.WriteRune(c)
			in = true
		}
	}
	if in {
		out = append(out, b.String())
	}
	return out
}

// parts splits a command line into the commands of its lists and pipelines.
// What stands inside quotes or after a backslash is not split: the pattern
// of a grep is not a pipeline. Substitutions are not looked into.
func parts(cmdline string) []string {
	var b strings.Builder
	quote := rune(0)
	escaped := false
	// For each open bracket, whether it began a substitution: "$(" or "${".
	var subst []bool
	// For each open bracket, whether the word it stands in is a leading
	// assignment: "PATH=$(pwd)/bin:$PATH git push". The command comes
	// after that word, and value is set while the rest of it goes by.
	var assign []bool
	// For each open bracket, whether it stood inside a word without being
	// a substitution: the braces of "logs/{app,db}/open", a glob qualifier.
	var glued []bool
	// For each open bracket, whether its word is an argument: a program
	// stands before it in its command.
	var argument []bool
	// For each bracket depth, the words of the command going on there,
	// its own only: what a bracket in one of its words held is one "X"
	// in that word. "A=$(pwd) " is an assignment and no program, whatever
	// ran inside it.
	own := []string{""}
	value := false
	line := []rune(cmdline)
	for i, c := range line {
		// What this character adds to the words of its command: itself,
		// and a blank inside quotes is no end of a word.
		top := len(own) - 1
		word := string(c)
		if (quote != 0 || escaped) && strings.ContainsRune(" \t\n\r", c) {
			word = "_"
		}
		switch {
		case escaped:
			escaped = false
		case c == '\\' && quote != '\'':
			escaped = true
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(' || c == '{':
			subst = append(subst, i > 0 && line[i-1] == '$')
			assign = append(assign, leadingAssignment(b.String()))
			argument = append(argument, afterProgram(own[top]))
			// A brace that opens a group has a blank after it; one that
			// starts a word ("{app,db}/open") is an expansion.
			glued = append(glued, i > 0 && !strings.ContainsRune(" \t\n\r;|&$(){}", line[i-1]) ||
				c == '{' && i+1 < len(line) && !strings.ContainsRune(" \t\n\r", line[i+1]))
			if !subst[len(subst)-1] && !glued[len(glued)-1] {
				// A subshell, a group, the body of a function: the
				// words before it are no part of a command after it.
				own[top] = ""
			}
			own, word = append(own, ""), ""
			c = '\n'
		case c == ')' || c == '}':
			was := len(subst) > 0 && subst[len(subst)-1]
			own1 := len(assign) > 0 && assign[len(assign)-1]
			inWord := len(glued) > 0 && glued[len(glued)-1]
			arg := len(argument) > 0 && argument[len(argument)-1]
			if len(subst) > 0 {
				subst, assign, glued = subst[:len(subst)-1], assign[:len(assign)-1], glued[:len(glued)-1]
				argument = argument[:len(argument)-1]
				own = own[:len(own)-1]
				top, word = len(own)-1, "X"
				if !was && !inWord {
					own[top], word = "", ""
				}
			} else {
				// The ")" of a case pattern: a command begins.
				own[top], word = "", ""
			}
			c = '\n'
			if inWord && i+1 < len(line) && !strings.ContainsRune(" \t\n\r;|&)}", line[i+1]) {
				// The rest of a word with braces in it is no command.
				c = ' '
			}
			if was && i+1 < len(line) && !strings.ContainsRune(" \t\n\r;|&)}", line[i+1]) {
				// "$(pwd):/code" and "${DIR}/open": what follows is the
				// rest of an argument, not the start of a command. It is
				// left with the words before it; quotes, separators and
				// further substitutions in it count as anywhere else.
				c = ' '
				value = value || own1 && len(subst) == 0
				// Where nothing stands before it in its command any more
				// (the inner of "cd $(dirname $(pwd))/code" has just
				// ended one), a word is put there: the rest of an
				// argument is no program. Where the word is the program
				// ("$(dirname $(which git))/git push"), the rest names it.
				if text := b.String(); arg && strings.TrimSpace(text[strings.LastIndexByte(text, '\n')+1:]) == "" {
					b.WriteString("_")
				}
			}
		case value && len(subst) == 0 && (c == ' ' || c == '\t'):
			// The assignment's value ends here; a command follows.
			value = false
			c = '\n'
			own[top], word = "", ""
		case strings.ContainsRune(";|&\n", c):
			value = false
			c = '\n'
			own[top], word = "", ""
		}
		own[top] += word
		b.WriteRune(c)
	}
	var out []string
	for _, p := range strings.Split(b.String(), "\n") {
		f := strings.Fields(p)
		// Words of a loop or a condition that stand before a command.
		// And "repeat 3" and "coproc", which run the command after them.
		for len(f) > 0 {
			switch {
			case leaders[f[0]] || f[0] == "coproc" && len(f) > 1:
				f = f[1:]
			case f[0] == "repeat" && len(f) > 2:
				f = f[2:]
			default:
				goto done
			}
		}
	done:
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
// earlier part of the list had already finished. A separator inside quotes
// or after a backslash is none.
func lastCommand(cmdline string) string {
	line := strings.TrimSpace(cmdline)
	if first, _, _ := strings.Cut(line, " "); keywords[first] {
		return line
	}
	start, escaped := 0, false
	quote := rune(0)
	for i, c := range line {
		switch {
		case escaped:
			escaped = false
		case c == '\\' && quote != '\'':
			escaped = true
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == ';' || strings.HasPrefix(line[i:], "&&") || strings.HasPrefix(line[i:], "||"):
			n := 1
			if c != ';' {
				n = 2
			}
			if strings.TrimSpace(line[i+n:]) != "" {
				start = i + n
			}
		}
	}
	return strings.TrimSpace(line[start:])
}

// afterProgram reports whether the word that text ends in comes after a
// program in its command: some word before it is no leader, wrapper, option
// or assignment. text is the command so far, its own words only.
func afterProgram(text string) bool {
	f := strings.Fields(text)
	if len(f) > 0 && !strings.HasSuffix(text, " ") && !strings.HasSuffix(text, "\t") {
		f = f[:len(f)-1] // the word the bracket stands in
	}
	return programIn(f)
}

// blankOutside reports whether w has a blank outside its brackets: more
// than one word of its own.
func blankOutside(w string) bool {
	depth := 0
	for _, c := range strings.TrimSpace(w) {
		switch c {
		case '(', '{':
			depth++
		case ')', '}':
			depth--
		case ' ', '\t', '\n':
			if depth <= 0 {
				return true
			}
		}
	}
	return false
}

// programIn reports whether one of the words is a program: no leader,
// wrapper, option or assignment, and not the word after an option, which
// may be its value ("sudo -u root"). Where that word was the program, none
// is found, and the next word is read as one: the careful side.
func programIn(f []string) bool {
	option := false
	for _, w := range f {
		_, wrapper := wrappers[filepath.Base(w)]
		switch {
		case strings.HasPrefix(w, "-"):
			option = true
		case option:
			option = false
		case !(wrapper || leaders[w] || isAssignment(w)):
			return true
		}
	}
	return false
}

// leadingAssignment reports whether the word that text ends in is an
// assignment standing where a command's leading assignments do: at the start
// of a command, or after other assignments.
func leadingAssignment(text string) bool {
	if i := strings.LastIndexByte(text, '\n'); i >= 0 {
		text = text[i+1:]
	}
	f := strings.Fields(text)
	if len(f) == 0 || strings.HasSuffix(text, " ") || strings.HasSuffix(text, "\t") {
		return false
	}
	// Wrappers and their options may stand before the assignments ("env
	// A=$(x)/y cmd", "sudo -E A=..."), and the words of a condition.
	// Behind a wrapper anything may stand before them: its options and
	// their values ("sudo -u deploy A=..."). That takes a word too many for
	// an assignment at times, which costs a line that is not offered.
	seen, wrapped := false, false
	for _, w := range f {
		_, wrapper := wrappers[filepath.Base(w)]
		switch {
		case isAssignment(w):
			seen = true
		case seen:
			return false
		case leaders[w]:
		case wrapper:
			wrapped = true
		case !wrapped:
			return false
		}
	}
	return seen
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
		if c, matched := neverIn(form, user, 0); matched {
			return c, false
		}
	}
	tw, tsure := words(lastCommand(typed))
	ct, mt := classify(lastCommand(typed), user)
	if len(tw) == 0 && !mt {
		// No program. A wrapper with options only ("caffeinate -dims",
		// "sudo -i") is itself what was running, and is offered like any
		// other command; a bare wrapper, a line of assignments, or nothing,
		// is not.
		if len(rawWords(lastCommand(typed))) > 1 {
			return Default, false
		}
		return None, false
	}
	ce, me, esure := Default, false, true
	if expanded != "" {
		_, esure = words(lastCommand(expanded))
		ce, me = classify(lastCommand(expanded), user)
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

// strictness orders the classes by how little they let happen by itself.
var strictness = map[Class]int{None: 4, Resume: 3, Prefill: 2, Reattach: 1, Auto: 0}

// byUser returns the class the user's rules give one command. A rule may
// name the program or a wrapper in front of it ("prefill sudo kubefwd",
// "none sudo"), and matches whatever options the wrappers have and whatever
// other wrappers stand before. Where several rules match in this way, the
// strictest wins: a line is held back if any of them says so.
func byUser(command string, user []Rule) (class Class, matched bool) {
	if len(user) == 0 {
		return Default, false
	}
	w, wrapped, _ := peel(command)
	views := append(wrapped, rawWords(command), w)
	for i, v := range views {
		if len(v) == 0 {
			continue
		}
		c, n := matchLen(normalize(v), user)
		if n < 0 {
			continue
		}
		if i < len(views)-1 && len(w) > 0 && n <= len(v)-len(w) && strictness[c] < strictness[Default] {
			// The rule's words end before the program: it names wrappers
			// and their options only, and says nothing about the program.
			// "auto sudo" or "auto caffeinate -dims" does not make every
			// command behind them run by itself; such a rule holds for
			// the wrapper alone.
			continue
		}
		if !matched || strictness[c] > strictness[class] {
			class, matched = c, true
		}
	}
	return class, matched
}

// classify returns the class of one command: what the user's rules say
// about it, and failing those the built-in rule for the program behind the
// wrappers. A user's rule about a wrapper only ever makes a line more
// careful than the program's own rule does: "auto caffeinate" is not a way
// to have "caffeinate -i git push" run by itself, nor to run
// "caffeinate -i tmux attach" without looking for its session.
func classify(command string, user []Rule) (Class, bool) {
	w, _ := words(command)
	pc, pm := match(w, user)
	uc, um := byUser(command, user)
	switch {
	case !um:
		return pc, pm
	case pm && strictness[pc] > strictness[uc]:
		// The program's own rule is the more careful one.
		return pc, true
	}
	return uc, true
}

// rawWords are a command's words with nothing skipped but assignments.
func rawWords(command string) []string {
	f := fields(command)
	for len(f) > 0 && isAssignment(f[0]) {
		f = f[1:]
	}
	if len(f) == 0 {
		return nil
	}
	return append([]string{filepath.Base(f[0])}, f[1:]...)
}

// scriptShells run the word after -c as a command line.
var scriptShells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true, "su": true}

// envValueNext reports whether w is a bundle of env's options whose last
// letter takes the next word as its value ("-u", "-iu"). In "-uTMP" and
// "-C/data" the value is attached: the first such letter takes the rest.
func envValueNext(w string) bool {
	if !strings.HasPrefix(w, "-") || strings.HasPrefix(w, "--") {
		return false
	}
	for k := 1; k < len(w); k++ {
		switch w[k] {
		case 'S':
			return false // a script, dealt with as one
		case 'u', 'C', 'P', 'a', 'L', 'U':
			return k == len(w)-1
		}
	}
	return false
}

// longScript is the script of a "--command=script" option, or empty.
func longScript(w string) string {
	for _, opt := range []string{"--command=", "--session-command=", "--init-command="} {
		if strings.HasPrefix(w, opt) {
			return strings.TrimPrefix(w, opt)
		}
	}
	return ""
}

// substitutions rewrites the backticks of a word as "$(" and ")", which
// parts splits off as commands.
func substitutions(w string) string {
	var b strings.Builder
	open := false
	for i := 0; i < len(w); i++ {
		switch {
		case w[i] == '`' && !open:
			b.WriteString("$(")
			open = true
		case w[i] == '`':
			b.WriteByte(')')
			open = false
		default:
			b.WriteByte(w[i])
		}
	}
	return b.String()
}

// scripts returns the command lines that one command of a line holds in its
// words: the script of "sh -c", of "su -c", of "eval" and of "env -S", and
// what stands in a command substitution.
func scripts(part string) []string {
	var out []string
	if strings.Contains(part, "`") {
		// Outside quotes too, where it does not end a word.
		out = append(out, substitutions(part))
	}
	f := fields(part)
	shell := ""   // the shell whose options are being read, or empty
	shellAt := -1 // where its name stands
	env := false  // env's own options are being read
	consumed := 0 // words up to here are options' values or a script
	// "eval" is one where it is the program, not where it is an argument
	// ("grep eval notes"). Where the program is not known for certain, any
	// word may be it; so it may behind a word that takes a command and is
	// not peeled off as a wrapper.
	prog, sure := words(part)
	evals := !sure || len(prog) > 0 && (filepath.Base(prog[0]) == "eval" || prog[0] == "repeat" || prog[0] == "coproc")
	option := func(w string) bool { return strings.HasPrefix(w, "-") || strings.HasPrefix(w, "+") }
	short := func(w, letters string) bool {
		return strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && strings.ContainsAny(w, letters)
	}
	// script takes the script that follows the option at i: the next word
	// that is not an option. A word before it that an "o" in a bundle takes
	// as its value ("bash -ceo pipefail '...'") is looked at as well, since
	// which one it is depends on the options. What follows the script are
	// its arguments, and no commands.
	script := func(i int) {
		values := strings.Count(f[i], "o") + strings.Count(f[i], "O")
		if strings.HasPrefix(f[i], "--") {
			values = 0
		}
		for k := i + 1; k < len(f); k++ {
			consumed = k
			if option(f[k]) {
				if short(f[k], "oO") || strings.HasPrefix(f[k], "+") {
					values++
				}
				continue
			}
			out = append(out, f[k])
			if values == 0 {
				break
			}
			values--
		}
		if shell != "fish" {
			shell = "" // one script; fish takes several -c
		}
	}
	for i, w := range f {
		base := filepath.Base(w)
		switch {
		case i <= consumed && i > 0:
		case shell != "" && (w == "--command" || w == "--session-command" || w == "--init-command"):
			// su and fish spell -c out.
			script(i)
		case shell != "" && longScript(w) != "":
			out = append(out, longScript(w))
		case shell != "" && short(w, "c"), shell == "fish" && short(w, "C"):
			// -c, or letters with it: -lc, -ce. fish has -C as well, for
			// commands to run first.
			script(i)
		case shell != "" && shell != "su" && i == shellAt+1 && !option(w) && !strings.ContainsAny(w, "<>") && base != "eval":
			// A script file, right after the shell's name. Its options and
			// words are its own: "bash bench.sh -c 4 x" runs no "x". After
			// options it may as well be the value of one ("fish -d debug
			// -c ..."), and the shell's options are read on: a line refused
			// for nothing costs less than a script not looked into.
			shell = ""
		case env && w == "--split-string" && i+1 < len(f):
			out = append(out, f[i+1])
			consumed = i + 1
		case env && strings.HasPrefix(w, "--split-string="):
			out = append(out, strings.TrimPrefix(w, "--split-string="))
		case env && short(w, "S"):
			// -Sscript, or -S at the end of a bundle ("env -iS 'a b'"),
			// or in the middle of one.
			if rest := w[strings.IndexByte(w, 'S')+1:]; rest != "" {
				out = append(out, rest)
			} else if i+1 < len(f) {
				out = append(out, f[i+1])
				consumed = i + 1
			}
		case env && i+1 < len(f) && (w == "--unset" || w == "--chdir" || w == "--argv0" || envValueNext(w)):
			consumed = i + 1 // the option's value
		case env && !option(w) && !isAssignment(w):
			// The command env runs: from here on the options are its own
			// ("env X=1 curl -sS url" splits no string).
			env = false
		}
		// Whatever else the word was taken for above.
		if evals && base == "eval" && i+1 < len(f) && !(i <= consumed && i > 0) {
			// Its words, joined, are a command line.
			rest := f[i+1:]
			if rest[0] == "--" {
				rest = rest[1:]
			}
			if len(rest) > 0 {
				out = append(out, strings.Join(rest, " "))
			}
			evals = !sure // an "eval" further on is an argument of this one
		}
		if strings.Contains(w, "$(") || strings.Contains(w, "`") {
			// Looked at as a line of its own. Where the word is an
			// argument, a word is put before it, so that what is left of
			// it after a substitution ("$(dirname $(pwd))/code") is not
			// taken for a program.
			// A word with a blank in it may be a line for the program
			// before it ("ssh host '...'"), and is read both ways.
			inner := substitutions(w)
			if programIn(f[:i]) {
				if blankOutside(w) {
					out = append(out, inner)
				}
				inner = "_ " + inner
			}
			out = append(out, inner)
		}
		// "SHELL=/bin/bash" names no shell that runs here.
		if isAssignment(w) {
			continue
		}
		if shell == "" && scriptShells[base] && i >= consumed {
			shell, shellAt = base, i
		}
		env = env || base == "env"
	}
	return out
}

// neverIn reports whether a "none" or "resume" rule matches any command of
// a line, also one inside a script that is a word of the line (sh -c "...",
// eval, env -S) or a command substitution. Such text is split as if it
// stood in the line itself, which finds a command too many rather than one
// too few. Scripts are followed three deep; a line with more than that is
// not offered again, since nobody has looked at what is further in.
func neverIn(cmdline string, user []Rule, depth int) (Class, bool) {
	for _, part := range parts(cmdline) {
		if c, matched := never(part, user); matched {
			return c, true
		}
		inner := scripts(part)
		if len(inner) > 0 && depth >= 3 {
			return None, true
		}
		for _, script := range inner {
			if c, matched := neverIn(script, user, depth+1); matched {
				return c, true
			}
		}
	}
	return Default, false
}

// never reports whether a "none" or "resume" rule matches one command of a
// line. Where the program was found for certain, only it is asked. Where it
// was not (a wrapper option this package does not know), every word is
// tried as the program: one match too many costs a command that is not
// offered again, one too few puts "git push" back at the prompt.
func never(part string, user []Rule) (Class, bool) {
	_, sure := words(part)
	if c, ok := classify(part, user); ok && (c == None || c == Resume) {
		return c, true
	}
	if sure {
		return Default, false
	}
	f := fields(part)
	for i := range f {
		cand := append([]string{filepath.Base(f[i])}, f[i+1:]...)
		if c, ok := match(cand, user); ok && (c == None || c == Resume) {
			return c, true
		}
	}
	return Default, false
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
		if c, ok := matchSet(w, set); ok {
			return c, true
		}
	}
	return Default, false
}

func matchSet(w []string, set []Rule) (Class, bool) {
	c, n := matchLen(w, set)
	return c, n >= 0
}

// matchLen is matchSet, and returns how many words the rule that matched
// has, or -1 when none did.
func matchLen(w []string, set []Rule) (Class, int) {
	best := -1
	var class Class
	for _, r := range set {
		if len(r.Words) > best && hasPrefix(w, r.Words) {
			best, class = len(r.Words), r.Class
		}
	}
	return class, best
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
// that must follow it. Blank lines, lines starting with # and what follows
// a # word on a line are ignored.
func Parse(r io.Reader) ([]Rule, error) {
	var rules []Rule
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		for i, w := range f {
			if strings.HasPrefix(w, "#") {
				f = f[:i]
				break
			}
		}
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

// notConversations are ways to start an agent that are not a conversation
// to go back to.
var notConversations = map[string]bool{
	"exec": true, "e": true, "-p": true, "--print": true, "mcp": true, "mcp-server": true,
	"app-server": true, "login": true, "logout": true, "run": true, "serve": true,
	"review": true, "apply": true, "completion": true, "update": true, "doctor": true,
	"config": true, "auth": true, "models": true, "upgrade": true,
}

// AgentAlone reports whether a line of class Resume is the agent and nothing
// else: one command, started as a conversation. Rex resumes that itself, or
// not at all; anything more is a line Rex does not resume, and the line is
// its own way back.
func AgentAlone(cmdline string) bool {
	p := parts(cmdline)
	if len(p) != 1 {
		return false
	}
	w, _ := words(p[0])
	for _, a := range w {
		if notConversations[a] {
			return false
		}
	}
	return len(w) > 0
}

// Fallback returns the command to put at the prompt for a command of class
// Resume, or "" if there is none. It is only ever put at the prompt:
// continuing a conversation is the user's call.
//
// There is one only for a line that is the agent and nothing else. In
// "cd app && claude" the conversation belongs to another directory than the
// pane comes back in, and "codex exec ..." was no conversation.
func Fallback(typed, expanded string) string {
	for _, form := range []string{typed, expanded} {
		p := parts(form)
		if len(p) != 1 {
			continue
		}
		w, sure := words(p[0])
		if !sure || len(w) == 0 || fallbacks[w[0]] == "" {
			continue
		}
		plain := true
		for _, a := range w[1:] {
			if notConversations[a] {
				plain = false
			}
		}
		if plain {
			return fallbacks[w[0]]
		}
	}
	return ""
}
