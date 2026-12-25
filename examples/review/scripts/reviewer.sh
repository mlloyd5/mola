#!/bin/sh
# Stands in for a reviewing agent, with no model call. A real one gets the same
# prompt on stdin, which names the file to review and describes the answer.
# This one's answers are fixed, but it does read the file to its last line: a
# review without the marker there doesn't count.
set -eu
cat >/dev/null
marker=$(tail -n 1 "$MOLA_REVIEW_INPUT")

finding() { # severity title start end body recommendation
	printf '{"severity":"%s","title":"%s","file":"share.sh","line_start":%s,"line_end":%s,"body":"%s","recommendation":"%s"}' "$@"
}
verdict=needs-attention
case $1 in
correctness)
	findings=$(finding high "The shares don't add up to the bill" 6 6 \
		"The division drops the remainder: 100 cents for 3 people gives 33 each, so 1 cent is never paid." \
		"Give the first people one cent more until the remainder is used up.")
	;;
security)
	verdict=approve findings=
	;;
skeptic)
	# One about the same line, one that is wrong, and one about a line that
	# doesn't exist. Models return all three kinds.
	findings=$(finding medium "Nobody to share with ends in a shell error" 5 6 \
		"With 0 people the division fails, and the caller sees a message of the shell." \
		"Check that PEOPLE is at least 1."
		echo ,
		finding low "One person pays nothing" 6 6 "With 1 person the result is 0." ""
		echo ,
		finding low "The usage text is out of date" 40 42 "It names an option that is gone." "")
	;;
*)
	echo "unknown lens $1" >&2
	exit 2
	;;
esac
printf '{"verdict":"%s","summary":"Read the change for %s.","findings":[%s],"end_marker":"%s"}\n' "$verdict" "$1" "$findings" "$marker"
