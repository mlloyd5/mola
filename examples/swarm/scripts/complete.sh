#!/bin/sh
# Exit 0 if every file in lib/ has a page and its piece is done, 1 if not.
set -eu
claims=$("$MOLA_BIN" board claims "$MOLA_RUN_ID") || exit 2
for file in lib/*.sh; do
	name=$(basename "$file" .sh)
	test -s "docs/$name.md" || exit 1
	printf '%s\n' "$claims" | grep -q "^$name  *done " || exit 1
done
