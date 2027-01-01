#!/bin/sh
# Stands in for a reviewing agent, with no model call. It reads the diff that
# Mola wrote, to its last line: a review without the marker there doesn't count.
set -eu
cat >/dev/null
verdict=approve findings=
if grep -q '^+.*|| echo "usage' "$MOLA_REVIEW_INPUT"; then
	verdict=needs-attention
	findings='{"severity":"high","title":"It greets nobody before it complains","file":"greet.sh","line_start":4,"line_end":4,"body":"Without a name it prints hello first, and exits with 0.","recommendation":"Check the arguments first, and exit with 2."}'
fi
printf '{"verdict":"%s","summary":"Read the commits.","findings":[%s],"end_marker":"%s"}\n' \
	"$verdict" "$findings" "$(tail -n 1 "$MOLA_REVIEW_INPUT")"
