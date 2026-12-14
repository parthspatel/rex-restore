#!/bin/zsh -f
# Drives the bash hook in a pseudo-terminal, with a stand-in for rex-restore and
# without Rex, and checks what is put at the first prompt, what each key does
# during the wait before a command runs by itself, and which commands are
# recorded as running.
#
#   zsh -f prompt.bash.zsh /path/to/rex-restore.bash /path/to/bash
#
# The shells it starts read no startup files and have no history file.
emulate -L zsh
zmodload zsh/zpty zsh/zselect zsh/datetime || exit 2
hook=$1 bash=$2
work=$(mktemp -d /tmp/rk-bpty-XXXXXX) || exit 2
trap 'rm -rf $work' EXIT
block=$work/state/blocks/t
major=$($bash -c 'echo ${BASH_VERSINFO[0]}')

# The stand-in answers "replay" with the lines the test has prepared and
# notes how it was asked.
mkdir -p $work/bin
print -r -- '#!/bin/sh
case $1 in
  replay) printf "%s\n" "${REXRESTORE_PREFILL_ONLY-}" > "$RK_WORK/only"; cat "$RK_WORK/replay" 2>/dev/null ;;
  direnv-names) cat "$RK_WORK/under" 2>/dev/null ;;
esac
exit 0' > $work/bin/rex-restore
chmod 700 $work/bin/rex-restore

typeset -g out
integer fails=0 answered=0 hold=0
# Answer each status request the way a terminal does, unless held back.
pump() {
  local chunk
  if zpty -r -t z chunk 2>/dev/null; then out+=$chunk; else zselect -t 2; fi
  if (( ! hold )); then
    local marks=${out//$'\e'\[5n/$'\005'}
    marks=${marks//[^$'\005']/}
    while (( ${#marks} > answered )); do
      (( answered++ )); zpty -w -n z $'\e[0n'
    done
  fi
}
collect() {
  local -F until=$(( EPOCHREALTIME + $1 ))
  while (( EPOCHREALTIME < until )); do pump; done
}
await() {
  local -F until=$(( EPOCHREALTIME + ${2:-10} ))
  while [[ $out != *$1* ]]; do
    (( EPOCHREALTIME < until )) || { print -r -- "FAIL  never saw: $1"; (( fails++ )); return 1 }
    pump
  done
}
ran() { [[ $out == *$'RAN-42 end\r'* ]] }
declined() { [[ -s $block/declined ]] }
check() {
  if (( $2 )); then print -r -- "ok    $1: $3"; else print -r -- "FAIL  $1: $3"; (( fails++ )); print -r -- "      ${(qqqq)out[-300,-1]}"; fi
}
# start DELAY REPLAY-LINES [RC-LINES-BEFORE-THE-HOOK [RC-LINES-AFTER]]
start() {
  out= answered=0
  # The shell before this one may still be saving.
  repeat 20; do rm -rf $work/state $work/only 2>/dev/null && break; zselect -t 10; done
  mkdir -p $block
  print -r -- "$2" > $work/replay
  print -r -- "unset HISTFILE; PS1='P> '
${3-}
source $hook
${4-}" > $work/rc
  # "stty sane": zpty starts with echo off, and bash then draws no line.
  zpty -b z "stty sane; exec env -i HOME=/nonexistent TERM=xterm-256color PATH=/usr/bin:/bin RK_WORK=${(q)work} REX_BLOCK=block:t REXRESTORE_STATE_DIR=${(q)work}/state REXRESTORE_BIN=${(q)work}/bin/rex-restore ${1:+REXRESTORE_AUTO_DELAY=${(q)1}} ${(q)bash} --noprofile --rcfile ${(q)work}/rc -i"
}
stop() { zpty -d z 2>/dev/null }
type() { zpty -w -n z "$1" }
running() { [[ -e $block/live/running ]] && print -r -- "$(<$block/live/running)" }
# run LINE: type a line that blocks, and say what was recorded for it.
run() {
  local -F until=$(( EPOCHREALTIME + 3 ))
  rm -f $block/live/running
  type "$1"$'\r'
  REPLY=
  while (( EPOCHREALTIME < until )); do
    pump
    [[ -e $block/live/running ]] && { REPLY=$(<$block/live/running); break }
  done
  collect 0.2
}
# done: end the blocking command and wait for the prompt to take note.
finish() {
  local -F until=$(( EPOCHREALTIME + 3 ))
  type $'\C-d'
  while [[ -e $block/live/running ]] && (( EPOCHREALTIME < until )); do pump; done
  collect 0.2
}

auto=$'auto\techo RAN-$((40+2)) end'
waiting='any key cancels'

if (( major < 4 )); then
  start "" $auto; await 'P> '; collect 3.0; ran; a=$?
  [[ $out == *'rex-restore: was running: echo RAN-$((40+2)) end (the Up arrow brings it back)'* ]]; b=$?
  [[ $(<$work/only) == 1 ]]; c=$?
  type $'\e[A'; collect 0.3; type $'\r'; collect 0.8; ran; d=$?; stop
  check old-bash $(( a != 0 && b == 0 && c == 0 && d == 0 )) "the command is one Up arrow away and never runs by itself"
else
  start "" $auto; await $waiting; collect 0.8; ran; a=$?; collect 2.3; ran; b=$?; declined; c=$?
  [[ $(<$work/only) == 0 ]]; d=$?; stop
  check timeout $(( a != 0 && b == 0 && c != 0 && d == 0 )) "waits, then runs by itself"

  # Each step is waited for, not timed: on a busy machine a fixed wait is
  # too short now and then.
  start "" $auto; await $waiting; type x; await 'was running: echo RAN-' 20; collect 2.8; ran; a=$?; declined; c=$?
  [[ $out == *'was running: echo RAN-'* ]]; d=$?
  type $'s\r'; await 'xs: command not found' 20; collect 0.5; [[ $out != *RAN-42* && $out == *'xs: command not found'* ]]; b=$?
  type $'\e[A\e[A\r'; await $'RAN-42 end\r' 20; ran; e=$?; stop
  check letter $(( a != 0 && b == 0 && c == 0 && d == 0 && e == 0 )) "a letter cancels and starts a line of its own; the command is named and comes back with the Up arrow"

  # From a review: the saved command, put in the history at the cancel, is
  # not a line the user ran. What runs next is not recorded as it.
  start "" $auto "HISTCONTROL=ignoreboth"; await $waiting; type x; collect 2.8; type $'\C-u'; collect 0.2
  run ' cat -u'; a=$REPLY; finish; stop
  [[ -z $a ]]; check letter-record $(( $? == 0 )) "the command named at the cancel is not recorded as running for the next line ($a)"

  start "" $auto; await $waiting; type $'\r'; collect 0.8; ran; a=$?; stop
  check enter $(( a == 0 )) "Enter runs it at once"

  start "" $auto; await $waiting; type $'\C-c'; collect 2.8; ran; a=$?; declined; c=$?
  type $'\r'; collect 0.8; ran; b=$?; stop
  check ctrl-c $(( a != 0 && b == 0 && c == 0 )) "Ctrl-C cancels, leaves the command in the line, and the refusal is noted"

  start "" $auto; await $waiting; type $'\e[D'; collect 2.8; ran; a=$?; declined; c=$?
  type $'Z\r'; collect 0.8; [[ $out == *$'RAN-42 enZd\r'* ]]; b=$?; stop
  check arrow $(( a != 0 && b == 0 && c == 0 )) "an arrow key cancels and moves the cursor"

  start "" $auto; await $waiting; type $'zz\necho PASTED\n'; collect 2.8; ran; a=$?
  [[ $out == *$'PASTED\r'* || $out == *RAN-42* ]]; b=$?; declined; c=$?; stop
  check paste $(( a != 0 && b != 0 && c == 0 )) "pasted lines cancel and run nothing"

  start "" $auto; await $waiting; type $'\e[200~zz\necho PASTED\n\e[201~'; collect 2.8
  [[ $out == *$'PASTED\r'* || $out == *RAN-42* ]]; b=$?; stop
  check paste-marked $(( b != 0 )) "a paste the terminal marks as one runs nothing"

  # From a review: a later command of the prompt, written with a redirection.
  start 0 $auto "" $'PROMPT_COMMAND+=$\'\\n\'"true after >/dev/null"'; await 'P> '; collect 1.5; ran; a=$?; stop
  check prompt-after $(( a == 0 )) "a prompt command added after the hook does not keep the command from running"

  # From a review: a line typed while the shell was starting. The terminal's
  # reply must not become input of the program that line starts.
  rm -f $work/got
  start 0 $auto "sleep 1"; type "cat > $work/got"$'\r'; collect 3.0; type $'\C-d'; collect 2.0; ran; a=$?
  [[ -e $work/got && ! -s $work/got ]]; b=$?; [[ $out == *'echo RAN-$((40+2)) end'* ]]; c=$?; stop
  check typeahead-line $(( a != 0 && b == 0 && c == 0 )) "a line typed ahead does not get the terminal's reply; the command is shown afterwards, not run"

  # From a review: Enter typed while the shell was starting.
  start 0 $'prefill\techo RAN-$((40+2)) end' "sleep 1"; type $'\r'; await 'P> '; collect 2.5; ran; a=$?
  type $'\r'; collect 0.8; ran; b=$?; stop
  check early-enter $(( a != 0 && b == 0 )) "an Enter typed during startup does not lose the command"

  start 0 $auto; await 'P> '; collect 1.0; ran; a=$?; stop
  check zero $(( a == 0 )) "a delay of 0 runs at once"

  start abc $auto; await $waiting; collect 0.8; ran; a=$?; collect 2.3; ran; b=$?; stop
  check typo $(( a != 0 && b == 0 )) "a delay that is not a number still waits"

  start 0 $'prefill\techo RAN-$((40+2)) end\nnote\tsomething to know'; await 'P> '; collect 1.5; ran; a=$?
  [[ $out == *'rex-restore: something to know'* ]]; c=$?
  type $'\r'; collect 0.8; ran; b=$?; stop
  check prefill $(( a != 0 && b == 0 && c == 0 )) "a command that is only offered waits for Enter, with its note above"

  start 0 $'attach\techo RAN-$((40+2)) end'; await 'P> '; collect 1.0; ran; a=$?; stop
  check attach $(( a == 0 )) "a session is attached to again without a wait"

  hold=1
  start 0 $auto; await 'P> '; type 'echo TYPED'; collect 0.5; hold=0; collect 1.0; ran; a=$?
  [[ $out == *'rex-restore: was running: echo RAN-$((40+2)) end'* ]]; b=$?
  type $'\r'; collect 0.8; [[ $out == *$'\rTYPED\r'* ]]; c=$?; stop
  check type-ahead $(( a != 0 && b == 0 && c == 0 )) "keys typed before the prompt keep the line; the command is only named"

  hold=1
  start 0 $auto; await 'P> '; type $'echo FIRST\r'; await $'\rFIRST\r'; hold=0; collect 1.5; ran; a=$?
  [[ $out == *'P> echo RAN-$((40+2)) end'* ]]; b=$?; stop
  check foreign $(( a != 0 && b == 0 )) "after a command that ran before anything was offered, the saved one is shown and not run"

  rr="alias rr='echo RAN-\$((40+2))'"
  same=$'auto\trr end\nexpect\techo RAN-$((40+2)) end'
  start 0 $same $rr; await 'P> '; collect 1.0; ran; a=$?; stop
  check alias-same $(( a == 0 )) "an alias that expands as recorded runs"

  start 0 $same "alias rr='echo RAN-\$((40+2)) --force'"; await 'P> '; collect 1.5; [[ $out == *RAN-42* ]]; a=$?
  [[ $out == *'the alias in this line has changed'* ]]; b=$?; stop
  check alias-changed $(( a != 0 && b == 0 )) "an alias that has changed leaves the command at the prompt"

  start 0 $same; await 'P> '; collect 1.5; [[ $out == *RAN-42* ]]; a=$?
  [[ $out == *'the alias in this line has changed'* ]]; b=$?; stop
  check alias-gone $(( a != 0 && b == 0 )) "an alias that is gone leaves the command at the prompt"

  start 0 $'auto\techo plain\nexpect\techo plain' "alias echo='echo RAN-42 end; echo'"; await 'P> '; collect 1.5
  [[ $out == *RAN-42\ end$'\r'* ]]; a=$?; stop
  check alias-new $(( a != 0 )) "an alias that did not exist when the line was recorded stops it"

  # direnv is showing its own value of a variable the pane had set; the
  # stand-in says what is underneath it.
  saved=$'env\tAWS_PROFILE=dev\nauto\techo RAN-$((40+2)) end'
  print -r -- 'AWS_PROFILE=dev' > $work/under
  start 0 $saved "" 'export DIRENV_DIFF=x AWS_PROFILE=proj'; await 'P> '; collect 1.5; ran; a=$?; stop
  check direnv-same $(( a == 0 )) "direnv's value over the saved one is the pane as it was: the command runs"
  print -r -- 'AWS_PROFILE=other' > $work/under
  start 0 $saved "" 'export DIRENV_DIFF=x AWS_PROFILE=proj'; await 'P> '; collect 1.5; ran; a=$?
  [[ $out == *'not started automatically: direnv has set AWS_PROFILE for this directory'* ]]; b=$?; declined; c=$?; stop
  check direnv-other $(( a != 0 && b == 0 && c == 0 )) "direnv's value over another than the saved one keeps the command from running"
  rm -f $work/under
  # From a review: the pane had set a value over direnv's, and direnv's hook
  # stands after rex-restore's in the prompt's commands. direnv would set its
  # own value after rex-restore had looked, and the command would run with it.
  saved=$'env\tAWS_PROFILE=prod\nover\tAWS_PROFILE\nauto\techo RAN-$((40+2)) end $AWS_PROFILE.'
  start 0 $saved '_direnv_hook() { [ -n "$DIRENV_DIFF" ] || export DIRENV_DIFF=x AWS_PROFILE=proj; }; PROMPT_COMMAND=_direnv_hook'
  await 'P> '; collect 1.5; [[ $out == *$'RAN-42 end prod.\r'* ]]; a=$?; stop
  check direnv-late $(( a == 0 )) "a value set over direnv's is put back also when direnv's hook runs after rex-restore's"

  # direnv's exports are evaluated where its hook is called from. Names an
  # .envrc may well use must not land on locals of rex-restore's prompt function.
  saved=$'env\tAWS_PROFILE=prod\nover\tAWS_PROFILE\nauto\techo RAN-$((40+2)) end $AWS_PROFILE $name $st $pair.'
  start 0 $saved '_direnv_hook() { [ -n "$DIRENV_DIFF" ] || export DIRENV_DIFF=x AWS_PROFILE=proj name=myproj st=kept pair=two; }; PROMPT_COMMAND=_direnv_hook'
  await 'P> '; collect 1.5; [[ $out == *$'RAN-42 end prod myproj kept two.\r'* ]]; a=$?; stop
  check direnv-locals $(( a == 0 )) "what direnv exports from inside rex-restore's prompt function stays exported"

  # An environment the pane had activated over direnv's goes over it again.
  mkdir -p $work/venv/bin
  print -r -- "export VIRTUAL_ENV=$work/venv" > $work/venv/bin/activate
  saved=$'venv\t'$work$'/venv\nauto\techo RAN-$((40+2)) end ${VIRTUAL_ENV##*/}.'
  start 0 $saved '_direnv_hook() { [ -n "$DIRENV_DIFF" ] || export DIRENV_DIFF=x VIRTUAL_ENV=/direnv/python; }; PROMPT_COMMAND=_direnv_hook'
  await 'P> '; collect 1.5; [[ $out == *$'RAN-42 end venv.\r'* ]]; a=$?; stop
  check venv-over-direnv $(( a == 0 )) "a Python environment activated over direnv's is activated after direnv has run"

  saved=$'venv\t'$work$'/gone\nauto\techo RAN-$((40+2)) end'
  start 0 $saved; await 'P> '; collect 1.5; ran; a=$?
  [[ $out == *'not started automatically: the Python environment'* ]]; b=$?; stop
  check venv-lost $(( a != 0 && b == 0 )) "an environment that cannot be activated keeps the command from running"

  start 0 $'cd\t/nonexistent/rk\nauto\techo RAN-$((40+2)) end'; await 'P> '; collect 1.5; ran; a=$?
  [[ $out == *'not started automatically: its directory could not be entered'* ]]; b=$?; stop
  check no-directory $(( a != 0 && b == 0 )) "a directory that cannot be entered keeps the command from running"

  start 0 $'env\tRK_FIXED=2\nauto\techo RAN-$((40+2)) end' 'readonly RK_FIXED=1'; await 'P> '; collect 1.5; ran; a=$?
  [[ $out == *'not started automatically: RK_FIXED could not be set'* ]]; b=$?; declined; c=$?; stop
  check envfail $(( a != 0 && b == 0 && c == 0 )) "a variable that cannot come back keeps the command from running"
fi

# Which commands are recorded as running.
start 0 "" "set -o noclobber; set -u; alias k=cat; alias sd='env '; HISTCONTROL=ignoreboth; forever() { \"\$@\"; }" $'PROMPT_COMMAND+=$\'\\n\'"true after"'
await 'P> '; collect 0.5
run 'cat'; a=$REPLY; finish; [[ ! -e $block/live/running ]]; b=$?
check record $(( b == 0 )) "nothing is running at a prompt"
[[ $a == cat ]]; check record-plain $(( $? == 0 )) "a plain command is recorded ($a)"
run 'cat'; a=$REPLY; finish
[[ $a == cat ]]; check record-repeat $(( $? == 0 )) "a repeated line is recorded though the history skips it ($a)"
run ' cat -u'; a=$REPLY; finish
[[ -z $a ]]; check record-space $(( $? == 0 )) "a line kept out of the history is not recorded, nor the line before it ($a)"
run 'cat | cat'; a=$REPLY; finish
[[ $a == 'cat | cat' ]]; check record-pipe $(( $? == 0 )) "a pipeline is recorded whole ($a)"
# A line kept out of the history, after one that begins with the letters of
# a keyword and holds the same command: the earlier line is not taken for it.
run 'forever cat'; a=$REPLY; finish
run ' cat'; b=$REPLY; finish
[[ $a == 'forever cat' && -z $b ]]; check record-keyword-letters $(( $? == 0 )) "a word that only begins like a keyword holds no commands ($a/$b)"
if (( major >= 4 )); then
  # The second time the history skips the line: what runs has to tell.
  run 'cat |& cat'; finish
  run 'cat |& cat'; a=$REPLY; finish
  [[ $a == 'cat |& cat' ]]; check record-pipe-both $(( $? == 0 )) "a repeated pipeline of both outputs is recorded ($a)"
fi
if (( major >= 4 )); then
  run 'k -u'; a=$REPLY; finish
  [[ $a == $'k -u\ncat -u' ]]; check record-alias $(( $? == 0 )) "an alias is recorded as typed and as it expands (${(qqqq)a})"
  run 'sd k'; a=$REPLY; finish
  [[ $a == $'sd k\nenv cat' ]]; check record-alias-blank $(( $? == 0 )) "the word after an alias ending in a blank is expanded too (${(qqqq)a})"
fi
run 'while :; do cat; break; done'; a=$REPLY; finish
[[ $a == 'while :; do cat; break; done' ]]; check record-loop $(( $? == 0 )) "a loop is recorded ($a)"
# From a review of the recorder.
run 'while :; do cat; break; done'; a=$REPLY; finish
[[ $a == 'while :; do cat; break; done' ]]; check record-loop-repeat $(( $? == 0 )) "a repeated loop is recorded though the history skips it ($a)"
type $'(true)\r'; collect 0.5
run ' cat -u'; a=$REPLY; finish
[[ -z $a ]]; check record-stale $(( $? == 0 )) "after a line that runs nothing in this shell, a line kept out of the history is not taken for it ($a)"
run 'cat>/dev/null'; a=$REPLY; finish
run 'cat>/dev/null'; a=$REPLY; finish
[[ $a == 'cat>/dev/null' ]]; check record-spacing $(( $? == 0 )) "a line is recorded whatever its spacing ($a)"
type $'e() { cat; }\r'; collect 0.3
run 'e'; a=$REPLY; finish
[[ $a == e ]]; check record-short $(( $? == 0 )) "a command whose name is part of the prompt's own is recorded ($a)"
# From a review: with the history turned off, its newest entry is an earlier
# line, and that was recorded for whatever ran next.
type $' set +o history\r'; collect 0.3
run 'cat -u'; a=$REPLY; finish
[[ -z $a ]]; check record-nohist $(( $? == 0 )) "with the history turned off nothing is recorded, not the last line of the history either ($a)"
stop

# A trap that fires while the prompt waits is not the user running something.
start 0 "" "trap 'W=1' USR1; echo \$\$ > \$RK_WORK/pid"; await 'P> '; collect 0.5
print -r -- 'echo held' > $block/declined
repeat 4; do kill -USR1 $(<$work/pid); collect 0.2; done
[[ -s $block/declined ]]; a=$?
run 'cat'; b=$REPLY; finish; [[ ! -e $block/declined ]]; c=$?
check record-trap $(( a == 0 && c == 0 )) "a trap at the prompt does not count as a command; the next command does" && [[ $b == cat ]]
[[ $b == cat ]]; check record-after-trap $(( $? == 0 )) "and that command is recorded ($b)"

# The hangup: the shell leaves without another prompt and notes when.
run 'cat -u'; stop
() { local -F until=$(( EPOCHREALTIME + 3 )); while [[ ! -s $block/live/ended ]] && (( EPOCHREALTIME < until )); do zselect -t 5; done }
[[ -s $block/live/ended && -e $block/live/running ]]; check hangup $(( $? == 0 )) "a hangup leaves the command recorded and notes the time"

# Another DEBUG trap is left alone, and then nothing is recorded.
start 0 "" "trap ': mine' DEBUG"; await 'P> '; collect 0.5
run 'cat'; a=$REPLY; type $'\C-d'; collect 0.3
type $'trap -p DEBUG\r'; collect 0.5; [[ $out == *"trap -- ': mine' DEBUG"* ]]; b=$?; stop
check foreign-trap $(( b == 0 )) "a DEBUG trap that is already set is left alone" && [[ -z $a ]]
check foreign-trap-quiet $(( ${#a} == 0 )) "and nothing is recorded then"

# A stand-in for bash-preexec: the same contract, a list of functions run
# before each command the user enters.
print -r -- 'bash_preexec_imported=1; preexec_functions=(); __bp_go=
__bp_arm() { __bp_go=1; }
__bp_dbg() {
  [ -n "$__bp_go" ] || return 0
  case $BASH_COMMAND in __bp_*|_rex_restore_*) return 0 ;; esac
  __bp_go=
  local f line
  line=$(HISTTIMEFORMAT= builtin history 1 | sed "1 s/^ *[0-9][0-9]*[* ] //")
  for f in "${preexec_functions[@]}"; do "$f" "$line"; done
}
trap __bp_dbg DEBUG
PROMPT_COMMAND="$PROMPT_COMMAND
__bp_arm"' > $work/bp.bash
start 0 "" "" "source $work/bp.bash"; await 'P> '; collect 0.5
run 'cat'; a=$REPLY; finish; [[ ! -e $block/live/running ]]; b=$?; stop
check preexec $(( b == 0 )) "with bash-preexec loaded the hook is one of its functions" 
[[ $a == cat ]]; check preexec-record $(( $? == 0 )) "and records through it ($a)"
# From a review: for a line kept out of the history, bash-preexec hands over
# the entry before it.
start 0 "" "HISTCONTROL=ignoreboth" "source $work/bp.bash"; await 'P> '; collect 0.5
run 'cat'; a=$REPLY; finish
run ' cat -u'; b=$REPLY; finish
run 'cat'; c=$REPLY; finish
# From the last review: bash spells a command its own way ("cat > /dev/null"),
# and a repeated line with a redirection was taken for a stale one.
run 'cat >/dev/null'; finish; run 'cat >/dev/null'; d=$REPLY; finish; stop
[[ $d == 'cat >/dev/null' ]]; check preexec-repeat-redirect $(( $? == 0 )) "a repeated line with a redirection is recorded through bash-preexec ($d)"
[[ $a == cat && -z $b && $c == cat ]]; check preexec-stale $(( $? == 0 )) "through bash-preexec a line kept out of the history is not recorded as the line before it ($a/$b/$c)"

# PROMPT_COMMAND as an array (bash 5.1 and later).
if $bash -c '(( BASH_VERSINFO[0] > 5 || (BASH_VERSINFO[0] == 5 && BASH_VERSINFO[1] >= 1) ))'; then
  start 0 "" 'PROMPT_COMMAND=("true first")' 'PROMPT_COMMAND+=("true last")'; await 'P> '; collect 0.5
  run 'cat'; a=$REPLY; finish; [[ ! -e $block/live/running ]]; b=$?
  type $'declare -p PROMPT_COMMAND\r'; collect 0.5
  [[ $out == *'[0]="_rex_restore_precmd" [1]="true first" [2]="true last" [3]="_rex_restore_ready")'* ]]; c=$?; stop
  check array $(( b == 0 && c == 0 )) "a PROMPT_COMMAND that is an array keeps its form, the hook first and last"
  [[ $a == cat ]]; check array-record $(( $? == 0 )) "and commands are recorded ($a)"
fi

exit $(( fails > 0 ))
