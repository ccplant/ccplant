#!/usr/bin/env bash
set -euo pipefail

action=
pr_number=
source_sha=

finish() {
  {
    echo "action=$action"
    echo "pr_number=$pr_number"
    echo "source_sha=$source_sha"
  } >>"$GITHUB_OUTPUT"
}
trap finish EXIT

if [[ "$WORKFLOW_CONCLUSION" != success || "$WORKFLOW_EVENT" != pull_request ]]; then
  echo 'Source run is not a successful pull request workflow; nothing to do.'
  exit 0
fi

case "$WORKFLOW_PATH" in
  .github/workflows/ci.yml)
    ;;
  .github/workflows/pr-preview-signal.yml)
    if [[ ! "$WORKFLOW_PR_NUMBER" =~ ^[0-9]+$ ]]; then
      associated_prs=$(gh api \
        "repos/$GITHUB_REPOSITORY/commits/$WORKFLOW_HEAD_SHA/pulls")
      matching_prs=$(jq \
        --arg repository "$GITHUB_REPOSITORY" \
        --arg head_sha "$WORKFLOW_HEAD_SHA" \
        '[.[] | select(.head.repo.full_name == $repository and .head.sha == $head_sha)]' \
        <<<"$associated_prs")
      if [[ "$(jq 'length' <<<"$matching_prs")" != 1 ]]; then
        echo 'Signal source commit is not associated with exactly one same-repository pull request; nothing to do.'
        exit 0
      fi
      WORKFLOW_PR_NUMBER=$(jq -r '.[0].number' <<<"$matching_prs")
    fi
    ;;
  *)
    echo "Unsupported source workflow path: $WORKFLOW_PATH"
    exit 0
    ;;
esac

if [[ ! "$WORKFLOW_PR_NUMBER" =~ ^[0-9]+$ ]]; then
  echo 'Source run is not associated with a pull request; nothing to do.'
  exit 0
fi

pr_number=$WORKFLOW_PR_NUMBER
pr=$(gh api "repos/$GITHUB_REPOSITORY/pulls/$pr_number")
state=$(jq -r .state <<<"$pr")
current_sha=$(jq -r .head.sha <<<"$pr")
head_repository=$(jq -r .head.repo.full_name <<<"$pr")

if [[ "$head_repository" != "$GITHUB_REPOSITORY" ]]; then
  echo 'Fork pull requests do not receive preview environments.'
  exit 0
fi

case "$WORKFLOW_PATH" in
  .github/workflows/ci.yml)
    if [[ "$state" != open || "$current_sha" != "$WORKFLOW_HEAD_SHA" ]]; then
      echo 'CI result is stale or the pull request is closed; skipping preview deployment.'
    elif jq -e 'any(.labels[]; .name == "preview")' >/dev/null <<<"$pr"; then
      action=deploy
      source_sha=$current_sha
    else
      echo 'The pull request does not request a preview environment.'
    fi
    ;;
  .github/workflows/pr-preview-signal.yml)
    if [[ "$state" != open ]] || ! jq -e 'any(.labels[]; .name == "preview")' >/dev/null <<<"$pr"; then
      action=destroy
    else
      successful_ci_runs=$(gh api \
        "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yml/runs?event=pull_request&status=success&head_sha=$current_sha&per_page=1" \
        --jq '.total_count')
      if [[ "$successful_ci_runs" -gt 0 ]]; then
        action=deploy
        source_sha=$current_sha
      else
        echo 'The preview was requested before CI succeeded; the successful CI run will deploy it.'
      fi
    fi
    ;;
esac
