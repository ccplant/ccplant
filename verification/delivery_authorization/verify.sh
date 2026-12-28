#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
jar="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools/tla2tools-1.8.0.jar"
mkdir -p "$(dirname "$jar")"
if [[ ! -f "$jar" ]]; then
  curl -fsSL https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar -o "$jar"
fi
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
for mode in good service operation scope request revision lease proof replay destination active event; do
  printf 'CONSTANT Broken = "%s"\nINIT Init\nNEXT Next\nINVARIANT Safe\n' "$mode" >"$scratch/model.cfg"
  if mise exec java@temurin-21 -- java -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock -noGenerateSpecTE -metadir "$scratch/$mode" -config "$scratch/model.cfg" DeliveryAuthorization.tla >"$scratch/log"; then
    [[ "$mode" == good ]]
    grep "states generated," "$scratch/log"
  else
    [[ "$mode" != good ]] && grep -q 'Invariant Safe is violated' "$scratch/log" || { cat "$scratch/log"; exit 1; }
    echo "expected counterexample: $mode"
  fi
done
