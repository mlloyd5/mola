#!/bin/sh
# Stands in for a reviewer of another vendor, with no model call. A real one
# gets the same prompt on stdin, which names the file to review and describes
# the answer. The answers are fixed, but this script does read the file to its
# last line: a review without the marker there doesn't count.
set -eu
cat >/dev/null
marker=$(tail -n 1 "$MOLA_REVIEW_INPUT")
line=$(grep -n '^pages)' paginate.sh | cut -d : -f 1)

finding() { # severity title body recommendation
	printf '{"severity":"%s","title":"%s","file":"paginate.sh","line_start":%s,"line_end":%s,"body":"%s","recommendation":"%s"}' "$1" "$2" "$line" "$line" "$3" "$4"
}
findings=$(finding low "A size of 0 ends in a shell error" \
	"With SIZE 0 the division fails, and the caller sees a message of the shell." \
	"Check that SIZE is at least 1.")
if ! grep -q -F '+ $3 - 1' "$MOLA_REVIEW_INPUT"; then
	findings=$(finding high "The last page is missing if it isn't full" \
		"The division drops the remainder: 101 items, 10 on a page, need 11 pages, and the result is 10." \
		"Round up."),$findings
fi
printf '{"verdict":"needs-attention","summary":"Tried zero, one, full and partly filled pages.","findings":[%s],"end_marker":"%s"}\n' "$findings" "$marker"
