#!/bin/sh
# usage: fixes.sh FLOW
#
# For each step of a flow that has failed, print its latest error and what the
# same step returned the next time it passed.
#
# This is an example of a retrieval program that an agent can write for its own
# question. It goes from coarse to fine: the first query finds which steps
# failed and the second reads a part of each, so only that is printed. Needs jq.
set -eu
mola=${MOLA_BIN:-mola}
flow=$(printf %s "$1" | sed "s/'/''/g") # quotes for SQL

"$mola" memory query -json - <<SQL |
SELECT run_id, seq, step, max(started_at) FROM steps
WHERE flow='$flow' AND status='error' GROUP BY step ORDER BY 4 DESC LIMIT 5
SQL
jq -r '.rows[] | "\(.run_id) \(.seq)"' | while read -r run seq; do
	"$mola" memory query -json - <<SQL |
SELECT s.run_id, s.step, substr(s.error,1,500) error, n.run_id passed, substr(n.output,1,500) output
FROM steps s LEFT JOIN steps n
  ON n.flow=s.flow AND n.step=s.step AND n.status='ok' AND n.started_at>s.started_at
WHERE s.run_id='$run' AND s.seq=$seq ORDER BY n.started_at LIMIT 1
SQL
	# To shorten long records first, end this loop with a call to a cheap model.
	jq -r '.rows[] | "\(.step) failed in \(.run_id): \(.error)\n  then passed in \(.passed // "no run yet"): \(.output // "")"'
done
