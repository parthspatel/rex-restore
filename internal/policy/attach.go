package policy

import "strings"

// SessionExists reports whether a multiplexer session is still running.
// global holds the options that select the server (tmux -L and -S). name is
// empty when the command named no session.
type SessionExists func(program string, global []string, name string) bool

// Attach works out how to get back into the tmux or zellij session a command
// was using. It returns the command to run and true when that session still
// exists. Otherwise it returns false and the caller prefills the original.
func Attach(cmdline string, exists SessionExists) (string, bool) {
	words := Words(cmdline)
	if len(words) == 0 || !Simple(cmdline) {
		return "", false
	}
	switch words[0] {
	case "tmux":
		// -L and -S pick the tmux server; without them the attach would go to
		// the default server and miss the session.
		var global []string
		for _, f := range []string{"-L", "-S"} {
			if v := flagValue(words[1:], f); v != "" {
				global = append(global, f, v)
			}
		}
		// Without a name there is no telling which session the pane was in,
		// and a bare "tmux attach" picks whichever was used last.
		name := flagValue(words[1:], "-t", "-s")
		if name == "" || !exists("tmux", global, name) {
			return "", false
		}
		cmd := "tmux"
		for _, g := range global {
			cmd += " " + quote(g)
		}
		return cmd + " attach -t " + quote(name), true
	case "zellij":
		name := flagValue(words[1:], "-s", "--session")
		if name == "" {
			// "zellij attach NAME" and "zellij a NAME"
			for i, w := range words[1:] {
				if (w == "attach" || w == "a") && i+2 < len(words) && !strings.HasPrefix(words[i+2], "-") {
					name = words[i+2]
				}
			}
		}
		if name == "" || !exists("zellij", nil, name) {
			return "", false // a bare "zellij" does not say which session it was
		}
		return "zellij attach " + quote(name), true
	}
	return "", false
}

// flagValue returns the value of the first of flags present in words, in
// either "-t name" or "-tname" form.
func flagValue(words []string, flags ...string) string {
	for i, w := range words {
		for _, f := range flags {
			if w == f && i+1 < len(words) {
				return words[i+1]
			}
			if len(f) == 2 && strings.HasPrefix(w, f) && len(w) > 2 {
				return w[2:]
			}
			if strings.HasPrefix(w, f+"=") {
				return w[len(f)+1:]
			}
		}
	}
	return ""
}

// quote makes name safe as one shell word.
func quote(name string) string {
	safe := true
	for _, c := range name {
		if !(c == '_' || c == '-' || c == '.' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			safe = false
		}
	}
	if safe && name != "" {
		return name
	}
	return "'" + strings.ReplaceAll(name, "'", `'\''`) + "'"
}
