#!/bin/sh
# Stands in for a model on the council, with no model call. It gets the pages
# and the board on stdin. council.sh examples|lenient
set -eu
awk -v strict="$1" '
	/^== docs\// { name = $2; sub(/^docs\//, "", name); sub(/\.md$/, "", name); names[++n] = name; next }
	/^== The message board/ { name = "" }
	name != "" && /→/ { shown[name] = 1 }
	END {
		if (strict == "examples")
			for (i = 1; i <= n; i++)
				if (!(names[i] in shown)) {
					printf "{\"verdict\": \"object\", \"piece\": \"%s\", \"reason\": \"The page has no example.\"}\n", names[i]
					exit
				}
		print "{\"verdict\": \"accept\", \"piece\": \"none\", \"reason\": \"Each page says what its function does.\"}"
	}'
