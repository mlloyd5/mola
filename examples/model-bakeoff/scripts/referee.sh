#!/bin/sh
# Stands in for a model that judges, with no model call. A real one gets the
# same prompt on stdin, with each answer under a line "=== Candidate N ===".
# This one likes the shortest answer.
awk '
	/^=== Candidate / { n = $3; next }
	/^Reply with only/ { n = "" }
	n != "" && NF && (!best || length($0) < best) { best = length($0); winner = n }
	END { printf "{\"winner\": %d, \"reason\": \"It says the same in fewer words.\"}", winner }'
