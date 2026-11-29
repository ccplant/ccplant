#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
tool_dir="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools"
jar="$tool_dir/tla2tools-1.8.0.jar"
mkdir -p "$tool_dir"
if [[ ! -s "$jar" ]]; then
  curl --fail --location --silent --show-error \
    https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar \
    --output "$jar"
fi
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT
cp "$root/verification/session_route/"SessionRoute.{tla,cfg} "$scratch"
cd "$scratch"

tlc() {
  mise exec java@temurin-21 -- java -XX:+UseParallelGC -cp "$jar" tlc2.TLC \
    -cleanup -deadlock -config "$1" SessionRoute
}

tlc SessionRoute.cfg
if [[ "${1:-}" == "--mutations" ]]; then
  for entry in duplicate:OneRoute upsert:NoResurrection clock:TimestampOrdered \
    forward:NoSuspendedForward early:RuntimeConfirmsReadiness probe:Converges; do
    mutation="${entry%:*}"
    property="${entry#*:}"
    sed "s/\"none\"/\"$mutation\"/" SessionRoute.cfg > "$mutation.cfg"
    if [[ "$mutation" == probe ]]; then
      expected="Temporal property $property was violated"
    else
      expected="Invariant $property is violated"
    fi
    if tlc "$mutation.cfg" > "$mutation.log" 2>&1 || ! rg -Fq "$expected" "$mutation.log"; then
      cat "$mutation.log"
      exit 1
    fi
    printf 'Detected %s mutation (%s)\n' "$mutation" "$property"
    sed -n '/^State 1:/,/^.*states generated/p' "$mutation.log"
  done
fi

cd "$root/backend"
mise exec go@1.26.11 -- go test ./internal/infrastructure/repositories ./internal/interfaces/controllers \
  -run 'Test(SessionRouteSnapshot|RouteTo(Suspended|Resuming)|RemoteObservationPreserves|ManagerHeartbeatWaitsForDirectRuntimeReadiness|ReconcileSessionRoutes)' -count=1
