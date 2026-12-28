#!/usr/bin/env bash
set -euo pipefail
cache="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools"
jar="$cache/tla2tools-1.8.0.jar"
mkdir -p "$cache"
tmp=$(mktemp -d)
trap 'find "$tmp" -depth -delete' EXIT
if [[ ! -s "$jar" ]]; then
  curl -fsSL https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar -o "$tmp/tools.jar"
  mv "$tmp/tools.jar" "$jar"
fi
cp "$(dirname "$0")/TeamMembership.tla" "$tmp"
cd "$tmp"
check() {
  printf 'CONSTANT Broken = "%s"\nSPECIFICATION Spec\nINVARIANTS Bound Expiry Isolation\n' "$1" > TeamMembership.cfg
  mise x java@temurin-21 -- java -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC -workers 1 -deadlock TeamMembership
}
check good
for gate in actor request operation team member role generation lease binding isolation expiry; do
  if check "$gate" >bad.log 2>&1; then exit 1; fi
  expected=Bound
  if [[ $gate == isolation || $gate == expiry ]]; then expected=${gate^}; fi
  grep -q "Invariant $expected is violated" bad.log
  echo "rejected $gate"
done
