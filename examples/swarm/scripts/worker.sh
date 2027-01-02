#!/bin/sh
# Stands in for a model that writes documentation, with no model call. A real
# one gets the same prompt on stdin and calls the same `mola board` commands.
set -eu
cat >/dev/null
mkdir -p out
did=
for file in lib/*.sh; do
	name=$(basename "$file" .sh)
	code=0
	"$MOLA_BIN" board claim "$MOLA_RUN_ID" "$name" >/dev/null 2>&1 || code=$?
	case $code in
	0) ;;
	3) continue ;; # another worker has it, or it is done
	*) echo "the board doesn't work" >&2; exit 1 ;;
	esac
	sleep 1 # writing takes time, so the others get pieces too

	# The first draft goes by the comment in the file, and one of them has no
	# example. If the board has an objection to that page, make one up.
	example=$(sed -n 's/^# Example: //p' "$file")
	if [ -z "$example" ] && "$MOLA_BIN" board read "$MOLA_RUN_ID" -kind objection | grep -q "^#.* on $name by"; then
		example="$name 12 0 10"
	fi
	{
		echo "# $name"
		sed -n '1s/^# //p' "$file"
		if [ -n "$example" ]; then
			echo
			echo "    $example"
			echo "    → $(. "./$file"; eval "$example")"
		fi
	} >page.tmp
	mv page.tmp "out/$name.md"
	"$MOLA_BIN" board "done" "$MOLA_RUN_ID" "$name" "Wrote the page${example:+, with an example}." >/dev/null
	did="$did $name"
done
echo "wrote:${did:- nothing}"
