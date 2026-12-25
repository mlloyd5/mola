#!/bin/sh
# Stands in for the agent that writes the change, with no model call. A real
# one gets the same prompt on stdin. This one can do one task, and one fix.
set -eu
prompt=$(cat)
case $prompt in
*"A review of the change"*)
	old='echo $(($2 \/ $3))' new='echo $((($2 + $3 - 1) \/ $3))'
	sed "s/$old/$new/" paginate.sh >paginate.tmp
	test='test "$(sh paginate.sh pages 101 10)" -eq 11'
	answer="The last page counts now, also when it isn't full."
	;;
*pages*)
	# Right for 100 items, 10 on a page. Not for 101.
	sed -e 's/^set -eu$/# paginate.sh pages ITEMS SIZE    how many pages the items fill\
&/' -e 's/^\*) .*/pages) echo $(($2 \/ $3)) ;;\
&/' paginate.sh >paginate.tmp
	test='test "$(sh paginate.sh pages 100 10)" -eq 10'
	answer="Added the command pages, with a test."
	;;
*)
	echo "this scripted agent only knows how to add the command pages" >&2
	exit 1
	;;
esac
cat paginate.tmp >paginate.sh # keeps the file mode
rm paginate.tmp
sed "s/^echo .*/$(printf '%s' "$test" | sed 's/[&\/]/\\&/g')\\
&/" test.sh >test.tmp
cat test.tmp >test.sh
rm test.tmp
echo "$answer"
