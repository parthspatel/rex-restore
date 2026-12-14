# rexkeep shell hook for zsh. Source it from ~/.zshrc, as early as possible:
#
#   source /path/to/rexkeep.zsh
#
# It does nothing outside a Rex pane, inside tmux, zellij or screen, or in a
# shell nested in a pane (nix develop, a zsh started by hand).

[[ -o interactive && -n ${REX_BLOCK-} ]] || return 0

# Rex puts the directory of its own CLI on PATH, but a system zshenv that sets
# PATH outright (nix-darwin does) removes it again. Without "rex" on PATH,
# Rex's agent hooks fail silently and Claude Code and Codex are never resumed.
# Set REXKEEP_NO_PATH=1 to leave PATH alone.
if [[ -z ${REXKEEP_NO_PATH-} && -n ${REX_BIN_DIR-} && -x $REX_BIN_DIR/rex ]]; then
  (( ${path[(Ie)$REX_BIN_DIR]} )) || path+=("$REX_BIN_DIR")
fi

[[ -z ${TMUX-}${ZELLIJ-}${STY-} ]] || return 0
[[ -z ${REXKEEP_DISABLE-} ]] || return 0

# REXKEEP_OWNER names the pane's outermost shell as "<block> <pid>".
# A nested shell inherits it while that shell is alive, and stays out of the
# way. The same pid means this shell replaced itself (exec zsh): keep
# recording, but there is nothing to replay. A dead pid is a value left over
# from an earlier server run, and this shell is the outermost one.
typeset -g _rexkeep_fresh=1
if [[ ${REXKEEP_OWNER-} == "$REX_BLOCK "* ]]; then
  if [[ $REXKEEP_OWNER == "$REX_BLOCK $$" ]]; then
    _rexkeep_fresh=0
  elif kill -0 "${REXKEEP_OWNER##* }" 2>/dev/null; then
    unset _rexkeep_fresh
    return 0
  fi
fi
export REXKEEP_OWNER="$REX_BLOCK $$"

if [[ -n ${REXKEEP_STATE_DIR-} ]]; then
  typeset -g _rexkeep_root=$REXKEEP_STATE_DIR
elif [[ $OSTYPE == darwin* ]]; then
  typeset -g _rexkeep_root="$HOME/Library/Application Support/rexkeep"
else
  typeset -g _rexkeep_root="${XDG_STATE_HOME:-$HOME/.local/state}/rexkeep"
fi
typeset -g _rexkeep_dir="$_rexkeep_root/blocks/${REX_BLOCK#block:}"
[[ -e $_rexkeep_root/disabled ]] && return 0

zmodload -F zsh/files b:zf_mv b:zf_mkdir b:zf_rm b:zf_chmod 2>/dev/null

# Write one line to a file in live/ through a rename, so a reader (or a crash)
# never sees half a line. Uses builtins only: no fork per prompt.
_rexkeep_put() {
  emulate -L zsh
  local live="$_rexkeep_dir/live"
  [[ -d $live ]] || zf_mkdir -p -m 700 -- "$live" 2>/dev/null || return 0
  { print -r -- "$2" >| "$live/.$1.$$" } 2>/dev/null || return 0
  zf_chmod 600 -- "$live/.$1.$$" 2>/dev/null
  zf_mv -f -- "$live/.$1.$$" "$live/$1" 2>/dev/null
}

# Put a command at the first prompt, and run it if the policy said so.
#
# This happens in the line editor, once it starts, and only if nothing has
# been typed yet. Keys typed while the shell was starting must never end up
# running a command the user has not seen.
_rexkeep_line_init() {
  add-zle-hook-widget -d line-init _rexkeep_line_init
  local cmd=$_rexkeep_cmd run=$_rexkeep_run
  unset _rexkeep_cmd _rexkeep_run
  [[ -n $cmd ]] || return 0
  if [[ -n $BUFFER ]] || (( PENDING + ${KEYS_QUEUED_COUNT:-0} )); then
    zle -M "rexkeep: was running: $cmd"
    return 0
  fi
  BUFFER=$cmd
  CURSOR=$#BUFFER
  [[ $run == 1 ]] && zle accept-line
}
# Registered from the first precmd, after the rest of .zshrc has run, so a
# zle-line-init the user defines there is wrapped and not lost.
_rexkeep_arm() {
  add-zsh-hook -d precmd _rexkeep_arm
  autoload -Uz add-zle-hook-widget 2>/dev/null
  add-zle-hook-widget line-init _rexkeep_line_init 2>/dev/null
}

# Ask rexkeep what the previous server run left for this pane. It prints the
# saved output straight to the terminal: nothing is typed, so the shell never
# runs it and it never enters the history. What it sends back here is the
# directory to return to and the command that was running.
_rexkeep_replay() {
  emulate -L zsh
  local -a lines
  local line
  lines=("${(@f)$("${REXKEEP_BIN:-rexkeep}" replay "$REX_BLOCK" 2>/dev/null)}") || return 1
  for line in $lines; do
    case $line in
      cd$'\t'*)      builtin cd -q -- "${line#*$'\t'}" 2>/dev/null ;;
      prefill$'\t'*) typeset -g _rexkeep_cmd="${line#*$'\t'}" _rexkeep_run=0 ;;
      auto$'\t'*)    typeset -g _rexkeep_cmd="${line#*$'\t'}" _rexkeep_run=1 ;;
    esac
  done
  return 0
}

autoload -Uz add-zsh-hook

if (( _rexkeep_fresh )) && [[ -d $_rexkeep_dir ]]; then
  # If rexkeep cannot answer, leave the saved state untouched and do not save
  # over it: the daemon takes care of this pane instead.
  _rexkeep_replay || { unset _rexkeep_fresh; return 0 }
  [[ -n ${_rexkeep_cmd-} ]] && add-zsh-hook precmd _rexkeep_arm
fi
unset _rexkeep_fresh

# Tell the daemon this pane has a hook and has finished replaying. Until this
# file is newer than the server's start, the daemon leaves the pane alone.
[[ -d $_rexkeep_dir ]] || zf_mkdir -p -m 700 -- "$_rexkeep_dir" 2>/dev/null
{ print -r -- $$ >| "$_rexkeep_dir/hook" } 2>/dev/null && zf_chmod 600 -- "$_rexkeep_dir/hook" 2>/dev/null

# Record the command about to run. "running" exists only while a command is in
# flight, so finding it after a restart means the server died under it.
# A command typed with a leading space is left out, as in the shell history.
_rexkeep_preexec() {
  [[ -e $_rexkeep_root/disabled ]] && return 0
  [[ $1 == ' '* || $1 == *$'\n'* ]] && return 0
  _rexkeep_put last_cmd "$1"
  _rexkeep_put running "$1"
}

# Each time a command finishes: note the directory, and save the screen.
# The capture runs in the background and never delays the prompt.
_rexkeep_precmd() {
  [[ -e $_rexkeep_root/disabled ]] && return 0
  # When the server dies the pane hangs up, the running command is killed and
  # this hook still runs once. The terminal is gone by then: leave the state
  # as it was, so "running" survives for the next start.
  { : >/dev/tty } 2>/dev/null || return 0
  zf_rm -f -- "$_rexkeep_dir/live/running" 2>/dev/null
  if [[ $PWD != ${_rexkeep_cwd-} ]]; then
    typeset -g _rexkeep_cwd=$PWD
    _rexkeep_put cwd "$PWD"
  fi
  # In a subshell, so the user's $! and job table are left alone.
  ( "${REXKEEP_BIN:-rexkeep}" snap "$REX_BLOCK" </dev/null &>/dev/null & )
}
add-zsh-hook preexec _rexkeep_preexec
add-zsh-hook precmd _rexkeep_precmd
