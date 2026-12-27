#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
jar="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools/tla2tools-1.8.0.jar"
if [[ ! -f "$jar" ]]; then
  mkdir -p "$(dirname "$jar")"
  curl -fsSL https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar -o "$jar"
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp Settings.* "$tmp/"
cd "$tmp"
mise exec java@temurin-21 -- java -cp "$jar" tlc2.TLC -workers 2 -cleanup -deadlock Settings.tla
for fault in alias missing service anonymous permission scope request target operation cancel update recreate; do
  sed "s/\"off\"/\"$fault\"/" Settings.cfg >"$tmp/Fault.cfg"
  if mise exec java@temurin-21 -- java -cp "$jar" tlc2.TLC -workers 2 -cleanup -deadlock -config "$tmp/Fault.cfg" -metadir "$tmp/states" Settings.tla >"$tmp/log" 2>&1 || ! grep -q "Invariant Safe is violated" "$tmp/log"; then
    cat "$tmp/log"
    exit 1
  fi
  echo "detected $fault"
done
