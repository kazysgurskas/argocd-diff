#!/usr/bin/env bash
# Hydrates the base and head checkouts of a scenario, diffs them, and writes
# out/<scenario>/diff.html.
#
#   ./test/smoke/run.sh              # the committed example
#   ./test/smoke/run.sh fleet        # a rollout to four clusters, for the report's larger views
#   ./test/smoke/run.sh local/mine   # your own scenario under test/smoke/local/ (gitignored)
#
# A scenario directory has base/ and head/. Each one is a checkout with an
# applications.yaml, and the source paths in that file are relative to the
# checkout. A pr-title file next to them sets the pull request title in the
# report header.
set -euo pipefail
cd "$(dirname "$0")"

example=${1:-example}
bin=${ARGOCD_DIFF_BIN:-../../bin/argocd-diff}
if [ ! -x "$bin" ]; then
  echo "building bin/argocd-diff" >&2
  (cd ../.. && make build >/dev/null)
fi

pr_title="Ingress to Gateway API migration"
if [ -f "$example/pr-title" ]; then
  pr_title=$(<"$example/pr-title")
fi

out=out/$(basename "$example")
rm -rf "$out" && mkdir -p "$out"
"$bin" --base "$example/base" --head "$example/head" --applications applications.yaml \
  --charts-dir cache --rendered-dir "$out" --report "$out/diff.html" --summary "$out/diff.md" \
  --repo example/gitops --pr-number 1 --pr-title "$pr_title" \
  --base-ref main --head-ref feature/gateway-api --author smoke
echo "open $(pwd)/$out/diff.html"
