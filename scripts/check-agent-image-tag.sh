#!/usr/bin/env bash
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tag=$("$repo_root/scripts/agent-image-tag.sh")
image="ghcr.io/ccplant/ccplant-agent:$tag"
files=(
  backend/Dockerfile
  backend/pkg/config/config.go
  backend/helm/agentapi-proxy/values.yaml
  chart/session-manager/values.yaml
)

status=0
for file in "${files[@]}"; do
  if ! grep -Fq "$image" "$repo_root/$file"; then
    echo "$file must reference $image" >&2
    status=1
  fi
done

# The nfa control API, fingerprint, and canary form a cross-repository wire
# contract. Every production default must use the same immutable image or one
# chart can silently ship a binary that predates that contract.
nfa_files=(
  backend/pkg/config/config.go
  backend/helm/agentapi-proxy/values.yaml
  chart/session-manager/values.yaml
)
mapfile -t nfa_images < <(
  grep -hEo 'ghcr.io/takutakahashi/nfa(@sha256:[a-f0-9]{64}|:[^"[:space:]]+)' \
    "${nfa_files[@]/#/$repo_root/}" | sort -u
)
if [[ ${#nfa_images[@]} -ne 1 || ! ${nfa_images[0]:-} =~ ^ghcr\.io/takutakahashi/nfa@sha256:[a-f0-9]{64}$ ]]; then
  echo "network-filter defaults must share one immutable nfa digest; found: ${nfa_images[*]:-(none)}" >&2
  status=1
else
  for file in "${nfa_files[@]}"; do
    if ! grep -Fq "${nfa_images[0]}" "$repo_root/$file"; then
      echo "$file must reference ${nfa_images[0]}" >&2
      status=1
    fi
  done
fi
exit "$status"
