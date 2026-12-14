package policy

import "testing"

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
		{"ta work", "tmux attach -t work", Reattach, true},
		// "none" and "resume" win whichever form they match.
		{"gp", "git push", None, false},
		{"gp origin main", "git push origin main", None, false},
		{"git push", "hub push", None, false},
		{"k9s", "danger --now", None, false},
		{"k9s", "claude", Resume, false},
		{"cc", "claude --continue", Resume, false},
		{"claude", "claude --dangerously-skip-permissions", Resume, false},
		// The typed form decides when a rule matches it.
		{"k9s", "k9s --readonly", Auto, false},
		{"kubectl logs x", "kubecolor logs x", Auto, false},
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
