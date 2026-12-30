#!/bin/sh
# Start the agent with the given flags. When -token-file is one of them, wait
# until something has put the token there.
set -eu
for flag in "$@"; do
  case $flag in
    -token-file=*) while [ ! -s "${flag#*=}" ]; do sleep 1; done ;;
  esac
done
exec uncontained-agent "$@"
