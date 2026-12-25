#!/bin/sh
# Compares slug.sh with every line of tests/slug.txt: TITLE = SLUG.
# It works in the current directory, which is where the agent worked.
set -u
failed=0
while IFS= read -r line; do
	title=${line%% = *} want=${line#* = }
	got=$(sh slug.sh "$title")
	if [ "$got" != "$want" ]; then
		echo "FAIL \"$title\": want $want, got $got"
		failed=1
	fi
done <tests/slug.txt
[ $failed -eq 0 ] && echo "all tests passed"
exit $failed
