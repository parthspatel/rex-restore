package envsave

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNamesThatAreSaved(t *testing.T) {
	user := []string{"MY_STAGE", "PATH", "AWS_SECRET_ACCESS_KEY", "lower"}
	for name, want := range map[string]bool{
		"KUBECONFIG":            true,
		"AWS_PROFILE":           true,
		"VIRTUAL_ENV":           true,
		"MY_STAGE":              true,  // from the user's list
		"OTHER":                 false, // on no list
		"PATH":                  false, // the never-list beats the user's list
		"AWS_SECRET_ACCESS_KEY": false,
		"lower":                 false,
		"LD_PRELOAD":            false,
		"REX_BLOCK":             false,
		"":                      false,
		"A B":                   false,
	} {
		if got := Allowed(name, user); got != want {
			t.Errorf("Allowed(%q) = %v, want %v", name, got, want)
		}
	}
	for _, name := range []string{"GITHUB_TOKEN", "DB_PASSWORD", "API_KEY", "DYLD_INSERT_LIBRARIES", "HOME", "9X", "a"} {
		if !Never(name) {
			t.Errorf("Never(%q) = false", name)
		}
	}
}

func TestNamesThatLookLikeCredentials(t *testing.T) {
	for _, name := range []string{
		"AWS_ACCESS_KEY_ID", "BORG_PASSPHRASE", "DATABASE_URL", "GH_PAT", "OPENAI_APIKEY", "NPM_AUTH",
		"SESSION_COOKIE", "REDIS_DSN", "MY_KEYS", "DB_PASS", "LC_ALL", "LANG",
	} {
		if !Never(name) {
			t.Errorf("Never(%q) = false", name)
		}
	}
	// Not everything with a suspicious fragment in it is one.
	for _, name := range []string{"TF_WORKSPACE", "MY_STAGE", "MONKEY", "KEYBOARD_LAYOUT", "PASSENGER", "PATTERN", "TENANT_ID"} {
		if Never(name) {
			t.Errorf("Never(%q) = true", name)
		}
	}
	for _, b := range Builtin {
		if Never(b) {
			t.Errorf("the built-in name %s is on the never-list", b)
		}
	}
	for _, v := range []string{"postgres://user:hunter2@db/x", "https://a:b@host"} {
		if ValidValue(v) {
			t.Errorf("ValidValue(%q) = true", v)
		}
	}
	for _, v := range []string{"https://host:8443/path", "/k/a:/k/b", "user@host", "arn:aws:iam::123:role/x", ""} {
		if !ValidValue(v) {
			t.Errorf("ValidValue(%q) = false", v)
		}
	}
}

func TestParseUser(t *testing.T) {
	names, err := ParseUser(strings.NewReader("# mine\nMY_STAGE\n\n  TF_WORKSPACE  \n"))
	if err != nil || len(names) != 2 || names[0] != "MY_STAGE" || names[1] != "TF_WORKSPACE" {
		t.Fatalf("names=%v err=%v", names, err)
	}
	// A bad line is reported, and the good ones still count.
	for _, bad := range []string{"AWS_*", "*", "my_var", "PATH", "GITHUB_TOKEN", "A=B", "TWO WORDS"} {
		names, err := ParseUser(strings.NewReader("MY_STAGE\n" + bad + "\nTF_WORKSPACE\n"))
		if err == nil || !strings.Contains(err.Error(), "line 2") {
			t.Errorf("%q accepted: %v", bad, err)
		}
		if len(names) != 2 {
			t.Errorf("%q: the good names were lost: %v", bad, names)
		}
	}
}

func TestLoadUser(t *testing.T) {
	file := filepath.Join(t.TempDir(), "env")
	t.Setenv("REXRESTORE_ENV_FILE", file)
	if names, known, err := LoadUser(); names != nil || !known || err != nil {
		t.Errorf("no file: %v %v %v", names, known, err)
	}
	os.WriteFile(file, []byte("MY_STAGE\nbad name\n"), 0o600)
	if names, known, err := LoadUser(); len(names) != 1 || !known || err == nil {
		t.Errorf("a bad line: %v %v %v", names, known, err)
	}
	if os.Getuid() != 0 {
		os.Chmod(file, 0)
		if _, known, err := LoadUser(); known || err == nil {
			t.Errorf("an unreadable file counts as known: %v %v", known, err)
		}
	}
}

func direnvDiff(t *testing.T, prev, next map[string]string) string {
	t.Helper()
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	if err := json.NewEncoder(w).Encode(map[string]any{"p": prev, "n": next}); err != nil {
		t.Fatal(err)
	}
	w.Close()
	return base64.URLEncoding.EncodeToString(z.Bytes())
}

func TestPick(t *testing.T) {
	diff := direnvDiff(t,
		map[string]string{"AWS_PROFILE": "mine", "HELM_NAMESPACE": "taken-away"},
		map[string]string{"AWS_PROFILE": "from-envrc", "AWS_REGION": "eu-west-1", "DOCKER_CONTEXT": "envrc-only"})
	got, unknown := Pick([]string{
		"KUBECONFIG=/k/a:/k/b",
		"AWS_PROFILE=from-envrc",      // direnv's value shows; the pane's own is under it
		"AWS_REGION=us-east-1",        // direnv set it, the pane changed it since
		"DOCKER_CONTEXT=envrc-only",   // direnv's alone: nothing of the pane's
		"HELM_KUBECONTEXT=two\nlines", // control character
		"CLOUDSDK_CORE_PROJECT=a=b",   // "=" in a value
		"MY_STAGE=prod",               // not listed
		"TF_WORKSPACE=blue",           // listed by the user
		"CLOUDSDK_CONFIG=" + strings.Repeat("x", MaxValue+1),
		"DIRENV_DIFF=" + diff,
		"PATH=/bin",
	}, []string{"TF_WORKSPACE"})
	want := map[string]string{
		"KUBECONFIG": "/k/a:/k/b", "AWS_PROFILE": "mine", "AWS_REGION": "us-east-1",
		"HELM_NAMESPACE":        "taken-away", // direnv unset it for this directory
		"CLOUDSDK_CORE_PROJECT": "a=b", "TF_WORKSPACE": "blue",
	}
	if len(got) != len(want) {
		t.Fatalf("Pick = %v", got)
	}
	for n, v := range want {
		if got[n] != v {
			t.Errorf("%s = %q, want %q", n, got[n], v)
		}
	}
	if len(unknown) != 2 || !unknown["HELM_KUBECONTEXT"] || !unknown["CLOUDSDK_CONFIG"] {
		t.Errorf("unknown = %v", unknown)
	}
	if p, n := Direnv("not base64 !"); p != nil || n != nil {
		t.Error("an undecodable DIRENV_DIFF gave names")
	}
	if p, n := Direnv(base64.URLEncoding.EncodeToString([]byte("not zlib"))); p != nil || n != nil {
		t.Error("an undecodable DIRENV_DIFF gave names")
	}
}

// direnv must neither erase the pane's own value nor make a startup value
// look like the pane's.
func TestDirenvDirectories(t *testing.T) {
	// The pane exported dev, then entered a directory whose .envrc sets proj.
	dir := t.TempDir()
	Save(dir, []string{"AWS_PROFILE=default"}, nil, true, "")
	Save(dir, []string{"AWS_PROFILE=dev"}, nil, false, "")
	in := []string{"AWS_PROFILE=proj", "DIRENV_DIFF=" + direnvDiff(t, map[string]string{"AWS_PROFILE": "dev"}, map[string]string{"AWS_PROFILE": "proj"})}
	Save(dir, in, nil, false, "")
	if got := env(t, dir, "live", "env"); got["AWS_PROFILE"] != "dev" {
		t.Errorf("entering a direnv directory erased the pane's own value: %v", got)
	}

	// A shell that starts inside such a directory: the baseline is what is
	// under direnv's value, so the startup value is not taken for a change.
	dir = t.TempDir()
	start := []string{"AWS_PROFILE=proj", "DIRENV_DIFF=" + direnvDiff(t, map[string]string{"AWS_PROFILE": "default"}, map[string]string{"AWS_PROFILE": "proj"})}
	Save(dir, start, nil, true, "")
	if got := env(t, dir, "live", "env_base"); got["AWS_PROFILE"] != "default" {
		t.Fatalf("baseline taken in a direnv directory = %v", got)
	}
	Save(dir, []string{"AWS_PROFILE=default"}, nil, false, "") // cd out
	if got := env(t, dir, "live", "env"); got != nil {
		t.Errorf("the startup value was saved as the pane's own: %v", got)
	}
}

// A variable a startup file sets and the pane unset stays unset.
func TestUnsetIsSaved(t *testing.T) {
	dir := t.TempDir()
	Save(dir, []string{"AWS_PROFILE=prod", "KUBECONFIG=/k"}, nil, true, "")
	Save(dir, []string{"KUBECONFIG=/k"}, nil, false, "")
	got := env(t, dir, "live", "env")
	if v, ok := got["AWS_PROFILE"]; !ok || v != "" || len(got) != 1 {
		t.Fatalf("live/env = %v", got)
	}
	os.Rename(filepath.Join(dir, "live"), filepath.Join(dir, "restored"))
	back, err := Restore(dir, nil, true, false)
	if err != nil || len(back.Unset) != 1 || back.Unset[0] != "AWS_PROFILE" || len(back.Vars) != 0 {
		t.Fatalf("Restore = %+v, %v", back, err)
	}
	// The new shell: the startup file set it again, the hook unset it.
	Save(dir, []string{"KUBECONFIG=/k"}, nil, true, "")
	if got := env(t, dir, "live", "env"); got == nil {
		t.Error("after one restart the unset is no longer saved")
	}
	// A value that cannot be saved is not mistaken for an unset.
	dir = t.TempDir()
	Save(dir, []string{"AWS_PROFILE=prod"}, nil, true, "")
	Save(dir, []string{"AWS_PROFILE=two\nlines"}, nil, false, "")
	if got := env(t, dir, "live", "env"); len(got) != 0 {
		t.Errorf("an unsaveable value was saved as unset: %v", got)
	}
}

// From a review: a value the pane set and that is not saved cannot be put
// back, and the restart has to know.
func TestAValueThatIsNotSavedIsReportedLost(t *testing.T) {
	user := []string{"HTTPS_PROXY"}
	dir := t.TempDir()
	Save(dir, []string{"HTTPS_PROXY=http://corp:3128"}, user, true, "")
	Save(dir, []string{"HTTPS_PROXY=http://me:pw@other:3128"}, user, false, "")
	data, _ := os.ReadFile(filepath.Join(dir, "live", "env"))
	if string(data) != "HTTPS_PROXY\n" {
		t.Fatalf("live/env = %q", data)
	}
	os.Rename(filepath.Join(dir, "live"), filepath.Join(dir, "restored"))
	back, err := Restore(dir, user, true, false)
	if err != nil || len(back.Vars)+len(back.Unset) != 0 || len(back.Dropped) != 1 || !strings.Contains(back.Dropped[0], "HTTPS_PROXY") {
		t.Fatalf("Restore = %+v, %v", back, err)
	}
	// Set back to something that can be saved: nothing is lost any more.
	dir = t.TempDir()
	Save(dir, []string{"HTTPS_PROXY=http://corp:3128"}, user, true, "")
	Save(dir, []string{"HTTPS_PROXY=http://me:pw@other:3128"}, user, false, "")
	Save(dir, []string{"HTTPS_PROXY=http://corp:3128"}, user, false, "")
	if _, err := os.Stat(filepath.Join(dir, "live", "env")); err == nil {
		t.Error("live/env is still there")
	}
	// A value the startup files give it, and that is not saved, is nothing
	// the pane did.
	dir = t.TempDir()
	Save(dir, []string{"HTTPS_PROXY=http://me:pw@corp:3128"}, user, true, "")
	Save(dir, []string{"HTTPS_PROXY=http://me:pw@corp:3128"}, user, false, "")
	if _, err := os.Stat(filepath.Join(dir, "live", "env")); err == nil {
		t.Error("a startup value was reported as lost")
	}
	base, _ := os.ReadFile(filepath.Join(dir, "live", "env_base"))
	if strings.Contains(string(base), "pw") {
		t.Errorf("the baseline holds the value: %q", base)
	}
}

// From a review: the saves of two quick prompts finish in either order.
func TestAnOlderPromptDoesNotWriteLast(t *testing.T) {
	dir := t.TempDir()
	Save(dir, []string{"KUBECONFIG=/base"}, nil, true, "77:1")
	Save(dir, []string{"KUBECONFIG=/b"}, nil, false, "77:3")
	Save(dir, []string{"KUBECONFIG=/a"}, nil, false, "77:2") // the earlier prompt, arriving late
	if got := env(t, dir, "live", "env")["KUBECONFIG"]; got != "/b" {
		t.Errorf("KUBECONFIG = %q, want the later prompt's /b", got)
	}
	// Another shell in the pane (exec zsh) starts counting again.
	Save(dir, []string{"KUBECONFIG=/c"}, nil, false, "78:1")
	if got := env(t, dir, "live", "env")["KUBECONFIG"]; got != "/c" {
		t.Errorf("KUBECONFIG = %q, want /c", got)
	}
}

func TestValuesWithSomethingBeforeTheHost(t *testing.T) {
	for v, want := range map[string]bool{
		"http://corp:3128":               true,
		"https://host/path@x":            false, // refused: it may be an address
		"redis://:s3cret@cache:6379/0":   false,
		"https://ghp_xxx@github.com/o/r": false,
		"http://me:pw@other:3128":        false,
		// From a review: a slash in the password, a password named in the
		// value, and no scheme at all.
		"postgres://app:ab/cd@db/x":                false,
		"postgres://db/x?user=a&password=hunter2":  false,
		"Server=db;User Id=a;Password=hunter2":     false,
		"app:hunter2@db:5432":                      false,
		"/Users/me/.kube/config:/Users/me/.kube/b": true,
		"us-east-1": true,
	} {
		if got := ValidValue(v); got != want {
			t.Errorf("ValidValue(%q) = %v", v, got)
		}
	}
	for _, n := range []string{"MYSQL_PWD", "AZURE_STORAGE_CONNECTION_STRING", "MY_JWT", "API_BEARER", "STRIPE_SK", "DB_CONN",
		"SSHPASS", "PGPASS", "DBPASS", "DB_PW", "ROOTPW", "PASSCODE", "MY_SALT"} {
		if !Never(n) {
			t.Errorf("%s may be saved", n)
		}
	}
	for _, n := range []string{"AWS_PROFILE", "KUBECONFIG", "HELM_NAMESPACE"} {
		if Never(n) {
			t.Errorf("%s is refused", n)
		}
	}
}

func TestEncodeDecode(t *testing.T) {
	in := map[string]string{"B": "2", "A": "x=y $(touch /tmp/no) `id`", "C": "sp ace"}
	data := Encode(in)
	if string(data) != "A=x=y $(touch /tmp/no) `id`\nB=2\nC=sp ace\n" {
		t.Fatalf("Encode = %q", data)
	}
	out := Decode(append(data, []byte("bad line\nlower=1\nD=\x1b[31m\n")...))
	if len(out) != 3 || out["A"] != in["A"] {
		t.Errorf("Decode = %v", out)
	}
}

func env(t *testing.T, dir, gen, name string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, gen, name))
	if err != nil {
		return nil
	}
	return Decode(data)
}

// The whole life of a variable: set in a startup file, changed in the pane,
// carried across two restarts, and dropped once the pane goes back to the
// startup value.
func TestBaselineAndRestore(t *testing.T) {
	dir := t.TempDir()
	// First prompt of a new pane: .zshrc has set a profile.
	if err := Save(dir, []string{"AWS_PROFILE=default", "KUBECONFIG=/k/base"}, nil, true, ""); err != nil {
		t.Fatal(err)
	}
	if got := env(t, dir, "live", "env"); got != nil {
		t.Fatalf("values from the startup files were saved: %v", got)
	}
	// The user picks another profile.
	Save(dir, []string{"AWS_PROFILE=prod", "KUBECONFIG=/k/base"}, nil, false, "")
	if got := env(t, dir, "live", "env"); len(got) != 1 || got["AWS_PROFILE"] != "prod" {
		t.Fatalf("live/env = %v", got)
	}

	// Restart: live/ becomes restored/ (done by the replay package).
	restart := func() {
		t.Helper()
		os.RemoveAll(filepath.Join(dir, "restored"))
		if err := os.Rename(filepath.Join(dir, "live"), filepath.Join(dir, "restored")); err != nil {
			t.Fatal(err)
		}
	}
	restart()
	back, err := Restore(dir, nil, true, false)
	if err != nil || len(back.Vars) != 1 || back.Vars[0] != (Var{"AWS_PROFILE", "prod"}) || len(back.Dropped) != 0 {
		t.Fatalf("Restore = %+v, %v", back, err)
	}
	// The hook set it before the first prompt, where the baseline is taken.
	// It must still count as the pane's own.
	Save(dir, []string{"AWS_PROFILE=prod", "KUBECONFIG=/k/base"}, nil, true, "")
	if got := env(t, dir, "live", "env"); got["AWS_PROFILE"] != "prod" {
		t.Fatalf("after one restart the value is no longer saved: %v", got)
	}
	if got := env(t, dir, "live", "env_base"); got["AWS_PROFILE"] != "default" {
		t.Fatalf("the baseline took the restored value: %v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "env_applied")); !os.IsNotExist(err) {
		t.Error("the list of applied names was kept after the baseline")
	}

	// A second restart still brings it back.
	restart()
	if back, _ := Restore(dir, nil, true, false); len(back.Vars) != 1 {
		t.Fatalf("second restart: %+v", back)
	}
	Save(dir, []string{"AWS_PROFILE=prod", "KUBECONFIG=/k/base"}, nil, true, "")
	// Back to the startup value: nothing of the pane's own is left.
	Save(dir, []string{"AWS_PROFILE=default", "KUBECONFIG=/k/base"}, nil, false, "")
	if got := env(t, dir, "live", "env"); got != nil {
		t.Errorf("a value equal to the baseline is still saved: %v", got)
	}
	restart()
	if back, _ := Restore(dir, nil, true, false); len(back.Vars) != 0 || len(back.Dropped) != 0 {
		t.Errorf("third restart: %+v", back)
	}
}

// A variable the pane set that no startup file sets has no baseline value.
func TestRestoredVariableWithoutABaselineValue(t *testing.T) {
	dir := t.TempDir()
	Save(dir, nil, nil, true, "")
	Save(dir, []string{"HELM_NAMESPACE=dev"}, nil, false, "")
	os.Rename(filepath.Join(dir, "live"), filepath.Join(dir, "restored"))
	if back, _ := Restore(dir, nil, true, false); len(back.Vars) != 1 {
		t.Fatalf("Restore = %+v", back)
	}
	Save(dir, []string{"HELM_NAMESPACE=dev"}, nil, true, "")
	if got := env(t, dir, "live", "env"); got["HELM_NAMESPACE"] != "dev" {
		t.Errorf("live/env = %v", got)
	}
}

func TestSaveWithoutABaselineWritesNothing(t *testing.T) {
	dir := t.TempDir()
	if err := Save(dir, []string{"AWS_PROFILE=prod"}, nil, false, ""); err != nil {
		t.Fatal(err)
	}
	if got := env(t, dir, "live", "env"); got != nil {
		t.Errorf("saved without a baseline: %v", got)
	}
}

func TestRestoreDropsWhatCannotBeGivenBack(t *testing.T) {
	dir := t.TempDir()
	kube := filepath.Join(dir, "kubeconfig")
	venv := filepath.Join(dir, "venv")
	os.MkdirAll(filepath.Join(venv, "bin"), 0o700)
	os.WriteFile(kube, []byte("x"), 0o600)
	os.WriteFile(filepath.Join(venv, "bin", "activate"), []byte("# activate\n"), 0o600)
	save := func(vars map[string]string) {
		t.Helper()
		os.MkdirAll(filepath.Join(dir, "restored"), 0o700)
		if err := os.WriteFile(filepath.Join(dir, "restored", "env"), Encode(vars), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	save(map[string]string{"KUBECONFIG": "/gone/a:" + kube, "VIRTUAL_ENV": venv, "MY_STAGE": "prod", "PATH": "/evil"})
	back, err := Restore(dir, []string{"MY_STAGE"}, true, true)
	if err != nil || len(back.Vars) != 2 || back.Venv != venv || len(back.Dropped) != 1 || !strings.Contains(back.Dropped[0], "PATH") {
		t.Fatalf("Restore = %+v, %v", back, err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "env_applied")); string(data) != "KUBECONFIG\nMY_STAGE\nVIRTUAL_ENV\n" {
		t.Errorf("env_applied = %q", data)
	}

	// Without the opt-in, the Python environment is not given back, and
	// that is said.
	back, _ = Restore(dir, []string{"MY_STAGE"}, true, false)
	if back.Venv != "" || len(back.Dropped) != 2 {
		t.Errorf("venv without opt-in: %+v", back)
	}
	// A kubeconfig none of whose files exist, a name the user took off the
	// list, an environment that is gone.
	save(map[string]string{"KUBECONFIG": "/gone/a:/gone/b", "MY_STAGE": "prod", "VIRTUAL_ENV": "/gone/venv"})
	back, _ = Restore(dir, nil, true, true)
	if len(back.Vars) != 0 || len(back.Dropped) != 3 {
		t.Errorf("Restore = %+v", back)
	}
	if _, err := os.Stat(filepath.Join(dir, "env_applied")); !os.IsNotExist(err) {
		t.Error("env_applied kept although nothing was given back")
	} // The names file could not be read: a name that was saved is not
	// dropped for being absent from a list nobody could read. PATH is.
	save(map[string]string{"MY_STAGE": "prod", "PATH": "/evil"})
	back, _ = Restore(dir, nil, false, true)
	if len(back.Vars) != 1 || back.Vars[0].Name != "MY_STAGE" || len(back.Dropped) != 1 {
		t.Errorf("with an unreadable names file: %+v", back)
	}
}

// From a review: the prompt counter starts again in a shell that replaced
// itself, with the same pid. The hooks therefore send a name of the shell
// instance, not the bare pid, and a save from another instance is never
// taken for an older one.
func TestSeqOfAnotherShellInstanceIsNotOlder(t *testing.T) {
	dir := t.TempDir()
	Save(dir, []string{"AWS_PROFILE=dev"}, nil, true, "100.111:1")
	Save(dir, []string{"AWS_PROFILE=stage"}, nil, false, "100.111:57")
	Save(dir, []string{"AWS_PROFILE=prod"}, nil, false, "100.222:1")
	if got := env(t, dir, "live", "env")["AWS_PROFILE"]; got != "prod" {
		t.Errorf("AWS_PROFILE = %q, want prod", got)
	}
}

// From a review: the save that takes the baseline may come after the save
// of a later prompt. It still takes the baseline, and leaves the newer save.
func TestALateBaselineKeepsTheNewerSave(t *testing.T) {
	dir := t.TempDir()
	// A baseline left by the shell before, in the same pane.
	Save(dir, []string{"AWS_PROFILE=dev"}, nil, true, "150.1:1")
	Save(dir, []string{"AWS_PROFILE=prod"}, nil, false, "200.1:2")
	Save(dir, []string{"AWS_PROFILE=dev"}, nil, true, "200.1:1")
	if got := env(t, dir, "live", "env")["AWS_PROFILE"]; got != "prod" {
		t.Errorf("AWS_PROFILE = %q, want prod", got)
	}
	if got := env(t, dir, "live", "env_base")["AWS_PROFILE"]; got != "dev" {
		t.Errorf("baseline AWS_PROFILE = %q, want dev", got)
	}
}

// From a review: a value that is not saved, already there at the baseline.
// Another such value later, or none, is the pane's doing.
func TestAnUnsavedValueThatChanges(t *testing.T) {
	user := []string{"HTTPS_PROXY"}
	a, b := "HTTPS_PROXY=http://u:p@proxy-a", "HTTPS_PROXY=http://u:p@proxy-b"
	dir := t.TempDir()
	Save(dir, []string{a}, user, true, "")
	if base, _ := os.ReadFile(filepath.Join(dir, "live", "env_base")); strings.Contains(string(base), "proxy") {
		t.Fatalf("the value is in the baseline: %s", base)
	}
	Save(dir, []string{a}, user, false, "")
	if _, err := os.Stat(filepath.Join(dir, "live", "env")); err == nil {
		t.Error("an unchanged value counts as changed")
	}
	Save(dir, []string{b}, user, false, "")
	data, _ := os.ReadFile(filepath.Join(dir, "live", "env"))
	if got := Odd(data); len(got) != 1 || got[0] != "HTTPS_PROXY" || strings.Contains(string(data), "proxy") {
		t.Errorf("after a change: %q", data)
	}
	Save(dir, nil, user, false, "")
	if v, has := env(t, dir, "live", "env")["HTTPS_PROXY"]; !has || v != "" {
		t.Errorf("after unset: %q", func() []byte { d, _ := os.ReadFile(filepath.Join(dir, "live", "env")); return d }())
	}
}

// From a review: the pane's own value showing over direnv's is told apart
// from direnv's value showing over the pane's, and is set again as it was.
func TestOwnValueOverDirenvs(t *testing.T) {
	diff := func(p, n map[string]string) string { return "DIRENV_DIFF=" + direnvDiff(t, p, n) }
	// Direnv's value (dev) is showing over the pane's (prod).
	under := []string{"AWS_PROFILE=dev", diff(map[string]string{"AWS_PROFILE": "prod"}, map[string]string{"AWS_PROFILE": "dev"})}
	// The pane's value (prod) is showing over direnv's (dev).
	over := []string{"AWS_PROFILE=prod", diff(map[string]string{}, map[string]string{"AWS_PROFILE": "dev"})}
	for name, c := range map[string]struct {
		environ []string
		want    bool
	}{"direnv's on top": {under, false}, "the pane's on top": {over, true}} {
		dir := t.TempDir()
		Save(dir, nil, nil, true, "")
		Save(dir, c.environ, nil, false, "")
		if got := env(t, dir, "live", "env")["AWS_PROFILE"]; got != "prod" {
			t.Fatalf("%s: saved %q, want prod", name, got)
		}
		_, err := os.Stat(filepath.Join(dir, "live", "env_over"))
		if (err == nil) != c.want {
			t.Errorf("%s: env_over present = %v", name, err == nil)
		}
		if err := os.Rename(filepath.Join(dir, "live"), filepath.Join(dir, "restored")); err != nil {
			t.Fatal(err)
		}
		back, err := Restore(dir, nil, true, false)
		if err != nil || len(back.Vars) != 1 || (len(back.Over) == 1) != c.want {
			t.Errorf("%s: restored %+v, %v", name, back, err)
		}
	}
}

// From a review: a value the pane set over direnv's is the pane's doing also
// when it is what the startup files had set, and so is an unset over
// direnv's. Without a saved line, direnv's value would show after a restart.
func TestOverDirenvEqualToTheBaseline(t *testing.T) {
	diff := func(p, n map[string]string) string { return "DIRENV_DIFF=" + direnvDiff(t, p, n) }
	dev := map[string]string{"AWS_PROFILE": "dev"}

	dir := t.TempDir()
	Save(dir, []string{"AWS_PROFILE=prod"}, nil, true, "")
	Save(dir, []string{"AWS_PROFILE=prod", diff(map[string]string{"AWS_PROFILE": "prod"}, dev)}, nil, false, "")
	if got, has := env(t, dir, "live", "env")["AWS_PROFILE"]; !has || got != "prod" {
		t.Fatalf("the baseline's value over direnv's: saved %q (%v)", got, has)
	}
	os.Rename(filepath.Join(dir, "live"), filepath.Join(dir, "restored"))
	if back, err := Restore(dir, nil, true, false); err != nil || len(back.Vars) != 1 || len(back.Over) != 1 {
		t.Errorf("restored %+v, %v", back, err)
	}

	dir = t.TempDir()
	Save(dir, nil, nil, true, "")
	Save(dir, []string{diff(map[string]string{}, dev)}, nil, false, "") // direnv set it, the pane unset it
	if got, has := env(t, dir, "live", "env")["AWS_PROFILE"]; !has || got != "" {
		t.Fatalf("an unset over direnv's: saved %q (%v)", got, has)
	}
	os.Rename(filepath.Join(dir, "live"), filepath.Join(dir, "restored"))
	if back, err := Restore(dir, nil, true, false); err != nil || len(back.Unset) != 1 || len(back.Over) != 1 {
		t.Errorf("restored %+v, %v", back, err)
	}
}

// From a review: a variable whose value at the baseline is not one to save,
// and which the pane unset, stayed unset for one restart only.
func TestUnsetOfAnUnsavedBaselineValueSurvivesRestarts(t *testing.T) {
	user := []string{"HTTPS_PROXY"}
	startup := []string{"HTTPS_PROXY=http://u:p@proxy"}
	dir := t.TempDir()
	Save(dir, startup, user, true, "")
	Save(dir, nil, user, false, "") // the pane unset it
	for restart := 1; restart <= 3; restart++ {
		os.RemoveAll(filepath.Join(dir, "restored"))
		if err := os.Rename(filepath.Join(dir, "live"), filepath.Join(dir, "restored")); err != nil {
			t.Fatalf("restart %d: %v", restart, err)
		}
		back, err := Restore(dir, user, true, false)
		if err != nil || len(back.Unset) != 1 || back.Unset[0] != "HTTPS_PROXY" {
			t.Fatalf("restart %d: restored %+v, %v", restart, back, err)
		}
		// The new shell: the startup file set it, the hook unset it again.
		Save(dir, nil, user, true, "")
		Save(dir, nil, user, false, "")
		if v, has := env(t, dir, "live", "env")["HTTPS_PROXY"]; !has || v != "" {
			t.Fatalf("restart %d: the unset is no longer saved", restart)
		}
	}
}

// From a review: a line saved by an earlier rex-restore, whose value is no
// longer one to save, was neither set again nor reported.
func TestALineSavedUnderEarlierRulesIsReported(t *testing.T) {
	user := []string{"DB_TARGET"}
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "restored"), 0o700)
	os.WriteFile(filepath.Join(dir, "restored", "env"), []byte("DB_TARGET=alice:pw@db\nAWS_PROFILE=prod\n"), 0o600)
	back, err := Restore(dir, user, true, false)
	if err != nil || len(back.Vars) != 1 || back.Vars[0].Name != "AWS_PROFILE" {
		t.Fatalf("restored %+v, %v", back, err)
	}
	if len(back.Dropped) != 1 || !strings.Contains(back.Dropped[0], "DB_TARGET") {
		t.Errorf("Dropped = %q", back.Dropped)
	}
	// In a running shell: a baseline with such a line. The unchanged
	// variable is not something the pane did.
	dir = t.TempDir()
	os.MkdirAll(filepath.Join(dir, "live"), 0o700)
	os.WriteFile(filepath.Join(dir, "live", "env_base"), []byte("DB_TARGET=alice:pw@db\n"), 0o600)
	Save(dir, []string{"DB_TARGET=alice:pw@db"}, user, false, "")
	if data, err := os.ReadFile(filepath.Join(dir, "live", "env")); err == nil {
		t.Errorf("an unchanged value counts as the pane's: %q", data)
	}
}

// From a review: what counts as a password in an address.
func TestBareAddresses(t *testing.T) {
	for v, want := range map[string]bool{
		"user:pa/ss@host":   false,
		":pw@host":          false,
		"//u:p@host/share":  false,
		"https://host/p@x":  false, // an "@" after a colon: refused where it may be an address
		"host:8080":         true,
		"a:b:c":             true,
		"/k/a@x:/k/b":       true,  // no "@" comes after the colon
		"system:admin@prod": false, // could be either; refused where it may be an address
		// From the last review: an address further on is not a scheme in front.
		"admin:hunter2@db.internal:5432/app?sslrootcert=file:///etc/ca.pem": false,
		"deploy:s3cr3t@10.0.0.5,http://fallback":                            false,
		// And every element of a value, with a domain before the user.
		"CORP/admin:Passw0rd@10.0.0.5":            false,
		" admin:pw@host":                          false,
		"host=db admin:pw@db":                     false,
		"///admin:pw@host":                        false,
		"http://a/x,deploy:s3cr3t@10.0.0.5":       false,
		"/usr/bin:/opt/homebrew/opt/python@3/bin": true,
		"ghcr.io/org/app:1.2@sha256:deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef": true,
		"app:1.2@sha256:deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef":             true,
		"./bin:/opt/homebrew/opt/python@3.12/bin":                                                     true,
		"lib/x:/opt/homebrew/opt/openjdk@17/lib":                                                      false, // a relative entry may as well be a user
		"-cp .:/opt/homebrew/opt/openjdk@17/libexec/lib":                                              false, // not a list of directories and nothing else
		// From the review of that: none of these is a list or an image.
		"CORP.LOCAL/admin:Passw0rd@10.0.0.5":                   false,
		"corp.example.com/svc:hunter2@dc01":                    false,
		"a/b/admin:pw@host":                                    false,
		"registry.example.com/user:tok3n@registry.example.com": false,
		"admin:/Secr3t@db.internal":                            false,
		"admin:hunter2@sha256:x":                               false,
		"admin:p@sha256:deadbeef@db.internal":                  false,
		"app:1.2@sha256:deadbeef":                              false, // no digest; refused where it may be an address
		"git@github.com:org/repo":                              true,
		// From the review of that rule: nothing is taken out of the value
		// before it is looked at.
		"admin:pa,/ss@db.internal":                     false,
		"admin:pa /ss@db.internal":                     false,
		"-u admin:pw -h /x@db":                         false,
		"postgres://admin:my pass@db.internal/app":     false,
		"admin:x,a://b/c@db.internal":                  false,
		"http://proxy.corp/|admin:hunter2@db.internal": false,
		"file:///admin:hunter2@db.internal":            false,
		":/Secr3t@redis.internal":                      false,
		// A password that begins with a slash, and a path after the host.
		":/Xk3+abc@redis.internal/0":   false,
		"/svc:/Xk3abc@db.internal/app": false,
		":/pw@10.0.0.5":                false,
		":/pw@10.0.0.5/0":              false,
		// Versions in the names of directories.
		"/opt/homebrew/opt/qt@5:/opt/homebrew/opt/openssl@3":            true,
		"/usr/local/lib:/opt/homebrew/opt/postgresql@16":                true,
		"/opt/homebrew/opt/python@3.12/bin:/usr/bin":                    true,
		"/home/me/.kube/config:/home/me/.kube/admin@prod.yaml":          true,
		"/Users/me@corp.com/.kube/config:/Users/me@corp.com/.kube/prod": true,
		"/a:/go/pkg/mod/github.com/foo/bar@v1.2.3":                      true,
		"/a:/opt/python@3.13t/bin":                                      true,
		"/usr/bin:/qt@5/bin":                                            false, // "@" in the first part of a path: refused
		"/svc:/ab/cd@db.internal":                                       true,  // known and left: a second slash in such a password
		"/usr/bin:/a/node_modules/@scope/pkg/bin":                       true,
		"/a/node_modules/@scope/pkg/bin:/usr/bin":                       true, // no "@" after the colon
		// Known and left: a host named as a digest is. No address is.
		"user:pw@sha256:deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef": true,
		"/svc:/Secr3t@db.internal": false,
		"admin:hunter2@sha256:deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef.db.internal": false,
		"/Users/me/Library/Application Support/x/bin:/opt/homebrew/opt/openssl@3/lib":                       true,
		"https://example.com/a/b?x=1": true,
		// From the last review: one rule, on the careful side.
		"~alice:hunter2@db.internal":              false,
		"~/.pgpass:admin:hunter2@db":              false,
		"/etc/app.conf:admin:hunter2@db.internal": false,
		"/alice:hunter2@host":                     false,
		"./x:hunter2@host":                        false,
		"CORP/alice:/Secr3t@db.internal":          false,
		"alice@corp.com:hunter2@db.internal":      false,
		"admin:pa,ss@host":                        false,
		"admin:pa ss@host":                        false,
		"bin:/opt/homebrew/opt/python@3.12/bin":   false, // refused where it may be an address
		":/opt/homebrew/opt/python@3.12/lib":      true,
		"~/bin:/opt/homebrew/opt/python@3.12/bin": true,
		"user@host:/srv/data":                     true,
		"alice@corp.com@cluster":                  true,
		"\"ghcr.io/org/app:1.2@sha256:deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef\"":                                                             true,
		"ghcr.io/org/app:1.2@sha512:deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef": true,
		"ghcr.io/org/app:1.2@sha256:deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef?x":                                                               false,
	} {
		if got := ValidValue(v); got != want {
			t.Errorf("ValidValue(%q) = %v", v, got)
		}
	}
	// The built-in variables name targets.
	for name, v := range map[string]string{"HELM_KUBECONTEXT": "system:admin@prod", "DOCKER_CONTEXT": "img:tag@sha256"} {
		if !ValidFor(name, v) {
			t.Errorf("ValidFor(%s, %q) = false", name, v)
		}
	}
	if ValidFor("HELM_KUBECONTEXT", "https://u:p@host") || ValidFor("MY_TARGET", "system:admin@prod") {
		t.Error("a password in an address got through")
	}
	own, unknown := Pick([]string{"HELM_KUBECONTEXT=system:admin@prod"}, nil)
	if own["HELM_KUBECONTEXT"] != "system:admin@prod" || len(unknown) != 0 {
		t.Errorf("Pick: %v %v", own, unknown)
	}
}

// From a review: a startup file that loads direnv early and exports a
// variable later shows its value over direnv's before the pane has done
// anything. That is not the pane's doing, and is not pinned: when the
// startup file changes, its new value shows.
func TestOverDirenvAtTheBaselineIsNotThePanes(t *testing.T) {
	diff := "DIRENV_DIFF=" + direnvDiff(t, map[string]string{}, map[string]string{"AWS_PROFILE": "prod"})
	dir := t.TempDir()
	Save(dir, []string{"AWS_PROFILE=dev", diff, "REXRESTORE_FRESH=1"}, nil, true, "")
	Save(dir, []string{"AWS_PROFILE=dev", diff}, nil, false, "")
	if got, has := env(t, dir, "live", "env")["AWS_PROFILE"]; has {
		t.Errorf("a startup file's value over direnv's was saved as the pane's: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "live", "env_over")); err == nil {
		t.Error("and listed as set over direnv's")
	}
	// Changed in the pane after that, it is the pane's.
	Save(dir, []string{"AWS_PROFILE=stage", diff}, nil, false, "")
	if got := env(t, dir, "live", "env")["AWS_PROFILE"]; got != "stage" {
		t.Errorf("the pane's own value over direnv's: saved %q", got)
	}
	// Put back by rex-restore at a restart, the value is the pane's still.
	os.Rename(filepath.Join(dir, "live"), filepath.Join(dir, "restored"))
	os.WriteFile(filepath.Join(dir, "env_applied"), []byte("AWS_PROFILE\n"), 0o600)
	Save(dir, []string{"AWS_PROFILE=stage", diff}, nil, true, "")
	Save(dir, []string{"AWS_PROFILE=stage", diff}, nil, false, "")
	if got := env(t, dir, "live", "env")["AWS_PROFILE"]; got != "stage" {
		t.Errorf("after a restart: saved %q", got)
	}
}

// From a review: a baseline is also taken by a shell that replaced another
// (exec zsh after the hook was installed). What shows over direnv's there may
// be the pane's own export, and is saved as before.
func TestOverDirenvAtALateBaselineIsStillThePanes(t *testing.T) {
	diff := "DIRENV_DIFF=" + direnvDiff(t, map[string]string{}, map[string]string{"AWS_PROFILE": "prod"})
	dir := t.TempDir()
	Save(dir, []string{"AWS_PROFILE=stage", diff}, nil, true, "")
	Save(dir, []string{"AWS_PROFILE=stage", diff}, nil, false, "")
	if got := env(t, dir, "live", "env")["AWS_PROFILE"]; got != "stage" {
		t.Errorf("the pane's value over direnv's: saved %q", got)
	}
}

// From a review: a startup file's value that is not one to save, showing
// over direnv's, is not something the pane lost.
func TestUnsavedStartupValueOverDirenvIsNotLost(t *testing.T) {
	user := []string{"GIT_REMOTE"}
	diff := "DIRENV_DIFF=" + direnvDiff(t, map[string]string{}, map[string]string{"GIT_REMOTE": "ssh://example/x"})
	envv := []string{"GIT_REMOTE=ssh://git:pw@example.com/org", diff}
	dir := t.TempDir()
	Save(dir, append([]string{"REXRESTORE_FRESH=1"}, envv...), user, true, "")
	Save(dir, envv, user, false, "")
	if data, err := os.ReadFile(filepath.Join(dir, "live", "env")); err == nil && len(data) > 0 {
		t.Errorf("the pane changed nothing, yet env says:\n%s", data)
	}
	// Another such value, set in the pane, is lost and said to be.
	Save(dir, []string{"GIT_REMOTE=ssh://git:other@example.com/org", diff}, user, false, "")
	if data, _ := os.ReadFile(filepath.Join(dir, "live", "env")); string(data) != "GIT_REMOTE\n" {
		t.Errorf("a value the pane set that cannot be saved: env = %q", data)
	}
}
