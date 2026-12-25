#!/bin/sh
set -eu

broker_token() {
  broker_repository=$1
  broker_url="${AGENTAPI_GITHUB_BROKER_URL:-http://localhost/github-credentials}"
  set -- -q -sS -w '\n%{http_code}'
  if [ -n "$broker_repository" ]; then
    set -- "$@" -G --data-urlencode "repository=$broker_repository"
  fi
  if [ -n "${AGENTAPI_GITHUB_BROKER_SOCKET:-}" ]; then
    set -- "$@" --unix-socket "$AGENTAPI_GITHUB_BROKER_SOCKET"
  else
    set -- "$@" -H "Authorization: Bearer $AGENTAPI_GITHUB_BROKER_TOKEN"
  fi

  response=$(curl "$@" "$broker_url") || return 1
  newline='
'
  status=${response##*"$newline"}
  body=${response%"$newline"*}
  case "$status" in
    [0-9][0-9][0-9]) ;;
    *)
      printf '%s\n' "[GITHUB_BROKER] repository=${broker_repository:-<default>}: missing HTTP status" >&2
      return 1
      ;;
  esac
  case "$status" in
    2[0-9][0-9])
      if printf '%s' "$body" | jq -er '.token | strings | select(length > 0)' 2>/dev/null; then
        return 0
      fi
      printf '%s\n' "[GITHUB_BROKER] repository=${broker_repository:-<default>} HTTP $status: missing broker token" >&2
      return 1
      ;;
  esac

  # Only print the broker's error field, never the response body.
  message=$(printf '%s' "$body" | jq -er '
    (.token // "" | strings) as $token |
    (.message // .error) | strings | select(length > 0) |
    gsub("[[:cntrl:]]"; " ") |
    gsub("(gh[pousr]_|github_pat_)[A-Za-z0-9_]+"; "[redacted]") |
    (env.AGENTAPI_GITHUB_BROKER_TOKEN // "") as $lease |
    reduce ([$lease, $token][] | select(length > 0)) as $secret
      (. ; split($secret) | join("[redacted]"))
  ' 2>/dev/null) || {
    # The provisioner's http.Error adds a trailing newline to these messages.
    plain_error=${body%"$newline"}
    case "$plain_error" in
      "GitHub credentials are not configured"|"invalid GitHub broker URL"|\
      "invalid GitHub broker request"|"GitHub broker upstream request failed") message=$plain_error ;;
      *) message="broker request failed" ;;
    esac
  }
  printf '%s\n' "[GITHUB_BROKER] repository=${broker_repository:-<default>} HTTP $status: $message" >&2
  case "$status" in
    4[0-9][0-9]) return 22 ;;
    *) return 1 ;;
  esac
}
