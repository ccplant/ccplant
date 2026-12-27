#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
cache="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools"
jar="$cache/tla2tools-1.8.0.jar"
scratch=$(mktemp -d)
trap 'find "$scratch" -depth -delete' EXIT
mkdir -p "$cache"
if [[ ! -s "$jar" ]]; then
  curl --fail --location --silent --show-error https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar -o "$scratch/tla2tools.jar"
  mv "$scratch/tla2tools.jar" "$jar"
fi

cp "$root"/verification/sandbox_domain_authorization/{SandboxDomainAuthorization,SandboxDomainPublication}.{tla,cfg} "$scratch/"
cd "$scratch"
tlc() {
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC -workers 1 "$@"
}
tlc SandboxDomainAuthorization
tlc SandboxDomainPublication
sed 's/EnforceFence = TRUE/EnforceFence = FALSE/' SandboxDomainPublication.cfg > broken.cfg
if tlc -config broken.cfg SandboxDomainPublication > broken.log 2>&1; then
  cat broken.log
  exit 1
fi
rg 'Invariant (PublicationWasFenced|PublishedBelongsToGeneration) is violated' broken.log

cd "$root/backend"
env -u GH_HOST mise x go@1.26.11 -- go test ./pkg/auth ./internal/infrastructure/repositories ./internal/app -run 'SandboxDomain' -count=1
