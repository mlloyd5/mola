#!/bin/sh
# Runs each file in tests/ with an empty list. It works in the current
# directory, which is where the agent worked.
failed=0
TODO_FILE=$(mktemp)
export TODO_FILE
for t in tests/*.sh; do
	: >"$TODO_FILE"
	if sh "$t"; then echo "ok   $t"; else echo "FAIL $t"; failed=1; fi
done
rm -f "$TODO_FILE"
exit $failed
