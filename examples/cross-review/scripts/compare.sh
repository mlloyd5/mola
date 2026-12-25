#!/bin/sh
# Compares `paginate.sh pages` with a slow way to get the same number: put the
# items on pages one by one. Exit code 1 if they differ.
set -eu
for size in 1 2 3 5; do
	items=0
	while [ $items -le 11 ]; do
		want=0 left=$items
		while [ $left -gt 0 ]; do
			want=$((want + 1)) left=$((left - size))
		done
		got=$(sh paginate.sh pages $items $size) || exit 2
		if [ "$got" -ne "$want" ]; then
			echo "$items items, $size on a page: want $want pages, got $got"
			exit 1
		fi
		items=$((items + 1))
	done
done
echo "pages is right for all sizes tried"
