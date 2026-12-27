#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cache="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools"
jar="$cache/tla2tools-1.8.0.jar"
mkdir -p "$cache"
if [[ ! -s "$jar" ]]; then
  curl --fail --location --silent --show-error \
    https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar --output "$jar"
fi
scratch=$(mktemp -d)
trap 'find "$scratch" -depth -delete' EXIT
cp "$root/verification/session_manager/SessionManager.tla" "$scratch/"
cd "$scratch"
for mutation in none allocation registration admin permission scope request target operation generation version expiry manager runner pool active token stream restore route emptyPayload; do
  cat >SessionManager.cfg <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS Binding
CFG
  status=0
  mise x java@temurin-21 -- java -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC -workers 1 -deadlock SessionManager >result.log 2>&1 || status=$?
  if [[ "$mutation" == none ]]; then
    if ((status)); then cat result.log; exit 1; fi
    grep 'distinct states found' result.log
  else
    invariant=Binding
    test "$status" != 0
    grep "Invariant $invariant is violated" result.log
  fi
done
