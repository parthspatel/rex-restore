package policy

import (
	"strings"
	"testing"
)

func TestClassifyBuiltin(t *testing.T) {
	cases := map[string]Class{
		"claude":                                  Resume,
		"claude --model opus":                     Resume,
		"codex resume abc":                        Resume,
		"tmux new -s work":                        Reattach,
		"zellij attach dev":                       Reattach,
		"nvim src/main.go":                        Prefill,
		"vim notes.md":                            Prefill,
		"nano /etc/hosts":                         Prefill,
		"k9s -n prod":                             Auto,
		"stern api -n prod":                       Auto,
		"kubefwd svc -n dev":                      Auto,
		"sudo kubefwd svc -n dev":                 Auto,
		"sudo -E kubefwd svc":                     Auto,
		"sudo rm -rf /tmp/x":                      None,
		"sudo":                                    None,
		"kubectl logs -f deploy/api":              Auto,
		"kubectl port-forward svc/api 8080":       Auto,
		"kubectl exec -it pod -- sh":              Prefill,
		"kubectl -n dev port-forward svc/api 80":  Prefill,
		"stern api":                               Auto,
		"stern \"api-.*\"":                        Prefill,
		"cd app && k9s":                           Prefill,
		"kubectl delete pod x":                    Prefill,
		"moon run app:dev":                        Prefill,
		"just dev":                                Prefill,
		"nix develop":                             Prefill,
		"nix build .#thing":                       Prefill,
		"zed .":                                   None,
		"code .":                                  None,
		"pycharm .":                               None,
		"rustrover .":                             None,
		"darwin-rebuild switch --flake .":         None,
		"home-manager switch":                     None,
		"home-manager build":                      Prefill,
		"git push origin main":                    None,
		"git log":                                 Prefill,
		"FOO=1 BAR=2 command k9s":                 Auto,
		"/opt/homebrew/bin/tmux a -t x":           Reattach,
		"time claude":                             Resume,
		"while :; do date; sleep 1; done":         Prefill,
		"clear; tmux -L x new -s spike":           Prefill,
		"ssh -t host \"tmux attach || tmux new\"": Prefill,
		"cd app && claude":                        Resume,
		"cd repo && code .":                       None,
		"make build || zed .":                     None,
		"cd app && npm run dev":                   Prefill,
		"echo hi;":                                Prefill,
		"":                                        None,
		"   ":                                     None,
		"FOO=bar":                                 None,
	}
	for cmd, want := range cases {
		if got := Classify(cmd, nil); got != want {
			t.Errorf("Classify(%q) = %s, want %s", cmd, got, want)
		}
	}
}

func TestClassifyUserRulesWin(t *testing.T) {
	user, err := Parse(strings.NewReader("# mine\nauto k9s\nnone kubectl\nprefill kubectl logs\nresume nvim\n"))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]Class{
		"k9s":               Auto,
		"kubectl get pods":  None,
		"kubectl logs -f x": Prefill, // longest match
		"nvim x":            Resume,
		"tmux":              Reattach, // falls through to built-in
		"claude":            Resume,
	}
	for cmd, want := range cases {
		if got := Classify(cmd, user); got != want {
			t.Errorf("Classify(%q) = %s, want %s", cmd, got, want)
		}
	}
}

func TestAutoOnlyForOneSimpleCommand(t *testing.T) {
	user, _ := Parse(strings.NewReader("auto k9s\nauto tail\n"))
	cases := map[string]Class{
		"k9s -n prod":                          Auto,
		"terraform apply -auto-approve && k9s": Prefill,
		"rm -rf build; k9s":                    Prefill,
		"k9s | tee log":                        Prefill,
		"k9s > out":                            Prefill,
		"k9s $(cat ctx)":                       Prefill,
		"tail -f 'my file'":                    Prefill,
		"tail -f a\\ b":                        Prefill,
		"FOO=1 k9s":                            Auto,
	}
	for cmd, want := range cases {
		if got := Classify(cmd, user); got != want {
			t.Errorf("Classify(%q) = %s, want %s", cmd, got, want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	for _, bad := range []string{"always k9s", "prefill"} {
		if _, err := Parse(strings.NewReader(bad)); err == nil {
			t.Errorf("Parse(%q) = nil error", bad)
		}
	}
}

func TestAttach(t *testing.T) {
	live := map[string]bool{"tmux:": true, "tmux:work": true, "zellij:dev": true, "tmux:my proj": true, "tmux -L alt:x": true}
	exists := func(p string, g []string, n string) bool {
		if len(g) > 0 {
			p += " " + strings.Join(g, " ")
		}
		return live[p+":"+n]
	}
	cases := []struct {
		cmd, want string
		ok        bool
	}{
		{"tmux", "", false},
		{"tmux new -s work", "tmux attach -t work", true},
		{"tmux a -twork", "tmux attach -t work", true},
		{"tmux attach -t gone", "", false},
		{"tmux -L alt new -s x", "tmux -L alt attach -t x", true},
		{"tmux -L other new -s x", "", false},
		{"clear; tmux -L alt new -s x", "", false},
		{"tmux new -s 'my proj'", "", false}, // a quoted line is never rewritten
		{"zellij attach dev", "zellij attach dev", true},
		{"zellij -s dev", "zellij attach dev", true},
		{"zellij --session=dev", "zellij attach dev", true},
		{"zellij", "", false},
		{"zellij attach gone", "", false},
		{"k9s", "", false},
	}
	for _, c := range cases {
		got, ok := Attach(c.cmd, exists)
		if got != c.want || ok != c.ok {
			t.Errorf("Attach(%q) = (%q, %v), want (%q, %v)", c.cmd, got, ok, c.want, c.ok)
		}
	}
	if q := quote("a b'c"); q != `'a b'\''c'` {
		t.Errorf("quote = %s", q)
	}
}
