package policy

import (
	"strings"
	"testing"
)

func TestGlobalOptionsAreSkippedForMatching(t *testing.T) {
	for cmd, want := range map[string]Class{
		"kubectl -n dev --context x port-forward svc/api 8080:80": Auto,
		"kubectl --namespace=dev logs -f api":                     Auto,
		"kubectl -ndev logs -f api":                               Auto,
		"kubectl --insecure-skip-tls-verify -s https://h logs x":  Auto,
		"kubectl --match-server-version=true proxy":               Auto,
		"kubectl -n dev get pods -w":                              Prefill,
		"kubectl --bogus logs x":                                  Prefill, // unknown option: no guess
		"kubectl --bogus=1 logs x":                                Prefill,
		"kubectl -n":                                              Prefill, // value missing
		"kubectl -n logs":                                         Prefill, // "logs" is the namespace here
		"kubectl logs":                                            Auto,
		"git --git-dir x push":                                    None,
		"git -C repo -c user.name=x push origin main":             None,
		"git --no-pager --work-tree=/w push":                      None,
		"git --git-dir x log":                                     Prefill,
		"git --bogus push":                                        Prefill,
		"sudo kubectl -n dev logs x":                              Auto,
		"k9s -n prod":                                             Auto, // not in the table: its rule has no subcommand
	} {
		if got := Classify(cmd, nil); got != want {
			t.Errorf("Classify(%q) = %s, want %s", cmd, got, want)
		}
	}
}

func TestDecideUsesBothForms(t *testing.T) {
	user := mustParse("auto just dev\nprefill stern\nnone danger")
	cases := []struct {
		typed, expanded string
		class           Class
		byExpanded      bool
	}{
		// An alias for a program with a rule.
		{"k logs -f x", "kubectl logs -f x", Auto, true},
		{"k -n dev logs -f x", "kubectl -n dev logs -f x", Auto, true},
		{"kpf", "kubectl port-forward svc/api 8080:80", Auto, true},
		{"ta work", "tmux attach -t work", Reattach, false}, // the attach command is built, not typed
		// "none" and "resume" win whichever form they match.
		{"gp", "git push", None, false},
		{"gp origin main", "git push origin main", None, false},
		{"git push", "hub push", None, false},
		{"k9s", "danger --now", None, false},
		{"k9s", "claude", Resume, false},
		{"cc", "claude --continue", Resume, false},
		{"claude", "claude --dangerously-skip-permissions", Resume, false},
		// The typed form decides when a rule matches it.
		{"k9s", "k9s --readonly", Auto, true},
		{"kubectl logs x", "kubecolor logs x", Prefill, false},    // what ran is kubecolor, which no rule names
		{"stern api", "stern --color always api", Prefill, false}, // the user's rule
		{"just dev", "just dev", Auto, false},
		// No rule for either form.
		{"v notes.md", "nvim notes.md", Prefill, false},
		{"npm run dev", "", Prefill, false},
		// Something runs by itself only when both forms are one plain command.
		{"k logs x", "kubectl logs x | cat", Prefill, false},
		{"k logs x", "kubectl logs x; true", Prefill, false},
		{"kl", "kubectl logs $(pod)", Prefill, false},
		{"k9s", "FOO=1 k9s > /tmp/log", Prefill, false},
		{"k9s | tee log", "", Prefill, false},
		// The same text twice is one form.
		{"k9s", "k9s", Auto, false},
		{"k9s", "  k9s  ", Auto, false},
	}
	for _, c := range cases {
		class, by := Decide(c.typed, c.expanded, user)
		if class != c.class || by != c.byExpanded {
			t.Errorf("Decide(%q, %q) = %s, %v; want %s, %v", c.typed, c.expanded, class, by, c.class, c.byExpanded)
		}
	}
}

func TestNormalizeLeavesOtherProgramsAlone(t *testing.T) {
	for _, cmd := range []string{"helm -n dev upgrade x", "k9s -n prod", "kubectl", "git"} {
		words := Words(cmd)
		got := normalize(words)
		if len(got) != len(words) {
			t.Errorf("normalize(%q) = %v", cmd, got)
		}
	}
}

func TestMissingGlobals(t *testing.T) {
	text := "The following options can be passed to any command:\n\n" +
		"    --as='':\n\tUsername to impersonate.\n\n" +
		"    -n, --namespace='':\n\tIf present, the namespace scope\n\n" +
		"    -z, --brand-new=false:\n\tNot known yet\n\n" +
		"    --other-new='':\n\tAlso new, see --as='' above\n"
	got := MissingGlobals("kubectl", text)
	if len(got) != 3 || got[0] != "-z" || got[1] != "--brand-new" || got[2] != "--other-new" {
		t.Errorf("MissingGlobals = %v", got)
	}
}

// What really ran decides whether a line may run by itself.
func TestAutoNeedsTheExpandedFormToAgree(t *testing.T) {
	for _, c := range []struct {
		typed, expanded string
		class           Class
		check           bool
	}{
		{"kubectl port-forward svc/db 5432", "kubectl --context dev port-forward svc/db 5432", Auto, true},
		{"stern api", "kubectl delete pod api", Prefill, false}, // an alias named after a harmless program
		{"k9s", "k9s", Auto, false}, // no alias: nothing to check
		{"k9s", "", Auto, false},
	} {
		if class, check := Decide(c.typed, c.expanded, nil); class != c.class || check != c.check {
			t.Errorf("Decide(%q, %q) = %s, %v; want %s, %v", c.typed, c.expanded, class, check, c.class, c.check)
		}
	}
}

// "none" and "resume" are found anywhere in a list or pipeline, behind
// wrappers with options, and behind a backslash or quotes.
func TestNeverOfferedAgainWhereverItStands(t *testing.T) {
	for typed, expanded := range map[string]string{
		"gp":                                  "git push origin HEAD && notify",
		"gp2":                                 "git push origin HEAD; echo ok",
		"up":                                  "darwin-rebuild switch && exec zsh",
		"gp3":                                 "sudo -u deploy git push",
		"\\git push":                          "",
		"\\rm -rf build":                      "",
		"'rm' -rf x":                          "",
		"sudo -u admin rm -rf /srv/x":         "",
		"nice -n 10 rm -rf x":                 "",
		"caffeinate -i darwin-rebuild switch": "",
		"yes | darwin-rebuild switch":         "",
		"timeout 5 rm x":                      "",
		"rm -rf build; k9s":                   "",
		"while :; do rm x; sleep 1; done":     "",
		"if true; then git push; fi":          "",
		"(cd repo && git push)":               "",
	} {
		if class, _ := Decide(typed, expanded, nil); class != None {
			t.Errorf("Decide(%q, %q) = %s, want none", typed, expanded, class)
		}
	}
	if class, _ := Decide("cd app && claude", "", nil); class != Resume {
		t.Errorf("an agent at the end of a list: %s", class)
	}
}

// A wrapper option that takes a value is not taken for the program, and one
// that is not known stops anything from running by itself.
func TestWrapperOptions(t *testing.T) {
	for cmd, want := range map[string]Class{
		"sudo kubefwd svc -n dev":       Auto,
		"sudo -E kubefwd svc -n dev":    Auto,
		"sudo -u root kubefwd svc":      Auto,
		"sudo -uroot kubefwd svc":       Auto,
		"sudo -u kubectl logs":          Prefill, // runs the program "logs" as user kubectl
		"sudo --weird kubefwd svc":      Prefill, // may or may not take a value
		"env -u FOO k9s":                Auto,
		"env -i FOO=1 k9s":              Auto,
		"nice -n 5 stern api":           Auto,
		"timeout 60 kubectl logs -f x":  Auto,
		"caffeinate -i k9s":             Auto,
		"caffeinate -t 60 k9s":          Auto,
		"time k9s":                      Auto,
		"command k9s":                   Auto,
		"/opt/homebrew/bin/k9s -n prod": Auto,
	} {
		if got := Classify(cmd, nil); got != want {
			t.Errorf("Classify(%q) = %s, want %s", cmd, got, want)
		}
	}
}

// From a review: separators inside quotes are not separators.
func TestQuotedTextIsNotSplit(t *testing.T) {
	for cmd, want := range map[string]Class{
		`tail -f app.log | grep -E "timeout|code|refused"`: Prefill,
		`kubectl logs -f x | grep -E "(open|close)"`:       Prefill,
		`stern api | grep -E 'a|pi|b'`:                     Prefill,
		`echo "x; rm y"`:                                   Prefill,
		`echo a\;rm b`:                                     Prefill,
		`kubectl logs -f x | grep "rm"`:                    Prefill,
		`'rm' -rf x`:                                       None,
		`\rm x`:                                            None,
		`echo "x" ; rm y`:                                  None,
		`tail -f log | grep 'x' && git push`:               None,
	} {
		if got := Classify(cmd, nil); got != want {
			t.Errorf("Classify(%q) = %s, want %s", cmd, got, want)
		}
	}
}

// From a review: where the program cannot be told for certain, "none" is
// looked for behind every word.
func TestNeverBehindWhatIsNotUnderstood(t *testing.T) {
	for cmd, want := range map[string]Class{
		"sudo -Eu root rm -rf x":           None,
		"sudo -nu deploy git push":         None,
		"sudo --user root git push":        None,
		"timeout --signal KILL 5 git push": None,
		`MSG="a b" git push`:               None,
		"git 'push'":                       None,
		"env -S rm stern x":                None,
		"env -S 'stern x'":                 Prefill, // -S is a command line of its own: never run by itself
		"sudo -En k9s":                     Auto,
		"sudo -Eu root k9s":                Auto,
		"sudo -Euroot k9s":                 Auto,
		"sudo -Ex k9s":                     Prefill, // x is no option of sudo's
		"kubectl logs -f rm":               Auto,    // a pod called rm: the program is known for certain
	} {
		if got := Classify(cmd, nil); got != want {
			t.Errorf("Classify(%q) = %s, want %s", cmd, got, want)
		}
	}
}

// From a review: a rule of the user's may name a wrapper, and a comment may
// follow a rule.
func TestUserRulesMayNameAWrapper(t *testing.T) {
	user, err := Parse(strings.NewReader("none sudo rm   # never\nprefill sudo kubefwd\nnone doas\nauto terraform plan # watch only\n"))
	if err != nil {
		t.Fatal(err)
	}
	for cmd, want := range map[string]Class{
		"sudo kubefwd svc":      Prefill,
		"kubefwd svc":           Auto,
		"sudo -E kubefwd svc":   Prefill, // whatever options sudo has
		"time sudo kubefwd svc": Prefill, // and whatever stands before it
		"nice doas -n k9s":      None,
		"doas k9s":              None,
		"sudo k9s":              Auto,
		"terraform plan":        Auto,
		"cd x && sudo kubefwd":  Prefill,
	} {
		if got := Classify(cmd, user); got != want {
			t.Errorf("Classify(%q) = %s, want %s", cmd, got, want)
		}
	}
}

// From a review: the way back to a conversation is offered only for a line
// that is the agent alone.
func TestFallbackOnlyForTheAgentAlone(t *testing.T) {
	for cmd, want := range map[string]string{
		"claude":                      "claude --continue",
		"claude --model opus":         "claude --continue",
		"sudo -E codex":               "codex resume --last",
		"cd app && claude":            "",
		"claude && npm run dev":       "",
		"git diff | claude -p review": "",
		"claude -p review":            "",
		"codex exec fix":              "",
		"codex mcp-server":            "",
	} {
		if got := Fallback(cmd, ""); got != want {
			t.Errorf("Fallback(%q) = %q, want %q", cmd, got, want)
		}
		if alone := AgentAlone(cmd); alone != (want != "") {
			t.Errorf("AgentAlone(%q) = %v", cmd, alone)
		}
	}
}

// From a review: a rule about a wrapper does not undo "none" or "resume" for
// the program behind it, holds with options and other wrappers in front,
// and a wrapper with options alone is a command like any other.
func TestWrapperRulesDoNotMaskTheProgram(t *testing.T) {
	rules := func(text string) []Rule {
		r, err := Parse(strings.NewReader(text))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, c := range []struct {
		rules, cmd string
		want       Class
	}{
		{"auto caffeinate", "caffeinate -i rm -rf big", None},
		{"auto caffeinate", "caffeinate -i git push", None},
		// A rule that names only the wrapper says nothing about a program
		// behind it; one that names both does.
		{"auto caffeinate", "caffeinate -i make watch", Prefill},
		{"auto caffeinate make watch", "caffeinate -i make watch", Auto},
		{"auto sudo", "sudo kubectl delete pod x", Prefill},
		{"auto caffeinate -dims", "caffeinate -dims kubectl delete pod x", Prefill},
		{"auto caffeinate -dims", "caffeinate -dims", Auto},
		{"auto sudo -E", "sudo -E kubectl delete pod x", Prefill},
		{"auto time sudo", "time sudo kubectl delete pod x", Prefill},
		{"auto timeout 5", "timeout 5 make install", Prefill},
		{"auto sudo kubefwd", "sudo -E kubefwd svc", Auto},
		// Nor does a wrapper rule make a line less careful than the
		// program's own rule.
		{"auto caffeinate", "caffeinate -i tmux attach -t main", Reattach},
		{"auto caffeinate tmux", "caffeinate -i tmux attach -t main", Reattach},
		{"auto caffeinate k9s\nprefill k9s", "caffeinate -i k9s", Prefill},
		{"auto caffeinate", "caffeinate -i", Auto},
		{"auto time", "time claude", Resume},
		{"auto nice", "nice -n 5 claude", Resume},
		{"prefill sudo", "sudo rm -rf build", None},
		{"prefill sudo", "sudo git push", None},
		{"prefill sudo", "sudo k9s", Prefill},
		{"prefill sudo", "nice sudo kubefwd svc -n x", Prefill},
		{"none sudo", "time sudo kubefwd svc", None},
		{"none sudo", "command sudo kubefwd svc", None},
		{"none sudo", "cd x && sudo -E k9s", None},
		{"none sudo", "k9s", Auto},
		// The strictest of the user's rules that match wins.
		{"auto sudo\nprefill sudo kubefwd", "sudo kubefwd svc", Prefill},
		{"auto sudo\nprefill kubefwd", "sudo kubefwd svc", Prefill},
		// A rule of the user's about the program itself still beats the
		// built-in one.
		{"auto git push", "git push", Auto},
		{"auto git push\nprefill sudo", "sudo git push", Prefill},
		{"prefill caffeinate", "caffeinate -dims", Prefill},
		{"", "caffeinate -dims", Prefill},
		{"", "sudo -i", Prefill},
		{"", "sudo", None},
		{"", "FOO=1 BAR=2", None},
	} {
		if got := Classify(c.cmd, rules(strings.ReplaceAll(c.rules, "\\n", "\n"))); got != c.want {
			t.Errorf("rules %q: Classify(%q) = %s, want %s", c.rules, c.cmd, got, c.want)
		}
	}
}

// From a review: a command that is never offered is found inside a quoted
// script and inside a substitution as well; quoted text that is no command
// line is still left alone.
func TestNeverInsideScripts(t *testing.T) {
	for cmd, want := range map[string]Class{
		`bash -c "npm run build; rm -rf dist"`:                   None,
		`sh -c 'cd repo && git push'`:                            None,
		`sudo bash -lc "cd app; rm -rf dist; npm run dev"`:       None,
		`echo "$(git push)"`:                                     None,
		"echo `git push`":                                        None,
		`bash -c "bash -c 'git push'"`:                           None,
		`grep -r "rm -rf" .`:                                     Prefill,
		`git commit -m "git push; rm -rf x"`:                     Prefill,
		`sh -c "npm run dev"`:                                    Prefill,
		`kubectl logs -f "$(kubectl get pod -o name | head -1)"`: Prefill,
		// From a review: other ways to hand a shell a script.
		`env -S "git push origin main"`: None,
		`env -S'rm -rf build'`:          None,
		`env --split-string="git push"`: None,
		`sh -ce "git push"`:             None,
		`bash -cx 'git push'`:           None,
		`bash -c -- "git push"`:         None,
		`eval "git push"`:               None,
		`eval git push`:                 None,
		`su -c "git push"`:              None,
		`sudo su -c "rm -rf x"`:         None,
		`bash -c "bash -c \"bash -c 'bash -c \\\"echo hi\\\"'\""`: None, // too deep to look into
		// What is left of a word after a substitution is no command.
		`docker run -v $(pwd):/code img`:   Prefill,
		`docker run -v "$(pwd):/code" img`: Prefill,
		"docker run -v `pwd`:/code img":    Prefill,
		`tail -f ${LOGDIR}/open`:           Prefill,
		`sort -S 10M big.txt`:              Prefill,
		// Spelled-out and bundled forms, and "eval" only as the program.
		`su --command "git push" dev`:      None,
		`su --command="git push"`:          None,
		`su --session-command "rm -rf x"`:  None,
		`fish --command "git push"`:        None,
		`fish --init-command="git push"`:   None,
		`env -iS "git push origin main"`:   None,
		`env -iS"git push"`:                None,
		`eval -- git push`:                 None,
		`time eval "git push"`:             None,
		`grep eval rm`:                     Prefill,
		`git log -S eval rm`:               Prefill,
		`git log -S code --split-string x`: Prefill,
		// An assignment with a substitution in it is still an assignment.
		`PATH=$(pwd)/bin:$PATH git push && npm run dev`: None,
		`A=${B}/x rm -rf build`:                         None,
		`A=1 B=$(pwd)/x git push`:                       None,
		`echo A=$(pwd)/x git push`:                      Prefill,
		// From the review of that: behind a wrapper or a condition.
		`env PATH=$(pwd)/bin:$PATH git push && npm run dev`:     None,
		`sudo PATH=${HOME}/bin:$PATH rm -rf build; tail -f log`: None,
		`if A=$(pwd)/x git push; then npm run dev; fi`:          None,
		// Braces inside a word are no commands, nor is what follows them.
		`tail -f logs/{app,db}/open`:         Prefill,
		`watch ls /srv/{blue,green}/code`:    Prefill,
		`{ git push; } && npm run dev`:       None,
		`(cd repo && git push); npm run dev`: None,
		// A script file's own options and words.
		`bash bench.sh -c 4 codex`:                    Prefill,
		`sh ./serve.sh -c conf.yaml open`:             Prefill,
		`bash -c 'npm run dev' git push`:              Prefill,
		`bash -o pipefail -c "git push"`:              None,
		`bash -ceo pipefail "git push"`:               None,
		`bash --rcfile x -c "git push"`:               None,
		`su dev -c "git push"`:                        None,
		`fish -C "git push"`:                          None,
		`fish -C "echo hi" -c "git push"`:             None,
		`repeat 3 eval "git push"`:                    None,
		`coproc eval "git push"`:                      None,
		`env GIT_PAGER=less git log -pS claude`:       Prefill,
		`env FOO=1 curl -sS https://example.com/open`: Prefill,
		// From the review of that: values of options, and state armed
		// by words that run nothing.
		`env -iu FOO -S "git push"`:                                    None,
		`env --unset FOO -S "git push"`:                                None,
		`env --chdir /srv -S "git push"`:                               None,
		`fish -d debug -c "git push"`:                                  None,
		`fish --profile /tmp/p --command "git push"`:                   None,
		`zsh --emulate csh -c "git push"`:                              None,
		`bash 2>/dev/null -c "git push"`:                               None,
		`SHELL=/bin/bash eval "git push"`:                              None,
		`EDITOR=/usr/bin/env eval "git push"`:                          None,
		`exec -a sh eval "git push"`:                                   None,
		`sudo -u deploy PATH=$(pwd)/bin:$PATH git push && npm run dev`: None,
		`nice -n 5 env A=$(pwd)/x rm -rf build; tail -f log`:           None,
		`repeat 3 git push; npm run dev`:                               None,
		`coproc git push; npm run dev`:                                 None,
		`time repeat 3 eval "git push"`:                                None,
		`tail -f {app,db}/open`:                                        Prefill,
		`watch ls {blue,green}/code`:                                   Prefill,
		`env -uTMP -S 'git push origin main'`:                          None,
		`env -C/data -S 'rm -rf build'`:                                None,
		`env -L deploy -S 'git push'`:                                  None,
		`env -U deploy --split-string='rm -rf build'`:                  None,
		`cd $(dirname $(pwd))/code && npm run dev`:                     Prefill,
		`tail -f $(dirname $(pwd))/logs/open`:                          Prefill,
		`tail -f ${LOG:-${HOME}}/open`:                                 Prefill,
		`tail -f "$(dirname $(pwd))/code"`:                             None,
		`cd "$(dirname $(pwd))/code" && npm run dev`:                   None,
		`watch ls "${PROJECTS:-$(pwd)}/code"`:                          None, // in quotes: read as a line, the careful side
		`tail -f $(pwd) $(dirname $(pwd))/open x`:                      Prefill,
		`watch ls ${HOME} $(dirname $(pwd))/code`:                      Prefill,
		`watch ls {a,b} ${D:-$(pwd)}/code`:                             Prefill,
		`sudo "$(dirname $(which git))/git" push`:                      None,
		// What an earlier bracket held is no program of the command.
		`A=$(pwd) $(dirname $(which git))/git push`:             None,
		`TOKEN=$(cat t) ${ROOT:-$(pwd)}/bin/git push`:           None,
		`sudo -u $(whoami) $(dirname $(which git))/git push`:    None,
		`A=(a b) $(dirname $(which git))/git push`:              None,
		`case $x in a) $(dirname $(which git))/git push;; esac`: None,
		`f() { $(dirname $(which git))/git push; }; f`:          None,
		`(cd x; $(dirname $(which git))/git push)`:              None,
		`ssh host "$(dirname $(which git))/git push"`:           None,
		// Only a plain program at the start of its command makes the
		// words after it arguments.
		"cd app && \\\n  $(dirname $(which git))/git push":    None,
		"FOO=1 \\\n  $(dirname $(which git))/git push":        None,
		`${SUDO} $(dirname $(which git))/git push`:            None,
		`${SUDO:+sudo} $(dirname $(which rm))/rm -rf build`:   None,
		`$(which sudo) $(dirname $(which rm))/rm -rf build`:   None,
		`$SUDO $(dirname $(which git))/git push`:              None,
		`timeout 5 $(dirname $(which git))/git push`:          None,
		`coproc $(dirname $(which git))/git push`:             None,
		`repeat 3 $(dirname $(which git))/git push`:           None,
		`>log $(dirname $(which git))/git push`:               None,
		`2>/dev/null $(dirname $(which git))/git push`:        None,
		`"sudo" $(dirname $(which git))/git push`:             None,
		`\sudo $(dirname $(which git))/git push`:              None,
		`sudo -n $(dirname $(which git))/git push`:            None,
		`watch "$(dirname $(which rm))/rm" -rf build`:         None,
		`$SUDO "$(dirname $(which rm))/rm" -rf build`:         None,
		`while true; do tail -f $(dirname $(pwd))/code; done`: Prefill,
		`FOO=1 tail -f $(dirname $(pwd))/code`:                Prefill,
		`echo "$(git push)"; sleep 5`:                         None,
		// ... but where that word is the program, the rest names it.
		`$(dirname $(which git))/git push origin main`:                   None,
		`cd app && $(dirname $(which git))/git push`:                     None,
		`sudo $(dirname $(which nixos-rebuild))/rm -rf build`:            None,
		`$(dirname $(which claude))/claude --resume`:                     Resume,
		`docker run -v $(dirname $(pwd))/code:/code node:20 npm run dev`: Prefill,
		`echo $(echo $(git push))/x; sleep 5`:                            None,
		`env -u FOO -S "git push"`:                                       None,
		// From the last review: quotes and further substitutions in the
		// rest of such a word, and a ")" that closes no substitution.
		`cd ${HOME}"/My Projects/app" && git push && npm run dev`: None,
		`echo $(date)'s log' ; git push; tail -f x`:               None,
		`cp ${SRC}"/my file" /tmp && rm -rf build && npm run dev`: None,
		`echo ${A}"b c" && claude "fix it" && sleep 5`:            Resume,
		`echo $(a)$(git push); sleep 5`:                           None,
		`tail -f ${D}$(rm -f x)`:                                  None,
		"echo ${D}`git push`; sleep 100":                          None,
		`case $x in a)rm -rf foo;; esac; sleep 100`:               None,
		`echo "$(a)$(git push)"`:                                  None,
		`bash -ceo pipefail 'git push'`:                           None,
		`bash -c -o pipefail 'git push'`:                          None,
		`echo $(git push):x`:                                      None,
	} {
		if got := Classify(cmd, nil); got != want {
			t.Errorf("Classify(%q) = %s, want %s", cmd, got, want)
		}
	}
}
