#!/bin/sh
# Strictly one object. Never put review text or PR metadata in shell source.
set -eu
umask 077
mkdir -p reviews
tmp=$(mktemp reviews/.review.XXXXXXXX)
trap 'rm -f "$tmp"' EXIT
jq -es '
  def text: type == "string" and length > 0;
  if length == 1 and (.[0] |
    type == "object" and (.blocking | type == "boolean") and
    (.summary | text) and (.issues | type == "array") and
    all(.issues[]; (.file | text) and (.problem | text) and
      (.line | type == "number" and . >= 0 and . == floor)))
  then .[0] else error("invalid review schema") end
' "$MOLA_LAST_OUTPUT_FILE" > "$tmp"
mv "$tmp" "reviews/$MOLA_RUN_ID.json"
