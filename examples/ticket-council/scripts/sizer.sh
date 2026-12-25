#!/bin/sh
# Stands in for a model that sizes up a ticket, with no model call. A real one
# gets the same prompt on stdin. This one goes by a few words of the text, and
# where the text says little, by its temper: sizer.sh bold|plain|wary
set -eu
ticket=$(sed -n '/^Title: /,/^effort is /p' | tr '[:upper:]' '[:lower:]')
case $ticket in
*typo* | *wording* | *rename*)
	effort=easy scope=narrow
	;;
*migrate* | *replace* | *format*)
	effort=hard scope=broad
	[ "$1" = bold ] && effort=medium
	;;
*)
	# Nothing to go by, so each one guesses. Models do that too.
	scope=narrow
	case $1 in
	bold) effort=easy ;;
	plain) effort=medium ;;
	*) effort=hard ;;
	esac
	;;
esac
printf '{"effort": "%s", "scope": "%s"}\n' "$effort" "$scope"
