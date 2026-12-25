#!/bin/sh
# Scores one branch: which share of its lines are the same as in the file with
# the right answers. score.sh FILE
awk 'NR == FNR { want[FNR] = $0; n = FNR; next } $0 == want[FNR] { right++ } END { print right / n }' "$1" "$MOLA_BRANCH_OUTPUT_FILE"
