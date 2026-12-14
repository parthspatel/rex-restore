package install

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const codexExisting = `{
  "hooks": {
    "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "remind"}]}],
    "SessionStart": [{"hooks": [{"type": "command", "command": "'/h/direnv-load.sh'"}]}]
  },
  "other": {"keep": [1, 2, 3]}
}
`

func sessionStart(t *testing.T, path string) []any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]any `json:"hooks"`
		Other map[string]any   `json:"other"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("%v\n%s", err, data)
	}
	if len(doc.Hooks["PreToolUse"]) != 1 || doc.Other["keep"] == nil {
		t.Errorf("other content was lost:\n%s", data)
	}
	return doc.Hooks["SessionStart"]
}

func TestCodexHookAddAndRemove(t *testing.T) {
	home := t.TempDir()
	path := CodexHooksPath(home)
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(codexExisting), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	bin := "/opt/my tools/rex-restore"
	for i := 0; i < 2; i++ { // twice: no second entry
		if err := CodexHook(home, bin, false, &out); err != nil {
			t.Fatal(err)
		}
	}
	list := sessionStart(t, path)
	if len(list) != 2 {
		t.Fatalf("SessionStart has %d entries, want 2: %v", len(list), list)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `'/opt/my tools/rex-restore' report --agent codex`) || !strings.Contains(string(data), "direnv-load.sh") {
		t.Errorf("file:\n%s", data)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o644 {
		t.Errorf("mode changed to %v", st.Mode().Perm())
	}
	if _, err := os.Stat(path + ".rex-restore-backup"); err != nil {
		t.Error("no backup of the file as it was")
	}

	if err := CodexHook(home, bin, true, &out); err != nil {
		t.Fatal(err)
	}
	if list := sessionStart(t, path); len(list) != 1 {
		t.Fatalf("after removal SessionStart has %d entries, want 1", len(list))
	}
	data, _ = os.ReadFile(path)
	if strings.Contains(string(data), codexMark) {
		t.Errorf("the hook is still there:\n%s", data)
	}
}

func TestCodexHookCreatesTheFile(t *testing.T) {
	home := t.TempDir()
	if err := CodexHook(home, "/bin/rex-restore", true, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(CodexHooksPath(home)); !os.IsNotExist(err) {
		t.Fatal("removing from a missing file created it")
	}
	if err := CodexHook(home, "/bin/rex-restore", false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(CodexHooksPath(home))
	if strings.TrimSpace(string(data)) != CodexSnippet("/bin/rex-restore") {
		t.Errorf("new file:\n%s\nwant:\n%s", data, CodexSnippet("/bin/rex-restore"))
	}
}

func TestCodexHookLeavesWhatItDoesNotUnderstand(t *testing.T) {
	for name, content := range map[string]string{
		"not JSON":              "{ hooks: ",
		"hooks is a list":       `{"hooks": []}`,
		"SessionStart a string": `{"hooks": {"SessionStart": "x"}}`,
	} {
		home := t.TempDir()
		path := CodexHooksPath(home)
		os.MkdirAll(filepath.Dir(path), 0o700)
		os.WriteFile(path, []byte(content), 0o600)
		if err := CodexHook(home, "/bin/rex-restore", false, &bytes.Buffer{}); err == nil {
			t.Errorf("%s: no error", name)
		}
		if data, _ := os.ReadFile(path); string(data) != content {
			t.Errorf("%s: the file was changed", name)
		}
	}
	// A file managed elsewhere: untouched, and the entry is printed.
	home := t.TempDir()
	path := CodexHooksPath(home)
	os.MkdirAll(filepath.Dir(path), 0o700)
	target := filepath.Join(home, "managed.json")
	os.WriteFile(target, []byte(codexExisting), 0o444)
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := CodexHook(home, "/bin/rex-restore", false, &out); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(target); string(data) != codexExisting || !strings.Contains(out.String(), codexMark) {
		t.Errorf("managed file changed or no snippet printed: %s", out.String())
	}
	// An entry the user put other commands into is theirs.
	if isOurs(map[string]any{"hooks": []any{
		map[string]any{"type": "command", "command": "/bin/rex-restore " + codexMark},
		map[string]any{"type": "command", "command": "other"},
	}}) {
		t.Error("an entry with a second command was taken for rex-restore's own")
	}
}

// From a review.
func TestCodexHookKeepsTheFirstBackupAndTheFileAsItIs(t *testing.T) {
	home := t.TempDir()
	path := CodexHooksPath(home)
	os.MkdirAll(filepath.Dir(path), 0o700)
	orig := `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "a && b < c"}]}]}, "n": 12345678901234567890}` + "\n"
	os.WriteFile(path, []byte(orig), 0o644)
	var out bytes.Buffer
	for i := 0; i < 2; i++ {
		if err := CodexHook(home, "/bin/rex-restore", false, &out); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(out.String(), "added"); n != 1 || !strings.Contains(out.String(), "already") {
		t.Errorf("messages: %q", out.String())
	}
	backup, _ := os.ReadFile(path + ".rex-restore-backup")
	if string(backup) != orig {
		t.Errorf("the backup is not the file as it was:\n%s", backup)
	}
	data, _ := os.ReadFile(path)
	for _, want := range []string{"12345678901234567890", "a && b < c"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("%q was changed:\n%s", want, data)
		}
	}
	// Another place for the binary: the entry is replaced, not doubled, and
	// the backup stays the first one.
	out.Reset()
	if err := CodexHook(home, "/new/rex-restore", false, &out); err != nil || !strings.Contains(out.String(), "updated") {
		t.Fatalf("%v %q", err, out.String())
	}
	data, _ = os.ReadFile(path)
	if strings.Count(string(data), codexMark) != 1 || !strings.Contains(string(data), "/new/rex-restore") {
		t.Errorf("after an update:\n%s", data)
	}
	if backup, _ := os.ReadFile(path + ".rex-restore-backup"); string(backup) != orig {
		t.Error("the backup was replaced")
	}
	CodexHook(home, "/new/rex-restore", true, &out)
	if backup, _ := os.ReadFile(path + ".rex-restore-backup"); string(backup) != orig {
		t.Error("removing the hook replaced the backup")
	}
}

func TestCodexHookRefusesWhatIsNotAnObject(t *testing.T) {
	for _, content := range []string{"null", "[]", `"x"`, "{} {}", "3"} {
		home := t.TempDir()
		path := CodexHooksPath(home)
		os.MkdirAll(filepath.Dir(path), 0o700)
		os.WriteFile(path, []byte(content), 0o600)
		if err := CodexHook(home, "/bin/rex-restore", false, &bytes.Buffer{}); err == nil {
			t.Errorf("%q was accepted", content)
		}
		if data, _ := os.ReadFile(path); string(data) != content {
			t.Errorf("%q was changed to %q", content, data)
		}
	}
}

func TestCodexHookSaysNothingAboutALinkWithoutTheEntry(t *testing.T) {
	home := t.TempDir()
	path := CodexHooksPath(home)
	os.MkdirAll(filepath.Dir(path), 0o700)
	target := filepath.Join(t.TempDir(), "hooks.json")
	os.WriteFile(target, []byte("{}"), 0o600)
	if err := os.Symlink(target, path); err != nil {
		t.Skip(err)
	}
	var out bytes.Buffer
	if err := CodexHook(home, "/bin/rex-restore", true, &out); err != nil || out.Len() != 0 {
		t.Errorf("%v %q", err, out.String())
	}
	os.WriteFile(target, []byte(CodexSnippet("/bin/rex-restore")), 0o600)
	if err := CodexHook(home, "/bin/rex-restore", true, &out); err != nil || !strings.Contains(out.String(), "remove the entry") {
		t.Errorf("%v %q", err, out.String())
	}
}

// From a review: install, uninstall, install. The second install finds no
// entry of rex-restore's, and must still not replace the backup with the file
// rex-restore itself rewrote.
func TestCodexHookBackupSurvivesAReinstall(t *testing.T) {
	home := t.TempDir()
	path := CodexHooksPath(home)
	os.MkdirAll(filepath.Dir(path), 0o700)
	os.WriteFile(path, []byte(codexExisting), 0o644)
	var out bytes.Buffer
	for _, remove := range []bool{false, true, false} {
		if err := CodexHook(home, "/bin/rex-restore", remove, &out); err != nil {
			t.Fatal(err)
		}
	}
	if backup, _ := os.ReadFile(path + ".rex-restore-backup"); string(backup) != codexExisting {
		t.Errorf("the backup is not the file as the user wrote it:\n%s", backup)
	}
}

// From a review: what the user adds to rex-restore's entry stays through an
// update, where only the command changes, and is not lost with a removal.
func TestCodexHookKeepsWhatTheUserAddedToItsEntry(t *testing.T) {
	home := t.TempDir()
	path := CodexHooksPath(home)
	os.MkdirAll(filepath.Dir(path), 0o700)
	edited := `{"hooks": {"SessionStart": [
  {"matcher": "startup|resume", "hooks": [{"type": "command", "command": "'/old/rex-restore' report --agent codex", "timeout": 5}]},
  {"hooks": [{"type": "command", "command": "after"}]}
]}}` + "\n"
	os.WriteFile(path, []byte(edited), 0o644)
	var out bytes.Buffer
	if err := CodexHook(home, "/new/rex-restore", false, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "updated") {
		t.Errorf("message: %q", out.String())
	}
	var doc struct {
		Hooks struct {
			SessionStart []struct {
				Matcher string
				Hooks   []struct {
					Command string
					Timeout int
				}
			}
		}
	}
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	ss := doc.Hooks.SessionStart
	if len(ss) != 2 || ss[0].Matcher != "startup|resume" || ss[0].Hooks[0].Timeout != 5 ||
		ss[0].Hooks[0].Command != CodexCommand("/new/rex-restore") || ss[1].Hooks[0].Command != "after" {
		t.Errorf("after the update:\n%s", data)
	}
	if bin, found := CodexHookBinary(home); !found || bin != "/new/rex-restore" {
		t.Errorf("CodexHookBinary = %q, %v", bin, found)
	}
	// Removal takes the settings with the entry, and keeps the file as it was.
	before, _ := os.ReadFile(path)
	out.Reset()
	if err := CodexHook(home, "/new/rex-restore", true, &out); err != nil {
		t.Fatal(err)
	}
	if kept, _ := os.ReadFile(path + ".rex-restore-removed"); string(kept) != string(before) || !strings.Contains(out.String(), ".rex-restore-removed") {
		t.Errorf("the file as it was before the removal was not kept; message %q", out.String())
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "rex-restore") || !strings.Contains(string(data), "after") {
		t.Errorf("after the removal:\n%s", data)
	}
}

// From a review: a file rex-restore itself wrote is never the backup. It would
// keep the user's real file from being backed up later.
func TestCodexHookBackupIsNeverRexRestoresOwnFile(t *testing.T) {
	home := t.TempDir()
	path := CodexHooksPath(home)
	var out bytes.Buffer
	// No file at first: rex-restore creates it. Then the path changes, then
	// the hook is removed.
	for _, step := range []struct {
		bin    string
		remove bool
	}{{"/a/rex-restore", false}, {"/b/rex-restore", false}, {"/b/rex-restore", true}} {
		if err := CodexHook(home, step.bin, step.remove, &out); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(path + ".rex-restore-backup"); err == nil {
			t.Fatalf("a backup was made of a file rex-restore wrote:\n%s", data)
		}
	}
	// The user now writes hooks of their own; the next install backs
	// those up.
	os.WriteFile(path, []byte(codexExisting), 0o644)
	if err := CodexHook(home, "/b/rex-restore", false, &out); err != nil {
		t.Fatal(err)
	}
	if backup, _ := os.ReadFile(path + ".rex-restore-backup"); string(backup) != codexExisting {
		t.Errorf("the backup is not the user's file:\n%s", backup)
	}
}

// From a review: a second entry of rex-restore's goes at an install; if the user
// had added to it, the file as it was is kept. And a command the user wrote
// more into is theirs: it is left as it is, and kept at a removal.
func TestCodexHookKeepsWhatGoesWithALeftoverOrAnEditedCommand(t *testing.T) {
	home := t.TempDir()
	path := CodexHooksPath(home)
	os.MkdirAll(filepath.Dir(path), 0o700)
	two := `{"hooks": {"SessionStart": [
  {"hooks": [{"type": "command", "command": "'/old/rex-restore' report --agent codex"}]},
  {"matcher": "resume", "hooks": [{"type": "command", "command": "'/old/rex-restore' report --agent codex", "timeout": 9}]}
]}}` + "\n"
	os.WriteFile(path, []byte(two), 0o644)
	var out bytes.Buffer
	if err := CodexHook(home, "/new/rex-restore", false, &out); err != nil {
		t.Fatal(err)
	}
	if kept, _ := os.ReadFile(path + ".rex-restore-removed"); string(kept) != two || !strings.Contains(out.String(), ".rex-restore-removed") {
		t.Errorf("the leftover's settings were not kept (%q):\n%s", out.String(), kept)
	}
	if data, _ := os.ReadFile(path); strings.Count(string(data), "report --agent codex") != 1 {
		t.Errorf("want one entry:\n%s", data)
	}

	home = t.TempDir()
	path = CodexHooksPath(home)
	os.MkdirAll(filepath.Dir(path), 0o700)
	own := `{"hooks": {"SessionStart": [
  {"hooks": [{"type": "command", "command": "REXRESTORE_STATE_DIR=/x /old/rex-restore report --agent codex"}]}
]}}` + "\n"
	os.WriteFile(path, []byte(own), 0o644)
	out.Reset()
	if err := CodexHook(home, "/new/rex-restore", false, &out); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != own {
		t.Errorf("a command the user had written more into was changed:\n%s", data)
	}
	if err := CodexHook(home, "/new/rex-restore", true, &out); err != nil {
		t.Fatal(err)
	}
	if kept, _ := os.ReadFile(path + ".rex-restore-removed"); string(kept) != own {
		t.Errorf("the edited command was not kept at the removal:\n%s", kept)
	}
}

// From a review: nothing is reported as done before it is.
func TestCodexHookSaysNothingWhenItCannotWrite(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	home := t.TempDir()
	path := CodexHooksPath(home)
	os.MkdirAll(filepath.Dir(path), 0o700)
	edited := `{"hooks": {"SessionStart": [{"matcher": "x", "hooks": [{"type": "command", "command": "/a/rex-restore report --agent codex"}]}]}}` + "\n"
	os.WriteFile(path, []byte(edited), 0o644)
	os.Chmod(filepath.Dir(path), 0o500)
	defer os.Chmod(filepath.Dir(path), 0o700)
	var out bytes.Buffer
	if err := CodexHook(home, "/a/rex-restore", true, &out); err == nil {
		t.Fatal("no error from a directory that cannot be written")
	}
	if out.Len() != 0 {
		t.Errorf("said %q although nothing was written", out.String())
	}
	if data, _ := os.ReadFile(path); string(data) != edited {
		t.Errorf("the file changed:\n%s", data)
	}
}

// From a review: a file that holds rex-restore's entry but that the user has
// written into since (their own hooks, in their own order) is not rex-restore's
// own output. With no backup yet, it is kept before it is rewritten.
func TestCodexHookBacksUpAFileTheUserWroteIntoAfterTheInstall(t *testing.T) {
	home := t.TempDir()
	path := CodexHooksPath(home)
	var out bytes.Buffer
	if err := CodexHook(home, "/a/rex-restore", false, &out); err != nil {
		t.Fatal(err)
	}
	own, _ := os.ReadFile(path)
	edited := "{\"zeta\": 1,\n" + strings.TrimPrefix(string(own), "{")
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CodexHook(home, "/b/rex-restore", false, &out); err != nil {
		t.Fatal(err)
	}
	if backup, _ := os.ReadFile(path + ".rex-restore-backup"); string(backup) != edited {
		t.Errorf("the file as the user left it was not kept:\n%s", backup)
	}
	if now, _ := os.ReadFile(path); !strings.Contains(string(now), "/b/rex-restore") || !strings.Contains(string(now), "zeta") {
		t.Errorf("after the update:\n%s", now)
	}
}
