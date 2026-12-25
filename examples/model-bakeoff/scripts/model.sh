#!/bin/sh
# Stands in for three models, with no model call: model.sh amber|birch|cedar
# Real ones get the same prompt on stdin. These make the same mistakes each
# time, so that you can see what the pool should find out.
set -eu
sums() { # one sum on each line of stdin
	while read -r a op1 b op2 c; do
		case $1 in
		amber) echo $((a $op1 b ${op2:-+} ${c:-0})) ;;
		# From left to right, as on a cheap calculator.
		birch) echo $(((a $op1 b) ${op2:-+} ${c:-0})) ;;
		# Right, but loses count above 200.
		cedar) n=$((a $op1 b ${op2:-+} ${c:-0})); [ $n -gt 200 ] && n=$((n - 10)); echo $n ;;
		esac
	done
}
plurals() { # one word on each line of stdin
	while read -r word; do
		case $1:$word in
		birch:mouse) echo mice ;;
		birch:*y | cedar:*y) echo "${word%y}ies" ;;
		birch:*x | cedar:*x) echo "${word}es" ;;
		*) echo "${word}s" ;;
		esac
	done
}
read -r question
case $question in
"Work out"*) sed '/^$/d' | sums "$1" ;;
"Give the plural"*) sed '/^$/d' | plurals "$1" ;;
*)
	case $1 in
	amber) echo "The library that offers opening hours after the usual opening hours." ;;
	birch) echo "Quiet all day. Open all night." ;;
	cedar) echo "Books at night, for everyone who reads at night, every night." ;;
	esac
	;;
esac
