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

func TestParseUser(t *testing.T) {
	names, err := ParseUser(strings.NewReader("# mine\nMY_STAGE\n\n  TF_WORKSPACE  \n"))
	if err != nil || len(names) != 2 || names[0] != "MY_STAGE" || names[1] != "TF_WORKSPACE" {
		t.Fatalf("names=%v err=%v", names, err)
	}
	for _, bad := range []string{"AWS_*", "*", "my_var", "PATH", "GITHUB_TOKEN", "A=B", "TWO WORDS"} {
		if _, err := ParseUser(strings.NewReader("MY_STAGE\n" + bad + "\n")); err == nil || !strings.Contains(err.Error(), "line 2") {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
}

func direnvDiff(t *testing.T, set map[string]string) string {
	t.Helper()
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	if err := json.NewEncoder(w).Encode(map[string]any{"p": map[string]string{}, "n": set}); err != nil {
		t.Fatal(err)
	}
	w.Close()
	return base64.URLEncoding.EncodeToString(z.Bytes())
}

func TestPick(t *testing.T) {
	diff := direnvDiff(t, map[string]string{"AWS_PROFILE": "from-envrc", "AWS_REGION": "eu-west-1"})
	got := Pick([]string{
		"KUBECONFIG=/k/a:/k/b",
		"AWS_PROFILE=from-envrc",    // direnv's value: direnv's business
		"AWS_REGION=us-east-1",      // direnv set it, the pane changed it since
		"DOCKER_CONTEXT=two\nlines", // control character
		"HELM_NAMESPACE=",           // empty
		"CLOUDSDK_CORE_PROJECT=a=b", // "=" in a value
		"MY_STAGE=prod",             // not listed
		"TF_WORKSPACE=blue",         // listed by the user
		"HELM_KUBECONTEXT=" + strings.Repeat("x", MaxValue+1),
		"DIRENV_DIFF=" + diff,
		"PATH=/bin",
	}, []string{"TF_WORKSPACE"})
	want := map[string]string{"KUBECONFIG": "/k/a:/k/b", "AWS_REGION": "us-east-1", "CLOUDSDK_CORE_PROJECT": "a=b", "TF_WORKSPACE": "blue"}
	if len(got) != len(want) {
		t.Fatalf("Pick = %v", got)
	}
	for n, v := range want {
		if got[n] != v {
			t.Errorf("%s = %q, want %q", n, got[n], v)
		}
	}
	if DirenvSet("not base64 !") != nil || DirenvSet(base64.URLEncoding.EncodeToString([]byte("not zlib"))) != nil {
		t.Error("an undecodable DIRENV_DIFF gave names")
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
	if err := Save(dir, []string{"AWS_PROFILE=default", "KUBECONFIG=/k/base"}, nil, true); err != nil {
		t.Fatal(err)
	}
	if got := env(t, dir, "live", "env"); got != nil {
		t.Fatalf("values from the startup files were saved: %v", got)
	}
	// The user picks another profile.
	Save(dir, []string{"AWS_PROFILE=prod", "KUBECONFIG=/k/base"}, nil, false)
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
	back, err := Restore(dir, nil, false)
	if err != nil || len(back.Vars) != 1 || back.Vars[0] != (Var{"AWS_PROFILE", "prod"}) || len(back.Dropped) != 0 {
		t.Fatalf("Restore = %+v, %v", back, err)
	}
	// The hook set it before the first prompt, where the baseline is taken.
	// It must still count as the pane's own.
	Save(dir, []string{"AWS_PROFILE=prod", "KUBECONFIG=/k/base"}, nil, true)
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
	if back, _ := Restore(dir, nil, false); len(back.Vars) != 1 {
		t.Fatalf("second restart: %+v", back)
	}
	Save(dir, []string{"AWS_PROFILE=prod", "KUBECONFIG=/k/base"}, nil, true)
	// Back to the startup value: nothing of the pane's own is left.
	Save(dir, []string{"AWS_PROFILE=default", "KUBECONFIG=/k/base"}, nil, false)
	if got := env(t, dir, "live", "env"); got != nil {
		t.Errorf("a value equal to the baseline is still saved: %v", got)
	}
	restart()
	if back, _ := Restore(dir, nil, false); len(back.Vars) != 0 || len(back.Dropped) != 0 {
		t.Errorf("third restart: %+v", back)
	}
}

// A variable the pane set that no startup file sets has no baseline value.
func TestRestoredVariableWithoutABaselineValue(t *testing.T) {
	dir := t.TempDir()
	Save(dir, nil, nil, true)
	Save(dir, []string{"HELM_NAMESPACE=dev"}, nil, false)
	os.Rename(filepath.Join(dir, "live"), filepath.Join(dir, "restored"))
	if back, _ := Restore(dir, nil, false); len(back.Vars) != 1 {
		t.Fatalf("Restore = %+v", back)
	}
	Save(dir, []string{"HELM_NAMESPACE=dev"}, nil, true)
	if got := env(t, dir, "live", "env"); got["HELM_NAMESPACE"] != "dev" {
		t.Errorf("live/env = %v", got)
	}
}

func TestSaveWithoutABaselineWritesNothing(t *testing.T) {
	dir := t.TempDir()
	if err := Save(dir, []string{"AWS_PROFILE=prod"}, nil, false); err != nil {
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
	back, err := Restore(dir, []string{"MY_STAGE"}, true)
	if err != nil || len(back.Vars) != 2 || back.Venv != venv || len(back.Dropped) != 1 || !strings.Contains(back.Dropped[0], "PATH") {
		t.Fatalf("Restore = %+v, %v", back, err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "env_applied")); string(data) != "KUBECONFIG\nMY_STAGE\nVIRTUAL_ENV\n" {
		t.Errorf("env_applied = %q", data)
	}

	// Without the opt-in, the Python environment is not given back, and
	// that is said.
	back, _ = Restore(dir, []string{"MY_STAGE"}, false)
	if back.Venv != "" || len(back.Dropped) != 2 {
		t.Errorf("venv without opt-in: %+v", back)
	}
	// A kubeconfig none of whose files exist, a name the user took off the
	// list, an environment that is gone.
	save(map[string]string{"KUBECONFIG": "/gone/a:/gone/b", "MY_STAGE": "prod", "VIRTUAL_ENV": "/gone/venv"})
	back, _ = Restore(dir, nil, true)
	if len(back.Vars) != 0 || len(back.Dropped) != 3 {
		t.Errorf("Restore = %+v", back)
	}
	if _, err := os.Stat(filepath.Join(dir, "env_applied")); !os.IsNotExist(err) {
		t.Error("env_applied kept although nothing was given back")
	}
}
