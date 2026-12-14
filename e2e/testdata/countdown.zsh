#!/bin/zsh -f
# Drives the hook's line-init widget in a pseudo-terminal and checks what each
# key does during the wait before a command runs by itself.
#
#   zsh -f countdown.zsh /path/to/rexkeep.zsh
#
# The shells it starts read no startup files and have no history file.
emulate -L zsh
zmodload zsh/zpty zsh/zselect || exit 2
hook=$1
zsh=${commands[zsh]:-/bin/zsh}
work=$(mktemp -d /tmp/rk-zpty-XXXXXX) || exit 2
trap 'rm -rf $work' EXIT

# Only the two functions under test, without the rest of the hook.
{
  print -r -- 'unset HISTFILE; autoload -Uz add-zsh-hook'
  sed -n '/^_rexkeep_line_init() {/,/^}/p; /^_rexkeep_arm() {/,/^}/p' $hook
  print -r -- '_rexkeep_cmd='\''echo RAN-$((40+2)) end'\'' _rexkeep_run=1'
  print -r -- 'add-zsh-hook precmd _rexkeep_arm'
} > $work/driver.zsh

typeset -g out
fails=0

# collect SECONDS: read the terminal's output for that long.
collect() {
  local chunk
  local -F until=$(( EPOCHREALTIME + $1 ))
  while (( EPOCHREALTIME < until )); do
    if zpty -r -t z chunk 2>/dev/null; then out+=$chunk; else zselect -t 3; fi
  done
}
ran() { [[ $out == *$'RAN-42 end\r'* ]] }
check() { # name, condition result, description
  if (( $2 )); then print -r -- "ok    $1: $3"; else print -r -- "FAIL  $1: $3"; (( fails++ )); fi
}
start() { # delay setting ("" for the default)
  out=
  # zpty joins its arguments into one command line, so quote what may hold a
  # space, and do not pass the caller's PATH at all.
  zpty -b z "env -i HOME=/nonexistent TERM=xterm-256color PATH=/usr/bin:/bin ${1:+REXKEEP_AUTO_DELAY=${(q)1}} ${(q)zsh} -f -i"
  zpty -w z "PS1='P> '; source $work/driver.zsh"
}
stop() { zpty -d z 2>/dev/null }

zmodload zsh/datetime

start ""; collect 1.2; ran; a=$?; collect 2.3; ran; b=$?; stop
check timeout $(( a != 0 && b == 0 )) "waits, then runs by itself"

start ""; collect 0.7; zpty -w -n z x; collect 2.8; ran; a=$?
zpty -w -n z $'\r'; collect 0.8; [[ $out == *$'RAN-42 endx\r'* ]]; b=$?; stop
check letter $(( a != 0 && b == 0 )) "a letter cancels and is typed after the command"

start ""; collect 0.7; zpty -w -n z $'\r'; collect 0.6; ran; a=$?; stop
check enter $(( a == 0 )) "Enter runs it at once"

start ""; collect 0.7; zpty -w -n z $'\C-c'; collect 2.8; ran; a=$?
zpty -w -n z $'\r'; collect 0.8; ran; b=$?; stop
check ctrl-c $(( a != 0 && b == 0 )) "Ctrl-C cancels and leaves the command in the line"

start ""; collect 0.7; zpty -w -n z $'\e[A'; collect 2.8; ran; a=$?; stop
check arrow $(( a != 0 )) "an arrow key cancels"

start ""; collect 0.7; zpty -w -n z $'\e[200~zz\necho PASTED\n\e[201~'; collect 2.8; ran; a=$?
[[ $out == *$'PASTED\r'* ]]; b=$?; stop
check paste $(( a != 0 && b != 0 )) "pasted lines cancel and run nothing"

start 0; collect 1.0; ran; a=$?; stop
check zero $(( a == 0 )) "a delay of 0 runs at once"

start abc; collect 1.2; ran; a=$?; collect 2.3; ran; b=$?; stop
check typo $(( a != 0 && b == 0 )) "a delay that is not a number still waits"

exit $(( fails > 0 ))
