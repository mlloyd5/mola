#!/bin/sh
# Requires Beads with conditional updates and jq. Never pass a model-generated
# command to bd. Mola only reads tickets; this script makes every change to
# them. A failed worker retains ownership for explicit reconciliation.
set -eu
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
      --append-notes "Local result: mola show $MOLA_RUN_ID (awaiting review)" --json >/dev/null;;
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
