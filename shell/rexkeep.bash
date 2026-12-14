# rexkeep shell hook for bash. Source it from ~/.bashrc, as early as possible:
#
#   source /path/to/rexkeep.bash
#
# It replays saved output and saves the screen at each prompt. Unlike the zsh
# hook it does not record the running command, so nothing is put back at the
# prompt after a restart. It does nothing outside a Rex pane, inside tmux,
# zellij or screen, or in a shell nested in a pane.

case $- in *i*) ;; *) return 0 ;; esac
[ -n "${REX_BLOCK-}" ] || return 0

if [ -z "${REXKEEP_NO_PATH-}" ] && [ -n "${REX_BIN_DIR-}" ] && [ -x "$REX_BIN_DIR/rex" ]; then
  case ":$PATH:" in *":$REX_BIN_DIR:"*) ;; *) PATH="$PATH:$REX_BIN_DIR" ;; esac
fi

[ -z "${TMUX-}${ZELLIJ-}${STY-}" ] || return 0
[ -z "${REXKEEP_DISABLE-}" ] || return 0

# See the zsh hook for what REXKEEP_OWNER means.
_rexkeep_fresh=1
case "${REXKEEP_OWNER-}" in
  "$REX_BLOCK $$") _rexkeep_fresh= ;;
  "$REX_BLOCK "*)
    if kill -0 "${REXKEEP_OWNER##* }" 2>/dev/null; then
      unset _rexkeep_fresh
      return 0
    fi ;;
esac
export REXKEEP_OWNER="$REX_BLOCK $$"

if [ -n "${REXKEEP_STATE_DIR-}" ]; then
  _rexkeep_root=$REXKEEP_STATE_DIR
elif [ "$(uname -s)" = Darwin ]; then
  _rexkeep_root="$HOME/Library/Application Support/rexkeep"
else
  _rexkeep_root="${XDG_STATE_HOME:-$HOME/.local/state}/rexkeep"
fi
_rexkeep_dir="$_rexkeep_root/blocks/${REX_BLOCK#block:}"
[ -e "$_rexkeep_root/disabled" ] && return 0

if [ -n "$_rexkeep_fresh" ] && [ -d "$_rexkeep_dir" ]; then
  # rexkeep prints the saved output to the terminal itself; what comes back
  # here is only the directory to return to. If it cannot answer, leave the
  # saved state untouched and do not save over it.
  _rexkeep_out=$("${REXKEEP_BIN:-rexkeep}" replay "$REX_BLOCK" 2>/dev/null) || {
    unset _rexkeep_fresh _rexkeep_out
    return 0
  }
  while IFS= read -r _rexkeep_line; do
    case $_rexkeep_line in
      cd"	"*) builtin cd -- "${_rexkeep_line#*	}" 2>/dev/null ;;
    esac
  done <<EOT
$_rexkeep_out
EOT
  unset _rexkeep_out _rexkeep_line
fi
unset _rexkeep_fresh

_rexkeep_cwd=
_rexkeep_prompts=0
_rexkeep_precmd() {
  local st=$?
  [ -e "$_rexkeep_root/disabled" ] && return $st
  { : >/dev/tty; } 2>/dev/null || return $st
  # From the second prompt on, the user has run something: the command
  # offered at the last restart has been run or passed over.
  if [ "$_rexkeep_prompts" = 1 ]; then
    command rm -f -- "$_rexkeep_dir/pending" 2>/dev/null
    _rexkeep_prompts=2
  elif [ "$_rexkeep_prompts" = 0 ]; then
    _rexkeep_prompts=1
  fi
  command mkdir -p -m 700 -- "$_rexkeep_dir/live" 2>/dev/null
  # Written here and not when the hook loads: a later line of .bashrc may
  # replace PROMPT_COMMAND, and the daemon must then treat the pane as one
  # without a hook.
  { printf '%s\n' "$$" > "$_rexkeep_dir/hook"; } 2>/dev/null &&
    command chmod 600 -- "$_rexkeep_dir/hook" 2>/dev/null
  if [ "$PWD" != "$_rexkeep_cwd" ]; then
    _rexkeep_cwd=$PWD
    { printf '%s\n' "$PWD" > "$_rexkeep_dir/live/.cwd.$$"; } 2>/dev/null &&
      command chmod 600 -- "$_rexkeep_dir/live/.cwd.$$" 2>/dev/null &&
      command mv -f -- "$_rexkeep_dir/live/.cwd.$$" "$_rexkeep_dir/live/cwd" 2>/dev/null
  fi
  ( "${REXKEEP_BIN:-rexkeep}" snap "$REX_BLOCK" </dev/null >/dev/null 2>&1 & )
  return $st
}
case ";${PROMPT_COMMAND-};" in
  *";_rexkeep_precmd;"*) ;;
  *) PROMPT_COMMAND="_rexkeep_precmd${PROMPT_COMMAND:+;$PROMPT_COMMAND}" ;;
esac
