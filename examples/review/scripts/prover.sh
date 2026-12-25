#!/bin/sh
# Stands in for an agent that tries to show each finding with a command. The
# prompt lists them as "finding <id>: <where>: <title>". The commands are its
# own: text from a finding must never become part of one.
set -eu
grep '^finding [0-9]*: ' | while IFS= read -r line; do
	id=${line#finding }
	id=${id%%:*}
	case $line in
	*"add up"*) command='test $(($(sh share.sh 100 3) * 3)) -eq 100' ;;
	*"Nobody"*) command='sh share.sh 100 0 || exit 1' ;;
	*"One person"*) command='test "$(sh share.sh 100 1)" -eq 100' ;;
	*) continue ;;
	esac
	# Exit code 1 says that it wasn't reproduced. That is a result too.
	"$MOLA_BIN" finding reproduce "$id" -run "$command" 2>&1 || test $? -eq 1
done
