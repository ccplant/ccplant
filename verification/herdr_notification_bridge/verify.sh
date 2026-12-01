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
cp "$root/verification/herdr_notification_bridge/HerdrNotificationBridge.tla" "$scratch/"
cd "$scratch"

check() {
  local mutation=$1 expected=${2:-} result=0
  cat > HerdrNotificationBridge.cfg <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS TypeOK NoStartupNotification NotifyOnlySettled NotifyAfterWorking ExplicitReportSuppressesFallback AtMostOncePerTurn
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock HerdrNotificationBridge > result.log 2>&1 || result=$?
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
check startup NoStartupNotification
check blocked NotifyOnlySettled
check skip-working NotifyAfterWorking
check ignore-report ExplicitReportSuppressesFallback
check duplicate AtMostOncePerTurn

cd "$root/backend"
mise x go@1.26.11 -- go test ./pkg/provisioner \
  -run 'Test(RunHerdrNotificationBridge|HerdrCompletionMessages|WatchHerdrChildCompletions)' \
  -count=1 -timeout 2m
