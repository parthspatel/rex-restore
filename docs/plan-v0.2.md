# rex-restore v0.2 plan

(Written when the project was called rexkeep; the names have been changed throughout.)

Status: phases 0–6 are built (2026-12-14), one commit each plus review fixes; phase 7 (browser
panes) and the fish hook are not built, by the owner's decision. What was verified and how is in
`docs/spikes.md`. Nothing is installed on the live machine. The text below is the plan as it
was written on 2026-12-13; it covers improvements 1–9 and 11 from the review of v0.1.
Improvement 10 (control over what is saved) is out of scope.

Basis: five research runs on throwaway Rex 1.0.1 servers (API revision 31), each re-checked by a
second agent. "Observed" below means seen on a throwaway server or in a local shell; "unverified"
means read from docs or source only. Nothing here was run against the live server.

## What the research changed

| Finding | Effect on the plan |
|---|---|
| Rex documents its client protocol (`GET /llms.txt` on the socket): a WebSocket at `/api/control`, JSON messages. A call on an open connection takes 0.3–30 ms against 40–135 ms through the CLI (observed). | Item 8 is a supported path, not reverse engineering. |
| A prefilled command the user has not run yet is **lost on the next restart** (observed). | New bug fix, phase 1. The crash-loop guard is useless without it. |
| A pending prefill/auto **fires later** when Rex itself resumed a program in that pane and the user quits it (observed). | New bug fix, phase 1. |
| A policy file with a syntax error drops the user's `prefill`/`none` rules and built-in `auto` rules still run (observed). | Bug fix, phase 0. |
| `block_closed` carries no `reason` at revision 31, so closed panes' state is never deleted before the 7-day sweep (observed). | Bug fix, phase 0. |
| Scrollback is not bounded at 1 MB: 2.0 MB and 6.6 MB captures were seen. | Correct `docs/spikes.md`; tail-only capture in phase 6. |
| Rex does **not** report Codex ("Rex ships a rule, but nothing reports yet"); the Codex hook from `rex skill setup` produces no resume record (observed with a stand-in). | README is wrong today. Item 6 gains a Codex reporter decision. |
| Order in a pane Rex resumes is fixed: rc file, `precmd`, `preexec`, program. Replay before Rex's job is safe (observed, zsh only). | Item 4's ordering question is closed for zsh. |
| direnv prepends its hook, so it always runs before rex-restore's prompt hook. | Environment restore must apply at source time, not at the first prompt. |
| zsh `preexec` gives the alias-expanded line for free. | Item 5 needs no expansion logic. One point is disputed: whether `$2` is cut short on long lines. Phase 2 starts by settling it. |
| The upstream `rexweb` pane script does not work on Rex 1.0.1 (needs `REX_SESSION`); fix unmerged. rexweb is not installed here. | Item 11 cannot be verified end to end today. |
| `nix build` probably runs unit tests for `cmd/rex-restore` only (`subPackages`). | Fix in phase 0. |

## Phases

Order: tests first, then what makes auto-run safe, then matching and environment, then agents,
other shells, speed, browser. Each phase ends with the e2e suite green on a throwaway server.

### Phase 0 — Test foundation and bug fixes (item 9)

Everything later depends on being able to rerun the crash test without doing it by hand.

1. **Daemon seams, no behaviour change.** A `Rex` interface in place of `*rexcli.Client`, an
   injected clock, and `schedule()` returning its picks. One commit, `go test -race`.
2. **Unit tests** for `internal/daemon`, `save`, `capture`, `state` with a shared fake
   (`internal/rextest`). Mutation check: removing the instance guard in `capture()` or the
   replay-pending wait in `captureOnce()` must fail a test.
3. **e2e suite** (`e2e/`, build tag `e2e`, standard library only). Starts a throwaway server in
   `/tmp`, creates panes with `rex new`/`split`/`send`/`send-key`, kills, restarts, asserts with
   polling. First cases, all already reproduced by hand: replay once, cwd, prefill not run,
   auto-run runs, `exec zsh` no replay, hookless pane saved by the daemon. tmux reattach behind
   "tmux on PATH", run three times before it is trusted. Loss window asserted against the
   daemon's last capture time, with wall-clock time logged only.
4. **Harness safety rules** (see "Safety rules for tests").
5. **Nix:** `checkPhase` runs `go test ./...`; a check that compiles the e2e package;
   `nix run .#e2e` to run it where Rex is installed (it prints SKIP elsewhere).
6. **Bug fixes found by the research:**
   - Broken policy file: cap the result at prefill (`none`/`resume` stay).
   - `block_closed` without a reason: treat as closed after `CloseGrace`.
   - Hook-written files are mode 0644; make them 0600 (`umask 077` in `_rex_restore_put`).
   - `docs/spikes.md`: scrollback size, Codex, clean stop sends no `block_closed`.
   - README: Codex is not resumed by Rex today; `vibe` has no Rex rule.

Accept: `go test -race ./...` and `go test -tags e2e ./e2e -count=3` pass; `nix flake check`
shows every package's tests.

### Phase 1 — Safe auto-run (items 2, 3, and two new bugs)

1. **Carry an un-run command forward.** `rex-restore replay` writes the typed line to
   `blocks/<id>/pending` when it emits prefill or auto; the hook removes it at the first
   `preexec`. Replay uses it when `restored/` has no `running`.
2. **Stand back when Rex resumes the pane.** If `preexec` runs before the line editor first
   starts, the first command did not come from the user: turn auto into prefill, and show the
   prefill only if that command ended within a few seconds (Rex's resume failed).
3. **Crash-loop guard (item 2).**
   - The shell stamps the death: in the existing hangup branch of `precmd`, write `live/ended`.
     Observed within 5 ms of `kill -9` in every pane with a command in flight.
   - Per-block ledger `blocks/<id>/autorun.json`. A command whose server died within 60 s of it
     starting is held at prefill, and stays held until a run of it survives 60 s. Start time is
     the mtime of `running`, so runs the user started by hand count too.
   - Global breaker: three server starts in five minutes turn every auto into prefill.
   - The note says "Rex stopped N s after the last restart; not started automatically". It does
     not blame the pane's command, because a server death is global.
4. **Cancellable auto-run (item 3).** In the one-shot line-init widget: command in the buffer,
   message, `zle -R`, then `read -t 2 -k 1`. A key is handed back with `zle -U`; Ctrl-C leaves
   the command in the buffer; bracketed paste is enabled before the wait so a paste cannot run
   it. Delay from `REXRESTORE_AUTO_DELAY` (text-parsed; only a literal `0` disables it).
   Non-blocking alternatives (`zle -F`, `sched`, `TMOUT`) were tested and do not work.

Accept (e2e): kill twice without pressing Enter → command still prefilled; a command that kills
the server is held on the second restart and stays held; a detect-rule pane does not re-run after
quitting; nine key cases under zpty for the countdown.

Known cost: the countdown blocks the line editor for up to 2 s, so an async prompt pauses.

### Phase 2 — Matching (item 5)

1. **Settle the `$2` question first** with a zpty test on a 300-character aliased line. Use the
   complete form (`$3` with newlines replaced by `; ` if `$2` is cut short).
2. **One file, two lines.** `running` = typed line, then the expanded line, in one rename. Every
   current reader takes line 1 only, so old and new binaries and hooks mix safely.
3. **Classify both forms.** If either is `none` or `resume`, that wins; otherwise the typed
   form's class if a rule matched, else the expanded form's. Auto and reattach need both forms
   to be one plain command. What is prefilled or run is always the typed line.
4. **Alias changed between shells.** When the decision came from the expanded form, replay also
   prints `expect<TAB><expanded>`; the hook re-expands the first word and downgrades to prefill
   on a mismatch.
5. **Global flags before the subcommand.** Built-in tables for kubectl (from `kubectl options`,
   v1.36.3) and git, used for matching only. An unknown flag stops the walk, so the line falls
   back to prefill. No user-extensible table in this round. `rex-restore doctor` reports kubectl
   flags missing from the table.

Accept (unit): `k logs -f x` → auto; `gp` (alias of `git push`) → none; `git` aliased to `hub`
then `git push` → none; `kubectl -n dev --context x port-forward …` → auto; `kubectl --bogus
logs` → prefill; `git --git-dir x push` → none.

### Phase 3 — Per-pane environment (item 1)

1. **Capture in Go, not shell.** The `rex-restore snap` the hook already starts at each prompt
   inherits the shell's environment; it filters by an allowlist and writes `live/env` (0600).
   No extra fork; same code for every shell.
2. **Allowlist, exact names only:** `KUBECONFIG`, `HELM_KUBECONTEXT`, `HELM_NAMESPACE`,
   `AWS_PROFILE`, `AWS_DEFAULT_PROFILE`, `AWS_REGION`, `AWS_DEFAULT_REGION`, `CLOUDSDK_*`
   (six named ones), `DOCKER_CONTEXT`, `VIRTUAL_ENV`. User additions in `~/.config/rex-restore/env`,
   exact names; a line with `*` is rejected. A fixed never-list (PATH, HOME, shell specials,
   anything lower-case) the user file cannot override. Values with control characters or over
   4 kB are not saved.
3. **Save only what the pane changed.** A baseline is taken at the shell's first prompt; replay
   emits only names whose value differs from it. Otherwise a value from `.zshrc` is pinned
   forever in restored panes.
4. **Apply twice.** At source time, right after `cd`, so direnv sees the value as the previous
   one and puts it back on leaving a directory; and at the first prompt for names an rc export
   overwrote, skipping names direnv manages. Each name is guarded before export (array,
   read-only, special), and the prefill widget is armed before the loop.
5. **Wrong-cluster guard.** If a saved variable is dropped (for example a `KUBECONFIG` whose
   files are all gone), auto becomes prefill for that pane.
6. **venv:** source `<VIRTUAL_ENV>/bin/activate` if readable. Owner decision below.

Not solvable: kubectl's current context lives in the kubeconfig file, not the environment. A
pane has its own context only if it has its own `KUBECONFIG`.

Accept (e2e): `export AWS_PROFILE=x`, crash, restart → set before the auto command runs; a
direnv directory keeps its own value; a value containing `$(touch …)` is not executed.

### Phase 4 — Agents (items 4, 6)

1. **PATH without the interactive hook.** Home Manager module adds one line to `.zshenv`
   (`programs.zsh.envExtra`) appending `$REX_BIN_DIR` when set. No global `rex` wrapper: that
   would make agent hooks run in every terminal. `doctor` tests `/bin/sh -c 'command -v rex'`
   and says that agents started before the fix keep their old PATH.
2. **Verify real Claude Code and Codex** (owner present, about an hour, never restarts the live
   server):
   - Throwaway server with the live PATH reset reproduced; start real `claude`; check for
     exactly one record, chosen and trusted; `kill -9`; restart; check it resumes and that
     scrollback sits above it. One paid prompt is optional.
   - Same for Codex with a reporter (step 4), logging whether the hook sees the token and a tty.
   - Live server, read-only: `program_resume_records` for a freshly started agent pane.
3. **Fallback when Rex will not resume.** For class `resume`, replay emits a prefill (never
   auto) of `claude --continue` / `codex resume --last` / `opencode --continue`; phase 1 step 2
   drops it when Rex's job runs.
4. **Codex reporter.** `rex-restore report --agent codex` as a Codex SessionStart hook: builds the
   OSC 7577 report, writes it to the owner process's tty, never reports with a shell's pid (that
   poisons the pane's record), `--clear` to undo. Installed only by an explicit
   `rex-restore install --codex-hook`. Owner decision below.
5. **OpenCode:** document; the public reporter plugin targets OpenCode 2 and the local one is
   1.19.3, so the working path is the `opencode --continue` prefill. Unverified: OpenCode's
   plugin API (the docs site was blocked by the proxy).
6. **nvim:** document the three recipes from Rex's docs (reporter plugin, autocmd +
   `:mksession`, detect rule). Each needs a rule in the owner's `~/.config/rex/init.lua`;
   rex-restore does not edit that file.

Risk to know: Rex's default `claude` rule resumes a session with
`--dangerously-skip-permissions` if it was started that way.

### Phase 5 — bash and fish (item 7)

1. **bash recording** of the running command: bash-preexec if loaded, else a DEBUG trap only
   when none is set. Typed line from `HISTTIMEFORMAT= history 1`.
2. **bash prefill and auto (4.0+):** bind the terminal's status reply to a `bind -x` function
   and ask for it once; a two-step macro hands a cancel key back and avoids a second query
   (tested in 5.3 and in a Rex pane). bash 3.2: `history -s` plus a hint line.
3. **fish:** prefill only, gated on a real test run. fish is not installed here; testing needs
   `nix shell nixpkgs#fish` (owner decision). Every line of the sketch is unverified.

### Phase 6 — Socket transport (item 8)

1. **`internal/rexws`:** standard-library WebSocket client for `rex.control.v1`. Hello pinned to
   revision 31; no compression offered; 2 s handshake deadline; one writer; any timeout closes
   the connection; events are never dropped (overflow → reconnect and relist).
2. **Daemon** uses one connection for events and captures. Block → session map kept from event
   envelopes; `target.resolve` on a miss. Detached blocks are included, stated and tested.
   Concurrency stays at 2 until the 20-pane case is measured.
3. **`rex-restore snap`** on the socket: resolve, attach, format, close frame (0.9 ms observed for
   the cycle against one 40–100 ms spawn today).
4. **Tail-only capture:** keep the first call at 983,040 bytes; on overflow one `blob_read` of
   the tail; drop a leading partial line only if a line break is near; retry once if the blob
   is gone.
5. **Fallback:** CLI transport whenever the endpoint is not a local unix socket or the welcome
   is not revision 31; `REXRESTORE_TRANSPORT=cli` forces it. Replay gate uses
   `welcome.api_server_revision`.

Accept: no `rex` child processes under the daemon; e2e suite passes on both transports; the M3
loss-window test repeated; 20 panes with 5 busy measured and recorded.

What it does not fix: the server spends 13–30 ms formatting a large pane per capture whatever
the transport.

### Phase 7 — Browser panes (item 11), gated

Gate: rexweb installed and able to open a pane on this Rex. Until then build nothing.

Design, if the gate opens: a dedicated path, not a policy class. The daemon reads RexWeb's
local `/list` (token-protected loopback) only while a candidate pane exists and stores the URL
per block. On restore the hook runs `rex-restore browser-exec`, which supervises the pane script as
a child (URL as one argv element, http/https only, stored and passed unchanged) and falls back
to a shell if the script exits. Browser panes are not captured as scrollback. `Settle` and
`Pending` need to know the `browser` file; both gaps were reproduced.

Restored: the pane, its last URL, sign-in state. Not restored: history, scroll, zoom, forms.

Worth checking first: a Rex trust rule for the pane script might make Rex restart the pane
itself, which would shrink this phase to a reporter.

## Safety rules for tests

Written down because the research broke the first one.

- Test shells never touch the real history: `zsh -f` or `unset HISTFILE` as the first rc line
  (`/etc/zshrc` sets `HISTFILE` even with a custom `ZDOTDIR`); bash with `--norc --noprofile`.
- A throwaway server's environment is built from an allowlist and always includes
  `REXRESTORE_SERVER` and `REX_SERVER` for its own socket. Panes of a non-app server otherwise
  reach the live server with a bare `rex`.
- The harness refuses a socket path outside its work directory and signals only the pid it
  started. Server and client share the same `HOME`.
- `GOCACHE` under the work directory.
- Never send keys to a restored pane before its prefill/auto assertion.

## Owner decisions

| # | Question | Default if not answered |
|---|---|---|
| 1 | Guard thresholds: 60 s quick death, three starts in 5 min for the global breaker | As stated |
| 2 | Should tmux/zellij reattach go through the countdown and the guard? | Guard yes, countdown no |
| 3 | venv activation on restore: on by default or opt-in? | Opt-in |
| 4 | A pane's saved value overrides one set in `.zshrc`? | Yes, only for values the pane changed |
| 5 | Ship the Codex reporter, or document and wait for Rex? | Ship, installed only on request |
| 6 | Which nvim recipe? | Document all three, install none |
| 7 | May fish be fetched with `nix shell` for testing? | No fish hook until yes |
| 8 | Hand-written WebSocket (no dependencies, `vendorHash = null`) or a library? | Hand-written |
| 9 | Build browser support now (inert without rexweb) or wait? | Wait |

## Size

| Phase | Rough effort |
|---|---|
| 0 Tests and fixes | 2 days |
| 1 Safe auto-run | 1.5 days |
| 2 Matching | 1 day |
| 3 Environment | 1.5 days |
| 4 Agents | 1 day + 1 hour with the owner |
| 5 bash and fish | 1 day |
| 6 Socket transport | 2 days |
| 7 Browser | 1.5 days, gated |

## Not verified by anyone

Real Claude Code or Codex resuming after the PATH fix; how Rex delivers a resume job in bash;
OpenCode's plugin API; any fish behaviour; anything against a real RexWeb; revision pinning
against a Rex newer than 31; the countdown with a real async prompt; conda environments.
