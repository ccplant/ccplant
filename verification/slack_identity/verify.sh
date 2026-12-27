#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")" && pwd)
cache="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools"
mkdir -p "$cache"
jar="$cache/tla2tools-1.8.0.jar"
scratch=$(mktemp -d)
trap 'find "$scratch" -depth -delete' EXIT
if [[ ! -s "$jar" ]]; then
  curl -fsSL https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar -o "$scratch/tools.jar"
  mv "$scratch/tools.jar" "$jar"
fi
cp "$root/SlackIdentity.tla" "$scratch"
cd "$scratch"
check() {
  printf 'CONSTANT Fence = %s\nSPECIFICATION Spec\nINVARIANTS Bound Consumed Unlinked\n' "$1" > SlackIdentity.cfg
  mise x java@temurin-21 -- java -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC -workers 1 -deadlock SlackIdentity
}
check TRUE
if check FALSE >broken.log 2>&1; then exit 1; fi
rg 'Invariant Bound is violated' broken.log
