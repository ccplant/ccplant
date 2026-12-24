#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
tool_dir="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools"
jar="$tool_dir/tla2tools-1.8.0.jar"
mkdir -p "$tool_dir"
if [[ ! -s "$jar" ]]; then
  curl --fail --location --silent --show-error \
    https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar --output "$jar"
fi

scratch=$(mktemp -d)
trap 'find "$scratch" -depth -delete' EXIT
cp "$root/verification/schedule/Schedule.tla" "$scratch/"
cd "$scratch"

check() {
  local one_shot=$1 mutation=$2 expected=${3:-} result=0
  cat > model.cfg <<CFG
CONSTANTS OneShot = $one_shot Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS ActiveOnly UniqueExecution OneShotOnce Fenced
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock -config model.cfg Schedule.tla > result.log 2>&1 || result=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ "$result" == 0 ]]
  else
    if [[ "$result" == 0 ]] || ! rg -Fq "Invariant $expected is violated" result.log; then
      cat result.log
      return 1
    fi
    printf '%s rejects %s at %s\n' "$one_shot" "$mutation" "$expected"
    sed -n '/Error: Invariant/,/states generated/p' result.log
  fi
}
check TRUE none
check FALSE none
check TRUE inactive ActiveOnly
check FALSE replay UniqueExecution
check FALSE manual-replay UniqueExecution
check TRUE reset-admission UniqueExecution
check TRUE retry-unknown OneShotOnce
check TRUE unfenced Fenced
check TRUE unfenced-finalize Fenced
check TRUE stale-edit Fenced

cd "$root/backend"
mise x go@1.26.11 -- go test ./internal/modules/schedule ./internal/interfaces/controllers -run 'Schedule|TestStartAppliesDefaultSessionTTL|TestTriggerStartBindsSignedIdentity' -count=1
