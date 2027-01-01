# repeat N TEXT: prints TEXT N times, on one line.
# Example: repeat 3 ab
repeat() {
	i=0
	while [ "$i" -lt "$1" ]; do printf '%s' "$2"; i=$((i + 1)); done
	echo
}
