#!/bin/sh
# Puts the page of each piece that a worker finished since the last time into the
# run's directory. collect.sh DIR... has the directory of each worker in the order
# of the branches, or an empty argument for one that failed.
set -eu
pages=$MOLA_RUN_DIR/pages
mkdir -p "$pages"
"$MOLA_BIN" board claims "$MOLA_RUN_ID" >"$pages/claims"
for file in lib/*.sh; do
	name=$(basename "$file" .sh)
	# The number of the message with the result, and the branch that posted it. You
	# can finish a piece too, and then there is no branch.
	last=$(awk -v name="$name" '$1 == name && $2 == "done" { b = $0; print $NF, sub(/.*\(branch /, "", b) ? b + 0 : "none" }' "$pages/claims")
	result=${last% *} branch=${last#* }
	test -n "$result" || continue
	# A piece that was done again has a new number, and its old page is no good.
	test "$result" != "$(cat "$pages/$name.result" 2>/dev/null)" || continue
	rm -f "$pages/$name.md"
	n=0
	for dir; do
		if test $n = "$branch" && test -n "$dir" && test -f "$dir/out/$name.md"; then
			cp "$dir/out/$name.md" "$pages/"
		fi
		n=$((n + 1))
	done
	echo "$result" >"$pages/$name.result"
done
