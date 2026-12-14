# M0 spikes

Run 2026-12-13 against a throwaway server (Rex 1.0.1, API revision 31, macOS arm64):

```sh
rex server run --listen unix:///tmp/rexkeep-spike/s.sock \
  --state-dir /tmp/rexkeep-spike/state --config /tmp/rexkeep-spike/init.lua
```

started with `ZDOTDIR` pointing at a test `.zshrc` that logs what each pane's shell sees.
Every client call used `--autostart=false -S unix:///tmp/rexkeep-spike/s.sock`.

## Results

| # | Question | Answer |
|---|---|---|
| 1 | Are block IDs / `$REX_BLOCK` stable across a clean stop? | **Yes.** Session, window, split and block IDs identical; layout tree identical. |
| 1 | …and across `kill -9`? | **Yes.** Same IDs for all three blocks. |
| 2 | Does a restored pane's shell run its rc file with `REX_BLOCK` set, before the first prompt? | **Yes.** `REX_BLOCK`, `REX_BIN_DIR`, `OSC7577_TOKEN` are set. `REX_SESSION` is not. `REX_SERVER` was not set in panes of this non-app server. |
| 2 | Is rc output placed before the resume job of a resumed program? | **Open.** Needs a resumable program; deferred to M5. |
| 3 | Does layout survive `kill -9`? | **Yes**, including a split made ~1 s before the kill (`clean_shutdown=false` path). |
| 3 | Is the saved cwd stale after a crash? | **Not reproduced.** A `cd` ~1 s before the kill was restored. The plugin still records cwd itself (cheap, and the split may have forced the save). |
| – | Is scrollback restored by Rex? | **No.** Restored panes start empty apart from `Last login: …`. |
| 4 | `format` latency | 85 kB: 138 ms · 724 kB: 208 ms · full buffer: 207 ms. A bare CLI call costs 80–105 ms, so the server part is 30–110 ms. |
| 4 | Scrollback size | The buffer is bounded by memory, not bytes: 10 MB of short lines left `total = 866 689` bytes, but 30,000 coloured lines gave 2.0 MB and 48 MB of 120-byte coloured lines settled at 6.6 MB (measured later, for v0.2). A capture can therefore take several `blob_read` parts. |
| 4 | Without `max_bytes` | Fails with `too_large` (413) once the reply passes 1 048 576 bytes. `max_bytes` is required. |
| 4 | Blob files | Created only when the reply overflows (`id` set). Four files of ~217 kB were kept per terminal and rotated, so disk use is bounded. |
| 4 | Overflow shape | `max_bytes: 983040` returned the **head** (804 306 of 866 689 bytes) plus `id`. The tail must be read with `blob_read {id, offset}`. |
| 5 | What does `vt` + `unwrap` + `trim` contain? | Text, `\r\n` line ends, SGR (`ESC[…m`, 256-colour and truecolor) and cursor-forward `ESC[nC` in place of runs of spaces. No OSC seen. |
| 6 | Does `process_changed` fire at command start and end? | **Yes**, within ~60 ms of each. Payload has `generation`, `foreground {pid, name, path, invoked_path, argv0, cwd}` and `ancestors[]`. |
| – | Event envelope from `rex events --all --json` | `{type:"session_event", payload:{session_id, event:{type:"block_event", payload:{block_id, creator_name, name, payload}}}}` |
| – | Stopping `rex events` | Needs SIGINT; prints `Error: interrupted`. `alarm`+`exec` does not stop it. |
| – | Event noise | Every CLI call emits a `client_joined`/`client_left` pair to `--all` listeners. |

## Consequences for the design

- **Go.** In-place replay keyed on `$REX_BLOCK` works; no rebuild path is needed.
- 1 Hz polling of a busy pane is affordable (≤ ~210 ms per capture, bounded size).
- The "outermost shell" guard cannot use `SHLVL` (it was 2 in a top-level pane because the
  server inherited it). Use an exported marker variable instead.
- The sanitiser must keep SGR and handle `ESC[nC` (expand to spaces).
- Capture flow: one `format` call with `max_bytes`; if `id` is set, `blob_read` the remainder.
- The shell hook cannot rely on `REX_SERVER`; it falls back to the default endpoint.

## Open prerequisite on the live machine

Claude Code resume is not recording: `program_resume_records` for a live Claude pane returned
no records. The installed `SessionStart` hook runs bare `rex … || true`, and `rex` was not on
`PATH` inside that Claude session, although a fresh pane on the throwaway server did have Rex's
directory on `PATH`.

Cause: nix-darwin's `/etc/zshenv` sources `set-environment`, which sets `PATH` to a fixed list
(guarded by `__NIX_DARWIN_SET_ENVIRONMENT_DONE`) and so drops the directory Rex prepended. The
throwaway server inherited that guard from the shell that started it, which is why its panes
kept `rex` on `PATH`. The rexkeep hook now appends `$REX_BIN_DIR` to `PATH` when it is missing.
Whether Claude Code then records a resume session on the live machine is not yet verified.

`~/.zshrc` is a home-manager symlink, so the installer cannot edit it and the home-manager
module is required.

## Verification runs (same throwaway server, 2026-12-13)

| Milestone | Test | Result |
|---|---|---|
| M1 | `seq 1 5000`, clean stop, start | Last 4,000 lines and the divider shown before the first prompt; colours kept. `exec zsh` and a nested `zsh` replayed nothing. History held only typed commands. |
| M2 | `cd`, start `sleep 300`, `kill -9` within 2 s, start | Pane back in the new directory with its scrollback, printed once. Found and fixed: the hangup ran `precmd`, which erased the "running" marker. |
| M3 | Loop printing a timestamp every 0.2 s, `kill -9` | Kill at 17:21:56.1; last replayed line captured at 17:21:54.98: about 1.2 s lost. Daemon followed the new server in under 1 s and did not write before the shell replayed. |
| M3 | Five panes each running that loop, 20 s | 17 captures per pane (one per ~1.2 s). Capture time: median 99 ms, max 133 ms. CPU over the 20 s: daemon 0.64 s, Rex server 2.26 s. The `rex` processes spawned per capture were not measured. |
| M4 | `sleep 600` running, `kill -9`, start | Command at the prompt, not run. |
| M4 | `tmux -L … attach -t spike` running, `kill -9`, start | Pane attached to the session again by itself. |
| M4 | A function named `zed` running, `kill -9`, start | Scrollback only; nothing at the prompt. |
| M5 | Shell started with `rex` stripped from `PATH` | Hook put `$REX_BIN_DIR` back; `command -v rex` found it. |
| M5 | `/bin/bash` 3.2 with the bash hook | Saved state replayed once; directory and scrollback saved at the prompt. |
| M6 | `install` then `uninstall` in a scratch `HOME` | rc file restored byte for byte; plist passes `plutil -lint`. The launchd agent was not loaded. |

## After the code review (2026-12-13)

A six-agent review of the first version gave 30 findings (19 confirmed, 10 plausible, 1 refuted).
The fixes: replay moved from shell code into `rexkeep replay` (package `internal/replay`, under a
lock, marker written before printing); the daemon waits for a pane's shell to replay before it
captures; the command is put at the prompt from a one-shot `zle-line-init` widget and only if
nothing is typed; `auto` and `reattach` apply to one plain command only; tmux attach needs a named
session and keeps `-L`/`-S`; nested shells are saved by the daemon; closed panes are deleted
after a grace period.

Rerun on the throwaway server after the fixes, three panes, `kill -9` at 17:51:48:

| Pane | Result |
|---|---|
| `seq 1 300`, then `sleep 600` running | Scrollback and one divider; `sleep 600` at the prompt, not run; directory restored. `exec zsh` afterwards replayed nothing. |
| `tmux -L … attach -t spike` running | Attached again by itself. |
| Loop printing a timestamp every 0.2 s | Last replayed line stamped 17:51:48; the loop command at the prompt, not run. |
| State written by the first version (clean stop) | Replayed once by the new code. |

The first rerun failed for the two prompt cases: `autoload +X add-zle-hook-widget` returns 1
when the function is already loaded, so the widget was never registered. Fixed by dropping `+X`.
Daemon followed each new server in about 0.6 s. Unit tests pass (install, policy, replay,
sanitize); `nix build` of the package passes.

The bash hook was rechecked for saving only (directory and scrollback at the prompt). The Home
Manager module was evaluated in a throwaway configuration (hook first in the generated `.zshrc`,
launchd agent, policy file) but never activated.

Phase 5 (bash), 2026-12-14. Checked in a pseudo-terminal with `/bin/bash` 3.2.57 and bash
5.3.9 (`e2e/testdata/prompt.bash.zsh`, 12 and 36 cases), and in a pane of a throwaway Rex
server with both (`TestBash`). What was found on the way:

- A function bound with `bind -x` to the terminal's status reply (`ESC [ 0 n`) runs once the
  line editor reads, behind any type-ahead, and can set the line. It cannot run it: the reply
  is bound to a macro of two sequences, and the function rebinds the second, to `accept-line`
  or to the keys that stopped the wait. A binding changed inside the function applies to the
  rest of the macro (bash 5.3).
- `read -n 1` turns `ISIG` on again itself, so `stty -isig` does not keep Ctrl-C from ending
  the function; a temporary `INT` trap does.
- `trap -p DEBUG` prints nothing inside a function. The question is asked from an entry of
  `PROMPT_COMMAND`.
- BSD `chmod 600 -- FILE` fails ("--: No such file"): with the stock tools first on `PATH`,
  the v0.1 bash hook never saved the pane's directory. Found by running with
  `PATH=/usr/bin:/bin`.
- Rex starts the account's login shell in a pane whatever `SHELL` says, through `login`, with
  the real home directory; and a pane created with a command comes back with the login shell.
  The bash pane of the crash test is therefore a zsh whose startup file is `exec bash …`.
  A pane started with `--shell=none -- bash` ignores the hangup: bash and its child outlive
  the server.
- At a server death, bash in a pane is not ended by the hangup: its command is, and the
  prompt hook runs once more without a terminal, as in zsh. That is where the time is noted.
- zpty starts with echo off, and bash's line editor then draws nothing: `stty sane` first.

Not verified for bash: versions 4.0 to 5.2 (none here); the real bash-preexec (a stand-in with
the same contract was used); starship or another tool with its own `DEBUG` trap.

Not yet verified: activating the Home Manager module;
the order of rc output and Rex's resume job in a pane where Rex resumes an
agent; the 20-pane case; anything on the live server; Linux.


## v0.2: agents (2026-12-13)

Checked on a throwaway server with a stand-in for Codex (a native program named `codex` that
runs `rexkeep report --agent codex` as a child, the way a SessionStart hook would be run):

- Rex held one record: `command ["codex","resume","<id>"]`, `rule "codex"`, `trusted true`,
  `owner {name "codex", pid …}`, with the pane's directory.
- After `kill -9` and a restart, Rex ran `codex resume <id>` in the pane, the stand-in
  reported again, and rexkeep offered nothing (no countdown, nothing at the prompt after the
  program ended).
- A program named `opencode` that reports nothing was not resumed by Rex; rexkeep put
  `opencode --continue` at the prompt with a note and did not run it.

Both are in the end-to-end suite (`TestReporterMakesRexResumeAnAgent`,
`TestAgentRexDoesNotResume`). The report format is tested against the four examples of the
protocol specification, revision 0.6.

### Not checked: the real agents

No test starts Claude Code or Codex. To check them (about an hour, never on the live server's
panes that matter; the first two steps need a throwaway server started with
`rex --autostart=false -S unix:///tmp/<dir>/s.sock server run`):

1. **Claude Code.** In a pane of the throwaway server, with `rex` on `PATH`
   (`/bin/sh -c 'command -v rex'`), start `claude`. Run
   `rex -S … block call -b <block> program_resume_records '{}'`: expect one record, chosen
   and trusted. `kill -9` the server, start it again, and check that Claude Code comes back
   in that pane with the earlier scrollback above it. A prompt to the model is not needed.
2. **Codex.** Add the entry `rexkeep install --codex-hook` would add (it prints it when
   `~/.codex/hooks.json` is a symbolic link) to a copy of the hooks file, start `codex`, and
   run the same `program_resume_records` call. Two things are unknown and decide whether this
   works: whether Codex passes `OSC7577_TOKEN` on to its hooks, and whether the hook has a
   terminal to write to (`rexkeep report` tries the terminal of the `codex` process first,
   then `/dev/tty`). `rexkeep report` prints nothing on success; run it by hand inside the
   hook's environment to see an error.
3. **Live server, reading only.** In a pane where an agent was started after `PATH` was
   fixed: `rexkeep doctor` lists the pane's resume records and Rex's verdict.
