#!/usr/bin/env bash
# Makes the argocd CLI calls that argo-diff (github.com/vince-riv/argo-diff)
# makes for one pull request, in the same order and with the same
# concurrency, so that its time can be measured without a GitHub pull
# request:
#
#   ./test/bench/argo-diff-loop.sh <repo-url> <revision> [workers]
#
# It checks the server version and lists the Applications. Then it runs
# "argocd app diff" against <revision> for each Application that has a
# source in <repo-url>, <workers> at a time (the default of argo-diff is 4).
# For a multi-source Application, it passes the revision for each source in
# <repo-url>, by position. The diffs are written to stdout, where argo-diff
# reads them. The argocd CLI must already be logged in, for example through
# ARGOCD_OPTS. The script leaves out the other things that argo-diff does:
# the GitHub API calls and the comment.
set -euo pipefail

if [ $# -lt 2 ]; then
  echo "usage: $0 <repo-url> <revision> [workers]" >&2
  exit 2
fi
repo_url=$1
revision=$2
workers=${3:-4}

# diff_application diffs one Application. positions lists the source
# positions to diff at the revision, comma-separated, or is empty for a
# single-source Application. "argocd app diff" exits with 1 when it finds a
# difference.
diff_application() {
  local name=$1 positions=${2:-} args=()
  if [ -z "$positions" ]; then
    args=(--revision "$REVISION")
  else
    local position
    for position in ${positions//,/ }; do
      args+=(--revisions "$REVISION" --source-positions "$position")
    done
  fi
  local status=0
  argocd app diff "$name" --app-namespace argocd "${args[@]}" || status=$?
  if [ "$status" -gt 1 ]; then
    echo "argocd app diff $name failed with status $status" >&2
    return 255
  fi
}
export -f diff_application
export REVISION=$revision

argocd version >/dev/null
argocd app list -o json |
  jq -r --arg repo "$repo_url" '.[]
    | if .spec.sources then
        [.spec.sources | to_entries[] | select(.value.repoURL == $repo) | .key + 1] as $positions
        | select($positions | length > 0)
        | "\(.metadata.name) \($positions | map(tostring) | join(","))"
      elif .spec.source.repoURL == $repo then .metadata.name
      else empty end' |
  xargs -P "$workers" -L 1 bash -c 'diff_application "$@"' _
