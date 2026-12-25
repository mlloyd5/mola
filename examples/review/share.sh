#!/bin/sh
# Splits a bill: share.sh CENTS PEOPLE prints what each person pays.
set -eu
cents=$1
people=$2
echo $((cents / people))
