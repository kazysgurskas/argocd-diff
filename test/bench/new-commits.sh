#!/usr/bin/env bash
# Adds an empty commit to each given branch of a bare repository. A tool
# that caches its rendered output by commit then has to render again, as it
# would for a new pull request:
#
#   ./test/bench/new-commits.sh <repo.git> <branch>...
set -euo pipefail

if [ $# -lt 2 ]; then
  echo "usage: $0 <repo.git> <branch>..." >&2
  exit 2
fi
repo=$1
shift

export GIT_AUTHOR_NAME=bench GIT_AUTHOR_EMAIL=bench@example.com
export GIT_COMMITTER_NAME=bench GIT_COMMITTER_EMAIL=bench@example.com
for branch in "$@"; do
  commit=$(git -C "$repo" commit-tree "$branch^{tree}" -p "$branch" -m "new commit")
  git -C "$repo" update-ref "refs/heads/$branch" "$commit"
done
