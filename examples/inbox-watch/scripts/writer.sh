#!/bin/sh
# Stands in for a model that writes, with no model call: writer.sh summary|digest
# A real one gets the same prompt on stdin. This one skips the instructions,
# which end at the first empty line, and shortens what follows.
sed '1,/^$/d' | case $1 in
summary) awk 'NF && first == "" { first = $0 } { words += NF } END { printf "%s (%d words)\n", first, words }' ;;
digest) awk 'NF { print "- " $0; n++ } END { print n " texts came in." }' ;;
esac
