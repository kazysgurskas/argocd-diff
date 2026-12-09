#!/usr/bin/env bash
# Times argocd-diff, argocd-diff-preview and argo-diff on generated GitOps
# repositories of several sizes, and writes the results as a Markdown table:
#
#   ./test/bench/run.sh              # 10, 50 and 200 Applications
#   ./test/bench/run.sh 10 1000      # other sizes
#
# It needs git, go, jq, helm, kubectl, kind, argocd, hyperfine and a Docker
# daemon with buildx. Everything runs on this machine: test/bench/gitserver
# serves the generated repositories to the local clusters from a container
# in the Docker host, so nothing is pushed anywhere. See
# test/bench/README.md for what each phase measures.
#
# Settings, from the environment:
#
#   BENCH_DIR    where fixtures, tools and results go
#                (default: ~/.cache/argocd-diff-bench)
#   PHASES       which phases to run (default: all of them, in this order:
#                argocd-diff argocd-diff-docker adp-ephemeral adp-reused
#                argo-diff)
#   RUNS         timed runs per measurement of argocd-diff (default: 10)
#   SLOW_RUNS    timed runs per measurement of the other tools (default: 3)
#   GIT_HOST     address at which pods in a kind cluster reach the git
#                server's published port (default: 172.17.0.1, the gateway of
#                Docker's default bridge)
#   GIT_PORT     port the git server is published on (default: 8080)
#   ADP_VERSION  argocd-diff-preview release (default: v0.2.18)
#   ARGOCD_CHART argo-cd Helm chart version for both cluster-based tools
#                (default: 10.20.4, ArgoCD v3.6.4)
#   TIMEOUT      seconds the cluster-based tools may take to render or sync
#                (default: 3600)
set -euo pipefail

repo_root=$(cd "$(dirname "$0")/../.." && pwd)
bench=$repo_root/test/bench
sizes=("$@")
if [ ${#sizes[@]} -eq 0 ]; then
  sizes=(10 50 200)
fi

BENCH_DIR=${BENCH_DIR:-$HOME/.cache/argocd-diff-bench}
PHASES=${PHASES:-argocd-diff argocd-diff-docker adp-ephemeral adp-reused argo-diff}
RUNS=${RUNS:-10}
SLOW_RUNS=${SLOW_RUNS:-3}
GIT_HOST=${GIT_HOST:-172.17.0.1}
GIT_PORT=${GIT_PORT:-8080}
ADP_VERSION=${ADP_VERSION:-v0.2.18}
ARGOCD_CHART=${ARGOCD_CHART:-10.20.4}
TIMEOUT=${TIMEOUT:-3600}

tools=$BENCH_DIR/tools
results=$BENCH_DIR/results
mkdir -p "$tools" "$results"
# The credentials of the clusters are written to a separate file, so the
# user's kubeconfig is never changed.
export KUBECONFIG=$BENCH_DIR/kubeconfig
port_forward=""
trap cleanup EXIT
trap 'exit 130' INT TERM

log() {
  echo "==> $*" >&2
}

repo_url() {
  echo "http://$GIT_HOST:$GIT_PORT/apps-$1/repo.git"
}

# measure runs hyperfine. It writes the result to <name>.json in results/
# and the output of the commands to <name>.log. When a run fails, it writes
# <name>.failed instead and continues.
measure() {
  local name=$1
  shift
  rm -f "$results/$name.json" "$results/$name.failed"
  if ! hyperfine --shell=bash --style basic --output "$results/$name.log" --export-json "$results/$name.json" "$@"; then
    log "$name failed, see $results/$name.log"
    rm -f "$results/$name.json"
    touch "$results/$name.failed"
  fi
}

build_tools() {
  log "building argocd-diff and the git server image"
  local arch
  arch=$(docker version --format '{{.Server.Arch}}')
  (
    cd "$repo_root"
    make build >/dev/null
    GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -o bin/bench-gitserver/gitserver ./test/bench/gitserver
    docker build --quiet -t argocd-diff-bench-gitserver -f test/bench/gitserver/Dockerfile bin/bench-gitserver >/dev/null
  )
  if [ ! -x "$tools/argocd-diff-preview-$ADP_VERSION/argocd-diff-preview" ]; then
    log "downloading argocd-diff-preview $ADP_VERSION"
    local os arch
    os=$(uname -s)
    arch=$(uname -m)
    if [ "$arch" = arm64 ]; then
      arch=aarch64
    fi
    mkdir -p "$tools/argocd-diff-preview-$ADP_VERSION"
    curl -fsSL "https://github.com/dag-andersen/argocd-diff-preview/releases/download/$ADP_VERSION/argocd-diff-preview-$os-$arch.tar.gz" |
      tar -xz -C "$tools/argocd-diff-preview-$ADP_VERSION"
  fi
}

# start_git_server serves BENCH_DIR from a container, on GIT_PORT of the
# Docker host. It runs in a container and not on this machine, so that the
# clusters reach it like a real Git host and no process is started on this
# machine for every request. It runs as the owner of the repositories,
# because git requires that.
start_git_server() {
  log "serving $BENCH_DIR on port $GIT_PORT"
  docker rm -f argocd-diff-bench-gitserver >/dev/null 2>&1 || true
  docker run -d --rm --name argocd-diff-bench-gitserver --user "$(id -u):$(id -g)" -p "$GIT_PORT:8080" \
    -v "$BENCH_DIR:/repos:ro" argocd-diff-bench-gitserver -listen :8080 -root /repos >/dev/null
}

# cleanup runs when the script ends for any reason. It stops the git server
# and the port-forward to ArgoCD and deletes the clusters, so that a failed
# run leaves nothing running that would slow down the next run.
cleanup() {
  if [ -n "$port_forward" ]; then
    kill "$port_forward" 2>/dev/null || true
  fi
  docker stop argocd-diff-bench-gitserver >/dev/null 2>&1 || true
  kind delete cluster --name argocd-diff-preview >/dev/null 2>&1 || true
  kind delete cluster --name argo-diff >/dev/null 2>&1 || true
}

# generate_fixtures writes a repository for each size. It skips a size that
# already has a repository written by the same fixture.sh with the same URL.
generate_fixtures() {
  local size dir stamp
  for size in "${sizes[@]}"; do
    dir=$BENCH_DIR/apps-$size
    stamp="$(shasum <"$bench/fixture.sh" | cut -d' ' -f1) $(repo_url "$size")"
    if [ -f "$dir/fixture.stamp" ] && [ "$(<"$dir/fixture.stamp")" = "$stamp" ]; then
      log "reusing $size Applications"
      continue
    fi
    log "generating $size Applications"
    "$bench/fixture.sh" "$size" "$dir" "$(repo_url "$size")"
    echo "$stamp" >"$dir/fixture.stamp"
  done
}

# argocd_diff times argocd-diff on this machine: once with every cache
# empty, and once with the charts cached by the previous run.
argocd_diff() {
  local size bin=$repo_root/bin/argocd-diff
  for size in "${sizes[@]}"; do
    local fixture=$BENCH_DIR/apps-$size cold=$BENCH_DIR/cold
    local run="$bin --base $fixture/base-branch --head $fixture/target-branch --report $fixture/argocd-diff.html --summary $fixture/argocd-diff.md"
    log "argocd-diff, $size Applications"
    measure "argocd-diff-cold-$size" --runs "$RUNS" \
      --prepare "rm -rf $cold && mkdir -p $cold" \
      "HELM_CACHE_HOME=$cold/helm HELM_CONFIG_HOME=$cold/helm HELM_DATA_HOME=$cold/helm $run --charts-dir $cold/charts"
    measure "argocd-diff-warm-$size" --runs "$RUNS" --warmup 1 \
      "$run --charts-dir $BENCH_DIR/charts"
  done
}

# argocd_diff_docker times the argocd-diff image in the Docker VM, with the
# charts cached between runs. In the VM it has the same CPUs and memory as
# the cluster-based tools.
argocd_diff_docker() {
  log "building the argocd-diff image"
  (cd "$repo_root" && make docker VERSION=bench >/dev/null)
  local size
  for size in "${sizes[@]}"; do
    log "argocd-diff in Docker, $size Applications"
    measure "argocd-diff-docker-$size" --runs "$RUNS" --warmup 1 \
      "docker run --rm --user $(id -u):$(id -g) -v $BENCH_DIR:/bench -w /bench/apps-$size argocd-diff:bench --base base-branch --head target-branch --charts-dir /bench/charts-docker --report argocd-diff-docker.html"
  done
}

adp() {
  local size=$1
  shift
  echo "cd $BENCH_DIR/apps-$size && $tools/argocd-diff-preview-$ADP_VERSION/argocd-diff-preview" \
    "--repo-regex '$GIT_HOST:$GIT_PORT/apps-$size/repo' --base-branch main --target-branch change" \
    "--argocd-chart-version $ARGOCD_CHART --cluster kind --timeout $TIMEOUT --output-folder adp-output $* 2>&1"
}

# adp_ephemeral times argocd-diff-preview the way its documentation runs it:
# it creates a kind cluster, installs ArgoCD, renders, and deletes the
# cluster.
adp_ephemeral() {
  local size
  for size in "${sizes[@]}"; do
    log "argocd-diff-preview, ephemeral cluster, $size Applications"
    measure "adp-ephemeral-$size" --runs "$SLOW_RUNS" \
      --prepare "kind delete cluster --name argocd-diff-preview" \
      "$(adp "$size")"
  done
}

# adp_reused times argocd-diff-preview against a cluster that already has
# ArgoCD installed, with each render method that doesn't need the argocd
# CLI. Before each run, both branches get a new commit, so that ArgoCD can't
# reuse the manifests that it cached for the previous commit.
adp_reused() {
  log "creating a cluster with Argo CD for argocd-diff-preview"
  kind delete cluster --name argocd-diff-preview
  (eval "$(adp "${sizes[0]}" --keep-cluster-alive)") >/dev/null
  local size method
  for size in "${sizes[@]}"; do
    for method in server-api repo-server-api; do
      log "argocd-diff-preview, reused cluster, $method, $size Applications"
      measure "adp-reused-$method-$size" --runs "$SLOW_RUNS" --warmup 1 \
        --prepare "$bench/new-commits.sh $BENCH_DIR/apps-$size/repo.git main change" \
        "$(adp "$size" --create-cluster=false --render-method "$method")"
    done
  done
  kind delete cluster --name argocd-diff-preview
}

# argo_diff times the argocd CLI calls that argo-diff makes for a pull
# request, against an ArgoCD that has the Applications of the base branch
# synced. Each size gets its own cluster, so that the resources synced for
# one size don't add load for the next. Before each run, the change branch
# gets a new commit, like the head of a pull request on every push.
argo_diff() {
  local size
  for size in "${sizes[@]}"; do
    start_argocd
    log "argo-diff, $size Applications: syncing the base branch"
    kubectl apply -f "$BENCH_DIR/apps-$size/base-branch/applications.yaml" >/dev/null
    local apps
    apps=$(argocd app list -o name)
    # shellcheck disable=SC2086 # one argument per Application
    argocd app sync $apps --async >/dev/null
    # shellcheck disable=SC2086
    argocd app wait $apps --sync --operation --timeout "$TIMEOUT" >/dev/null
    log "argo-diff, $size Applications"
    # One more run that isn't timed. Its diffs are saved so that they can be
    # checked.
    "$bench/new-commits.sh" "$BENCH_DIR/apps-$size/repo.git" change
    "$bench/argo-diff-loop.sh" "$(repo_url "$size")" change >"$BENCH_DIR/apps-$size/argo-diff.txt"
    measure "argo-diff-$size" --runs "$SLOW_RUNS" \
      --prepare "$bench/new-commits.sh $BENCH_DIR/apps-$size/repo.git change" \
      "$bench/argo-diff-loop.sh $(repo_url "$size") change"
    stop_argocd
  done
}

# start_argocd creates the kind cluster argo-diff, installs ArgoCD in it,
# forwards localhost:18080 to its server and logs in the argocd CLI.
start_argocd() {
  log "creating a cluster with Argo CD for argo-diff"
  kind delete cluster --name argo-diff
  kind create cluster --name argo-diff --wait 2m
  helm upgrade --install argocd argo-cd --repo https://argoproj.github.io/argo-helm \
    --version "$ARGOCD_CHART" --namespace argocd --create-namespace --wait \
    --set dex.enabled=false --set notifications.enabled=false --set applicationSet.replicas=0 >/dev/null
  kubectl -n argocd port-forward svc/argocd-server 18080:80 >/dev/null 2>&1 &
  port_forward=$!
  sleep 2
  export ARGOCD_OPTS="--config $BENCH_DIR/argocd.config --server localhost:18080 --insecure"
  argocd login localhost:18080 --insecure --username admin \
    --password "$(kubectl -n argocd get secret argocd-initial-admin-secret -o jsonpath='{.data.password}' | base64 -d)" >/dev/null
}

# stop_argocd undoes start_argocd.
stop_argocd() {
  kill "$port_forward"
  port_forward=""
trap cleanup EXIT
trap 'exit 130' INT TERM
  kind delete cluster --name argo-diff
}

# summarize writes results/results.md. For every measurement and size, it
# has the median wall time with the fastest and the slowest run. It also has
# the peak memory of argocd-diff. It covers every size in results/, from
# this run and from earlier runs.
summarize() {
  local out=$results/results.md row name size measured=()
  while read -r size; do
    measured+=("$size")
  done < <(find "$results" -name '*.json' -o -name '*.failed' | sed -nE 's/.*-([0-9]+)\.(json|failed)$/\1/p' | sort -nu)
  local jq_seconds='def seconds: if . < 1 then "\(. * 1000 | round) ms" else "\(. * 10 | round / 10) s" end;'
  local jq_time="$jq_seconds"' .results[0].summary.time_wall_clock | " \(.median | seconds) (\(.min | seconds)–\(.max | seconds)) |"'
  local jq_memory='.results[0].summary.memory_peak_resident | " \(.max / 1048576 | round) MiB |"'
  {
    printf '| Tool | Mode |'
    for size in "${measured[@]}"; do printf ' %s apps |' "$size"; done
    printf '\n|---|---|'
    for size in "${measured[@]}"; do printf -- '---:|'; done
    printf '\n'
    for row in \
      "argocd-diff-cold|argocd-diff|native, empty cache" \
      "argocd-diff-warm|argocd-diff|native, charts cached" \
      "argocd-diff-docker|argocd-diff|Docker VM, charts cached" \
      "adp-ephemeral|argocd-diff-preview|ephemeral cluster" \
      "adp-reused-server-api|argocd-diff-preview|reused cluster, server-api" \
      "adp-reused-repo-server-api|argocd-diff-preview|reused cluster, repo-server-api" \
      "argo-diff|argo-diff (its argocd calls)|running Argo CD"; do
      IFS='|' read -r name tool mode <<<"$row"
      printf '| %s | %s |' "$tool" "$mode"
      for size in "${measured[@]}"; do
        if [ -f "$results/$name-$size.json" ]; then
          jq -j "$jq_time" "$results/$name-$size.json"
        elif [ -f "$results/$name-$size.failed" ]; then
          printf ' failed |'
        else
          printf ' – |'
        fi
      done
      printf '\n'
    done
    printf '\nPeak memory of argocd-diff:\n\n| Mode |'
    for size in "${measured[@]}"; do printf ' %s apps |' "$size"; done
    printf '\n|---|'
    for size in "${measured[@]}"; do printf -- '---:|'; done
    printf '\n'
    for row in "argocd-diff-cold|empty cache" "argocd-diff-warm|charts cached"; do
      IFS='|' read -r name mode <<<"$row"
      printf '| %s |' "$mode"
      for size in "${measured[@]}"; do
        if [ -f "$results/$name-$size.json" ]; then
          jq -j "$jq_memory" "$results/$name-$size.json"
        else
          printf ' – |'
        fi
      done
      printf '\n'
    done
  } >"$out"
  cat "$out"
}

build_tools
start_git_server
generate_fixtures
for phase in $PHASES; do
  case $phase in
    argocd-diff) argocd_diff ;;
    argocd-diff-docker) argocd_diff_docker ;;
    adp-ephemeral) adp_ephemeral ;;
    adp-reused) adp_reused ;;
    argo-diff) argo_diff ;;
    *) echo "unknown phase $phase" >&2 && exit 2 ;;
  esac
done
summarize
