#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
jar="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools/tla2tools-1.8.0.jar"
if [[ ! -f "$jar" ]]; then
  mkdir -p "$(dirname "$jar")"
  curl -fsSL https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar -o "$jar"
fi
mise exec java@temurin-21 -- java -cp "$jar" tlc2.TLC -cleanup -deadlock SettingsSecret.tla
