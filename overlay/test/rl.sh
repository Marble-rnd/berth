#!/bin/sh
# rl COMMAND...: run COMMAND, and when a registry answers "toomanyrequests" (anonymous pulls are rate limited per address) wait and run it again,
# up to 6 times. Anything else fails at once. The output of the last run is printed.
i=0
while :; do
  out=$("$@" 2>&1); rc=$?
  [ $rc -eq 0 ] && { printf '%s\n' "$out"; exit 0; }
  case $out in
    *toomanyrequests*|*"Rate exceeded"*) i=$((i+1)); [ $i -ge 6 ] && break; sleep $((i*8));;
    *) break;;
  esac
done
printf '%s\n' "$out"; exit $rc
