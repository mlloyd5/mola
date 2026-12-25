#!/bin/sh
# Prints the change to review: what the checkout has and BASE doesn't, or the
# sample if there is no BASE. Files that Git doesn't track yet aren't in it.
set -eu
if [ -n "${1:-}" ]; then
	git diff --no-ext-diff --no-textconv --merge-base --end-of-options "$1"
else
	cat sample.diff
fi
