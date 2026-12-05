#!/bin/sh
# Run a command with .env, in the current directory, filling only the variables the environment leaves unset: what the
# caller exported, even as an empty value, wins over .env. make livecheck runs the livecheck through it from the root
# of the checkout.
#
# .env is read as shell with set -a, so each of its NAME=value lines is exported. The caller's exported environment is
# saved before and restored after (export -p quotes every value so that eval gives it back unchanged). It prints
# nothing of its own. If a value cannot be restored (a readonly variable, such as an exported SHELLOPTS under bash),
# the shell stops with that error and the command does not run.
set -eu
saved=$(export -p)
if [ -f .env ]; then
  set -a
  # shellcheck source=/dev/null
  . ./.env
  set +a
  eval "${saved}"
fi
exec "$@"
