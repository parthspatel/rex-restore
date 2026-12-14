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
	bin := "/opt/my tools/rexkeep"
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
	if !strings.Contains(string(data), `'/opt/my tools/rexkeep' report --agent codex`) || !strings.Contains(string(data), "direnv-load.sh") {
		t.Errorf("file:\n%s", data)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o644 {
		t.Errorf("mode changed to %v", st.Mode().Perm())
	}
	if _, err := os.Stat(path + ".rexkeep-backup"); err != nil {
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
	if err := CodexHook(home, "/bin/rexkeep", true, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(CodexHooksPath(home)); !os.IsNotExist(err) {
		t.Fatal("removing from a missing file created it")
	}
	if err := CodexHook(home, "/bin/rexkeep", false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(CodexHooksPath(home))
	if strings.TrimSpace(string(data)) != CodexSnippet("/bin/rexkeep") {
		t.Errorf("new file:\n%s\nwant:\n%s", data, CodexSnippet("/bin/rexkeep"))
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
		if err := CodexHook(home, "/bin/rexkeep", false, &bytes.Buffer{}); err == nil {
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
	if err := CodexHook(home, "/bin/rexkeep", false, &out); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(target); string(data) != codexExisting || !strings.Contains(out.String(), codexMark) {
		t.Errorf("managed file changed or no snippet printed: %s", out.String())
	}
	// An entry the user put other commands into is theirs.
	if isOurs(map[string]any{"hooks": []any{
		map[string]any{"type": "command", "command": "/bin/rexkeep " + codexMark},
		map[string]any{"type": "command", "command": "other"},
	}}) {
		t.Error("an entry with a second command was taken for rexkeep's own")
	}
}
