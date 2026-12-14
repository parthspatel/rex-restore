package policy

import "strings"

// flagSet lists the options a program accepts before its subcommand. The
// value says whether the option takes an argument.
type flagSet map[string]bool

// Globals holds, per program, the options that may stand between the program
// and its subcommand: "kubectl -n dev logs", "git -C repo push". They are
// skipped when a command is matched against the rules, and only then: what
// is put at the prompt or run is always the line as it was typed.
//
// The kubectl list is "kubectl options" of v1.36.3; "rex-restore doctor" reports
// options of the installed kubectl that are missing here.
var Globals = map[string]flagSet{
	"kubectl": {
		"--as": true, "--as-group": true, "--as-uid": true, "--as-user-extra": true,
		"--cache-dir": true, "--certificate-authority": true, "--client-certificate": true,
		"--client-key": true, "--cluster": true, "--context": true, "--kubeconfig": true,
		"--kuberc": true, "--log-flush-frequency": true, "-n": true, "--namespace": true,
		"--password": true, "--profile": true, "--profile-output": true,
		"--request-timeout": true, "-s": true, "--server": true, "--tls-server-name": true,
		"--token": true, "--user": true, "--username": true, "-v": true, "--v": true,
		"--vmodule":             true,
		"--disable-compression": false, "--insecure-skip-tls-verify": false,
		"--match-server-version": false, "--warnings-as-errors": false,
	},
	"git": {
		"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true,
		"--config-env": true, "--attr-source": true, "--super-prefix": true,
		"--exec-path": false, "-p": false, "--paginate": false, "-P": false, "--no-pager": false,
		"--no-replace-objects": false, "--no-lazy-fetch": false, "--no-optional-locks": false,
		"--no-advice": false, "--bare": false, "--literal-pathspecs": false,
		"--glob-pathspecs": false, "--noglob-pathspecs": false, "--icase-pathspecs": false,
	},
}

// normalize removes the options between a program and its subcommand, for
// the programs in Globals. An option it does not know stops it, and the words
// come back unchanged: such a line then matches no subcommand rule, and a
// command no rule matches is only ever put at the prompt.
func normalize(words []string) []string {
	if len(words) < 2 {
		return words
	}
	flags, ok := Globals[words[0]]
	if !ok {
		return words
	}
	i := 1
	for i < len(words) && strings.HasPrefix(words[i], "-") {
		w := words[i]
		name, _, hasValue := strings.Cut(w, "=")
		takesValue, known := flags[name]
		switch {
		case known && hasValue:
			i++ // --context=prod, --insecure-skip-tls-verify=true
		case known && takesValue:
			if i+1 >= len(words) {
				return words // the value is missing
			}
			i += 2 // -n dev
		case known:
			i++
		case len(w) > 2 && !strings.HasPrefix(w, "--") && flags[w[:2]]:
			i++ // -ndev
		default:
			return words
		}
	}
	if i == 1 {
		return words
	}
	out := append([]string{words[0]}, words[i:]...)
	return out
}

// MissingGlobals reads the output of "kubectl options" and returns the
// options it lists that Globals does not have for that program. A command
// using one of them is not matched by a subcommand rule.
func MissingGlobals(program, optionsText string) []string {
	known := Globals[program]
	var missing []string
	for _, line := range strings.Split(optionsText, "\n") {
		// "    -n, --namespace='':" or "    --context='':"
		if !strings.HasPrefix(line, "    -") {
			continue
		}
		spec, _, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		for _, name := range strings.Split(spec, ", ") {
			if _, have := known[name]; !have && strings.HasPrefix(name, "-") && !strings.ContainsAny(name, " \t") {
				missing = append(missing, name)
			}
		}
	}
	return missing
}
