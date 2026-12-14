# M0 spikes

(The project was called rexkeep when these notes were written. Names in them, also in commands
and paths that were run at the time, have been changed to rex-restore.)

Run 2026-12-13 against a throwaway server (Rex 1.0.1, API revision 31, macOS arm64):

```sh
rex server run --listen unix:///tmp/rex-restore-spike/s.sock \
  --state-dir /tmp/rex-restore-spike/state --config /tmp/rex-restore-spike/init.lua
```

started with `ZDOTDIR` pointing at a test `.zshrc` that logs what each pane's shell sees.
Every client call used `--autostart=false -S unix:///tmp/rex-restore-spike/s.sock`.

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
kept `rex` on `PATH`. The rex-restore hook now appends `$REX_BIN_DIR` to `PATH` when it is missing.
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
The fixes: replay moved from shell code into `rex-restore replay` (package `internal/replay`, under
a lock, marker written before printing); the daemon waits for a pane's shell to replay before it
captures; the command is put at the prompt from a one-shot `zle-line-init` widget and only if
nothing is typed; `auto` and `reattach` apply to one plain command only; tmux attach needs a named
session and keeps `-L`/`-S`; nested shells are saved by the daemon; closed panes are deleted after a
grace period.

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
runs `rex-restore report --agent codex` as a child, the way a SessionStart hook would be run):

- Rex held one record: `command ["codex","resume","<id>"]`, `rule "codex"`, `trusted true`,
  `owner {name "codex", pid …}`, with the pane's directory.
- After `kill -9` and a restart, Rex ran `codex resume <id>` in the pane, the stand-in
  reported again, and rex-restore offered nothing (no countdown, nothing at the prompt after the
  program ended).
- A program named `opencode` that reports nothing was not resumed by Rex; rex-restore put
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
2. **Codex.** Add the entry `rex-restore install --codex-hook` would add (it prints it when
   `~/.codex/hooks.json` is a symbolic link) to a copy of the hooks file, start `codex`, and
   run the same `program_resume_records` call. Two things are unknown and decide whether this
   works: whether Codex passes `OSC7577_TOKEN` on to its hooks, and whether the hook has a
   terminal to write to (`rex-restore report` tries the terminal of the `codex` process first,
   then `/dev/tty`). `rex-restore report` prints nothing on success; run it by hand inside the
   hook's environment to see an error.
3. **Live server, reading only.** In a pane where an agent was started after `PATH` was
   fixed: `rex-restore doctor` lists the pane's resume records and Rex's verdict.

## v0.2: socket transport (2026-12-14)

Checked against a throwaway Rex 1.0.1 server (API revision 31) with rex-restore's own client:

- **The protocol is as documented** (`GET /llms.txt` on the socket). Connecting, the WebSocket
  upgrade and hello/welcome take 0.6–2.3 ms; a request takes 0.3–0.9 ms; `format` of a 2.7 MB
  pane with `max_bytes` takes 40–64 ms, which is the server's own work.
- **A connection attached to nothing is refused block calls** (`conflict: stream is not attached
  to session …`). `session.attach_all` makes every session usable without making the connection
  a viewer of any; with `event_scope: "all"` it also delivers block events.
- **An event's `payload` is, byte for byte, the line `rex events --all --json` prints**, and
  `server.status` and `session.list` have the fields rex-restore reads from `whoami --json` and
  `ls --json`. The socket client therefore sits behind the same three methods as the CLI one.
- **Detached blocks** (in no window) are missing from `session.view` and from
  `rex session inspect`, and present in `session.list_blocks` with `placement: "detached"`.
  `target.resolve` finds their session and block calls work. Detaching sends no `block_closed`.
  The socket transport lists blocks with `session.list_blocks`; the CLI transport does not see
  a detached pane.
- **Errors seen:** `not_found` for a block that does not exist and for a stored result that is
  gone, `session_not_found` for a wrong session. A `blob_read` at or past the end returns empty
  data with `eof: true`.
- **`blob_read` at an arbitrary offset** starts mid-line and can start inside an escape
  sequence (`[0m…`). The tail read drops everything up to the first line break.
- **A `blob_read` that starts inside a character** returns U+FFFD for each byte left of it
  (offset inside `é`: `"\ufffdllo"`), three bytes of text for one of output. **A reply always
  ends between two characters** (`max_bytes` 3 to 5 at a `✓` returns one `✓`), and returns at
  least one. A read from a character boundary to the end has exactly `total - offset` bytes.
  The tail read therefore moves a start that shows U+FFFD forward a byte at a time, and
  checks the length at the end.
- **`rex` takes a plain absolute path** for a unix socket, in `-S` and in `REX_SERVER`, and
  reports it as `unix://…`.
- **`max_bytes` counts the JSON-encoded size**, where an ESC is six bytes, so a tail read can
  stop short of the end; the read goes on until `eof`.

Measured with 20 panes, 15 idle with 3,000 lines each and 5 running a loop that prints five
lines a second, over 30 s, daemon at its default settings:

| | socket | `rex` command |
| --- | --- | --- |
| Captures of each busy pane | 28–29 | 26–27 |
| Capture time, median / 90th / max | 9.5 / 24 / 55 ms | 103 / 126 / 153 ms |
| Daemon CPU (without its children) | 0.9 s | 1.2 s |
| Server CPU | 2.0 s | 4.4 s |
| Child processes of the daemon at once | 0 | up to 3 |

A save from the prompt (`rex-restore snap`) of the 2.7 MB pane took 0.11 s on the socket and 0.21 s
through the command, and wrote the same bytes. Concurrency stays at two captures at a time:
with five busy panes each is still saved once a second.

The end-to-end suite passes on both transports (`REXRESTORE_E2E_TRANSPORT=cli` for the command),
including the loss-window case, and on the socket checks that the daemon has no child process.

Not checked: a server that speaks a newer revision than 31 (the hello asks for 31 exactly; such
a server translates, and replay stays off as before), a server reached over TCP or Tailscale
(the `rex` command is used), and Linux, where Rex's default socket path is not known to rex-restore
and the socket is used only when `REX_SERVER` or `REXRESTORE_SERVER` names it.

### After the reviews of phases 5 and 6 (2026-12-14)

Two review runs (24 and 14 findings, all but two confirmed) were worked through; each fix has a
test, and the bash cases were checked to fail against the hook as it was. Running the
end-to-end suite on the fixes found two more things, which unit and pty tests could not:

- **zsh: clearing the message and setting a new one in the same widget** (`zle -M ''`, then a
  changed `BUFFER`, then `zle -M text`) left the prompt drawn one row too high on the real
  screen, over the divider. The pty driver reads the byte stream, not the screen, and passed.
  The hook now sets the one message.
- **A server that is back within a tenth of a second** is up before the old shell has noted
  its end, so that note does not count, and a full-screen program (tmux) leaves no capture
  after its start either: the guard then held a session that had run for a long time. Where
  the daemon noted when the server went away, that time now ends the command's life.

`TestCountdownKeys` case `direnv-same` failed once while a review run kept the machine busy
and passed in every run since: a timing limit in the driver, not seen again.

A third review, of the fixes themselves, had 33 findings (30 confirmed), all worked through
with tests. The ones that changed behaviour:

- **The note of the server's end now says when that run started**, and counts as the end of a
  command's life only for a command that started in that run. A pane that sat through a later
  run without being replayed could otherwise borrow that run's long life.
- **The daemon notes an end only when nothing listens on the socket** (or another run
  answers). A server that hangs, or a daemon that is being stopped, is not an end.
- **`none` rules are also found** in `env -S "…"`, `eval …`, `su -c`, and after `-c` in any
  letter order (`sh -ce`, `bash -c --`). The rest of a word after a substitution
  (`$(pwd):/code`, `${DIR}/open`) is no longer read as a command.
- **A rule that names a wrapper alone does not promote the program behind it**: `auto sudo`
  no longer runs `sudo kubectl delete …` by itself; `auto sudo kubefwd` is the way to say it.
- **A value set over direnv's is set at the first prompt**, after direnv, so that direnv does
  not take it for the value to put back on leaving the directory. In bash, direnv's hook is
  run first if it stands later in `PROMPT_COMMAND`.
- **zsh: the first Up arrow after a cancelled countdown** passed the command by, because
  `print -s` gives the new entry the number of the line being edited. The hook moves the
  editor on (`HISTNO++`). Seen in the pty driver once a case pressed Up before any Enter.

A last pass over those fixes (32 findings: 1 high, 9 medium, 22 low) was limited to what loses
state, runs or records the wrong command, breaks a prompt or stalls the daemon. The high and
the mediums are fixed, with the low ones that were a line or two.

The remaining low ones were taken up after that:

- The daemon notes, next to a pane's saved state (`live/run`), which server run it captured it
  in. The guard uses the note of a server's end only for that run; where the state names no
  run (a pane the daemon never captured while its command ran), the note must be of a run that
  had begun when the command started, and a later run's start cuts a late end stamp short.
- A note dated after the next server's start counts as that start, if it says when its own
  run began.
- `none` rules are looked for behind `--command`, `--session-command` and `--init-command`
  (also with `=`), `-S` anywhere in a bundle of `env` options, and `eval --`. A word `eval`
  that is an argument of another program is no longer read as the shell's.
- A leading assignment with a substitution in it (`PATH=$(pwd)/bin:$PATH git push`) is an
  assignment: the command after it is looked at.
- bash: direnv's hook, when rex-restore runs it early, runs where no local variable can take
  what an `.envrc` exports. It is also run early when a Python environment is to be put
  back, which then goes over direnv's; one that cannot be activated keeps the command from
  running by itself.
- bash: a repeated `cmd |& other` is recognised as the line that runs.
- A value that showed over direnv's at the shell's first prompt, before the pane did
  anything, is a startup file's doing and is not saved (`live/env_base_over`).
- The Codex hook file is backed up before a rewrite unless it reads exactly as rex-restore wrote
  it; the copy kept at a removal is written after the file itself.
- A call on the socket that is given up while it is being sent says so, instead of
  reporting a write that timed out.

A review of that round (15 findings: 1 high, 4 medium, 10 low; all confirmed, all fixed):

- High, and new in that round: state that named its run, with a note of a later run, no
  longer cut a late end stamp at all. Any note of a run that began after the command started
  cuts the stamp at that start, whoever's it is; only vouching needs the names to match.
- `restored/run` is replaced together with `running` when a run ends before its first
  capture. A note seen after the next server's start vouches only where the state names its
  run.
- Policy: assignments with substitutions behind `env`, `sudo` or `if`; braces inside a word
  (`logs/{app,db}/open`) no longer start commands; the words after a script file
  (`bash bench.sh -c 4 x`) and the options of the command `env` runs are not scripts;
  `fish -C`; `eval` behind `repeat` and `coproc`.
- bash: `set -u` no longer stops the prompt function; a word that only begins with the
  letters of a keyword (`timeout`, `forever`) is not taken to hold the command that runs.
- A value over direnv's at the baseline is a startup file's only in a shell that starts a
  pane and takes the baseline at its first prompt (`REXRESTORE_FRESH`); after `exec zsh` it is
  the pane's, as before. A startup file's unsavable value over direnv's is not reported as
  lost.
- The address check looks at every element of a value and at `DOMAIN/user:password@host`.
- The Codex side copy never replaces an earlier one, also when ninety-nine exist.

A review of those fixes (13 findings: 5 medium, 8 low; all confirmed). Fixed: values of
`env` and shell options before a `-S` or `-c` (`env --unset X -S …`, `fish -d debug -c …`),
`eval` after a word that only looks like a shell (`SHELL=/bin/bash eval …`), assignments
behind a wrapper's option value (`sudo -u deploy A=$(…) cmd`), the command behind `repeat N`
and `coproc`, a brace expansion that starts its word, image digests and directory lists
taken for addresses with a password, and `for((` and the like in bash.

A last pass over that (8 findings: 3 medium, 5 low). Fixed: an `env` option with its value
attached before `-S` (`env -uTMP -S …`), env's `-L` and `-U`, the rest of a word after a
nested substitution (`$(dirname $(pwd))/code`), and the address check, which had been
narrowed too far: a domain with a dot, a password that starts with a slash and a `sha256:`
that is no digest are refused again, while directory lists and images with a full digest
pass. The late-note rule was taken back to the cautious side (below).

After the rename, a review of the last two commits (15 findings, 13 confirmed). The check that
keeps `user:password@host` out of the saved environment had been patched three times, too
strict and too loose in turn; it is now one rule on the careful side: a colon with an `@`
anywhere after it is refused, except in an element with a scheme, a list of directories whose
every entry is a path, and the digest of an image. A list with a bare relative entry
(`bin:/opt/python@3.12/bin`) is refused with it, and said to be lost. Also fixed: the rest of a
word after a nested substitution is still the program where that word is the program
(`$(dirname $(which git))/git push`); the bash countdown leaves the command out where the pane
is too narrow, and allows for wide characters; the hold message names the command again.

One more review, of that commit (12 findings, 11 confirmed), found eight ways around or past
the address rule, all from what it let through: elements were dropped before the look, so a
password with a comma or a blank hid behind a path-like piece or a scheme. Nothing is taken
out now. A value that is a list of directories and nothing else passes (an entry with an `@`
has to go on as a path does, `/opt/python@3/bin`), a digest that ends an image reference
passes, and any other colon with an `@` after it is refused: also a URL with an `@` in its
path, a value with two `user@host:path`, and a directory list behind an option
(`-cp .:/opt/openjdk@17/lib`). Those are said to be lost; the user sets them again. Also
fixed: an argument that begins with a nested substitution is no program, in quotes
(`tail -f "$(dirname $(pwd))/code"`) and after an earlier bracket on the line
(`tail -f $(pwd) $(dirname $(pwd))/open x`); the bash countdown asks for plain ASCII in the C
locale, where a range does not follow the locale's order.

Two more reviews of that fix found that each way of looking for "a program before this
word" opened something: words inside earlier brackets counted (`A=$(pwd) $(dirname $(which
git))/git push` was offered), then a bracket's placeholder, a line continuation, `timeout 5`,
`$SUDO`. The rule is now a narrow one. Each command's own words are kept apart from what its
brackets held, and a word is an argument only where its command begins, after leaders and
assignments, with a program that is written out and is no wrapper: `tail -f $(pwd)
$(dirname $(pwd))/open` is offered, and behind `sudo -n`, `caffeinate -i`, `timeout 5`,
`$SUDO`, a quote, a redirection or a continuation the next word is read as a possible
program. A subshell, a group and a case pattern begin a command. A quoted word with a
substitution in it is read as a line of its own again. Decisions were compared with the
commit before on some sixty lines: nothing that was refused there is offered, but for
arguments after an earlier bracket.

In a directory list an `@` now has to stand in a later part of a path than the first:
`/opt/homebrew/opt/openssl@3`, `~/.kube/admin@prod.yaml` and Go's `bar@v1.2.3` pass, and
`:/pw@redis.internal/0` does not.

Left as they are, known:

- For state that names no run, a note written in time by another server on the same state
  directory can vouch for a command's life (and so start it). Sharing one state directory
  between two servers is not supported; give each its own `REXRESTORE_STATE_DIR`.
- A pane's own end stamp is believed up to the next server's start where the daemon left no
  note: a program that ignored the hangup and ended a minute later looks like a server that
  lived that long.
- A note of another run that began after the command started cuts the pane's end stamp at
  that start, also when the state names its run. With two servers on one state directory
  that holds a command that did live long (one Enter, at each restart for which the other
  server's note is the latest).
- A note the daemon wrote after the next server was up vouches for no life, whether the
  state names its run or not: the end it could give is the new server's start, a time at
  which nobody saw the old one alive. After a restart faster than the daemon notices, a
  command that left no stamp of its own is held (one Enter).
- bash: a line kept out of the history is taken for the history's last line when that is a
  loop or the like and holds the command's text anywhere (` top` after
  `for ((;;)); do top -l1; done`). bash prints the command it runs with its own spacing, so
  the two are compared without blanks, and word ends are lost.
- A shell that replaces itself before its first prompt (`exec zsh` at the end of a startup
  file) takes its baseline as a shell that carries the pane's own exports: a startup file's
  value over direnv's is then saved as the pane's. Telling it from `exec zsh` typed in a
  pane whose hook was just installed needs something the older shell did not leave.
- A hook file from before `REXRESTORE_FRESH` with a newer binary: the same. The hook and the
  binary are installed together.
- A harmless line whose argument holds a nested substitution is not offered where it stands
  behind a wrapper or in quotes (`caffeinate -i tail -f ${LOG:-${HOME}}/open`,
  `tail -f "$(dirname $(pwd))/code"`) and what is left of the word ends in a name that is
  never offered.
- An address without a scheme, with an empty or path-like user and a password that begins
  with a slash and holds another (`/svc:/ab/cd@db.internal`), passes as a list of
  directories. So does `user:pw@sha256:` with 64 hex digits after it.
- `docker://registry:5000/org/app@sha256:…` is refused: a scheme, a port and an `@`.
- bash 3.2 with a read-only `LC_ALL` takes every command for a wide one (the countdown is
  not shown on 3.2).
- `time repeat 3 git push`: the command behind `repeat` is found only where `repeat` starts
  the command.
- A refused connection is taken for a server that is gone; a live server with a full accept
  queue refuses too. The cost is a note of an end that is too early, which can hold a command
  (never run one); the note is written again when the server does go.
- Two Rex servers that share a state directory: a pane the daemon never captured while its
  command ran is still judged by times alone.
- A word `sh`, `env` or `-c` that is an argument of some other program is read as if it
  started a script. That finds a command too many, never one too few.
- bash: a repeated line that ends in a comment may not be recognised as the line that runs,
  and is then not recorded.
- bash 3.2: a repeated `cmd |& other` is not recognised (the pattern needs bash 4).


