#!/bin/sh
# A `before` hook: the agent may work only on a Git branch of its own.
branch=$(git branch --show-current) || exit 1
case $branch in
main | master | "")
	echo "This checkout is on '${branch:-no branch}'. Make a branch for the change first: git switch -c NAME"
	exit 1
	;;
esac
