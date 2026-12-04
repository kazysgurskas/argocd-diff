# Benchmarks

Two kinds of benchmark live in this repository.

## Go benchmarks

`make bench` runs the `Benchmark*` functions next to the code they time:

| Benchmark | What it times |
|---|---|
| `BenchmarkRoot` (`internal/cmd`) | a whole run: both checkouts hydrated, diffed, and the report and summary written, for 10, 100 and 500 Applications. The charts come from a Helm repository the benchmark serves, and they are cached after the first run. |
| `BenchmarkCompare` (`internal/diff`) | the comparison of two rendered trees of 100 and 1,000 Applications |
| `BenchmarkRender` (`internal/report`) | the HTML report for 100 to 10,000 modified manifests |
| `BenchmarkWriteMarkdown` (`internal/report`) | the Markdown summary for the same results |

They need no network. To compare a change against `main`, run them on both
with `-count 10` and compare the outputs with
[benchstat](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat).

## Comparison with other tools

`make bench-tools`, or `./test/bench/run.sh [sizes...]`, times argocd-diff,
[argocd-diff-preview](https://github.com/dag-andersen/argocd-diff-preview)
and [argo-diff](https://github.com/vince-riv/argo-diff) on generated GitOps
repositories of 10, 50 and 200 Applications by default; pass other sizes as
arguments. It writes the
results to `results/results.md` under `BENCH_DIR`.

### What it needs

git, Go, jq, Helm, kubectl, kind, the argocd CLI, hyperfine, and a Docker
daemon with buildx. On a Mac,
[Colima](https://github.com/abiosoft/colima) works:

```console
$ brew install colima docker docker-buildx kind argocd hyperfine jq helm kubectl
$ colima start bench --runtime docker --cpus 8 --memory 16
$ colima ssh -p bench -- sudo sysctl -w fs.inotify.max_user_instances=512
```

The second command raises a limit that kind runs out of when a run creates
clusters one after another, as [kind's known
issues](https://kind.sigs.k8s.io/docs/user/known-issues/#pod-errors-due-to-too-many-open-files)
describe.

The git server runs in a container on the Docker host, and the clusters
reach it at `GIT_HOST`, which is `172.17.0.1`, the gateway of Docker's
default bridge. The clusters' credentials go to `BENCH_DIR/kubeconfig`, so
your own kubeconfig isn't changed.

A repository is generated again only when `fixture.sh` or its URL changes.

### The fixture

`fixture.sh` writes a repository whose Applications cycle through four kinds
of source:

- the podinfo chart from its Helm repository, with a values file from the
  repository lent by a `ref` source
- a chart in the repository
- a kustomization over a shared base
- a directory of plain manifests

The `change` branch changes one group of four Applications in every ten (a
chart bump, an image tag in a values file, a kustomize image and a
ConfigMap) and adds one Application. `gitserver` serves the repository
over HTTP from a container, so the Argo CD in a local cluster can clone it
and nothing is pushed anywhere. On the Mac the benchmark was written on, a
git server running on the Mac itself couldn't keep up with the bursts of
requests Argo CD sends for thousands of Applications.

### What each phase measures

| Phase | What is timed |
|---|---|
| `argocd-diff` | the binary on this machine, with every cache empty, and again with the charts kept from the run before |
| `argocd-diff-docker` | the image in the Docker VM, with the charts kept, so that it gets the same CPUs as the cluster-based tools |
| `adp-ephemeral` | argocd-diff-preview as its documentation runs it: it creates a kind cluster, installs Argo CD, renders both branches and deletes the cluster |
| `adp-reused` | argocd-diff-preview against a cluster where Argo CD is already installed, with the `server-api` and `repo-server-api` render methods |
| `argo-diff` | the argocd CLI calls argo-diff makes for one pull request (`argo-diff-loop.sh`), against an Argo CD where the base branch is synced |

Argo CD caches the manifests it renders by commit. Before each run of
`adp-reused`, both branches get an empty commit, and before each run of
`argo-diff`, the change branch does. Argo CD has to render again, as it
would for a new pull request, while it keeps its clones and the charts it
pulled.

argo-diff can't run without a GitHub pull request: it reads the pull
request through the GitHub API and posts its result as a comment.
`argo-diff-loop.sh` makes the same `argocd` calls it makes, in the same
order and with its default of four at a time. It leaves out the GitHub
calls and the comment. It diffs only the Applications Argo CD already
knows, so the Application that the change adds isn't diffed, as with
argo-diff unless an app-of-apps renders it.
