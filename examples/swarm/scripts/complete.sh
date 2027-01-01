#!/bin/sh
# Exit 0 if every file in lib/ has a page from this run and its piece is done, 1
# if not. A piece that is done without a page is reopened, since no worker could
# claim it otherwise.
set -eu
claims=$("$MOLA_BIN" board claims "$MOLA_RUN_ID") || exit 2
missing=0
for file in lib/*.sh; do
	name=$(basename "$file" .sh)
	finished=0
	printf '%s\n' "$claims" | grep -q "^$name  *done " && finished=1
	if test -s "$MOLA_RUN_DIR/pages/$name.md"; then
		test $finished = 1 || missing=1
		continue
	fi
	missing=1
	test $finished = 0 || "$MOLA_BIN" board reopen "$MOLA_RUN_ID" "$name" "No page of it was left: its worker failed, or wrote none." || exit 2
done
exit $missing
