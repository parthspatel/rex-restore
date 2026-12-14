# rex-restore

Bring back what [Rex](https://www.superlogical.com/rex) does not restore after its server
restarts: each pane's scrollback, and the program that was running in it.

Rex already restores sessions, tabs, panes, labels and working directories, and resumes agents
that report a session. After a restart, a crash or a reboot, rex-restore adds:

- **Scrollback.** Each pane shows its earlier output, with colours, above the first prompt.
- **The running command.** A command that was running when the server stopped is put back at the
  prompt for you to run with Enter. Kubernetes watchers and forwarders (`k9s`, `kubefwd`, `stern`,
  `kubectl port-forward`/`logs`/`proxy`) are started again by themselves. A named tmux or zellij
  session that is still alive (`tmux attach -t work`) is attached again without asking.
- **A fresh working directory**, recorded at every prompt.

Saving is automatic. A finished command is saved about 0.3 s after its prompt returns. A command
that is still running is saved about once a second, so a crash loses one to two seconds of its
output.

Tested with Rex 1.0.1 (API revision 31) on macOS with zsh. See [Limits](#limits).

## Install

### With Nix and Home Manager

```nix
# flake inputs
inputs.rex-restore.url = "path:/path/to/rex-restore";

# Home Manager configuration
imports = [ inputs.rex-restore.homeManagerModules.default ];
programs.rex-restore.enable = true;
```

This installs the package, loads the hook at the top of the generated `.zshrc` and `.bashrc`,
and runs the daemon as a launchd agent (a systemd user service on Linux). Options:
`enableZshIntegration`, `enableBashIntegration`, `daemon.enable`, `policy`, `package`.

The zsh integration uses `programs.zsh.initContent`, so it needs Home Manager 25.05 or later.
Use a `path:` input as shown while the repository has no commits: a `git+file:` input only
sees committed files.

### Without Nix

```sh
go build -o ~/.local/bin/rex-restore ./cmd/rex-restore
rex-restore install
```

`install` copies the hooks to `~/.local/share/rex-restore`, adds a marked block to the top of
`~/.zshrc` and `~/.bashrc`, and loads a launchd agent. An rc file that is a symlink is left alone,
and the lines to add are printed instead. `rex-restore uninstall` removes what `install` added (and
an rc file that `install` created, if nothing else is in it); `--purge` also deletes saved state.

Panes pick the hook up when their shell next starts. Check the setup with `rex-restore doctor`.

The project was called rexkeep before its first release. Nothing is read from that name: not
`REXKEEP_*` variables, not `~/.config/rexkeep`, not state saved under it. If a build with the old
name was ever installed, run its `rexkeep uninstall` first: `rex-restore install` does not see
what that one added.

## What happens to a running command

When the server stops under a running command, rex-restore looks the command up in a policy:

| Class | After the restart | Built-in for |
| --- | --- | --- |
| `prefill` | The command is at the prompt, not run | Everything not listed below |
| `reattach` | Attached again if the command named a session and it still exists, otherwise prefilled | `tmux`, `zellij` |
| `resume` | Left to Rex's Program Resume. If Rex does not bring the program back, `claude --continue`, `codex resume --last` or `opencode --continue` is put at the prompt, never run | `claude`, `codex`, `opencode`, `pi`, `gemini`, `copilot`, `crush` |
| `none` | Scrollback only | `zed`, `code`, `cursor`, JetBrains launchers, `open`, `darwin-rebuild`, `home-manager switch`, `nixos-rebuild`, `rm`, `git push` |
| `auto` | Run again by itself after a 2-second wait that any key stops | `k9s`, `kubefwd`, `stern`, `kubectl port-forward`, `kubectl logs`, `kubectl proxy`; add more with your own rules |

A command that runs by itself is first shown at the prompt with "resuming in 2 s - any key
cancels". Enter runs it at once. Any other key stops it: an editing key (an arrow, Backspace,
Ctrl-C) leaves the command in the line, and a letter or digit starts your own line with it,
with the command one Up arrow away in the history.
`REXRESTORE_AUTO_DELAY` sets the seconds (0 for no wait). A command you stopped this way is
offered, not run, at the next restart too, until you have run something in that pane.

A command is run by itself only when something shows that the server went on for at least a
minute after the command started: the moment its pane lost the terminal, or a capture of the
pane by the daemon. This stops a loop in which a command brings the server down each time it
starts:

- If the server stopped within that minute, the command is only put at the prompt, with the
  reason under it, until a run of it lasts longer. A server stop is not traced to one pane, so
  every command started shortly before it is treated alike.
- If nothing shows how long the command ran (power loss, a killed shell, no daemon), it is
  treated the same way. This costs one Enter.
- A program that is slow to exit when its terminal goes away notes its end late. Where the
  daemon saw the server stop, that moment counts instead.
- If the server has started three times in five minutes, nothing is run by itself.

A command that was put at the prompt and not yet run is offered again after the next restart.
In a pane where Rex itself resumes a program, rex-restore's own command is not run.

Of a list such as `cd app && npm run dev`, the last command decides. `sudo`, `env`, `time` and
leading `VAR=value` words are skipped. Nothing is ever run by itself unless the line was one
plain command: `cd app && tmux attach -t work` and an `auto` rule matching part of a list are
only put at the prompt.

Your own rules go in `~/.config/rex-restore/policy` and win over the built-in ones:

```
auto just dev
prefill k9s
none kubectl get
resume nvim
```

Rules match the program and the words after it. Two things are seen through when matching:

- **Options before the subcommand**, for `kubectl` and `git`: `kubectl -n dev --context x
  port-forward …` matches `auto kubectl port-forward`, and `git -C repo push` matches
  `none git push`. An option rex-restore does not know stops this, and the line is put at the
  prompt. `rex-restore doctor` lists options of your kubectl that are not known.
- **Aliases** (zsh). The hook records the line as you typed it and as zsh expanded it, and a
  rule may match either: `k logs -f api` with `alias k=kubectl` runs again like
  `kubectl logs -f api`, and `gp` with `alias gp='git push'` is never offered again. What is
  put at the prompt or run is always the line you typed.

`none` and `resume` win wherever they match: in either form, in the middle of a list or a
pipeline (`git push && npm run dev` is not offered again), behind `sudo -u x`, `\rm` or
`'rm'`. For `auto` it is the other way round, and everything has to fit: the expanded form
must match an `auto` rule itself (with `alias kubectl=kubecolor`, add `auto kubecolor logs`),
and a wrapper option rex-restore does not know (`sudo --weird k9s`) makes the line a prefill.

A command that runs by itself is checked once more in the new shell: the line must still
expand to exactly what it expanded to when it was recorded. If an alias in it is gone, new or
changed, the line is put at the prompt with a note and not run. Shell functions are not looked
into: for a function `kl`, add a rule `auto kl`.

`rex-restore policy -- <command>` prints what a command would get;
`rex-restore policy --expanded '<expanded>' -- <command>` does so for an aliased line.

A rule may name a wrapper: `prefill sudo kubefwd` holds `sudo kubefwd …` back (with options between
the two as well, `sudo -E kubefwd …`) while plain `kubefwd` still runs by itself, and `none sudo`
never offers any `sudo` line again. A wrapper rule only ever makes a line more careful than the
program's own rule: `auto sudo` does not bring back `sudo rm …` or `sudo claude`. A rule that names
the wrapper alone says nothing about the program behind it either: to have `sudo kubefwd …` run by
itself, write `auto sudo kubefwd`. `none` rules are also looked for inside `sh -c '…'` (and
`--command`), `eval`, `env -S`, `$(…)` and backticks, three scripts deep; a line with more inside it
than that is not offered again. Text after a `#` word on a rule's line is a comment.

A command also does not run by itself when the pane is not as it was: its directory is gone,
or one of its variables could not be put back (see below). It is put at the prompt with the
reason, at this restart and the next.

### bash

bash 4.0 and later behaves like zsh: the command is put at the prompt or, for `auto`, run
after the wait, and any key during the wait stops it. Three things differ.

- **bash 3.2**, the `/bin/bash` of macOS, cannot put text at the prompt. The command is added
  to the history and named in a line above the prompt; the Up arrow brings it back. Nothing
  runs by itself.
- **Recording the running command** uses [bash-preexec](https://github.com/rcaloras/bash-preexec)
  when it is loaded, and a `DEBUG` trap otherwise. If something else has set a `DEBUG` trap
  (some prompt tools do, when bash-preexec is not there), rex-restore leaves it alone and no
  command is recorded: load bash-preexec to get both.
- **Aliases** are followed for the first word of a line only (and the word after an alias that
  ends in a blank), which is where bash expands them in a plain command. A line kept out of
  the history (a leading space with `HISTCONTROL=ignorespace`, `HISTIGNORE`) is not recorded.

Putting the command at the prompt asks the terminal for its status once, at the first prompt
(`ESC [ 5 n`); the answer is what tells bash's line editor to insert the text.

## Environment variables

A pane often differs from its neighbours only by a variable: `AWS_PROFILE=prod`, a
`KUBECONFIG` of its own. rex-restore gives a restored pane these back, before it puts a command at
the prompt or runs it:

`KUBECONFIG`, `HELM_KUBECONTEXT`, `HELM_NAMESPACE`, `AWS_PROFILE`, `AWS_DEFAULT_PROFILE`,
`AWS_REGION`, `AWS_DEFAULT_REGION`, `CLOUDSDK_ACTIVE_CONFIG_NAME`, `CLOUDSDK_CONFIG`,
`CLOUDSDK_CORE_ACCOUNT`, `CLOUDSDK_CORE_PROJECT`, `CLOUDSDK_COMPUTE_REGION`,
`CLOUDSDK_COMPUTE_ZONE`, `DOCKER_CONTEXT`.

- **More names** go in `~/.config/rex-restore/env`, one per line (Home Manager: `env`). Exact
  names only. `PATH`, `HOME`, `LANG`, `LC_*` and other names the shell depends on are refused,
  and so are names that look like credentials (`*TOKEN*`, `*SECRET*`, `*_KEY`, `*_URL`,
  `*_PAT`, …) and values with a password in an address: saved state is a plain file. A bad
  line is skipped and reported by `rex-restore doctor`; the rest of the file still counts.
- **Only what the pane changed is saved.** The values at the shell's first prompt are the
  baseline; a variable is saved while it differs from that. A value from `.zshrc` is not
  frozen into restored panes.
- **Unset counts too.** A variable `.zshrc` sets and the pane unset is unset again.
- **direnv keeps its own.** What is saved is the pane's value underneath whatever direnv has
  set for the current directory, and on restore direnv's value is not replaced. The one
  exception is a variable the pane itself had set over direnv's value: that value is set
  again once direnv has loaded, as it was.
- **A value is set, never run.** `$(…)` and backticks in a value stay text.
- **A value that is not saved** (a proxy address with a password in it, a value with a line
  break) cannot come back either. If the pane had given a variable such a value, the pane
  says so after the restart, and its command is not run by itself.
- **If a variable cannot come back** (a `KUBECONFIG` whose files are gone, a name the shell
  has made read-only), the pane says so in a dim line under the restored output, and its
  command is put at the prompt and is not run by itself, at this restart or the next: it
  could reach another cluster than before.
- **Python environments** are off by default. With `REXRESTORE_ACTIVATE_VENV=1` (Home Manager:
  `activateVenv`), a pane that had a virtual environment active gets it activated again by
  sourcing its `bin/activate`. Without it, such a pane's command is not run by itself.

Not covered: the current context of `kubectl config use-context` lives in the kubeconfig
file, which all panes share unless a pane has its own `KUBECONFIG`.

## Agents

rex-restore does not resume agents itself. Rex does, through Program Resume, for an agent that
tells it how to come back. rex-restore's part is to make that work, and to offer a way back when
it does not.

| Agent | Who reports it | What to do |
| --- | --- | --- |
| Claude Code | The hook `rex skill setup` installs | Make sure `rex` is on `PATH` (below) |
| Pi | Pi itself | Nothing |
| Codex | Nobody: Rex has a rule for Codex, but Codex does not report | `rex-restore install --codex-hook` (below) |
| OpenCode | Nobody. A public reporter plugin exists for OpenCode 2 | The prefill below, or the plugin |
| Neovim | Your own configuration | One of Rex's three recipes (below) |

**When Rex does not resume an agent**, rex-restore puts the agent's own way back at the prompt:
`claude --continue`, `codex resume --last` or `opencode --continue`, with a note. It is never
run by itself, and flags of the original line are not carried over. When Rex does resume the
agent, rex-restore sees the program start before the first prompt and offers nothing.

**`rex` must be on `PATH`.** Claude Code's hook runs `rex`. A system `zshenv` that sets `PATH`
outright, as nix-darwin's does, removes the directory Rex added, and the hook then fails
silently. The zsh hook puts `$REX_BIN_DIR` back for interactive shells (`REXRESTORE_NO_PATH=1`
stops it), and the Home Manager module adds the same line to `.zshenv`, which also covers
programs not started from a prompt (`fixPath = false` stops it). An agent that was already
running keeps the `PATH` it started with: restart it once. `rex-restore doctor` tests this and
lists the pane's resume records with Rex's verdict on each.

**Codex.** `rex-restore install --codex-hook` adds one `SessionStart` hook to `~/.codex/hooks.json`:
`rex-restore report --agent codex`. At the start of a session it tells Rex that `codex resume
<session id>` brings the session back, which Rex's own Codex rule trusts. Nothing else in the file
is changed, the file as it was before the first change is kept as `hooks.json.rex-restore-backup`
(written once, never overwritten), and `rex-restore uninstall --codex-hook` takes the hook out. If
you had added something to rex-restore's entry, installing again keeps it, and uninstalling saves
the entry as `hooks.json.rex-restore-removed`. The hook names rex-restore by the path it has on
`PATH`, so an upgrade does not break it; `rex-restore doctor` says so if the program it names is
gone. It reports only a Codex that is a conversation in the foreground of its pane, not `codex exec`
in a script or a server an editor starts. If the file is a symbolic link (managed by Home Manager,
say), it is left alone and the entry to add is printed. This has been tested with a stand-in for
Codex on a throwaway server, not with Codex itself; see `docs/spikes.md` for how to check it with
the real program.

**Other programs.** `rex-restore report --owner NAME -- COMMAND…`, run from inside the program
(a hook, a plugin, a wrapper), records COMMAND as the way to bring NAME back; `--clear` removes
the record. Rex runs a reported command only if one of its resume rules trusts it: see Rex's
documentation on resume rules.

**Neovim.** Rex's documentation has three recipes: a reporter plugin, an `autocmd` that runs
`:mksession` and reports `nvim -S <file>`, and a `detect` rule. Each needs a rule in
`~/.config/rex/init.lua`, which rex-restore does not edit. Add `resume nvim` to your policy so
rex-restore does not also put `nvim …` at the prompt.

**Know this about Claude Code:** Rex's rule resumes a session with
`--dangerously-skip-permissions` if the session was started with it.

While an agent is in the foreground its screen is not saved: a resumed agent redraws its own
transcript.

## Commands

| Command | What it does |
| --- | --- |
| `rex-restore status` | What is saved for each pane, and how old it is |
| `rex-restore doctor` | Checks the setup; changes nothing |
| `rex-restore snap [BLOCK]` | Saves one pane now (the hook runs this at every prompt) |
| `rex-restore daemon` | Saves panes with a running command; runs until stopped |
| `rex-restore policy [--expanded TEXT] -- CMD` | Prints the class and command a restore would use |
| `rex-restore install` / `uninstall` | Sets up or removes the hooks and the daemon |
| `rex-restore hook zsh\|bash` | Prints the hook |

Environment: `REXRESTORE_DISABLE=1` turns everything off, as does a file named `disabled` in the
state directory. `REXRESTORE_STATE_DIR`, `REXRESTORE_REX`, `REXRESTORE_SERVER` and
`REXRESTORE_POLICY` override paths. `REXRESTORE_LOG=debug` makes the daemon log each capture.
`REXRESTORE_AUTO_DELAY` and `REXRESTORE_MIN_UPTIME` (seconds, default 2 and 60) set the wait before
a command runs by itself and how long the server must outlive a command's start for it to do so.
`REXRESTORE_MAX_STARTS` (default 3) is how many server starts within five minutes stop every command
from running by itself. `REXRESTORE_TRANSPORT=cli` makes rex-restore run the `rex` command for every
question instead of using the server's socket.

State is kept in `~/Library/Application Support/rex-restore` on macOS and
`$XDG_STATE_HOME/rex-restore` elsewhere, one directory per pane, readable only by you.

## How it works

- The shell hook runs in each pane's outermost shell. At every prompt it records the directory
  and starts `rex-restore snap` in the background, which reads the pane's screen and scrollback from
  Rex, keeps text and colour only, and writes the last 4,000 lines.
- The daemon follows Rex's event stream. While a pane has a program in the foreground it saves
  that pane about once a second; a pane without a hook is saved every 15 seconds.
- Rex keeps a pane's ID across a restart and starts its shell again. When that shell finds saved
  state for its own pane, it prints it before the first prompt. The output is written to the
  terminal, never typed, so the shell does not run it and it does not enter the history.
- rex-restore talks to the server over its unix socket, the control connection that Rex's own
  clients use, pinned to API revision 31. The daemon holds one connection per server run for
  events and captures and starts no processes; `rex-restore snap` opens one for the time of a save.
  A server that is not on a local unix socket, or that cannot speak revision 31, is reached by
  running `rex` for each question, as is every server when `REXRESTORE_TRANSPORT=cli` is set.
  `rex-restore doctor` says which of the two is in use. A connection that gets no answer within
  five seconds, or falls far behind on events, is closed and opened again, and the panes are
  listed afresh; what the daemon knows about that server run is kept. If the socket is there
  and cannot be used, the daemon goes on through `rex` and tries the socket again now and
  then. `REX_SERVER` or `REXRESTORE_SERVER` may name the socket as `unix:///path` or as a plain
  absolute path.
- Of a long scrollback only the end is read: Rex says how long the whole is, and rex-restore asks
  for the last 600 kB of it. If cleaning leaves less of that than the limits allow (output
  full of links, say), it reads again from further back. What it read is checked against the
  length Rex gave; a capture that does not add up is dropped and the saved one stays.
- Panes that are in no window (detached) are saved like any other when the socket is in use.
  Over the `rex` command they are not seen until they are placed in a window again.
- rex-restore never creates, moves or closes anything in Rex, never starts a server, and never
  touches Rex's own saved state.

[docs/spikes.md](docs/spikes.md) has the measurements behind these choices.

## Development

```sh
go test -race ./...                      # unit tests
go test -tags e2e ./e2e -count=1         # crash tests on a throwaway Rex server
REXRESTORE_E2E_TRANSPORT=cli go test -tags e2e ./e2e -count=1   # the same, through the rex command
nix flake check path:.                   # unit tests, and the crash tests compile
nix run path:.#e2e                       # crash tests from the packaged binary
```

The crash tests start their own Rex server under `/tmp`, kill it and check what each pane shows
after the restart. They never talk to the server you are working in, and they print SKIP when
Rex is not installed.

## Limits

- **Saved scrollback is plain text on disk.** Anything that was on screen, including secrets, is
  in the state directory until the pane is closed.
- **Scrollback is the last 4,000 lines or 400 kB**, and only what Rex itself still holds, which
  is a few megabytes per pane at most.
- **Full-screen programs are not saved.** A pane showing vim, k9s or tmux keeps the scrollback
  from before the program started.
- **The old prompt line stays** above the "restored by rex-restore" divider.
- **Programs are not kept alive.** Their state is gone; only the command line comes back. Use
  tmux or zellij inside a pane for a program that must survive.
- **Colours are as they were.** Output keeps its original colours after a theme change.
- **Many busy panes save more slowly.** Two captures run at a time, each about 10 ms on the
  socket and 0.1 s through the `rex` command.
- **bash 3.2** gets the command in its history, not at the prompt. **fish and nushell** have no
  hook: their panes are saved every 15 seconds and nothing is replayed.
- **A pane started with a command** (`rex new x -- bash`) comes back, after a restart, with
  your login shell: that is how Rex 1.0.1 restores it. rex-restore restores into whichever shell
  starts there, if it has the hook.
- **Keys typed while the shell starts win.** If anything is already typed when the first prompt
  appears, the command is shown as a message under the prompt and is neither inserted nor run.
- **A Rex server started from inside tmux** hands `TMUX` to its panes, and the hook then stays
  out of them. `rex-restore doctor` says so when it is run in such a pane.
- **A newer Rex turns replay off** until rex-restore is tested with it, in case Rex then restores
  scrollback itself. Saving continues. `REXRESTORE_ALLOW_UNTESTED_API=1` overrides this.
- **Browser panes are not handled.** Rex has none of its own.
- **Linux is untested**, and `rex-restore install` sets up the daemon only on macOS.
