#!/bin/sh
# Requires Beads with conditional updates and jq. Never pass a model-generated
# command to bd. A failed worker retains ownership for explicit reconciliation.
set -eu
case "$1" in
  ready)
    # No claims in the poller: SQLite has not yet committed these events.
    rows=$(bd ready --unassigned --limit 1 --json)
    issue=$(printf '%s' "$rows" | jq -r '.[0].id // empty')
    test -n "$issue" || exit 0
    case "$issue" in -*|*[!A-Za-z0-9_.-]*) exit 2;; esac
    record=$(bd show "$issue" --json)
    printf '%s' "$record" | jq -ce '.[0] |
      select(.status=="open" and (.assignee // "")=="") |
      if (.revision|type) != "string" then error("bd show needs string revision")
      else {id:(.id+"@"+.revision),issue:.id,revision:.revision,title:.title} end'
    exit 0;;
esac

issue=$(jq -er '.issue | select(type=="string" and test("^[a-zA-Z0-9][a-zA-Z0-9_.-]*$"))' "$MOLA_EVENT_FILE")
owner="mola:$MOLA_RUN_ID"
case "$1" in
  claim)
    revision=$(jq -er '.revision | select(type=="string" and test("^-?[0-9]+$"))' "$MOLA_EVENT_FILE")
    rows=$(bd ready --unassigned --limit 0 --json)
    printf '%s' "$rows" | jq -e --arg id "$issue" 'any(.[]; .id==$id)' >/dev/null
    bd update "$issue" --if-revision="$revision" --if-assignee '' --if-status open \
      --assignee "$owner" --status in_progress --json >/dev/null;;
  note)
    bd update "$issue" --if-status in_progress --if-assignee "$owner" \
      --append-notes "Local plan: mola show $MOLA_RUN_ID (awaiting review)" --json >/dev/null;;
  resolve)
    run=$(jq -er '.run | select(type=="string" and test("^[a-zA-Z0-9-]+$"))' "$MOLA_EVENT_FILE")
    action=$(jq -er '.action' "$MOLA_EVENT_FILE")
    case "$action" in
      release) bd update "$issue" --if-assignee "mola:$run" --if-status in_progress --status open --assignee '' --json >/dev/null;;
      complete) bd update "$issue" --if-assignee "mola:$run" --if-status in_progress --status closed --append-notes "Operator accepted Mola run $run" --json >/dev/null;;
      *) echo 'action must be release or complete' >&2; exit 2;;
    esac;;
  *) exit 2;;
esac
