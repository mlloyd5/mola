#!/bin/sh
# The project's own check. It passes, although share.sh is wrong.
set -eu
cd "$(dirname "$0")"
test "$(sh share.sh 100 4)" -eq 25
test "$(sh share.sh 90 1)" -eq 90
echo "2 tests passed"
