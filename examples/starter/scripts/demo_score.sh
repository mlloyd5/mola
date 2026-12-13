#!/usr/bin/env bash
# Fake score that improves each attempt: 0.2, 0.4, 0.6, 0.8 ...
n=$(( $(cat "$MOLA_RUN_DIR/demo_count" 2>/dev/null || echo 0) + 1 ))
echo "$n" > "$MOLA_RUN_DIR/demo_count"
echo "scoring attempt $n" >&2
awk -v n="$n" 'BEGIN { printf "%.1f\n", n * 0.2 }'
