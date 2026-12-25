---
title: Finish items
---

## Problem

People can add items to the list, but not get rid of them. An empty list
prints nothing, which looks like an error.

## Approach

Stay with the text file and POSIX sh. Every command gets a test in `tests/`.

## Tasks

### done: Remove an item that is done
type: feature
priority: 1
files: [todo.sh, tests/done.sh]
check: tests

Add `todo.sh done NUMBER`. It removes the item that `list` shows with that
number.

Done when:
- a test removes the first of two items and still finds the second

### left: Count what is left to do
type: feature
after: done
files: [todo.sh, tests/left.sh]
check: tests

Add `todo.sh left`. It prints how many items are on the list.

Done when:
- a test adds two items, finishes one, and gets 1

### empty: Say when the list is empty
type: bug
after: left
files: [todo.sh, tests/empty.sh]
check: tests

`todo.sh list` prints nothing for an empty list. It should print "Nothing to do."

Done when:
- a test lists an empty file
