# slug TEXT: prints TEXT in lower case, with a dash for everything but letters and digits.
# Example: slug "Hello, World"
slug() {
	printf '%s' "$1" | tr '[:upper:]' '[:lower:]' | tr -cs 'a-z0-9' '-'
	echo
}
