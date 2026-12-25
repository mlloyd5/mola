#!/bin/sh
# Prints one JSON object for each file in inbox/. Mola runs each "id" once, so
# it doesn't matter that every file is listed every time. The ID has a checksum
# of the content: a file that changes gets a new one, and runs again.
#
# A file name can contain anything: quotes, a line break, text that looks like
# more JSON. So only names of plain characters are printed. For any other, the
# event says what is wrong, and the flow fails with that. Leaving it out would
# hide the file from you.
set -eu
LC_ALL=C
export LC_ALL
for path in inbox/*; do
	# No directories, and no links: one could lead to a file outside inbox/.
	[ -f "$path" ] && [ ! -L "$path" ] || continue
	name=${path#inbox/}
	case $name in
	*[!A-Za-z0-9._\ -]*)
		sum=$(printf '%s' "$name" | cksum | tr ' ' -)
		printf '{"id":"name-%s","problem":"inbox/ has a file whose name has other characters than A-Z a-z 0-9 . _ - and space: rename it"}\n' "$sum"
		;;
	*)
		sum=$(cksum <"$path" | tr ' ' -)
		printf '{"id":"%s@%s","file":"%s"}\n' "$name" "$sum" "$name"
		;;
	esac
done
