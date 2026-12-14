#!/bin/zsh -f
# Drives the hook's line-init widget in a pseudo-terminal and checks what each
# key does during the wait before a command runs by itself.
#
#   zsh -f countdown.zsh /path/to/rex-restore.zsh
#
# The shells it starts read no startup files and have no history file.
emulate -L zsh
zmodload zsh/zpty zsh/zselect || exit 2
hook=$1
zsh=${commands[zsh]:-/bin/zsh}
work=$(mktemp -d /tmp/rk-zpty-XXXXXX) || exit 2
trap 'rm -rf $work' EXIT

# Only the functions under test, without the rest of the hook.
# driver NAME LINE...: a startup file that sets up the command to restore.
driver() {
  local name=$1; shift
  {
    print -r -- 'unset HISTFILE; autoload -Uz add-zsh-hook; zmodload -F zsh/files b:zf_chmod b:zf_rm'
    print -r -- "_rex_restore_dir=$work/block"
    sed -n '/^_rex_restore_expand() {/,/^}/p; /^_rex_restore_declined() {/,/^}/p; /^_rex_restore_line_init() {/,/^}/p; /^_rex_restore_arm() {/,/^}/p; /^_rex_restore_setenv() {/,/^}/p; /^_rex_restore_env_again() {/,/^}/p' $hook
    print -rl -- "$@"
    print -r -- 'add-zsh-hook precmd _rex_restore_arm'
  } > $work/$name.zsh
}
driver driver '_rex_restore_cmd='\''echo RAN-$((40+2)) end'\'' _rex_restore_run=1'
# A command that runs because of what its alias stood for.
driver same 'alias rr='\''echo RAN-$((40+2))'\' \
  '_rex_restore_cmd='\''rr end'\'' _rex_restore_run=1 _rex_restore_expect='\''echo RAN-$((40+2)) end'\'
driver changed 'alias rr='\''echo RAN-$((40+2)) --force'\' \
  '_rex_restore_cmd='\''rr end'\'' _rex_restore_run=1 _rex_restore_expect='\''echo RAN-$((40+2)) end'\'
driver list 'alias rr='\''echo RAN-$((40+2));'\' \
  '_rex_restore_cmd='\''rr end'\'' _rex_restore_run=1 _rex_restore_expect='\''echo RAN-$((40+2)) end'\'
# No alias when recorded; one of that name in the new shell.
driver new 'alias echo='\''echo RAN-42 end; echo'\' \
  '_rex_restore_cmd='\''echo plain'\'' _rex_restore_run=1 _rex_restore_expect='\''echo plain'\'
driver gone '_rex_restore_cmd='\''rr end'\'' _rex_restore_run=1 _rex_restore_expect='\''echo RAN-$((40+2)) end'\'
driver global 'alias rr='\''echo RAN-$((40+2))'\' 'alias -g end='\''end; echo MORE'\' \
  '_rex_restore_cmd='\''rr end'\'' _rex_restore_run=1 _rex_restore_expect='\''echo RAN-$((40+2)) end'\'

# direnv is showing its own value of a variable the pane had set. "under"
# is what a stand-in for rex-restore says is underneath it.
print -r -- '#!/bin/sh
[ "$1" = direnv-names ] && cat "$RK_UNDER"
exit 0' > $work/rex-restore; chmod 700 $work/rex-restore
print -r -- 'AWS_PROFILE=dev' > $work/under-same
print -r -- 'AWS_PROFILE=other' > $work/under-other
print -r -- 'AWS_PROFILE' > $work/under-none
for name in same other none; do
  driver direnv-$name "export REXRESTORE_BIN=$work/rex-restore RK_UNDER=$work/under-$name DIRENV_DIFF=x AWS_PROFILE=proj" \
    '_rex_restore_env=(AWS_PROFILE=dev); _rex_restore_env_again' \
    '_rex_restore_cmd='\''echo RAN-$((40+2)) end'\'' _rex_restore_run=1'
done
driver direnv-unset "export REXRESTORE_BIN=$work/rex-restore RK_UNDER=$work/under-none DIRENV_DIFF=x AWS_PROFILE=proj" \
  '_rex_restore_env=(AWS_PROFILE); _rex_restore_env_again' \
  '_rex_restore_cmd='\''echo RAN-$((40+2)) end'\'' _rex_restore_run=1'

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
# await TEXT SECONDS: read until TEXT has been printed. Keys are only sent
# once the wait has visibly started; sent earlier they would be type-ahead,
# which the hook treats differently.
await() {
  local chunk
  local -F until=$(( EPOCHREALTIME + ${2:-10} ))
  while [[ $out != *$1* ]]; do
    (( EPOCHREALTIME < until )) || { print -r -- "FAIL  never saw: $1"; (( fails++ )); return 1 }
    if zpty -r -t z chunk 2>/dev/null; then out+=$chunk; else zselect -t 3; fi
  done
}
waiting='any key cancels'
declined() { [[ -s $work/block/declined ]] }
check() { # name, condition result, description
  if (( $2 )); then print -r -- "ok    $1: $3"; else print -r -- "FAIL  $1: $3"; (( fails++ )); fi
}
start() { # delay setting ("" for the default), driver name (optional)
  out=
  rm -rf $work/block; mkdir -p $work/block
  # zpty joins its arguments into one command line, so quote what may hold a
  # space, and do not pass the caller's PATH at all.
  zpty -b z "env -i HOME=/nonexistent TERM=xterm-256color PATH=/usr/bin:/bin ${1:+REXRESTORE_AUTO_DELAY=${(q)1}} ${(q)zsh} -f -i"
  zpty -w z "PS1='P> '; source $work/${2:-driver}.zsh"
}
stop() { zpty -d z 2>/dev/null }

zmodload zsh/datetime

start ""; await $waiting; collect 0.8; ran; a=$?; collect 2.3; ran; b=$?; declined; c=$?; stop
check timeout $(( a != 0 && b == 0 && c != 0 )) "waits, then runs by itself"

start ""; await $waiting; zpty -w -n z x; collect 2.8; ran; a=$?; declined; c=$?
[[ $out == *'was running: echo RAN-'* ]]; d=$?
zpty -w -n z $'s\r'; collect 0.8; [[ $out != *RAN-42* && $out == *'command not found: xs'* ]]; b=$?
zpty -w -n z $'\e[A\e[A\r'; collect 0.8; ran; f=$?; stop
check letter $(( a != 0 && b == 0 && c == 0 && d == 0 && f == 0 )) "a letter cancels and starts a line of its own; the command is named and comes back with the Up arrow"

# From a review: the Up arrow must bring the command back at once, before
# any line has been entered.
start ""; await $waiting; zpty -w -n z x; collect 2.8; zpty -w -n z $'\C-u\e[A'; collect 0.3
zpty -w -n z $'\r'; collect 0.8; ran; a=$?; stop
check letter-up $(( a == 0 )) "after a letter cancelled, the first Up arrow brings the command back"

start ""; await $waiting; zpty -w -n z $'\r'; collect 0.6; ran; a=$?; stop
check enter $(( a == 0 )) "Enter runs it at once"

start ""; await $waiting; zpty -w -n z $'\C-c'; collect 2.8; ran; a=$?; declined; c=$?
zpty -w -n z $'\r'; collect 0.8; ran; b=$?; stop
check ctrl-c $(( a != 0 && b == 0 && c == 0 )) "Ctrl-C cancels, leaves the command in the line, and the refusal is noted"

start ""; await $waiting; zpty -w -n z $'\e[A'; collect 2.8; ran; a=$?; declined; c=$?; stop
check arrow $(( a != 0 && c == 0 )) "an arrow key cancels"

start ""; await $waiting; zpty -w -n z $'\e[200~zz\necho PASTED\n\e[201~'; collect 2.8; ran; a=$?
[[ $out == *$'PASTED\r'* ]]; b=$?; declined; c=$?; stop
check paste $(( a != 0 && b != 0 && c == 0 )) "pasted lines cancel and run nothing"
# From a review: nor is the pasted text put after the saved command, where
# one Enter would run the two as one line.
start ""; await $waiting; zpty -w -n z $'\e[200~zz\e[201~'; collect 2.8; zpty -w -n z $'\r'; collect 0.8
[[ $out != *RAN-42* && $out == *'command not found: zz'* ]]; a=$?; stop
check paste-own-line $(( a == 0 )) "pasted text starts a line of its own"

start 0; collect 1.0; ran; a=$?; stop
check zero $(( a == 0 )) "a delay of 0 runs at once"

start abc; await $waiting; collect 0.8; ran; a=$?; collect 2.3; ran; b=$?; stop
check typo $(( a != 0 && b == 0 )) "a delay that is not a number still waits"

start 0 same; collect 1.0; ran; a=$?; stop
check alias-same $(( a == 0 )) "an alias that expands as recorded runs"

for name in changed gone global list; do
  start 0 $name; collect 1.5; [[ $out == *RAN-42* ]]; a=$?
  [[ $out == *$'rr end\r\r\nrex-restore: not started: the alias in this line has changed'* ]]; b=$?; stop
  check alias-$name $(( a != 0 && b == 0 )) "an alias that is $name leaves the command at the prompt"
done

start 0 new; collect 1.5; [[ $out == *RAN-42* ]]; a=$?
[[ $out == *'the alias in this line has changed'* ]]; b=$?; stop
check alias-new $(( a != 0 && b == 0 )) "an alias that did not exist when the line was recorded stops it"

# These start a stand-in program at the prompt; on a busy machine that takes
# a while, so the outcome is waited for and not a fixed time.
start 0 direnv-same; await $'RAN-42 end\r' 20; ran; a=$?; stop
check direnv-same $(( a == 0 )) "direnv's value over the saved one is the pane as it was: the command runs"
start 0 direnv-unset; await $'RAN-42 end\r' 20; ran; a=$?; stop
check direnv-unset $(( a == 0 )) "direnv's value over a variable the pane had unset, likewise"
for name in other none; do
  start 0 direnv-$name; await 'not started automatically' 20; collect 0.8; [[ $out == *RAN-42* ]]; a=$?
  [[ $out == *'not started automatically: direnv has set AWS_PROFILE for this directory'* ]]; b=$?; declined; c=$?; stop
  check direnv-$name $(( a != 0 && b == 0 && c == 0 )) "direnv's value over another than the saved one keeps the command from running"
done

exit $(( fails > 0 ))
