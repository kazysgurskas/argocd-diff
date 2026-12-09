# Benchmarks

This repository has two kinds of benchmark.

## Go benchmarks

`make bench` runs the `Benchmark*` functions. Each one is in the package
that it measures:

| Benchmark | Package | Measures |
|---|---|---|
| `BenchmarkRoot` | `internal/cmd` | A complete run for 10, 100 and 500 Applications: both checkouts are hydrated and diffed, and the report and the summary are written. The benchmark serves the charts from its own Helm repository, and they are cached after the first run. |
| `BenchmarkCompare` | `internal/diff` | The comparison of two rendered trees, for 100 and 1,000 Applications |
| `BenchmarkRender` | `internal/report` | The HTML report, for 100 to 10,000 modified manifests |
| `BenchmarkWriteMarkdown` | `internal/report` | The Markdown summary, for the same results |

The benchmarks don't need a network connection. To compare a change with
`main`, run them on both with `-count 10` and compare the outputs with
[benchstat](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat).

## Comparison with other tools

`make bench-tools` measures argocd-diff,
[argocd-diff-preview](https://github.com/dag-andersen/argocd-diff-preview)
and [argo-diff](https://github.com/vince-riv/argo-diff) on generated GitOps
repositories. By default the repositories have 10, 50 and 200 Applications.
To use other sizes, run `./test/bench/run.sh [sizes...]`. The results are
written to `results/results.md` under `BENCH_DIR`.

### Requirements

git, Go, jq, Helm, kubectl, kind, the argocd CLI, hyperfine, and a Docker
daemon with buildx. On a Mac, you can use
[Colima](https://github.com/abiosoft/colima):

```console
$ brew install colima docker docker-buildx kind argocd hyperfine jq helm kubectl
$ colima start bench --runtime docker --cpus 8 --memory 16
$ colima ssh -p bench -- sudo sysctl -w fs.inotify.max_user_instances=512
```

The last command raises the inotify limit. kind reaches this limit when a
run creates several clusters one after another. See
[kind's known issues](https://kind.sigs.k8s.io/docs/user/known-issues/#pod-errors-due-to-too-many-open-files).

The git server runs in a container on the Docker host. The clusters reach
it at `GIT_HOST`. The default is `172.17.0.1`, the gateway of Docker's
default bridge network. The credentials of the clusters are written to
`BENCH_DIR/kubeconfig`, so your own kubeconfig isn't changed.

A repository is generated again only when `fixture.sh` or the repository
URL changes.

### The fixture

`fixture.sh` generates a repository. Its Applications use four kinds of
source in turn:

- the podinfo chart from its Helm repository, with a values file that comes
  from the generated repository through a `ref` source
- a chart in the repository
- a kustomization over a shared base
- a directory of plain manifests

Four consecutive Applications, one of each kind, form a group. The `change`
branch changes one group in every ten: a chart version, an image tag in a
values file, a kustomize image and a ConfigMap. It also adds one
Application.

`gitserver` serves the repository over HTTP, so the ArgoCD in a local
cluster can clone it and nothing is pushed to a remote. The git server runs
in a container because, on the Mac where the benchmark was written, a git
server running on the Mac itself couldn't keep up with the bursts of
requests that ArgoCD sends for thousands of Applications.

### Phases

| Phase | Measures |
|---|---|
| `argocd-diff` | The binary on this machine. It runs once with every cache empty, and once with the charts cached by the previous run. |
| `argocd-diff-docker` | The image in the Docker VM, with the charts cached. Running it there gives it the same CPUs as the cluster-based tools. |
| `adp-ephemeral` | argocd-diff-preview, run the way its documentation describes: it creates a kind cluster, installs ArgoCD, renders both branches and deletes the cluster. |
| `adp-reused` | argocd-diff-preview against a cluster that already has ArgoCD installed, with the `server-api` and `repo-server-api` render methods |
| `argo-diff` | The argocd CLI calls that argo-diff makes for one pull request (`argo-diff-loop.sh`), against an ArgoCD that has the base branch synced |

ArgoCD caches the manifests that it renders, by commit. To make it render
again, as it would for a new pull request, the benchmark adds an empty
commit before each run: to both branches for `adp-reused`, and to the
`change` branch for `argo-diff`. ArgoCD keeps its clones and the charts
that it already pulled.

argo-diff can't run without a GitHub pull request, because it reads the
pull request through the GitHub API and posts its result as a comment.
`argo-diff-loop.sh` makes the same `argocd` calls as argo-diff, in the same
order and four at a time, which is the default of argo-diff. It leaves out
the GitHub calls and the comment.

The script diffs only the Applications that ArgoCD already knows, so the
Application that the `change` branch adds isn't diffed. argo-diff behaves
the same way, unless an app-of-apps renders the new Application.
