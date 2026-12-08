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
cp "$root/verification/manager_control_lifecycle/ManagerControlLifecycle.tla" "$scratch/"
cd "$scratch"

check() {
  local mutation=$1 expected=${2:-} result=0
  cat > model.cfg <<CFG
CONSTANT Mutation = "$mutation"
SPECIFICATION Spec
INVARIANTS DirectDataPlaneOnly RegisteredOwnerOnly ApplyAfterSuccess DeleteAfterSuccess NoResurrection SingleTerminalResult
PROPERTY ConnectedQueueCompletes
CFG
  mise x java@temurin-21 -- java -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock -config model.cfg ManagerControlLifecycle.tla > result.log 2>&1 || result=$?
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
check manager-data DirectDataPlaneOnly
check wrong-owner RegisteredOwnerOnly
check offline-finalize ApplyAfterSuccess
check duplicate-result SingleTerminalResult
check resurrect NoResurrection

cd "$root/backend"
mise x go@1.26.11 clang@23.1.6 -- env CGO_ENABLED=1 CC=clang go test -race ./internal/core/sessionrunner ./internal/interfaces/controllers \
  -run 'TestResolveRoute|Test.*SessionRoute|Test.*Remote.*Route' -count=1
