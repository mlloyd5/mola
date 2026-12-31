#!/bin/sh
# Stands in for a reviewer, with no model call. A real one gets the same prompt
# on stdin. The answers are fixed, but this script does read the change to its
# last line: a review without the marker there doesn't count.
set -eu
cat >/dev/null
verdict=approve findings=
if grep -q '^+done)' "$MOLA_REVIEW_INPUT" && ! grep -q '^+.*no item' "$MOLA_REVIEW_INPUT"; then
	line=$(grep -n '^done)' todo.sh | cut -d : -f 1)
	verdict=needs-attention
	findings=$(printf '{"severity":"medium","title":"A number that is not on the list is ignored","file":"todo.sh","line_start":%s,"line_end":%s,"body":"With two items, done 7 removes nothing and exits with 0, so a typing error looks like success.","recommendation":"Check the number against the length of the list."}' "$line" "$line")
fi
printf '{"verdict":"%s","summary":"Compared the change with the ticket and its tests.","findings":[%s],"end_marker":"%s"}\n' \
	"$verdict" "$findings" "$(tail -n 1 "$MOLA_REVIEW_INPUT")"
