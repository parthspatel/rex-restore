# Checks the bash hook's function that exports a saved variable.
#
#   bash --norc --noprofile setenv.bash /path/to/rex-restore.bash
work=$(mktemp -d /tmp/rk-setenv-XXXXXX) || exit 2
trap 'rm -rf "$work"' EXIT
eval "$(sed -n '/^_rex_restore_setenv() {/,/^}/p' "$1")"
declare -F _rex_restore_setenv >/dev/null || { echo "FAIL  function not found in $1"; exit 1; }
fails=0
check() { if [ "$2" = 1 ]; then echo "ok    $1"; else echo "FAIL  $1"; fails=$((fails+1)); fi; }
yes() { if "$@"; then echo 1; else echo 0; fi; }

_rex_restore_setenv 'AWS_PROFILE=prod'; check plain "$(( $? == 0 ))"
check "plain is exported" "$(yes test "$(command env | grep '^AWS_PROFILE=')" = AWS_PROFILE=prod)"
_rex_restore_setenv "RK_A=\$(touch $work/ran) \`touch $work/ran\` \${HOME} ; touch $work/ran"
check "a value is not expanded or run" "$(yes test ! -e "$work/ran" -a "$RK_A" = "\$(touch $work/ran) \`touch $work/ran\` \${HOME} ; touch $work/ran")"
_rex_restore_setenv 'RK_B=a=b c  d'; check "= and spaces in a value" "$(yes test "$RK_B" = 'a=b c  d')"
_rex_restore_setenv 'RK_C=(x y)'; check "a value in parentheses stays a string" "$(yes test "$RK_C" = '(x y)')"
export RK_D=old; _rex_restore_setenv 'RK_D=new'; check "an exported variable is replaced" "$(yes test "$RK_D" = new)"

_rex_restore_setenv 'lower=1'; check "a lower-case name is refused" "$(( $? != 0 ))"
_rex_restore_setenv 'RK E=1'; check "a name with a space is refused" "$(( $? != 0 ))"
_rex_restore_setenv 'x[$(touch '"$work"'/ran)]=1'; check "a subscript is refused" "$(( $? != 0 ))"
check "and nothing in it ran" "$(yes test ! -e "$work/ran")"
export RK_GONE=1; _rex_restore_setenv 'RK_GONE'; check "a name alone unsets the variable" "$(( $? == 0 ))"
check "and it is gone" "$(yes test -z "${RK_GONE+set}")"
readonly RK_RO2=keep; _rex_restore_setenv 'RK_RO2'; check "a read-only variable is not unset" "$(( $? != 0 ))"
readonly RK_RO=keep; _rex_restore_setenv 'RK_RO=changed'; check "a read-only variable is left alone" "$(( $? != 0 ))"
check "and keeps its value" "$(yes test "$RK_RO" = keep)"
RK_ARR=(a b); _rex_restore_setenv 'RK_ARR=flat'; check "an array is left alone" "$(( $? != 0 && ${#RK_ARR[@]} == 2 ))"
declare -i RK_INT=7; _rex_restore_setenv 'RK_INT=8+1'; check "an integer is left alone" "$(( $? != 0 && RK_INT == 7 ))"
exit $(( fails > 0 ))
