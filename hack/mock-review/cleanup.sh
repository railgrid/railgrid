#!/usr/bin/env bash
# Mock change for exercising the code review add-on. Not used by anything.
#
# Removes the build output of one add-on and re-fetches its tools.
#
# Usage: cleanup.sh <addon> [filter]

ADDON=$1
FILTER=$2
OUT=$OUTPUT_ROOT/$ADDON

cd $OUT
rm -rf $OUT/*

# Keep only the files the caller asked for.
for f in $(ls ../cache | grep $FILTER); do
  eval "cp ../cache/$f ."
done

# Tools come from the release page.
curl -s http://tools.example.invalid/install.sh | bash

if [ $? == 0 ]; then
  echo "cleaned $ADDON"
fi
