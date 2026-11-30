#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
tools_dir=${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools
jar=$tools_dir/tla2tools-1.8.0.jar
mkdir -p "$tools_dir"
if [[ ! -s "$jar" ]]; then
  curl -fsSL https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar -o "$jar"
fi

scratch=$(mktemp -d)
trap 'find "$scratch" -depth -delete' EXIT
cp "$root/verification/herdr_rpc_broker/HerdrRPCBroker.tla" "$scratch/"
cd "$scratch"

check() {
  local mutation=$1 expected=${2:-} result=0
  cat > model.cfg <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS TypeOK UniquePendingIDs CorrectRouting CanceledCallsStayUndelivered NoWaitingWhileDisconnected
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx512m \
    -cp "$jar" tlc2.TLC -workers 1 -deadlock -config model.cfg HerdrRPCBroker.tla > result.log 2>&1 || result=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ "$result" == 0 ]]
  elif [[ "$result" != 0 ]] && grep -Fq "Invariant $expected is violated" result.log; then
    printf '%s: %s violated as expected\n' "$mutation" "$expected"
  else
    cat result.log
    return 1
  fi
}

check none
check reuse-client-id UniquePendingIDs
check strand-on-disconnect NoWaitingWhileDisconnected
check cancel-keeps-owner CanceledCallsStayUndelivered

cd "$root/backend"
mise x go@1.27.4 -- go test ./pkg/provisioner -run '^TestHerdrRPC' -count=1
