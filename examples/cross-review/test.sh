#!/bin/sh
# The project's own tests.
set -eu
test "$(sh paginate.sh first 1 10)" -eq 1
test "$(sh paginate.sh first 3 10)" -eq 21
echo "all tests passed"
