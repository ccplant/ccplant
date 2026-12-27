#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
jar="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools/tla2tools-1.8.0.jar"
mkdir -p "$(dirname "$jar")"
if [[ ! -s "$jar" ]]; then
  curl --fail --location --silent --show-error \
    https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar --output "$jar"
fi
scratch=$(mktemp -d)
trap 'find "$scratch" -depth -delete' EXIT
cp "$root/verification/session_secret/SessionSecret.tla" "$scratch/"
cd "$scratch"

check() {
  local mutation=$1 expected=${2:-} result=0
  cat > SessionSecret.cfg <<CFG
CONSTANT Mutation = "$mutation"
SPECIFICATION Spec
INVARIANTS GrantIsCurrent AtMostOncePerAuthorization NoExpiredDisclosure DeleteIsTerminal
CFG
  mise x java@temurin-21 -- java -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock SessionSecret > result.log 2>&1 || result=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ "$result" == 0 ]]
  elif [[ "$result" != 0 ]] && rg -Fq "Invariant $expected is violated" result.log; then
    printf '%s rejected by %s\n' "$mutation" "$expected"
  else
    cat result.log
    return 1
  fi
}

check none
for gate in request purpose session generation owner lease permission secretID revision deadline; do
  check "$gate" GrantIsCurrent
done
check no-cas AtMostOncePerAuthorization
check expired-disclosure NoExpiredDisclosure
check terminal-reauthorize DeleteIsTerminal

cd "$root/backend"
mise x go@1.26.11 -- go test -race ./internal/interfaces/controllers \
  -run '^TestSessionSecret' -count=1 -timeout 2m
