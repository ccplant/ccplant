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
cp "$root/verification/session_route_convergence/"SessionRouteConvergence.{tla,cfg} "$scratch"
cd "$scratch"

tlc() {
  mise exec java@temurin-21 -- java -XX:+UseParallelGC -cp "$jar" tlc2.TLC \
    -cleanup -deadlock -config "$1" SessionRouteConvergence
}

tlc SessionRouteConvergence.cfg
if [[ "${1:-}" == "--mutations" ]]; then
  for entry in stale_session:SessionTimestampOrdered stale_route:RouteTimestampOrdered \
    stale_sse:SSETimestampOrdered early_ready:RuntimeConfirmsReadiness \
    resume_race:ResumeHasWorkload resurrect:NoTerminalResurrection \
    drop_final:EventuallyConverges leak_allocation:EventuallyConverges; do
    mutation="${entry%:*}"
    property="${entry#*:}"
    sed "s/\"none\"/\"$mutation\"/" SessionRouteConvergence.cfg > "$mutation.cfg"
    if [[ "$mutation" == drop_final || "$mutation" == leak_allocation ]]; then
      expected="Temporal property $property was violated"
    else
      expected="Invariant $property is violated"
    fi
    if tlc "$mutation.cfg" > "$mutation.log" 2>&1 || ! rg -Fq "$expected" "$mutation.log"; then
      cat "$mutation.log"
      exit 1
    fi
    printf 'Detected %s mutation (%s)\n' "$mutation" "$property"
  done
fi

"$root/verification/session_status_propagation/verify.sh"
"$root/verification/session_route/verify.sh" --mutations

cd "$root/backend"
mise exec go@1.26.11 -- go test ./internal/interfaces/controllers \
  -run 'Test(RouteStatusRelayRejectsStaleDuplicateAndPostTerminalEvents|RemoteStatusReachesSubscribersOnOtherReplicas|ManagerHeartbeatWaitsForDirectRuntimeReadiness|ReconcileSessionRoutes|DeleteDirectRuntimeUsesAllocatedRunnerID)' -count=1
mise exec go@1.26.11 -- go test ./internal/infrastructure/services \
  -run 'TestEnsureSessionWorkload(WaitsForSuspendedPodDeletionBeforeRecreate|RecreatesMissingDeployment|KeepsLocalManagerResumeBehavior)' -count=1
