#!/bin/sh
# Works out which items are on which page of a list.
# paginate.sh first PAGE SIZE     the number of the first item on a page
set -eu
case $1 in
first) echo $((($2 - 1) * $3 + 1)) ;;
*) echo "unknown command $1" >&2; exit 2 ;;
esac
