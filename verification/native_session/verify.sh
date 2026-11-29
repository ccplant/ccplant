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
cp "$root/verification/native_session/NativeSession.tla" "$scratch/"
cd "$scratch"

check() {
  local mutation=$1 expected=${2:-} result=0
  cat > model.cfg <<CFG
CONSTANT Mutation = "$mutation"
SPECIFICATION Spec
INVARIANTS NoLateStart DurableDelete RouteFenced Finalized
PROPERTY CleanupConverges
CFG
  mise x java@temurin-21 -- java -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock -config model.cfg NativeSession.tla > result.log 2>&1 || result=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ "$result" == 0 ]]
  elif [[ "$result" != 0 ]] && rg -q "Invariant $expected is violated" result.log; then
    printf '%s rejected by %s\n' "$mutation" "$expected"
  else
    cat result.log
    return 1
  fi
}

check none
check early-publish NoLateStart
check late-create NoLateStart
check unfenced-exec NoLateStart
check volatile-delete DurableDelete
check split-group Finalized
check restore-terminal RouteFenced
check open-route RouteFenced

cd "$root/backend"
mise x go@1.26.11 -- go test -race ./internal/infrastructure/services ./pkg/nativeexecution -run Native -count=1
