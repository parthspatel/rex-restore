package install

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setup(t *testing.T) (Options, *bytes.Buffer) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("ZDOTDIR", "")
	var out bytes.Buffer
	return Options{Home: home, Bin: "/opt/it's here/rex-restore", NoDaemon: true, Out: &out}, &out
}

func TestInstallThenUninstallRestoresRcFilesExactly(t *testing.T) {
	o, _ := setup(t)
	originals := map[string]string{
		".zshrc":  "# my zshrc\nexport FOO=1\n\nalias ll='ls -l'\n",
		".bashrc": "no trailing newline",
	}
	for name, content := range originals {
		if err := os.WriteFile(filepath.Join(o.Home, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ { // installing twice must not add a second block
		if err := Install(o); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range originals {
		got, _ := os.ReadFile(filepath.Join(o.Home, name))
		if strings.Count(string(got), begin) != 1 || !strings.HasPrefix(string(got), begin) || !strings.HasSuffix(string(got), content) {
			t.Errorf("%s after install:\n%s", name, got)
		}
		if info, _ := os.Stat(filepath.Join(o.Home, name)); info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode changed to %v", name, info.Mode().Perm())
		}
	}
	if _, err := os.Stat(filepath.Join(DataDir(o.Home), "rex-restore.zsh")); err != nil {
		t.Error("hook not copied:", err)
	}
	if err := Uninstall(o); err != nil {
		t.Fatal(err)
	}
	for name, content := range originals {
		if got, _ := os.ReadFile(filepath.Join(o.Home, name)); string(got) != content {
			t.Errorf("%s not restored: %q", name, got)
		}
	}
	if _, err := os.Stat(DataDir(o.Home)); !os.IsNotExist(err) {
		t.Error("data dir left behind")
	}
}

func TestInstallLeavesManagedRcAlone(t *testing.T) {
	o, out := setup(t)
	target := filepath.Join(o.Home, "store-zshrc")
	if err := os.WriteFile(target, []byte("managed\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(o.Home, ".zshrc")); err != nil {
		t.Fatal(err)
	}
	if err := Install(o); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(target); string(got) != "managed\n" {
		t.Errorf("managed file changed: %q", got)
	}
	if !strings.Contains(out.String(), "is a symlink") || !strings.Contains(out.String(), begin) {
		t.Errorf("no instructions printed:\n%s", out)
	}
	if _, err := os.Lstat(filepath.Join(o.Home, ".bashrc")); !os.IsNotExist(err) {
		t.Error(".bashrc was created")
	}
}

func TestInstallCreatesZshrcOnly(t *testing.T) {
	o, _ := setup(t)
	if err := Install(o); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(o.Home, ".zshrc"))
	if err != nil || string(got) != Block(o.Bin, filepath.Join(DataDir(o.Home), "rex-restore.zsh")) {
		t.Errorf(".zshrc = %q, %v", got, err)
	}
	if !strings.Contains(string(got), `'/opt/it'\''s here/rex-restore'`) {
		t.Errorf("binary path not quoted: %s", got)
	}
	if err := Uninstall(o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(o.Home, ".zshrc")); !os.IsNotExist(err) {
		t.Error("the .zshrc that install created was left behind")
	}
}

func TestInstallHonoursZDOTDIR(t *testing.T) {
	o, _ := setup(t)
	zdir := filepath.Join(o.Home, "zsh")
	if err := os.MkdirAll(zdir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZDOTDIR", zdir)
	if err := Install(o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(zdir, ".zshrc")); err != nil {
		t.Error("block not added to $ZDOTDIR/.zshrc")
	}
	if _, err := os.Lstat(filepath.Join(o.Home, ".zshrc")); !os.IsNotExist(err) {
		t.Error("a stray ~/.zshrc was created")
	}
}

func TestStrip(t *testing.T) {
	block := Block("/b", "/h")
	cases := []struct {
		in, want string
		had      bool
	}{
		{block + "rest\n", "rest\n", true},
		{"a\n" + block + "b\n", "a\nb\n", true},
		{"a\n" + block, "a\n", true},
		{"no block\n", "no block\n", false},
		{"x " + begin + "\nfoo\n" + end + "\n", "x " + begin + "\nfoo\n" + end + "\n", false}, // marker not at line start
		{begin + "\nnever closed\n", begin + "\nnever closed\n", false},
	}
	for _, c := range cases {
		got, had := strip(c.in)
		if got != c.want || had != c.had {
			t.Errorf("strip(%q) = (%q, %v), want (%q, %v)", c.in, got, had, c.want, c.had)
		}
	}
}

func TestPlistEscapes(t *testing.T) {
	p := Plist("/a&b/<rex-restore>", "/log")
	if !strings.Contains(p, "/a&amp;b/&lt;rex-restore&gt;") {
		t.Error(p)
	}
}
