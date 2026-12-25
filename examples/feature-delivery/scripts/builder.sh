#!/bin/sh
# Stands in for a coding agent, with no model call. A real one gets the same
# prompt on stdin. This one knows the three tasks of plans/finish-items.md, and
# really edits todo.sh and tests/.
set -eu
prompt=$(cat)

add_command() { # usage-line case-line: adds a command to todo.sh
	awk -v usage="$1" -v line="$2" '
		/^set -eu$/ { print usage }
		/^\*\) / { print line }
		{ print }' todo.sh >todo.new
	cat todo.new >todo.sh # keeps the file mode
	rm todo.new
}

case $prompt in
*"todo.sh done NUMBER"*)
	add_command '#   todo.sh done NUMBER' 'done) sed "$2d" "$file" >"$file.new" && mv "$file.new" "$file" ;;'
	cat >tests/done.sh <<'END'
sh todo.sh add milk
sh todo.sh add eggs
sh todo.sh done 1
test "$(sh todo.sh list)" = "1. eggs"
END
	echo "Added done, which removes the line with that number."
	;;
*"todo.sh left"*)
	add_command '#   todo.sh left' 'left) awk "END { print NR }" "$file" ;;'
	cat >tests/left.sh <<'END'
sh todo.sh add milk
sh todo.sh add eggs
sh todo.sh done 2
test "$(sh todo.sh left)" -eq 1
END
	echo "Added left, which counts the lines."
	;;
*"Nothing to do."*)
	awk '/^list\) / { sub(/ "\$file" ;;$/, ""); sub(/.$/, " END { if (!NR) print \"Nothing to do.\" }&"); $0 = $0 " \"$file\" ;;" } { print }' todo.sh >todo.new
	cat todo.new >todo.sh
	rm todo.new
	echo 'test "$(sh todo.sh list)" = "Nothing to do."' >tests/empty.sh
	echo "An empty list says so now."
	;;
*)
	echo "this scripted agent only knows the tasks of plans/finish-items.md" >&2
	exit 1
	;;
esac
