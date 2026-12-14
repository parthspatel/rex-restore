# rexkeep shell hook for bash. Source it from ~/.bashrc, as early as possible:
#
#   source /path/to/rexkeep.bash
#
# It replays saved output, saves the screen at each prompt, gives a pane back
# the variables it had set for itself, and records the command that is
# running. After a restart that command is put back at the prompt, and run
# if the policy says so, in bash 4.0 and later. bash 3.2 (the /bin/bash of
# macOS) cannot put text at the prompt: there the command is added to the
# history, one Up arrow away, and never run.
#
# The running command is recorded through bash-preexec when that is loaded,
# and through a DEBUG trap otherwise. If something else has set a DEBUG trap,
# it is left alone and no command is recorded.
#
# It does nothing outside a Rex pane, inside tmux, zellij or screen, or in a
# shell nested in a pane.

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

# Export one saved variable, given as NAME=value, or unset one, given as
# NAME alone, without expanding anything in the value. Returns 1 when the
# name is not a plain upper-case one or the shell has made it an array, an
# integer or read-only.
_rexkeep_setenv() {
  # In the C locale, so that A-Z means the 26 upper-case letters. In other
  # locales the range follows the collation order and takes in lower case.
  local LC_ALL=C
  local name=${1%%=*} value=${1#*=}
  case $name in ''|*[!A-Z0-9_]*|[0-9]*) return 1 ;; esac
  case "$(declare -p "$name" 2>/dev/null)" in
    ''|"declare -- "*|"declare -x "*) ;;
    *) return 1 ;;
  esac
  case $1 in
    *=*) export "$name=$value" 2>/dev/null ;;
    *) unset "$name" 2>/dev/null ;;
  esac
}

# Set REPLY to a line with single spaces between its words.
_rexkeep_squeeze() {
  local IFS=$' \t' noglob=
  case $- in *f*) noglob=1 ;; esac
  set -f
  # shellcheck disable=SC2086
  set -- $1
  REPLY=$*
  [ -n "$noglob" ] || set +f
}

# Set REPLY to a command line as it reads once bash has replaced the alias
# it starts with, with single spaces between words. Nothing is run. Only the
# first word is looked at, and the word after an alias whose text ends in a
# blank, which is where bash looks for aliases in a plain command.
_rexkeep_expand() {
  REPLY=
  case $1 in *$'\n'*) return 0 ;; esac
  local rest out= word value seen=' ' turns=0
  _rexkeep_squeeze "$1"
  rest=$REPLY
  if [ "${BASH_VERSINFO[0]}" -ge 4 ] && shopt -q expand_aliases; then
    while [ -n "$rest" ] && [ "$turns" -lt 20 ]; do
      turns=$((turns + 1))
      word=${rest%% *}
      [ -n "${BASH_ALIASES[$word]+set}" ] || break
      case $seen in *" $word "*) break ;; esac
      value=${BASH_ALIASES[$word]}
      case $rest in *" "*) rest=${rest#* } ;; *) rest= ;; esac
      case $value in
        *[[:blank:]])
          _rexkeep_squeeze "$value"
          out="$out${out:+ }$REPLY"
          seen=' ' ;;
        *)
          seen="$seen$word "
          _rexkeep_squeeze "$value $rest"
          rest=$REPLY ;;
      esac
    done
  fi
  REPLY="$out${out:+${rest:+ }}$rest"
}

# Note that a command was kept from starting by itself. It is then not
# started by itself at the next restart either, until the user has run
# something in this pane.
_rexkeep_declined() {
  { printf '%s\n' "$1" >| "$_rexkeep_dir/declined"; } 2>/dev/null &&
    command chmod 600 "$_rexkeep_dir/declined" 2>/dev/null
}

_rexkeep_env=
_rexkeep_over=
_rexkeep_venv=
_rexkeep_cmd=
_rexkeep_run=0
_rexkeep_note=
_rexkeep_expect=
_rexkeep_envfail=
_rexkeep_foreign=
_rexkeep_asked=
_rexkeep_bound=
_rexkeep_again=
# Without READLINE_LINE nothing can be put at the prompt, so nothing can be
# shown before it runs: rexkeep is told to offer the command and no more.
_rexkeep_can_fill=
[ "${BASH_VERSINFO[0]}" -ge 4 ] && _rexkeep_can_fill=1
# "new": the baseline is that of a shell that starts a pane, where a value
# showing over direnv's is a startup file's doing.
_rexkeep_base=${_rexkeep_fresh:+new}
# See the zsh hook for REXKEEP_BASED.
[ "${REXKEEP_BASED-}" = "$REX_BLOCK" ] || _rexkeep_base=${_rexkeep_base:-1}
if [ -n "$_rexkeep_fresh" ] && [ -d "$_rexkeep_dir" ]; then
  # rexkeep prints the saved output to the terminal itself; what comes back
  # here is only the directory to return to. If it cannot answer, leave the
  # saved state untouched and do not save over it.
  _rexkeep_out=$(REXKEEP_PREFILL_ONLY=$((${_rexkeep_can_fill:-0} ^ 1)) "${REXKEEP_BIN:-rexkeep}" replay "$REX_BLOCK" 2>/dev/null) || {
    unset _rexkeep_fresh _rexkeep_out
    return 0
  }
  while IFS= read -r _rexkeep_line; do
    case $_rexkeep_line in
      cd"	"*) builtin cd -- "${_rexkeep_line#*	}" 2>/dev/null ||
        _rexkeep_envfail="its directory could not be entered" ;;
      env"	"*|unset"	"*)
        _rexkeep_env="$_rexkeep_env${_rexkeep_line#*	}
"
        # What goes over direnv's value waits for the first prompt, when
        # direnv has set its own.
        _rexkeep_name=${_rexkeep_line#*	}
        case " ${_rexkeep_over-} " in *" ${_rexkeep_name%%=*} "*) continue ;; esac
        _rexkeep_setenv "${_rexkeep_line#*	}" || {
          _rexkeep_envfail=${_rexkeep_line#*	}
          _rexkeep_envfail="${_rexkeep_envfail%%=*} could not be set"
        } ;;
      over"	"*) _rexkeep_over="${_rexkeep_over-} ${_rexkeep_line#*	}" ;;
      venv"	"*) _rexkeep_venv=${_rexkeep_line#*	} ;;
      prefill"	"*) _rexkeep_cmd=${_rexkeep_line#*	} _rexkeep_run=0 ;;
      auto"	"*) _rexkeep_cmd=${_rexkeep_line#*	} _rexkeep_run=1 ;;
      attach"	"*) _rexkeep_cmd=${_rexkeep_line#*	} _rexkeep_run=attach ;;
      note"	"*) _rexkeep_note=${_rexkeep_line#*	} ;;
      expect"	"*) _rexkeep_expect=${_rexkeep_line#*	} ;;
    esac
  done <<EOT
$_rexkeep_out
EOT
  unset _rexkeep_out _rexkeep_line _rexkeep_name
fi
unset _rexkeep_fresh

# Write the two files that say which command is running, each through a
# rename, so a reader (or a crash) never sees half of one.
_rexkeep_put_cmd() {
  local live="$_rexkeep_dir/live"
  [ -d "$live" ] || command mkdir -p -m 700 -- "$live" 2>/dev/null || return 0
  (
    umask 077
    printf '%s\n' "$1" >| "$live/.running.$$" &&
      printf '%s\n' "$1" >| "$live/.last_cmd.$$" &&
      command mv -f -- "$live/.last_cmd.$$" "$live/last_cmd" &&
      command mv -f -- "$live/.running.$$" "$live/running"
  ) 2>/dev/null
}

# Record the command about to run. "running" exists only while a command is
# in flight, so finding it after a restart means the server died under it.
#
# bash does not hand the typed line to anyone. The newest history entry is
# the typed line if it is newer than the one there at the last prompt.
# Without a new entry, the line was a repeat the history skips, or was kept
# out of it (a leading space, HISTIGNORE), or what runs is no line of the
# user's at all: a trap, a key binding, a later command of the prompt. Then
# BASH_COMMAND, the plain command bash is about to run, decides: only a line
# that begins with it, or a loop or the like that holds it, is taken.
# Recording the wrong line would offer the wrong command after a restart.
_rexkeep_histno=
_rexkeep_hist() {
  local entry
  entry=$(HISTTIMEFORMAT='' builtin history 1 2>/dev/null)
  entry=${entry#"${entry%%[![:space:]]*}"}
  _rexkeep_histno=${entry%%[!0-9]*}
}
# Whether the line $1 is what bash is about to run: it begins with
# BASH_COMMAND, or is a loop or the like that holds it.
_rexkeep_is_running() {
  local full REPLY
  [ -n "$1" ] || return 1
  _rexkeep_expand "$1"
  full=$REPLY
  _rexkeep_squeeze "$BASH_COMMAND"
  [ -n "$REPLY" ] || return 1
  # bash prints the command with its own spacing ("ls 2> /dev/null" for
  # "ls 2>/dev/null"): the two are compared without any.
  # A line that holds the command without beginning with it is taken only
  # where it begins with a word that holds commands, and that is told
  # while the words still stand apart: "timeout 5 x" begins with no "time".
  local holds=
  case $full in
    '!'*|'{'*|'('*|'[['*) holds=1 ;;
    'time '*|'if '*|'while '*|'until '*|'for '*|'case '*|'select '*|'function '*|'coproc '*) holds=1 ;;
    'time('*|'if('*|'while('*|'until('*|'for('*) holds=1 ;;
  esac
  full=${full//[[:space:]]/} REPLY=${REPLY//[[:space:]]/}
  case $full in
    "$REPLY"|"$REPLY"[\;\&\|\#]*) return 0 ;;
    # "ls |& cat" is about to run as "ls 2>&1".
    "${REPLY%'2>&1'}|&"*) case $REPLY in *'2>&1') return 0 ;; esac ;;
    *"$REPLY"*) [ -z "$holds" ] || return 0 ;;
  esac
  return 1
}
# $1, if set, says the caller knows this is a line the user ran, and $2 is
# that line if the caller has it (bash-preexec). Returns 1 when what is
# about to run is not a line of the user's.
_rexkeep_record() {
  [ -e "$_rexkeep_root/disabled" ] && return 0
  local entry num text='' was=$_rexkeep_histno full user=${1-} REPLY
  entry=$(HISTTIMEFORMAT='' builtin history 1 2>/dev/null)
  entry=${entry#"${entry%%[![:space:]]*}"}
  num=${entry%%[!0-9]*}
  if [ -n "$num" ]; then
    # After the number: "*" or a space, one more space, then the line.
    text=${entry#"$num"}
    text=${text#?}
    text=${text# }
  fi
  if ! shopt -qo history; then
    # With the history turned off its newest entry is some earlier line,
    # and nothing can be recorded. Every command counts as the user's.
    user=1 text=''
  elif [ -n "$user" ]; then
    # bash-preexec hands over the newest entry of the history. Without a
    # new entry (a line kept out of it) that is an earlier line too, unless
    # it is the one that is about to run.
    [ -z "${2-}" ] || text=$2
    [ "$num" != "$was" ] || _rexkeep_is_running "$text" || text=''
  elif [ "$num" != "$was" ]; then
    user=1 # a new entry: the line
  elif _rexkeep_is_running "$text"; then
    user=1
  fi
  [ -n "$user" ] || return 1
  _rexkeep_histno=$num
  if [ -n "$_rexkeep_cmd" ]; then
    # Nothing has been offered at the prompt yet, so this command was not
    # typed in answer to it: Rex is resuming a program in this pane. The
    # saved command must not run by itself when that program ends.
    [ -n "$_rexkeep_foreign" ] || _rexkeep_foreign=$SECONDS
    _rexkeep_run=0
  elif [ -e "$_rexkeep_dir/pending" ] || [ -e "$_rexkeep_dir/declined" ]; then
    # The user ran something, so the command offered at the last restart
    # has been either run or passed over.
    command rm -f -- "$_rexkeep_dir/pending" "$_rexkeep_dir/declined" 2>/dev/null
  fi
  # A line with a leading space is left out, as in the history, and so is
  # one of several lines.
  case $text in ''|' '*|*$'\n'*) return 0 ;; esac
  _rexkeep_expand "$text"
  full=$REPLY
  _rexkeep_squeeze "$text"
  [ "$full" = "$REPLY" ] || text="$text
$full"
  _rexkeep_put_cmd "$text"
  return 0
}

# The DEBUG trap runs before every command, also those of the prompt, of
# traps and of key bindings. _rexkeep_ready, the last thing a prompt runs,
# says that a line of the user's may come next; _rexkeep_record tells such a
# line from the rest. What is not one is passed over, a few times: a line
# kept out of the history is not looked at command by command for ever.
_rexkeep_ready=0
_rexkeep_ready() { _rexkeep_hist; _rexkeep_ready=8; }
_rexkeep_debug() {
  if [ "$_rexkeep_ready" -gt 0 ] && [ "$BASH_SUBSHELL" = 0 ] && [ "${#FUNCNAME[@]}" -le 1 ] &&
    [ -z "${COMP_LINE-}${COMP_POINT-}${READLINE_POINT-}" ]; then
    case $BASH_COMMAND in
      _rexkeep_*) ;;
      *) if _rexkeep_record; then _rexkeep_ready=0; else _rexkeep_ready=$((_rexkeep_ready - 1)); fi ;;
    esac
  fi
  # Leaves $_ as the command before found it.
  : "$1"
}
# For bash-preexec, which knows by itself which command is the user's, and
# hands over the line.
_rexkeep_preexec() { _rexkeep_record sure "${1-}"; }

# When the server dies the pane hangs up and bash leaves without another
# prompt. Note when: how long the server lived after a command started is
# what tells a command that brings it down. Then leave as bash would have.
_rexkeep_ended() {
  [ -e "$_rexkeep_dir/live/running" ] && [ ! -e "$_rexkeep_dir/live/ended" ] || return 0
  local now
  now=$(command date +%s 2>/dev/null) &&
    { printf '%s\n' "$now" >| "$_rexkeep_dir/live/ended"; } 2>/dev/null
}
_rexkeep_hup() {
  _rexkeep_ended
  trap - HUP
  kill -HUP $$
}

# Decide once, at the first prompt and so after the rest of .bashrc, how the
# running command is recorded. Whether a DEBUG trap is set cannot be seen
# from inside a function; _rexkeep_boot, which the first prompt runs before
# anything else, has asked.
_rexkeep_boot='_rexkeep_dtrap=$(trap -p DEBUG)'
_rexkeep_recorder=
_rexkeep_install() {
  if [ -n "${bash_preexec_imported-}${__bp_imported-}" ]; then
    _rexkeep_recorder=preexec
    case " ${preexec_functions[*]-} " in
      *" _rexkeep_preexec "*) ;;
      *) preexec_functions+=(_rexkeep_preexec) ;;
    esac
  elif [ -z "${_rexkeep_dtrap-unknown}" ]; then
    _rexkeep_recorder=trap
    trap '_rexkeep_debug "$_"' DEBUG
  else
    _rexkeep_recorder=none
  fi
  [ -n "$(trap -p HUP)" ] || trap '_rexkeep_hup' HUP
  local item
  _rexkeep_hist
  # The question is asked once.
  case "$(declare -p PROMPT_COMMAND 2>/dev/null)" in
    "declare -a"*)
      local -a kept=()
      for item in "${PROMPT_COMMAND[@]}"; do
        [ "$item" = "$_rexkeep_boot" ] || kept+=("$item")
      done
      PROMPT_COMMAND=("${kept[@]}") ;;
    *)
      item="$_rexkeep_boot
"
      PROMPT_COMMAND=${PROMPT_COMMAND/"$item"/} ;;
  esac
}

# With the DEBUG trap, _rexkeep_ready has to be the last thing a prompt
# runs. Put it back there if something was added after it. That takes
# effect from the next prompt on, so it returns 1 for this one.
_rexkeep_last() {
  case "$(declare -p PROMPT_COMMAND 2>/dev/null)" in
    "declare -a"*)
      local n=${#PROMPT_COMMAND[@]} item
      local -a kept=()
      [ "$n" -gt 0 ] && [ "${PROMPT_COMMAND[n-1]}" = _rexkeep_ready ] && return 0
      for item in "${PROMPT_COMMAND[@]}"; do
        [ "$item" = _rexkeep_ready ] || kept+=("$item")
      done
      PROMPT_COMMAND=("${kept[@]}" _rexkeep_ready) ;;
    *)
      local tail='
_rexkeep_ready'
      case $PROMPT_COMMAND in *"$tail") return 0 ;; esac
      PROMPT_COMMAND=${PROMPT_COMMAND//"$tail"/}$tail ;;
  esac
  return 1
}

# Put the saved command at the first prompt, and run it if the policy said
# so (bash 4.0 and later).
#
# The terminal is asked for its status, and its reply is bound to
# _rexkeep_fill. The reply arrives as input, behind anything typed while the
# shell was starting, so the function runs once the line editor is reading
# and knows whether something was typed first. Keys typed before must never
# end up running a command the user has not seen.
#
# A function bound to a key can set the line but cannot run it. The reply is
# therefore bound to two steps: the function, then a second sequence that
# does nothing until the function binds it, to "run the line" or to the key
# that stopped the wait, which is how that key still does what it normally
# does.
_rexkeep_offer() {
  # A line that is already waiting (typed while the shell was starting, or
  # sent by Rex to resume a program) is read before the terminal's reply,
  # which would then go to the program that line starts. Do not ask now;
  # the next prompt does, if the offer still stands.
  if IFS= read -r -t 0 </dev/tty 2>/dev/null; then
    _rexkeep_asked=
    return 0
  fi
  bind '"\e[0n": "\e[7577;1~\e[7577;2~"' 2>/dev/null || return 0
  bind -x '"\e[7577;1~": _rexkeep_fill' 2>/dev/null || return 0
  bind -x '"\e[7577;2~": :' 2>/dev/null || return 0
  _rexkeep_asked=1 _rexkeep_bound=1
  printf '\033[5n' >/dev/tty
}
_rexkeep_unbind() {
  bind -r '\e[0n' 2>/dev/null
  bind -r '\e[7577;1~' 2>/dev/null
  bind -r '\e[7577;2~' 2>/dev/null
}
_rexkeep_say() { printf '\r\033[K\033[2mrexkeep: %s\033[0m\n' "$1" >/dev/tty; }
_rexkeep_fill() {
  [ -n "$_rexkeep_asked" ] || return 0
  _rexkeep_asked=
  local cmd=$_rexkeep_cmd run=$_rexkeep_run note=$_rexkeep_note expect=$_rexkeep_expect
  local foreign=$_rexkeep_foreign key= more back= wait saved REPLY
  if [ -n "$_rexkeep_envfail" ] && [ "$run" != 0 ]; then
    # The command would start in other surroundings than it was started in.
    # Noted like a refusal, so that it holds at the next restart as well.
    run=0 note="not started automatically: $_rexkeep_envfail"
    _rexkeep_declined "$cmd"
  fi
  _rexkeep_cmd='' _rexkeep_run=0 _rexkeep_note='' _rexkeep_expect='' _rexkeep_envfail='' _rexkeep_foreign=''
  [ -n "$cmd" ] || return 0
  if [ -n "$foreign" ]; then
    # A command ran before anything was offered: Rex resumed a program in
    # this pane, and it has ended. If it ran for a while, the pane has moved
    # on. If it ended at once, the saved command is the way back; it is
    # shown, never run.
    if [ $((SECONDS - foreign)) -gt 5 ]; then
      command rm -f -- "$_rexkeep_dir/pending" 2>/dev/null
      return 0
    fi
    run=0
  fi
  if [ -n "$READLINE_LINE" ]; then
    _rexkeep_say "was running: $cmd"
    return 0
  fi
  READLINE_LINE=$cmd
  READLINE_POINT=${#cmd}
  if [ "$run" != 0 ] && [ -n "$expect" ]; then
    # The command is to run as it read, with its alias replaced, when it
    # was recorded. If that alias has appeared, gone or changed since, the
    # line would do something else in this shell: show it and leave it.
    _rexkeep_expand "$cmd"
    saved=$REPLY
    _rexkeep_squeeze "$expect"
    [ "$saved" = "$REPLY" ] || run=0 note="not started: the alias in this line has changed"
  fi
  if [ "$run" = 0 ]; then
    [ -z "$note" ] || _rexkeep_say "$note"
    return 0
  fi
  # A typing mistake in the setting must not remove the wait.
  wait=${REXKEEP_AUTO_DELAY-2}
  case $wait in ''|*[!0-9]*|???*) wait=2 ;; esac
  [ "$wait" -le 60 ] || wait=2
  # Attaching to a session that is still running is not worth a wait.
  [ "$run" = attach ] && wait=0
  if [ "$wait" -gt 0 ]; then
    # Ctrl-C while waiting stops the wait and no more: left to itself it
    # would take the line away as well.
    saved=$(trap -p INT)
    trap 'run=0' INT
    printf '\r\033[K\033[2mrexkeep: in %s s, any key cancels:\033[0m %s' "$wait" "$cmd" >/dev/tty
    if IFS= read -r -s -d '' -n 1 -t "$wait" key </dev/tty; then
      run=0
      # Take what came with it: the rest of a key's sequence, or of a paste.
      while [ "${#key}" -lt 4096 ] && IFS= read -r -s -d '' -n 1 -t 0.02 more </dev/tty; do
        key=$key$more
      done
    fi
    if [ -n "$saved" ]; then eval "$saved"; else trap - INT; fi
    printf '\r\033[K' >/dev/tty
    if [ "$run" = 0 ]; then
      _rexkeep_declined "$cmd"
      case $key in
        ''|[[:cntrl:]]*) ;;
        *)
          # A letter is the start of something the user is typing, perhaps
          # without looking. It must not be typed onto the end of the saved
          # command, where the next Enter would run the two as one line.
          # The line is theirs; the saved command is named and kept in
          # reach.
          READLINE_LINE='' READLINE_POINT=0
          builtin history -s -- "$cmd"
          _rexkeep_hist # the entry just added is not a line the user ran
          _rexkeep_say "was running: $cmd (the Up arrow brings it back)" ;;
      esac
      case $key in
        $'\003'*) key= ;;
        $'\033[200~'*) ;;
        ?*[$'\n\r']*)
          # Several lines at once are a paste the terminal did not mark as
          # one. Only its first line is typed; no line of it is run.
          key=${key%%[$'\n\r']*} ;;
      esac
      # The keys are typed by the second step, after the command where it
      # is still in the line.
      while [ -n "$key" ]; do
        more=${key:0:1} key=${key:1}
        case $more in
          $'\n') back=$back'\C-j' ;;
          $'\r') back=$back'\C-m' ;;
          $'\033') back=$back'\e' ;;
          '"'|'\') back=$back'\'$more ;;
          *) back=$back$more ;;
        esac
      done
      [ -z "$back" ] || bind "\"\\e[7577;2~\": \"$back\"" 2>/dev/null
      return 0
    fi
  fi
  bind '"\e[7577;2~": accept-line' 2>/dev/null
}

_rexkeep_cwd=
# The shell is named by more than its pid: one that replaced itself (exec
# bash) has the same pid and starts counting again, and its saves must not
# be taken for older ones of the shell before.
_rexkeep_inst=$$.$RANDOM$RANDOM
_rexkeep_seq=0
_rexkeep_prompts=0
_rexkeep_status() { return "$1"; }

# The prompt's entry. direnv's hook is run from here where the pane had a
# value, or an environment of its own, over direnv's: that can only go over
# it once direnv has set its own, and direnv's hook may stand after this one
# in the prompt's commands. It finds nothing more to do when its turn comes.
# What direnv exports is evaluated in the scope of its caller, so it is
# called here, where the one local has a name no .envrc will export, and not
# from the function below.
_rexkeep_precmd() {
  local _rexkeep_st=$?
  if [ -n "${_rexkeep_over# }$_rexkeep_venv" ] && [ ! -e "$_rexkeep_root/disabled" ] &&
    declare -F _direnv_hook >/dev/null 2>&1; then
    _direnv_hook
  fi
  _rexkeep_status "$_rexkeep_st"
  _rexkeep_prompt
}

_rexkeep_prompt() {
  local st=$?
  if [ -e "$_rexkeep_root/disabled" ]; then
    # A baseline taken later is not that of a shell that has just started.
    [ -z "$_rexkeep_base" ] || _rexkeep_base=1
    return $st
  fi
  # When the server dies the pane hangs up and the running command is
  # killed. Where bash itself is not (the hangup signal can be ignored from
  # outside), this still runs once. The terminal is gone by then: leave the
  # state as it was, so "running" survives for the next start, and note
  # when, as _rexkeep_hup does.
  if ! { : >/dev/tty; } 2>/dev/null; then
    _rexkeep_ended
    return $st
  fi
  [ -d "$_rexkeep_dir/live" ] || command mkdir -p -m 700 -- "$_rexkeep_dir/live" 2>/dev/null
  if [ -e "$_rexkeep_dir/live/running" ]; then
    command rm -f -- "$_rexkeep_dir/live/running" 2>/dev/null
  fi
  if [ "$_rexkeep_prompts" = 0 ]; then
    _rexkeep_prompts=1
    _rexkeep_install
  else
    # What is in the history now was there before the next line is typed.
    _rexkeep_hist
    if [ "$_rexkeep_prompts" = 1 ]; then
      _rexkeep_prompts=2
      # Where no command can be recorded, a second prompt is all there is
      # to say that the user has moved on from the command offered at the
      # start.
      [ "$_rexkeep_recorder" != none ] ||
        command rm -f -- "$_rexkeep_dir/pending" "$_rexkeep_dir/declined" 2>/dev/null
    fi
  fi
  # Written here and not when the hook loads: a later line of .bashrc may
  # replace PROMPT_COMMAND, and the daemon must then treat the pane as one
  # without a hook.
  { printf '%s\n' "$$" >| "$_rexkeep_dir/hook"; } 2>/dev/null &&
    command chmod 600 "$_rexkeep_dir/hook" 2>/dev/null
  if [ "$PWD" != "$_rexkeep_cwd" ]; then
    _rexkeep_cwd=$PWD
    { printf '%s\n' "$PWD" >| "$_rexkeep_dir/live/.cwd.$$"; } 2>/dev/null &&
      command chmod 600 "$_rexkeep_dir/live/.cwd.$$" 2>/dev/null &&
      command mv -f -- "$_rexkeep_dir/live/.cwd.$$" "$_rexkeep_dir/live/cwd" 2>/dev/null
  fi
  if [ -n "$_rexkeep_env" ]; then
    # Set the saved variables again where a later line of .bashrc replaced
    # them, except those direnv has set for this directory.
    local pair name under= asked=
    while IFS= read -r pair; do
      name=${pair%%=*}
      [ -n "$name" ] || continue
      case $pair in
        *=*) [ "${!name-}" != "${pair#*=}" ] || continue ;;
        *) [ -n "${!name+set}" ] || continue ;;
      esac
      # Something else is showing. If it is direnv's value, rexkeep says
      # what is underneath it: NAME=value, or NAME alone for nothing. The
      # saved value underneath is the pane as it was. Otherwise direnv's
      # value is left alone, but the pane is not as it was, and neither is
      # it when a variable cannot be set: the saved command is not run by
      # itself.
      if [ -n "${DIRENV_DIFF-}" ] && [ -z "$asked" ]; then
        asked=1
        under="
$("${REXKEEP_BIN:-rexkeep}" direnv-names 2>/dev/null)
"
      fi
      case " ${_rexkeep_over-} " in
        *" $name "*)
          # A value the pane had set over direnv's goes over it again.
          _rexkeep_setenv "$pair" || _rexkeep_envfail="$name could not be set"
          continue ;;
      esac
      case $under in
        *"
$pair
"*) ;;
        *"
$name
"*|*"
$name="*) _rexkeep_envfail="direnv has set $name for this directory" ;;
        *) _rexkeep_setenv "$pair" || _rexkeep_envfail="$name could not be set" ;;
      esac
    done <<EOT
$_rexkeep_env
EOT
    _rexkeep_env=
  fi
  _rexkeep_over=
  if [ -n "$_rexkeep_venv" ]; then
    # direnv has had its turn (see _rexkeep_precmd), so the pane's own
    # environment goes over direnv's, as it was. Where it does not take,
    # the pane is not as it was.
    [ -r "$_rexkeep_venv/bin/activate" ] && . "$_rexkeep_venv/bin/activate"
    [ "${VIRTUAL_ENV-}" = "$_rexkeep_venv" ] ||
      _rexkeep_envfail="the Python environment $_rexkeep_venv could not be activated"
    _rexkeep_venv=
  fi
  # Numbered, because the saves of two quick prompts may finish in either
  # order, and the later prompt's must be the one that stays.
  _rexkeep_seq=$((_rexkeep_seq + 1))
  if [ -n "$_rexkeep_base" ]; then
    local fresh=
    [ "$_rexkeep_base" = new ] && [ "$_rexkeep_prompts" = 1 ] && fresh=1
    _rexkeep_base=
    export REXKEEP_BASED=$REX_BLOCK
    ( REXKEEP_FRESH=$fresh "${REXKEEP_BIN:-rexkeep}" snap --env-base --seq "$_rexkeep_inst:$_rexkeep_seq" "$REX_BLOCK" </dev/null >/dev/null 2>&1 & )
  else
    ( "${REXKEEP_BIN:-rexkeep}" snap --env --seq "$_rexkeep_inst:$_rexkeep_seq" "$REX_BLOCK" </dev/null >/dev/null 2>&1 & )
  fi
  if [ -n "$_rexkeep_cmd" ]; then
    if [ -z "$_rexkeep_can_fill" ]; then
      builtin history -s -- "$_rexkeep_cmd"
      _rexkeep_hist # the entry just added is not a line the user ran
      _rexkeep_say "was running: $_rexkeep_cmd (the Up arrow brings it back)"
      [ -z "$_rexkeep_note" ] || _rexkeep_say "$_rexkeep_note"
      _rexkeep_cmd='' _rexkeep_note=''
    elif [ "$_rexkeep_prompts" = 1 ]; then
      _rexkeep_offer
    elif [ -n "$_rexkeep_foreign" ] && [ -z "$_rexkeep_again" ] && [ $((SECONDS - _rexkeep_foreign)) -le 5 ]; then
      # A command ran before the terminal's answer reached the line editor,
      # which is what Rex resuming a program looks like, and it ended at
      # once. The answer went to that program: ask once more.
      _rexkeep_again=1
      _rexkeep_offer
    elif [ -z "$_rexkeep_foreign" ] && [ -z "$_rexkeep_again" ]; then
      # An empty line was entered before the command could be offered:
      # Enter, typed while the shell was starting, came in ahead of the
      # terminal's reply, or was waiting when the question would have been
      # asked. Nothing has run. The reply is still to come, or the question
      # is asked now.
      _rexkeep_again=1
      [ -n "$_rexkeep_asked" ] || _rexkeep_offer
    else
      # The pane has moved on, or the terminal does not answer.
      if [ -n "$_rexkeep_foreign" ]; then
        [ -n "$_rexkeep_again" ] || command rm -f -- "$_rexkeep_dir/pending" 2>/dev/null
      else
        builtin history -s -- "$_rexkeep_cmd"
        _rexkeep_hist # the entry just added is not a line the user ran
        _rexkeep_say "was running: $_rexkeep_cmd (the Up arrow brings it back)"
      fi
      _rexkeep_cmd='' _rexkeep_note='' _rexkeep_asked=''
    fi
  elif [ -n "$_rexkeep_bound" ] && [ "$_rexkeep_prompts" = 2 ]; then
    _rexkeep_bound=
    _rexkeep_unbind
  fi
  if [ "$_rexkeep_recorder" = trap ]; then
    # Where _rexkeep_ready was not last, it is from the next prompt on;
    # for this one, say so here.
    _rexkeep_last || _rexkeep_ready=8
  fi
  return $st
}
# First among the commands of the prompt, so that the others still find the
# exit status of the command the user ran, and _rexkeep_ready last. A line
# break between them, which holds whatever the one before ends in. Where
# bash-preexec is loaded already, it says which command is the user's, and
# anything after its own last command would look like one to it.
case "$(declare -p PROMPT_COMMAND 2>/dev/null)" in
  "declare -a"*)
    case " ${PROMPT_COMMAND[*]} " in
      *" _rexkeep_precmd "*) ;;
      *)
        PROMPT_COMMAND=("$_rexkeep_boot" _rexkeep_precmd "${PROMPT_COMMAND[@]}")
        [ -n "${bash_preexec_imported-}${__bp_imported-}" ] || PROMPT_COMMAND+=(_rexkeep_ready) ;;
    esac ;;
  *)
    case "
${PROMPT_COMMAND-}
" in
      *"
_rexkeep_precmd
"*) ;;
      *)
        PROMPT_COMMAND="$_rexkeep_boot
_rexkeep_precmd${PROMPT_COMMAND:+
$PROMPT_COMMAND}"
        [ -n "${bash_preexec_imported-}${__bp_imported-}" ] || PROMPT_COMMAND="$PROMPT_COMMAND
_rexkeep_ready" ;;
    esac ;;
esac
