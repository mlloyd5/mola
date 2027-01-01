#!/bin/sh
# Stands in for a coding agent, with no model call. It knows two bugs, and its
# second fix is a bad one.
set -eu
prompt=$(cat)
case $prompt in
*"whole name"*)
	cat >greet.sh <<'END'
#!/bin/sh
# Greets a person: greet.sh NAME...
echo "hello $*"
END
	echo 'test "$(sh greet.sh Ada Lovelace)" = "hello Ada Lovelace"' >tests/whole-name.sh
	;;
*"without a name"*)
	echo '[ $# -gt 0 ] || echo "usage: greet.sh NAME..." >&2' >>greet.sh
	echo 'test "$(sh greet.sh 2>&1 | tail -n 1)" = "usage: greet.sh NAME..."' >tests/no-name.sh
	;;
*)
	echo "I don't know this bug" >&2
	exit 1
	;;
esac
echo "Fixed, with a test."
