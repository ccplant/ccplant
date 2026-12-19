#!/usr/bin/env bash
set -euo pipefail

source_sha=${1:?Pass a full commit SHA from ccplant/ccplant main}
[[ "$source_sha" =~ ^[a-f0-9]{40}$ ]]
preview_id="e2e-$(openssl rand -hex 4)"
api="https://ccplant-api-manual-$preview_id.fly.dev"
expected="preview.manual-$preview_id.$source_sha"

# Check both dispatch contracts before allocating any resources.
for target in ccplant:pr-preview.yml ccplant-deploy:preview-destroy.yml; do
  gh api "repos/ccplant/${target%:*}/contents/.github/workflows/${target#*:}?ref=main" --jq '.content' |
    base64 --decode | awk '/^      preview_id:/ { found=1 } END { exit !found }' || {
    echo "Manual preview input is unavailable on main in ${target%:*}/${target#*:}" >&2
    exit 1
  }
done

dispatch_run() {
  local repository=$1 workflow=$2 url
  shift 2
  url=$(gh workflow run "$workflow" --repo "$repository" --ref main "$@")
  if [[ ! "$url" =~ /actions/runs/([0-9]+)$ ]]; then
    echo "No run URL returned for $repository/$workflow" >&2
    return 1
  fi
  printf '%s\n' "${BASH_REMATCH[1]}"
}

watch_run() {
  timeout 30m gh run watch "$2" --repo "$1" --exit-status
}

cleanup() {
  local status=$? destroy_run
  trap - EXIT
  if ! destroy_run=$(dispatch_run ccplant/ccplant-deploy preview-destroy.yml -f "preview_id=$preview_id") ||
     ! watch_run ccplant/ccplant-deploy "$destroy_run"; then
    echo "Cleanup failed for $preview_id" >&2
    exit 1
  fi
  if curl --fail --silent --max-time 15 "$api/health" >/dev/null; then
    echo "Preview API still responds after cleanup: $api" >&2
    exit 1
  fi
  exit "$status"
}

echo "Testing preview $preview_id"
trap cleanup EXIT
source_run=$(dispatch_run ccplant/ccplant pr-preview.yml -f "preview_id=$preview_id" -f "source_sha=$source_sha")
watch_run ccplant/ccplant "$source_run"
deploy_run=$(gh run view "$source_run" --repo ccplant/ccplant --log |
  sed -nE 's@.*https://github.com/ccplant/ccplant-deploy/actions/runs/([0-9]+).*@\1@p' | sort -u)
[[ "$deploy_run" =~ ^[0-9]+$ ]]
watch_run ccplant/ccplant-deploy "$deploy_run"

for ((attempt=0; attempt<90; attempt++)); do
  version=$(curl --fail --silent --max-time 10 "$api/health" | jq -r '.version') || true
  if [[ "$version" == "$expected" ]]; then
    exit 0
  fi
  sleep 10
done
echo "Preview API did not report $expected" >&2
exit 1
