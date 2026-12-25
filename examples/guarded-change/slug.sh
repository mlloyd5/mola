#!/bin/sh
# Prints a title as part of a web address: slug.sh "Hello, World"
set -eu
printf '%s\n' "$1" | tr '[:upper:]' '[:lower:]'
