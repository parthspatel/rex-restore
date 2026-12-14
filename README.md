# rexkeep

Bring back what [Rex](https://www.superlogical.com/rex) does not restore after its server
restarts: each pane's scrollback, and the program that was running in it.

Rex already restores sessions, tabs, panes, labels and working directories, and resumes agents
that report a session. After a restart, a crash or a reboot, rexkeep adds:

- **Scrollback.** Each pane shows its earlier output, with colours, above the first prompt.
- **The running command.** A command that was running when the server stopped is put back at
  the prompt for you to run with Enter. Kubernetes watchers and forwarders (`k9s`, `kubefwd`,
  `stern`, `kubectl port-forward`/`logs`/`proxy`) are started again by themselves. A named tmux or zellij session that is still alive
  (`tmux attach -t work`) is attached again without asking.
- **A fresh working directory**, recorded at every prompt.

Saving is automatic. A finished command is saved about 0.3 s after its prompt returns. A command
that is still running is saved about once a second, so a crash loses one to two seconds of its
output.

Tested with Rex 1.0.1 (API revision 31) on macOS with zsh. See [Limits](#limits).

## Install

### With Nix and Home Manager

```nix
# flake inputs
inputs.rexkeep.url = "path:/path/to/rexkeep";

# Home Manager configuration
imports = [ inputs.rexkeep.homeManagerModules.default ];
programs.rexkeep.enable = true;
```

This installs the package, loads the hook at the top of the generated `.zshrc` and `.bashrc`,
and runs the daemon as a launchd agent (a systemd user service on Linux). Options:
`enableZshIntegration`, `enableBashIntegration`, `daemon.enable`, `policy`, `package`.

The zsh integration uses `programs.zsh.initContent`, so it needs Home Manager 25.05 or later.
Use a `path:` input as shown while the repository has no commits: a `git+file:` input only
sees committed files.

### Without Nix

```sh
go build -o ~/.local/bin/rexkeep ./cmd/rexkeep
rexkeep install
```

`install` copies the hooks to `~/.local/share/rexkeep`, adds a marked block to the top of
`~/.zshrc` and `~/.bashrc`, and loads a launchd agent. An rc file that is a symlink is left
alone, and the lines to add are printed instead. `rexkeep uninstall` removes what `install` added (and an rc file that `install` created, if
nothing else is in it); `--purge` also deletes saved state.

Panes pick the hook up when their shell next starts. Check the setup with `rexkeep doctor`.

## What happens to a running command

When the server stops under a running command, rexkeep looks the command up in a policy:

| Class | After the restart | Built-in for |
| --- | --- | --- |
| `prefill` | The command is at the prompt, not run | Everything not listed below |
| `reattach` | Attached again if the command named a session and it still exists, otherwise prefilled | `tmux`, `zellij` |
| `resume` | Left to Rex's Program Resume | `claude`, `codex`, `opencode`, `pi`, `gemini`, `copilot`, `crush`, `vibe` |
| `none` | Scrollback only | `zed`, `code`, `cursor`, JetBrains launchers, `open`, `darwin-rebuild`, `home-manager switch`, `nixos-rebuild`, `rm`, `git push` |
| `auto` | Run again by itself after a 2-second wait that any key stops | `k9s`, `kubefwd`, `stern`, `kubectl port-forward`, `kubectl logs`, `kubectl proxy`; add more with your own rules |

A command that runs by itself is first shown at the prompt with "resuming in 2 s - any key
cancels". A key stops it and leaves the command in the line; Enter runs it at once.
`REXKEEP_AUTO_DELAY` sets the seconds (0 for no wait). A command you stopped this way is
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
- If the server has started three times in five minutes, nothing is run by itself.

A command that was put at the prompt and not yet run is offered again after the next restart.
In a pane where Rex itself resumes a program, rexkeep's own command is not run.

Of a list such as `cd app && npm run dev`, the last command decides. `sudo`, `env`, `time` and
leading `VAR=value` words are skipped. Nothing is ever run by itself unless the line was one
plain command: `cd app && tmux attach -t work` and an `auto` rule matching part of a list are
only put at the prompt.

Your own rules go in `~/.config/rexkeep/policy` and win over the built-in ones:

```
auto just dev
prefill k9s
none kubectl get
resume nvim
```

Rules match the program and the words after it. Two things are seen through when matching:

- **Options before the subcommand**, for `kubectl` and `git`: `kubectl -n dev --context x
  port-forward …` matches `auto kubectl port-forward`, and `git -C repo push` matches
  `none git push`. An option rexkeep does not know stops this, and the line is put at the
  prompt. `rexkeep doctor` lists options of your kubectl that are not known.
- **Aliases** (zsh). The hook records the line as you typed it and as zsh expanded it, and a
  rule may match either: `k logs -f api` with `alias k=kubectl` runs again like
  `kubectl logs -f api`, and `gp` with `alias gp='git push'` is never offered again. `none`
  and `resume` win whichever form they match. What is put at the prompt or run is always the
  line you typed.

A command that runs again because of what its alias stood for is checked once more in the new
shell: if the alias is gone or now expands to something else, the line is put at the prompt
with a note and not run. Shell functions are not looked into: for a function `kl`, add a rule
`auto kl`.

`rexkeep policy -- <command>` prints what a command would get;
`rexkeep policy --expanded '<expanded>' -- <command>` does so for an aliased line.

## Environment variables

A pane often differs from its neighbours only by a variable: `AWS_PROFILE=prod`, a
`KUBECONFIG` of its own. rexkeep gives a restored pane these back, before it puts a command at
the prompt or runs it:

`KUBECONFIG`, `HELM_KUBECONTEXT`, `HELM_NAMESPACE`, `AWS_PROFILE`, `AWS_DEFAULT_PROFILE`,
`AWS_REGION`, `AWS_DEFAULT_REGION`, `CLOUDSDK_ACTIVE_CONFIG_NAME`, `CLOUDSDK_CONFIG`,
`CLOUDSDK_CORE_ACCOUNT`, `CLOUDSDK_CORE_PROJECT`, `CLOUDSDK_COMPUTE_REGION`,
`CLOUDSDK_COMPUTE_ZONE`, `DOCKER_CONTEXT`.

- **More names** go in `~/.config/rexkeep/env`, one per line (Home Manager: `env`). Exact
  names only. `PATH`, `HOME` and other names the shell depends on are refused, and so are
  names that look like credentials (`*TOKEN*`, `*SECRET*`, `*_KEY`, …): saved state is a plain
  file.
- **Only what the pane changed is saved.** The values at the shell's first prompt are the
  baseline; a variable is saved while it differs from that. A value from `.zshrc` is not
  frozen into restored panes.
- **direnv keeps its own.** A value direnv has set for a directory is not saved, and is not
  replaced on restore.
- **A value is set, never run.** `$(…)` and backticks in a value stay text.
- **If a variable cannot come back** (a `KUBECONFIG` whose files are gone, a name the shell
  has made read-only), the pane's command is put at the prompt with the reason and is not run
  by itself: it could reach another cluster than before.
- **Python environments** are off by default. With `REXKEEP_ACTIVATE_VENV=1` (Home Manager:
  `activateVenv`), a pane that had a virtual environment active gets it activated again by
  sourcing its `bin/activate`. Without it, such a pane's command is not run by itself.

Not covered: the current context of `kubectl config use-context` lives in the kubeconfig
file, which all panes share unless a pane has its own `KUBECONFIG`.

## Agents

rexkeep does not resume agents. Rex does, through Program Resume, for agents that report their
session: Claude Code through the hook `rex skill setup` installs, Pi by itself. Rex has a rule
for Codex, but nothing reports a Codex session yet, so Codex is not resumed. The Claude Code
hook runs `rex`, so **`rex` must be on `PATH`** inside a pane. A system `zshenv` that sets `PATH`
outright, as nix-darwin's does, removes the directory Rex added, and the hook then fails
silently. The rexkeep hook puts `$REX_BIN_DIR` back on `PATH` (set `REXKEEP_NO_PATH=1` to stop
it), and `rexkeep doctor` reports whether `rex` is found.

For OpenCode and Neovim, use a reporter such as `opencode-osc7577` or `nvim-osc7577`, and add
`resume nvim` to your policy so rexkeep does not also prefill it.

While an agent is in the foreground its screen is not saved: a resumed agent redraws its own
transcript.

## Commands

| Command | What it does |
| --- | --- |
| `rexkeep status` | What is saved for each pane, and how old it is |
| `rexkeep doctor` | Checks the setup; changes nothing |
| `rexkeep snap [BLOCK]` | Saves one pane now (the hook runs this at every prompt) |
| `rexkeep daemon` | Saves panes with a running command; runs until stopped |
| `rexkeep policy [--expanded TEXT] -- CMD` | Prints the class and command a restore would use |
| `rexkeep install` / `uninstall` | Sets up or removes the hooks and the daemon |
| `rexkeep hook zsh\|bash` | Prints the hook |

Environment: `REXKEEP_DISABLE=1` turns everything off, as does a file named `disabled` in the
state directory. `REXKEEP_STATE_DIR`, `REXKEEP_REX`, `REXKEEP_SERVER` and `REXKEEP_POLICY`
override paths. `REXKEEP_LOG=debug` makes the daemon log each capture. `REXKEEP_AUTO_DELAY` and
`REXKEEP_MIN_UPTIME` (seconds, default 2 and 60) set the wait before a command runs by itself
and how long the server must outlive a command's start for it to do so.

State is kept in `~/Library/Application Support/rexkeep` on macOS and
`$XDG_STATE_HOME/rexkeep` elsewhere, one directory per pane, readable only by you.

## How it works

- The shell hook runs in each pane's outermost shell. At every prompt it records the directory
  and starts `rexkeep snap` in the background, which reads the pane's screen and scrollback from
  Rex, keeps text and colour only, and writes the last 4,000 lines.
- The daemon follows Rex's event stream. While a pane has a program in the foreground it saves
  that pane about once a second; a pane without a hook is saved every 15 seconds.
- Rex keeps a pane's ID across a restart and starts its shell again. When that shell finds saved
  state for its own pane, it prints it before the first prompt. The output is written to the
  terminal, never typed, so the shell does not run it and it does not enter the history.
- rexkeep never creates, moves or closes anything in Rex, never starts a server, and never
  touches Rex's own saved state.

[docs/spikes.md](docs/spikes.md) has the measurements behind these choices.

## Development

```sh
go test -race ./...                      # unit tests
go test -tags e2e ./e2e -count=1         # crash tests on a throwaway Rex server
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
- **The old prompt line stays** above the "restored by rexkeep" divider.
- **Programs are not kept alive.** Their state is gone; only the command line comes back. Use
  tmux or zellij inside a pane for a program that must survive.
- **Colours are as they were.** Output keeps its original colours after a theme change.
- **Many busy panes save more slowly.** Two captures run at a time, each about 0.1 s.
- **bash** gets replay and saving but no command at the prompt. **fish and nushell** have no
  hook: their panes are saved every 15 seconds and nothing is replayed.
- **Keys typed while the shell starts win.** If anything is already typed when the first prompt
  appears, the command is shown as a message under the prompt and is neither inserted nor run.
- **A Rex server started from inside tmux** hands `TMUX` to its panes, and the hook then stays
  out of them. `rexkeep doctor` says so when it is run in such a pane.
- **A newer Rex turns replay off** until rexkeep is tested with it, in case Rex then restores
  scrollback itself. Saving continues. `REXKEEP_ALLOW_UNTESTED_API=1` overrides this.
- **Browser panes are not handled.** Rex has none of its own.
- **Linux is untested**, and `rexkeep install` sets up the daemon only on macOS.
