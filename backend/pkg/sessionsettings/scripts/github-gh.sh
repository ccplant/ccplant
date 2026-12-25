
github_host=${GH_HOST:-${GITHUB_API:-github.com}}
github_host=${github_host#https://}
github_host=${github_host#http://}
github_host=${github_host%%/*}
case "$github_host" in api.github.com) github_host=github.com ;; esac

# Split a URL or host-qualified name into a host and a path. A bare
# owner/repo has no host. Do not retain userinfo from remote URLs.
split_repository_reference() {
  reference_host=""
  reference_path=${1%/}
  case "$reference_path" in
    https://*|http://*|ssh://*|git://*)
      reference_path=${reference_path%%\?*}
      reference_path=${reference_path%%\#*}
      reference_path=${reference_path%/}
      reference_path=${reference_path#*://}
      reference_host=${reference_path%%/*}
      reference_path=${reference_path#*/}
      ;;
    *:*)
      reference_host=${reference_path%%:*}
      reference_path=${reference_path#*:}
      ;;
    */*/*)
      reference_host=${reference_path%%/*}
      reference_path=${reference_path#*/}
      ;;
  esac
  reference_host=${reference_host##*@}
}

normalize_repository_path() {
  path_owner=${1%%/*}
  path_repo=${1#*/}
  case "$1" in */*) ;; *) return 1 ;; esac
  case "$path_owner" in ''|*[!a-zA-Z0-9_-]*) return 1 ;; esac
  case "$path_repo" in ''|.|..|*[!a-zA-Z0-9_.-]*) return 1 ;; esac
  printf '%s/%s\n' "$path_owner" "$path_repo"
}

normalize_repository() {
  split_repository_reference "$1"
  normalize_repository_path "${reference_path%.git}"
}

repository_from_args() {
  command_name=""
  subcommand=""
  positional=""
  repo_option=""
  options=true
  while [ "$#" -gt 0 ]; do
    arg=$1
    shift
    if [ "$options" = true ]; then
      case "$arg" in
        --) options=false; continue ;;
        -R|--repo)
          [ "$#" -gt 0 ] || return 1
          repo_option=$1
          shift
          continue
          ;;
        --repo=*) repo_option=${arg#--repo=}; continue ;;
        -R?*) repo_option=${arg#-R}; repo_option=${repo_option#=}; continue ;;
        -*=*) continue ;;
      esac
      case "$command_name:$subcommand:$arg" in
        api:*:-i|pr:create:-[def]|pr:view:-c|issue:view:-c|issue:create:-e|\
        pr:checkout:-f|pr:merge:-[dmrs]|pr:review:-[acr]|pr:comment:-e|issue:comment:-e) continue ;;
      esac
      case "$arg" in
        # Boolean flags may precede the positional repository or endpoint.
        --web|--paginate|--slurp|--include|--silent|--verbose|\
        --draft|--fill|--fill-first|--fill-verbose|--editor|--comments|--patch|--name-only|\
        --force|--auto|--disable-auto|--admin|--merge|--rebase|--squash|--delete-branch|\
        --approve|--comment|--request-changes|--watch|--fail-fast|--required|\
        -w) continue ;;
        --*|-?)
          # A separate value may look like a flag, URL, or API endpoint.
          [ "$#" -eq 0 ] || shift
          continue
          ;;
        -*) continue ;;
      esac
    fi
    case "$command_name:$subcommand" in
      :) command_name=$arg ;;
      repo:|pr:|issue:) subcommand=$arg ;;
      *) [ -n "$positional" ] || positional=$arg ;;
    esac
  done

  if [ -n "$repo_option" ]; then
    normalize_repository "$repo_option"
    return
  fi
  case "$command_name:$subcommand" in
    repo:clone|repo:view) normalize_repository "$positional" ;;
    api:*)
      endpoint=${positional#/}
      endpoint=${endpoint%%\?*}
      case "$endpoint" in repos/*/*)
        path=${endpoint#repos/}
        owner=${path%%/*}
        repo=${path#*/}
        normalize_repository_path "$owner/${repo%%/*}"
        ;;
        *) return 1 ;;
      esac
      ;;
    pr:*|issue:*)
      case "$positional" in https://*|http://*) ;; *) return 1 ;; esac
      split_repository_reference "$positional"
      owner=${reference_path%%/*}
      path=${reference_path#*/}
      repo=${path%%/*}
      case "${path#*/}" in
        pull/[0-9]*|issues/[0-9]*) normalize_repository_path "$owner/$repo" ;;
        *) return 1 ;;
      esac
      ;;
    *) return 1 ;;
  esac
}

origin_repository() {
  remote=$(git remote get-url origin 2>/dev/null) || return 1
  case "$remote" in
    https://*|http://*|ssh://*|git://*|*:*/*) ;;
    *) return 1 ;;
  esac
  split_repository_reference "$remote"
  origin_host=$(printf '%s' "${reference_host%%:*}" | tr '[:upper:]' '[:lower:]')
  target_host=$(printf '%s' "${github_host%%:*}" | tr '[:upper:]' '[:lower:]')
  [ -n "$origin_host" ] && [ "$origin_host" = "$target_host" ] || return 1
  normalize_repository_path "${reference_path%.git}"
}

inferred=false
if repository=$(repository_from_args "$@"); then
  :
elif repository=$(normalize_repository "${GH_REPO:-}"); then
  :
elif repository=$(origin_repository); then
  inferred=true
fi

if token=$(broker_token "$repository"); then
  :
else
  result=$?
  if [ "$inferred" != true ] || [ "$result" -ne 22 ]; then
    exit "$result"
  fi
  printf '%s\n' "[GITHUB_BROKER] Warning: falling back to default credentials after origin repository=$repository was refused" >&2
  repository=""
  token=$(broker_token "$repository")
fi
printf '%s\n' "[GITHUB_BROKER] Invoking gh with broker credential host=$github_host repository=${repository:-<default>}" >&2
