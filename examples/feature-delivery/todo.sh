#!/bin/sh
# Keeps a list in todo.txt, one item on a line.
#   todo.sh add TEXT
#   todo.sh list
set -eu
file=${TODO_FILE:-todo.txt}
touch "$file"
case ${1:-} in
add) printf '%s\n' "$2" >>"$file" ;;
list) awk '{ print NR ". " $0 }' "$file" ;;
*) echo "unknown command: ${1:-none}" >&2; exit 2 ;;
esac
