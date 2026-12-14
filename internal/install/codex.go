package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// codexMark is how rex-restore's entry in Codex's hooks file is recognised.
const codexMark = "report --agent codex"

// CodexHooksPath is Codex's hooks file.
func CodexHooksPath(home string) string { return filepath.Join(home, ".codex", "hooks.json") }

// CodexCommand is the hook command: it tells Rex, when a Codex session
// starts, how to bring that session back after a restart.
func CodexCommand(bin string) string { return shQuote(bin) + " " + codexMark }

// CodexSnippet is the entry to add by hand where the file is managed by
// something else.
func CodexSnippet(bin string) string {
	data, _ := json.MarshalIndent(map[string]any{"hooks": map[string]any{"SessionStart": []any{codexEntry(bin)}}}, "", "  ")
	return string(data)
}

func codexEntry(bin string) map[string]any {
	return map[string]any{"hooks": []any{map[string]any{"type": "command", "command": CodexCommand(bin)}}}
}

// CodexHook adds rex-restore's SessionStart hook to Codex's hooks file, or with
// remove set takes it out again. Everything else in the file is kept, though
// the file is written anew: its keys come out sorted and its layout changes,
// so the file as it was before rex-restore first changed it is kept beside it as
// hooks.json.rex-restore-backup.
//
// A file that is a symbolic link is managed by something else (Home Manager,
// a dotfiles tool) and is left alone; the entry to add is printed instead.
func CodexHook(home, bin string, remove bool, out io.Writer) error {
	path := CodexHooksPath(home)
	if st, err := os.Lstat(path); err == nil && st.Mode()&os.ModeSymlink != 0 {
		if !remove {
			fmt.Fprintf(out, "%s is a symbolic link and was not changed. Add this where the file is managed:\n%s\n", path, CodexSnippet(bin))
			return nil
		}
		// Say so only if the entry is there to be removed.
		if data, err := os.ReadFile(path); err == nil {
			if doc, err := decode(data); err == nil {
				hooks, _ := doc["hooks"].(map[string]any)
				list, _ := hooks["SessionStart"].([]any)
				for _, e := range list {
					if isOurs(e) {
						fmt.Fprintf(out, "%s is a symbolic link and was not changed; remove the entry containing %q where the file is managed.\n", path, codexMark)
						break
					}
				}
			}
		}
		return nil
	}
	doc := map[string]any{}
	orig, err := os.ReadFile(path)
	switch {
	case err == nil:
		if doc, err = decode(orig); err != nil {
			return fmt.Errorf("%s was not changed: %w", path, err)
		}
	case errors.Is(err, os.ErrNotExist):
		if remove {
			return nil
		}
	default:
		return err
	}
	// A file that reads exactly as rex-restore writes one is rex-restore's own
	// output, not the user's file as it was.
	own := false
	if orig != nil {
		if again, err := encode(doc); err == nil {
			own = bytes.Equal(again, orig)
		}
	}
	hooks, ok := doc["hooks"].(map[string]any)
	if !ok {
		if doc["hooks"] != nil {
			return fmt.Errorf("%s: \"hooks\" is not an object; the file was not changed", path)
		}
		hooks = map[string]any{}
	}
	list, ok := hooks["SessionStart"].([]any)
	if !ok && hooks["SessionStart"] != nil {
		return fmt.Errorf("%s: \"SessionStart\" is not a list; the file was not changed", path)
	}
	var kept []any
	// lost: an entry that goes carried something the user had added.
	had, same, lost := false, false, false
	for _, e := range list {
		if !isOurs(e) {
			kept = append(kept, e)
			continue
		}
		// The first of rex-restore's entries stays where it is, with whatever
		// the user has added to it (a matcher, a timeout); only its command
		// is set, and not even that if the user has written more into the
		// command itself. Any further one is a leftover and goes.
		if had || remove {
			had = true
			lost = lost || extended(e)
			continue
		}
		had = true
		if plain(command(e)) {
			same = command(e) == CodexCommand(bin)
			e.(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"] = CodexCommand(bin)
		} else if strings.Contains(command(e), bin) {
			same = true
		} else {
			// The user has written more into the command, and it names
			// another program than this one. It is theirs to change.
			fmt.Fprintf(out, "the SessionStart hook in %s was edited by hand and does not run %s; it was not changed. Its command should be:\n  %s\n", path, bin, CodexCommand(bin))
			return nil
		}
		kept = append(kept, e)
	}
	// What is said is said once the files are written.
	var said []string
	switch {
	case remove && !had:
		return nil
	case remove:
		said = append(said, fmt.Sprintf("removed the hook from %s", path))
	case same && len(kept) == len(list):
		fmt.Fprintf(out, "the SessionStart hook is already in %s\n", path)
		return nil
	case had:
		said = append(said, fmt.Sprintf("updated the SessionStart hook in %s", path))
	default:
		kept = append(kept, codexEntry(bin))
		said = append(said, fmt.Sprintf("added a SessionStart hook to %s (new Codex sessions report themselves to Rex)", path))
	}
	if kept == nil {
		kept = []any{}
	}
	hooks["SessionStart"] = kept
	doc["hooks"] = hooks
	text, err := encode(doc)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if orig != nil {
		if st, err := os.Stat(path); err == nil {
			mode = st.Mode().Perm()
		}
		// The backup is the file as it was before rex-restore first touched
		// it. No later run replaces it: not one that finds rex-restore's entry
		// in the file, and not one after the entry was removed, when the
		// file is already one rex-restore has written.
		// Nor is a file that holds rex-restore's entry and reads as rex-restore
		// wrote it ever the backup: that is not the user's file as it
		// was. One the user has written into since is kept.
		backup := path + ".rex-restore-backup"
		if _, err := os.Lstat(backup); errors.Is(err, os.ErrNotExist) && !(had && own) {
			if err := writeKeepingMode(backup, orig, mode); err != nil {
				return err
			}
		}
	} else if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := writeKeepingMode(path, text, mode); err != nil {
		return err
	}
	if lost {
		// Settings of the user's go with the entry. Keep the file as it
		// was, so they are not gone for good.
		// Under a name that is free: an earlier copy is not replaced.
		before := path + ".rex-restore-removed"
		for n := 2; n < 100; n++ {
			if _, err := os.Lstat(before); errors.Is(err, os.ErrNotExist) {
				break
			}
			before = fmt.Sprintf("%s.rex-restore-removed.%d", path, n)
		}
		if _, err := os.Lstat(before); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s was changed, but the file as it was could not be kept: no free name beside it (%s exists)", path, before)
		}
		// After the file itself: a copy beside a file that did not change
		// would explain nothing.
		if err := writeKeepingMode(before, orig, 0o600); err != nil {
			return fmt.Errorf("%s was changed, but the file as it was could not be kept: %w", path, err)
		}
		said = append(said, fmt.Sprintf("an entry that was removed had settings added to it; the file as it was is in %s", before))
	}
	for _, line := range said {
		fmt.Fprintln(out, line)
	}
	return nil
}

// encode writes a hooks file the way rex-restore does.
func encode(doc map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// plain reports whether a command isOurs has accepted is the one rex-restore
// writes: one word, the program, before the arguments. Anything more in
// front (a variable, a wrapper) is the user's.
func plain(cmd string) bool {
	prog := strings.TrimSuffix(cmd, " "+codexMark)
	if !strings.ContainsAny(prog, " \t") {
		return true
	}
	// One word in single quotes, as shQuote writes it: a quote inside is
	// written '\''.
	if len(prog) < 2 || prog[0] != '\'' || prog[len(prog)-1] != '\'' {
		return false
	}
	return !strings.Contains(strings.ReplaceAll(prog[1:len(prog)-1], `'\''`, ""), "'")
}

// decode reads a hooks file, which has to be one JSON object. Numbers are
// kept as they are written, whatever their size.
func decode(data []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("not valid JSON: %w", err)
	}
	if dec.More() {
		return nil, errors.New("more than one JSON value")
	}
	doc, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("not a JSON object")
	}
	return doc, nil
}

// command returns the command of an entry isOurs has accepted.
func command(entry any) string {
	c := entry.(map[string]any)["hooks"].([]any)[0].(map[string]any)
	cmd, _ := c["command"].(string)
	return cmd
}

// isOurs reports whether a SessionStart entry holds rex-restore's command and
// nothing else. An entry the user extended with other commands is theirs.
func isOurs(entry any) bool {
	e, ok := entry.(map[string]any)
	if !ok {
		return false
	}
	cmds, ok := e["hooks"].([]any)
	if !ok || len(cmds) != 1 {
		return false
	}
	c, ok := cmds[0].(map[string]any)
	if !ok {
		return false
	}
	cmd, _ := c["command"].(string)
	return strings.HasSuffix(cmd, " "+codexMark)
}

// extended reports whether an entry isOurs has accepted carries anything the
// user added: a key of the entry besides "hooks", or of the command besides
// "type" and "command".
func extended(entry any) bool {
	e := entry.(map[string]any)
	if len(e) != 1 || !plain(command(entry)) {
		return true
	}
	for k := range e["hooks"].([]any)[0].(map[string]any) {
		if k != "type" && k != "command" {
			return true
		}
	}
	return false
}

// CodexHookBinary returns the program rex-restore's entry in Codex's hooks file
// runs, and whether there is such an entry.
func CodexHookBinary(home string) (bin string, found bool) {
	data, err := os.ReadFile(CodexHooksPath(home))
	if err != nil {
		return "", false
	}
	doc, err := decode(data)
	if err != nil {
		return "", false
	}
	hooks, _ := doc["hooks"].(map[string]any)
	list, _ := hooks["SessionStart"].([]any)
	for _, e := range list {
		if isOurs(e) {
			bin = strings.TrimSuffix(command(e), " "+codexMark)
			if len(bin) >= 2 && bin[0] == '\'' && bin[len(bin)-1] == '\'' {
				bin = strings.ReplaceAll(bin[1:len(bin)-1], `'\''`, "'")
			}
			return bin, true
		}
	}
	return "", false
}
