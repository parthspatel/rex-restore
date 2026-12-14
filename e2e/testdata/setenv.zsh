#!/bin/zsh -f
# Checks the hook's function that exports a saved variable.
#
#   zsh -f setenv.zsh /path/to/rex-restore.zsh
emulate -L zsh
work=$(mktemp -d /tmp/rk-setenv-XXXXXX) || exit 2
trap 'rm -rf $work' EXIT
eval "$(sed -n '/^_rex_restore_setenv() {/,/^}/p' $1)"
(( $+functions[_rex_restore_setenv] )) || { print "FAIL  function not found in $1"; exit 1 }
fails=0
check() { if (( $2 )); then print -r -- "ok    $1"; else print -r -- "FAIL  $1"; (( fails++ )); fi }

_rex_restore_setenv 'AWS_PROFILE=prod'; check plain $(( $? == 0 )); [[ $AWS_PROFILE == prod && ${(t)AWS_PROFILE} == *export* ]]; check "plain is exported" $(( $? == 0 ))
_rex_restore_setenv "RK_A=\$(touch $work/ran) \`touch $work/ran\` \${HOME} ; touch $work/ran"
[[ ! -e $work/ran && $RK_A == "\$(touch $work/ran) \`touch $work/ran\` \${HOME} ; touch $work/ran" ]]; check "a value is not expanded or run" $(( $? == 0 ))
_rex_restore_setenv 'RK_B=a=b c  d'; [[ $RK_B == 'a=b c  d' ]]; check "= and spaces in a value" $(( $? == 0 ))
_rex_restore_setenv 'RK_C=(x y)'; [[ $RK_C == '(x y)' && ${(t)RK_C} == scalar-export ]]; check "a value in parentheses stays a string" $(( $? == 0 ))
export RK_D=old; _rex_restore_setenv 'RK_D=new'; [[ $RK_D == new ]]; check "an exported variable is replaced" $(( $? == 0 ))

_rex_restore_setenv 'lower=1'; check "a lower-case name is refused" $(( $? != 0 && ! $+lower ))
_rex_restore_setenv 'RK E=1'; check "a name with a space is refused" $(( $? != 0 ))
_rex_restore_setenv 'x[$(touch '$work'/ran)]=1'; check "a subscript is refused" $(( $? != 0 )); [[ ! -e $work/ran ]]; check "and nothing in it ran" $(( $? == 0 ))
export RK_GONE=1; _rex_restore_setenv 'RK_GONE'; check "a name alone unsets the variable" $(( $? == 0 && ! $+RK_GONE ))
_rex_restore_setenv 'RK_NEVER_SET'; check "unsetting what is not set is fine" $(( $? == 0 ))
typeset -r RK_RO2=keep; _rex_restore_setenv 'RK_RO2' 2>/dev/null; check "a read-only variable is not unset" $(( $? != 0 && $+RK_RO2 ))
typeset -r RK_RO=keep; _rex_restore_setenv 'RK_RO=changed' 2>/dev/null; check "a read-only variable is left alone" $(( $? != 0 )); [[ $RK_RO == keep ]]; check "and keeps its value" $(( $? == 0 ))
typeset -a RK_ARR; RK_ARR=(a b); _rex_restore_setenv 'RK_ARR=flat'; check "an array is left alone" $(( $? != 0 && $#RK_ARR == 2 ))
typeset -i RK_INT=7; _rex_restore_setenv 'RK_INT=8+1'; check "an integer is left alone" $(( $? != 0 && RK_INT == 7 ))
old=$MANPATH; _rex_restore_setenv 'MANPATH=/x'; check "a tied special variable is left alone" $(( $? != 0 )); [[ $MANPATH == $old ]]; check "and keeps its value" $(( $? == 0 ))
() { setopt localoptions ksharrays shwordsplit nounset noclobber; _rex_restore_setenv 'RK_F=a b' }; [[ $RK_F == 'a b' ]]; check "works under the user's options" $(( $? == 0 ))
exit $(( fails > 0 ))
