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
zmodload -F zsh/datetime p:EPOCHSECONDS 2>/dev/null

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

# Set REPLY to a command line as it reads after alias expansion, with single
# spaces between words, or to nothing if the shell cannot say. Nothing is
# run: giving a function a body makes zsh parse the text, which is where
# aliases are expanded, and reading the body back gives the result. It is the
# same text preexec receives as its third argument.
_rexkeep_expand() {
  REPLY=
  [[ -o aliases ]] || { REPLY=${(j: :)${=1}}; return 0 }
  [[ $1 == *$'\n'* ]] && return 0
  emulate -L zsh
  setopt aliases
  local body
  { functions[_rexkeep_expanded]=$1 } 2>/dev/null || return 0
  body=${functions[_rexkeep_expanded]-}
  unfunction _rexkeep_expanded 2>/dev/null
  # One command per line here; preexec joins the lines of its text the same
  # way, so a line that has become a list does not read like one command.
  body=${body//$'\n'/; }
  REPLY=${(j: :)${=body}}
}

# Put a command at the first prompt, and run it if the policy said so.
#
# This happens in the line editor, once it starts, and only if nothing has
# been typed yet. Keys typed while the shell was starting must never end up
# running a command the user has not seen.
#
# A command that is to run by itself waits REXKEEP_AUTO_DELAY seconds first
# (2 by default, 0 for none). Any key in that time stops it: the command
# stays in the line, and the key does what it normally does.
_rexkeep_line_init() {
  emulate -L zsh
  add-zle-hook-widget -d line-init _rexkeep_line_init
  local cmd=${_rexkeep_cmd-} run=${_rexkeep_run-0} note=${_rexkeep_note-} key wait intr=0
  local expect=${_rexkeep_expect-} REPLY
  local -i foreign=${_rexkeep_foreign--1}
  if [[ -n ${_rexkeep_envfail-} && $run != 0 ]]; then
    # The command would start in other surroundings than it was started in.
    # Noted like a refusal, so that it holds at the next restart as well,
    # when nothing may be left to show that the variable is missing.
    run=0 note="not started automatically: $_rexkeep_envfail"
    _rexkeep_declined "$cmd"
  fi
  unset _rexkeep_cmd _rexkeep_run _rexkeep_note _rexkeep_foreign _rexkeep_expect _rexkeep_envfail
  [[ -n $cmd ]] || return 0
  if (( foreign >= 0 )); then
    # A command ran before the line editor first started: Rex resumed a
    # program in this pane, and it has now ended. If it ran for a while, the
    # pane has moved on and the saved command is dropped. If it ended at
    # once, the resume failed, and the saved command is the way back; it is
    # shown, never run.
    if (( SECONDS - foreign > 5 )); then
      zf_rm -f -- "$_rexkeep_dir/pending" 2>/dev/null
      return 0
    fi
    run=0
  fi
  if [[ -n $BUFFER ]] || (( PENDING + ${KEYS_QUEUED_COUNT:-0} )); then
    zle -M "rexkeep: was running: $cmd"
    return 0
  fi
  BUFFER=$cmd
  CURSOR=$#BUFFER
  if [[ $run != 0 && -n $expect ]]; then
    # The command is to run as it read, after alias expansion, when it was
    # recorded. If an alias in it has appeared, gone or changed since, the
    # line would do something else in this shell: show it and leave it.
    _rexkeep_expand "$cmd"
    if [[ $REPLY != "${(j: :)${=expect}}" ]]; then
      run=0 note="not started: the alias in this line has changed"
    fi
  fi
  if [[ $run == 0 ]]; then
    [[ -n $note ]] && zle -M "rexkeep: $note"
    return 0
  fi
  # A typing mistake in the setting must not remove the wait.
  wait=${REXKEEP_AUTO_DELAY-2}
  [[ $wait == <0-60> ]] || wait=2
  # Attaching to a session that is still running is not worth a wait.
  [[ $run == attach ]] && wait=0
  if (( wait > 0 )); then
    setopt localtraps
    trap 'intr=1' INT
    # With bracketed paste on, pasted text arrives as one sequence and is
    # handed to the paste widget below, instead of its first line being run.
    print -n -- "${zle_bracketed_paste[1]-}"
    zle -M "rexkeep: resuming in $wait s - any key cancels"
    zle -R
    if read -t $wait -k 1 key; then
      _rexkeep_declined "$cmd"
      # What a key or a paste sends after ESC has arrived with it.
      local more= c=
      if [[ $key == $'\e' ]]; then
        while (( $#more < 5 )) && read -t 0.02 -k 1 c; do more+=$c; done
      fi
      if [[ $key != [[:print:]] && $more != '[200~' ]]; then
        zle -M ''
      else
        # A letter is the start of something the user is typing, perhaps
        # without looking, and so is pasted text. It must not be typed onto
        # the end of the saved command, where the next Enter would run the
        # two as one line. The line is theirs; the saved command is named
        # and kept in reach.
        # The new entry takes the number of the line being edited; the
        # editor moves on to the line after it, or the first Up arrow
        # would pass the entry by.
        print -rs -- "$cmd"
        (( HISTNO++ )) 2>/dev/null
        BUFFER=
        zle -M "rexkeep: was running: $cmd (the Up arrow brings it back)"
      fi
      zle -U -- "$key$more"
      return 0
    fi
    zle -M ''
    if (( intr )); then
      _rexkeep_declined "$cmd"
      return 0
    fi
  fi
  zle accept-line
}
# Note that the user stopped a command from starting by itself. It is then
# not started by itself at the next restart either, until the user has run
# something in this pane.
_rexkeep_declined() {
  { print -r -- "$1" >| "$_rexkeep_dir/declined" } 2>/dev/null &&
    zf_chmod 600 -- "$_rexkeep_dir/declined" 2>/dev/null
}

# Registered from the first precmd, after the rest of .zshrc has run, so a
# zle-line-init the user defines there is wrapped and not lost.
_rexkeep_arm() {
  add-zsh-hook -d precmd _rexkeep_arm
  autoload -Uz add-zle-hook-widget 2>/dev/null
  add-zle-hook-widget line-init _rexkeep_line_init 2>/dev/null
}

# Export one saved variable, given as NAME=value, or unset one, given as
# NAME alone. The value is taken as it is: nothing in it is expanded or run.
# Returns 1 without changing anything when the name is not a plain upper-case
# one, or when this shell has made the name something an export would break:
# an array, a read-only or tied parameter, a special one.
_rexkeep_setenv() {
  emulate -L zsh
  setopt extendedglob
  local name=${1%%=*} value=${1#*=} kind
  [[ $name == [A-Z_][A-Z0-9_]# ]] || return 1
  kind=${(Pt)name-}
  [[ -z $kind || $kind == scalar || $kind == scalar-export ]] || return 1
  if [[ $1 == *=* ]]; then
    typeset -gx -- "$name=$value"
  else
    unset -- "$name"
  fi
}

# At the first prompt: set the saved variables again where a startup file
# has replaced them since the hook loaded. A value direnv has set for the
# directory is left alone. That is the pane as it was when the saved value
# is the one underneath. When it is not (the pane had set its own over
# direnv's), or when a variable cannot be set, the pane is not as it was:
# the saved command is not run by itself.
_rexkeep_env_again() {
  emulate -L zsh
  local pair name
  local -a under
  local -i asked=0
  for pair in $_rexkeep_env; do
    name=${pair%%=*}
    if [[ $pair == *=* ]]; then
      [[ ${(P)name-} == "${pair#*=}" ]] && continue
    else
      [[ -v $name ]] || continue
    fi
    # Something else is showing. If it is direnv's value, rexkeep says what
    # is underneath it: NAME=value, or NAME alone for nothing.
    if [[ -n ${DIRENV_DIFF-} ]] && (( ! asked )); then
      asked=1
      under=("${(@f)$("${REXKEEP_BIN:-rexkeep}" direnv-names 2>/dev/null)}")
    fi
    # A value the pane had set over direnv's goes over it again.
    if (( ${_rexkeep_over[(Ie)$name]} )); then
      _rexkeep_setenv "$pair" || typeset -g _rexkeep_envfail="$name could not be set"
      continue
    fi
    # The saved value underneath direnv's: the pane as it was.
    (( ${under[(Ie)$pair]} )) && continue
    if (( ${under[(Ie)$name]} + ${under[(I)$name=*]} )); then
      typeset -g _rexkeep_envfail="direnv has set $name for this directory"
      continue
    fi
    _rexkeep_setenv "$pair" || typeset -g _rexkeep_envfail="$name could not be set"
  done
  unset _rexkeep_env _rexkeep_over
}

# Ask rexkeep what the previous server run left for this pane. It prints the
# saved output straight to the terminal: nothing is typed, so the shell never
# runs it and it never enters the history. What it sends back here is the
# directory to return to and the command that was running.
_rexkeep_replay() {
  emulate -L zsh
  local -a lines
  local line
  typeset -ga _rexkeep_env _rexkeep_over
  lines=("${(@f)$("${REXKEEP_BIN:-rexkeep}" replay "$REX_BLOCK" 2>/dev/null)}") || return 1
  for line in $lines; do
    case $line in
      cd$'\t'*)      builtin cd -q -- "${line#*$'\t'}" 2>/dev/null ||
                       typeset -g _rexkeep_envfail="its directory could not be entered" ;;
      prefill$'\t'*) typeset -g _rexkeep_cmd="${line#*$'\t'}" _rexkeep_run=0 ;;
      auto$'\t'*)    typeset -g _rexkeep_cmd="${line#*$'\t'}" _rexkeep_run=1 ;;
      attach$'\t'*)  typeset -g _rexkeep_cmd="${line#*$'\t'}" _rexkeep_run=attach ;;
      note$'\t'*)    typeset -g _rexkeep_note="${line#*$'\t'}" ;;
      expect$'\t'*)  typeset -g _rexkeep_expect="${line#*$'\t'}" ;;
      # Set now, before the rest of .zshrc and before direnv first looks, so
      # that direnv takes it as the value to put back on leaving a directory.
      env$'\t'*|unset$'\t'*)
                     _rexkeep_env+=("${line#*$'\t'}")
                     # What goes over direnv's value waits for the first
                     # prompt, when direnv has set its own.
                     (( ${_rexkeep_over[(Ie)${${line#*$'\t'}%%=*}]} )) ||
                     _rexkeep_setenv "${line#*$'\t'}" ||
                       typeset -g _rexkeep_envfail="${${line#*$'\t'}%%=*} could not be set" ;;
      over$'\t'*)    _rexkeep_over+=("${line#*$'\t'}") ;;
      venv$'\t'*)    typeset -g _rexkeep_venv="${line#*$'\t'}" ;;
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
  (( ${#_rexkeep_env} )) || unset _rexkeep_env
fi
# The outermost shell of a pane takes the baseline of its environment at its
# first prompt. A shell that replaced itself (exec zsh) keeps the one it has:
# what the pane exported before is still the pane's own. REXKEEP_BASED says
# that a baseline was taken; it is missing when the shell before this one
# replaced itself before it reached a prompt.
# "new": the baseline is that of a shell that starts a pane, where a value
# showing over direnv's is a startup file's doing and not the pane's.
if (( _rexkeep_fresh )); then
  typeset -g _rexkeep_base=new
elif [[ ${REXKEEP_BASED-} != "$REX_BLOCK" ]]; then
  typeset -g _rexkeep_base=1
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
  # A baseline taken after a command has run is not a starting shell's.
  [[ -n ${_rexkeep_base-} ]] && typeset -g _rexkeep_base=1
  [[ -e $_rexkeep_root/disabled ]] && return 0
  if [[ -n ${_rexkeep_cmd-} ]]; then
    # The line editor has not started yet, so this command was not typed:
    # Rex is resuming a program in this pane. The saved command must not run
    # by itself when that program ends; _rexkeep_line_init decides whether it
    # is still worth showing.
    [[ -n ${_rexkeep_foreign-} ]] || typeset -g _rexkeep_foreign=$SECONDS
    typeset -g _rexkeep_run=0
  else
    # The user ran something, so the command offered at the last restart has
    # been either run or passed over.
    zf_rm -f -- "$_rexkeep_dir/pending" "$_rexkeep_dir/declined" 2>/dev/null
  fi
  [[ $1 == ' '* || $1 == *$'\n'* ]] && return 0
  # Line 1 is the command as typed, which is what is offered again. Line 2
  # is the same after alias expansion, which is what the rules are matched
  # against as well. ($2 is cut short for long lines; $3 is complete, with
  # one command of a list per line.)
  local text="$1" full="${3-}"
  full=${full//$'\n'/; }
  [[ -n $full && $full != "$1" ]] && text+=$'\n'$full
  _rexkeep_put last_cmd "$text"
  _rexkeep_put running "$text"
}

# Each time a command finishes: note the directory, and save the screen.
# The capture runs in the background and never delays the prompt.
_rexkeep_precmd() {
  [[ -e $_rexkeep_root/disabled ]] && return 0
  # When the server dies the pane hangs up, the running command is killed and
  # this hook still runs once. The terminal is gone by then: leave the state
  # as it was, so "running" survives for the next start.
  if ! { : >/dev/tty } 2>/dev/null; then
    # Note when the terminal went away. How long the server lived after a
    # command started is what tells a command that brings it down.
    [[ -e $_rexkeep_dir/live/running ]] && _rexkeep_put ended "${EPOCHSECONDS-}"
    return 0
  fi
  zf_rm -f -- "$_rexkeep_dir/live/running" 2>/dev/null
  if [[ $PWD != ${_rexkeep_cwd-} ]]; then
    typeset -g _rexkeep_cwd=$PWD
    _rexkeep_put cwd "$PWD"
  fi
  (( ${+_rexkeep_env} )) && _rexkeep_env_again
  if [[ -n ${_rexkeep_venv-} ]]; then
    # Only with activateVenv on. The file is the pane's own environment,
    # the one it had activated before the restart.
    [[ -r $_rexkeep_venv/bin/activate ]] && source "$_rexkeep_venv/bin/activate"
    unset _rexkeep_venv
  fi
  # The capture also saves the variables this pane has set for itself
  # (rexkeep reads them from the environment it inherits). In a subshell, so
  # the user's $! and job table are left alone.
  # Numbered, because the saves of two quick prompts may finish in either
  # order, and the later prompt's must be the one that stays.
  # The shell is named by more than its pid: one that replaced itself
  # (exec zsh) has the same pid and starts counting again, and its saves
  # must not be taken for older ones of the shell before.
  typeset -gi _rexkeep_seq
  typeset -g _rexkeep_inst
  : ${_rexkeep_inst:=$$.$RANDOM$RANDOM}
  (( _rexkeep_seq++ ))
  if [[ -n ${_rexkeep_base-} ]]; then
    local fresh=
    [[ $_rexkeep_base == new ]] && fresh=1
    unset _rexkeep_base
    export REXKEEP_BASED=$REX_BLOCK
    ( REXKEEP_FRESH=$fresh "${REXKEEP_BIN:-rexkeep}" snap --env-base --seq "$_rexkeep_inst:$_rexkeep_seq" "$REX_BLOCK" </dev/null &>/dev/null & )
  else
    ( "${REXKEEP_BIN:-rexkeep}" snap --env --seq "$_rexkeep_inst:$_rexkeep_seq" "$REX_BLOCK" </dev/null &>/dev/null & )
  fi
}
add-zsh-hook preexec _rexkeep_preexec
add-zsh-hook precmd _rexkeep_precmd
