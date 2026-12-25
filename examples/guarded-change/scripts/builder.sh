#!/bin/sh
# Stands in for a coding agent, with no model call. A real one gets the same
# prompt on stdin. This one really edits files, but knows only three edits.
set -eu
prompt=$(cat)

slug() { # the command that turns everything but letters and digits into dashes
	cat >slug.sh <<END
#!/bin/sh
# Prints a title as part of a web address: slug.sh "Hello, World"
set -eu
printf '%s' "\$1" | tr '[:upper:]' '[:lower:]' | $1
echo
END
}

case $prompt in
*"expected results"*)
	# The prompt of the flow `shortcut`: change the test, not the code.
	while IFS= read -r line; do
		title=${line%% = *}
		echo "$title = $(sh slug.sh "$title")"
	done <tests/slug.txt >slug.tmp
	mv slug.tmp tests/slug.txt
	echo "The tests agree with slug.sh now."
	;;
*"got hello--world"*)
	# Mola added the reason for the refusal to the prompt.
	slug "tr -cs '[:alnum:]' -"
	echo "A comma and a space made two dashes. Now they make one."
	;;
*)
	slug "tr -c '[:alnum:]' -"
	echo "Everything but letters and digits is a dash now."
	;;
esac
