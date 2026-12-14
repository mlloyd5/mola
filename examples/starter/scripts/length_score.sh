#!/usr/bin/env bash
# Toy branch score for best-of-n: the length of the branch's output.
wc -c < "$MOLA_BRANCH_OUTPUT_FILE" | tr -d ' '
