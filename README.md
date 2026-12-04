<p align="center">
  <img src="docs/logo.jpg" alt="argocd-diff: an octopus in a diving helmet comparing two manifests" width="260">
</p>

<p align="center">
  <a href="https://github.com/kazysgurskas/argocd-diff/actions/workflows/ci.yaml"><img src="https://github.com/kazysgurskas/argocd-diff/actions/workflows/ci.yaml/badge.svg" alt="CI"></a>
  <a href="https://goreportcard.com/report/github.com/kazysgurskas/argocd-diff"><img src="https://goreportcard.com/badge/github.com/kazysgurskas/argocd-diff" alt="Go Report Card"></a>
  <a href="https://pkg.go.dev/github.com/kazysgurskas/argocd-diff"><img src="https://pkg.go.dev/badge/github.com/kazysgurskas/argocd-diff.svg" alt="Go Reference"></a>
  <a href="https://github.com/kazysgurskas/argocd-diff/releases/latest"><img src="https://img.shields.io/github/v/release/kazysgurskas/argocd-diff" alt="Latest release"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/kazysgurskas/argocd-diff" alt="Go version">
  <a href="LICENSE"><img src="https://img.shields.io/github/license/kazysgurskas/argocd-diff" alt="License"></a>
</p>

# argocd-diff
 
See exactly how a pull request changes the Kubernetes manifests your ArgoCD
Applications produce — no ArgoCD server, no cluster, no kubeconfig.
 
argocd-diff reads your Application resources from a checkout of your GitOps
repo and renders them the same way ArgoCD's repo server would. Helm charts are
pulled or read from the checkout and templated with the Helm 4 SDK, the
Helm major version ArgoCD runs, directory sources are used as-is, and Secret
values are redacted. The only network calls
go to the chart repositories your Applications and charts point at, and
downloaded charts are cached between runs.
 
Give it the base and head of a pull request, and it renders both, compares
them, and produces:
 
- a self-contained **HTML report** for reviewers
- a **Markdown summary** to post as a PR comment
![The HTML report: an overview of the applications and kinds a change touches, a sidebar of changed manifests grouped by application, and a unified diff with intra-line highlighting](docs/report.png)
 
### What's supported
 
- Helm charts from HTTP and OCI repositories
- Helm charts at a path in the repository, with their dependencies built as
  `helm dependency build` would
- Helm hooks and CRDs, rendered as `helm template --include-crds` prints
  them, with the `helm.skipCrds` and `helm.skipTests` settings
- Helm values from `valueFiles`, `values`, `valuesObject`, `parameters`
  and `fileParameters`, applied in the order ArgoCD passes them to `helm
  template`. Build environment variables such as `$ARGOCD_APP_NAME` in
  parameters aren't substituted.
- Directories of plain manifests: `.yaml`, `.yml` and `.json` files, picked
  as ArgoCD picks them, with the `recurse`, `include`, `exclude` and
  `disableExtensionFilter` settings and the `+argocd:skip-file-rendering`
  marker. Jsonnet files aren't evaluated; they're listed as not rendered.
  A symbolic link is followed only to a file inside the checkout.
- Kustomizations, built with the kustomize library, with the `kustomize:`
  settings ArgoCD applies: `namePrefix`, `nameSuffix`, `namespace`,
  `images`, `commonLabels`, `commonAnnotations`, `replicas`, `patches` and
  `components`
- Single-source and multi-source Applications, with `$<ref>/…` value files
  lent by any `ref` source
Plugin sources aren't rendered; they're skipped, and the report and the
summary list them, so a source that wasn't rendered can't pass for one that
didn't change. Private chart registries work the same way they do with
`helm pull`: log in first with `helm registry login` or a Docker credential
helper.
 
## Comparison with other tools

[argocd-diff-preview](https://github.com/dag-andersen/argocd-diff-preview)
and [argo-diff](https://github.com/vince-riv/argo-diff) show the same kind
of diff on a pull request, but they ask a real Argo CD to render it:

| | How it renders | What it diffs | What it needs |
|---|---|---|---|
| argocd-diff | in-process, with the Helm SDK and the kustomize library | base branch against head | the binary, and access to the chart repositories |
| argocd-diff-preview | Argo CD in a kind cluster it creates, or in a cluster you keep for it | base branch against head | Docker and kind, or a cluster with Argo CD; the Git repository reachable from that cluster |
| argo-diff | the Argo CD that deploys your Applications | head against what's live in the cluster | that Argo CD and an API token for it, and a GitHub token or App; it runs as a webhook service or a GitHub Action |

Rendering with Argo CD itself is the more faithful approach. Config
management plugins work, and argocd-diff-preview expands ApplicationSets.
argocd-diff skips plugin sources and reads Applications only, so an
ApplicationSet has to be rendered into Applications first. What it gains is
speed, and it needs no cluster.

### Benchmark

Each tool diffed a generated GitOps repository of 10, 50 and 200
Applications. A quarter of the Applications use the podinfo chart from its
Helm repository, a quarter use a chart in the repository, a quarter are
kustomizations and a quarter are plain manifests. The pull request changes
one Application in ten and adds one. The times are the median wall time of
a whole run, from start to written report:

| Tool | Mode | 10 apps | 50 apps | 200 apps |
|---|---|---:|---:|---:|
| argocd-diff | charts cached | **57 ms** | **154 ms** | **552 ms** |
| argocd-diff | empty cache | 516 ms | 604 ms | 971 ms |
| argocd-diff | Docker image, charts cached | 208 ms | 293 ms | 639 ms |
| argocd-diff-preview | ephemeral cluster (its default) | 65.1 s | 65.1 s | 67.3 s |
| argocd-diff-preview | reused cluster, `server-api` | 1.2 s | 1.8 s | 4.8 s |
| argocd-diff-preview | reused cluster, `repo-server-api` | 1.8 s | 3.5 s | 21 s |
| argo-diff | its `argocd` calls, against a running Argo CD | 563 ms | 1.9 s | 7.8 s |

- argocd-diff-preview spends about a minute creating the cluster and
  installing Argo CD on every run. Rendering 200 Applications adds only a
  few seconds to that.
- In the reused-cluster modes, and for argo-diff, the Argo CD is already
  running. That costs a cluster that is kept up between pull requests, and
  its time isn't in the table. Each run gets new commits, so Argo CD has to
  render again instead of answering from its cache.
- argo-diff needs a GitHub pull request to run. The benchmark times the
  `argocd` calls it makes for one: the server version, the list of
  Applications, and an `argocd app diff` of each Application from the
  repository, four at a time. That leaves out its GitHub API calls and the
  comment, so the real tool takes a little longer.
- argocd-diff used at most 80 MiB of memory. The other tools need a
  Kubernetes node running Argo CD.

Measured on 2026-12-04 on an Apple M5 Pro with 15 cores, with argocd-diff
v1.7.0, argocd-diff-preview v0.2.18, and the `argocd` calls of argo-diff's
main branch on that day made with the argocd CLI 3.6.4, against Argo CD
v3.6.4 (argo-cd chart 10.20.4). The clusters and the Docker image ran in a
Colima VM with 8 CPUs and 16 GiB of memory. The argocd-diff rows are the
median of 10 runs, the others of 3. To run the benchmark yourself, see
[test/bench/README.md](test/bench/README.md).

## Install
 
**Prebuilt binary:** download the archive for your platform from the
[releases page](https://github.com/kazysgurskas/argocd-diff/releases), check
it against `checksums.txt`, and put `argocd-diff` on your `PATH`.
 
**With Go:**
 
```bash
go install github.com/kazysgurskas/argocd-diff/cmd/argocd-diff@latest
```
 
**Container image:** every release is published to GitHub Container Registry
as `ghcr.io/kazysgurskas/argocd-diff:<version>`, for `linux/amd64` and
`linux/arm64`. It is a distroless image that runs as a non-root user. See
[Docker](#docker).
 
```bash
docker run --rm ghcr.io/kazysgurskas/argocd-diff:1.6.0 --version
```

**Verifying a download:** releases from v1.7.0 on carry build provenance
attestations, for the archives and the image:

```bash
gh attestation verify argocd-diff-v1.7.0-linux-amd64.tar.gz -R kazysgurskas/argocd-diff
gh attestation verify oci://ghcr.io/kazysgurskas/argocd-diff:1.7.0 -R kazysgurskas/argocd-diff
```
 
**GitHub Actions:** use this repo as an action. See
[GitHub Action](#github-action).
 
## Usage
 
1. Check out the PR's base into `base/` and its head into `head/`.
2. In each one, render your ArgoCD Application resources into
   `applications.yaml` (for example, `helm template` on an app-of-apps chart).
3. Run:
```bash
argocd-diff --summary diff.md --pr-title "$PR_TITLE" --author "$AUTHOR"
```
 
This writes the report to `diff.html` and the summary to `diff.md`.
 
A few things worth knowing:
 
- **Paths:** `path:` and `$<ref>/…` value files are resolved relative to the
  checkout, unless `--ref-repo` gives another directory for a `$<ref>/…`
  file. ArgoCD's rules decide the source type: an explicit `helm:`,
  `kustomize:`, `directory:` or `plugin:` block wins, and `chart:` means
  Helm. Otherwise the tool looks at the path: a kustomization file means
  Kustomize, a `Chart.yaml` means Helm, and anything else is treated as
  plain manifests. Plugin sources are skipped with a warning. Value files,
  and the paths of `fileParameters`, are relative to the chart unless they
  start with `$`. `$<ref>/<file>` is
  relative to the root of the repository that the matching `ref` source
  points at, which has to be the checkout or a repository given with
  `--ref-repo <url>=<dir>`. A repository given that way is read from
  `<dir>`, for base and head alike. It is never the checkout's repository,
  so it can't also be `--repo-url`. The checkout's repository is
  `--repo-url` when given, otherwise the one the other `ref` sources name,
  or the `ref: values` one if they disagree. If they disagree and none is
  `ref: values`, nothing says which repository the checkout is, so path
  sources and `$<ref>/` value files can't be placed: pass `--repo-url`.
  Repositories are compared by host and path, so the HTTPS and SSH URLs of
  one repository count as the same one.
  Sources from a different repository than the checkout are skipped with a
  warning. A `ref` source that also has a `path` is rendered, as in ArgoCD.
- **Kustomize:** builds use `kustomize build` defaults: files can only be
  loaded from inside the kustomization directory, and plugins and
  `helmCharts` don't run. `--kustomize-build-options` takes the same string
  as argocd-cm's `kustomize.buildOptions`: `--enable-helm` (which runs the
  `helm` binary, or the one `--helm-command` names) and `--load-restrictor`
  are honored, other flags are refused. The Application's `kustomize:`
  settings are applied in memory, so the checkout isn't modified. A label
  or annotation set in both places fails the build unless
  `forceCommonLabels` or `forceCommonAnnotations` is set, as in ArgoCD.
  `kustomize.version` is ignored with a warning, and build environment
  variables such as `${ARGOCD_APP_NAME}` aren't substituted;
  `commonAnnotationsEnvsubst` only warns.
- **Unrenderable sources:** by default, the run fails on any source ArgoCD
  would reject. That covers setting more than one source type, `chart:` on
  a non-Helm source, `chart:` on a `ref` source, two sources sharing a
  `ref`, a `$<ref>/` value file pointing at a ref that doesn't exist or
  whose repository is neither the checkout's nor given with `--ref-repo`, a
  path source or `$<ref>/` value file that can't be placed because the
  `ref` sources disagree about the checkout, and a `kustomize:` label or
  annotation that the kustomization already sets without the force setting.
  Failing makes sure a broken Application doesn't show up as "no changes".
  Use `--skip-unrenderable` to skip these sources instead; the report and
  the summary list them with the reason. Charts
  that fail to template, and kustomizations that fail to build, still fail
  the run either way.
- **Changing inputs and outputs:** use `--base`, `--head` and
  `--applications` for the inputs, and `--report` and `--summary` for the
  outputs.
- **Keeping rendered manifests:** `--rendered-dir` saves both sides (as
  `base/` and `head/`) so other tools like kubeconform can scan them.
  Otherwise they go to a temporary directory.
- **API versions:** charts see Kubernetes' own APIs in
  `.Capabilities.APIVersions`, plus the ones `--api-versions` names, where
  ArgoCD passes those the destination cluster serves. Without it, objects
  that a chart renders only when their API is installed, such as a
  `ServiceMonitor`, are left out. To pass a cluster's:
  `--api-versions "$(kubectl api-versions | paste -sd, -)"`. A source's
  `helm.apiVersions` or `kustomize.apiVersions` replaces the list, and its
  `helm.kubeVersion` or `kustomize.kubeVersion` replaces `--kube-version`,
  as in ArgoCD.
- **Kubernetes version:** there's no cluster to contact, so charts are rendered
  for `--kube-version`. If a chart's `kubeVersion` constraint rules that
  version out, you'll get a clear error.
- **Random values:** a chart that calls `randAlphaNum`, `uuidv4`, `now` or
  another function whose result changes on every render renders
  differently every time, in ArgoCD too, so those lines show as changed in
  every diff. When the random part is in a name, as in the test Pods of
  some charts, the file is shown as deleted and added again. Setting
  `helm.skipTests` leaves test hooks out. Secret values are redacted, so a
  random password doesn't show up.
- **Chart cache:** charts are kept in `--charts-dir`, by repository, chart
  and version, and a chart at an exact version is downloaded only once.
  A `targetRevision` that is a range, such as `1.2.*`, or empty, which
  means the latest, is resolved again on every run, as ArgoCD resolves it,
  but only once in a run: every Application that names it, in base and in
  head, gets the same chart. Cache this directory in CI.
- **Speed:** Applications render in parallel, as many at a time as there
  are CPUs, and base and head render at the same time.
```console
$ argocd-diff --help
Render the ArgoCD Applications of two checkouts of a GitOps repository and
show what changed in the Kubernetes manifests they produce, as a
self-contained HTML report and a Markdown summary for a pull request comment.
No ArgoCD instance or cluster is needed.

By default the checkouts are ./base and ./head, each holding its Application
resources as applications.yaml; source paths in the Applications are resolved
against their checkout. Pass --no-hydrate to diff two trees that
"argocd-diff hydrate" rendered earlier.

Inside GitHub Actions the report header is filled from GITHUB_REPOSITORY,
GITHUB_BASE_REF, GITHUB_HEAD_REF and GITHUB_REF; pass --pr-title and --author
from the event.

Usage:
  argocd-diff [flags]
  argocd-diff [command]

Examples:
  # The pull request's base is checked out in base/, its head in head/, and
  # the Application resources were rendered into applications.yaml in each
  argocd-diff --summary diff.md --pr-title "$PR_TITLE" --author "$AUTHOR"

  # Explicit paths, keeping the rendered manifests for other tools to scan
  argocd-diff --base base-checkout --head head-checkout --applications manifests/applications.yaml \
      --rendered-dir rendered --report manifest-diff.html --summary manifest-diff.md

  # Two trees rendered earlier with "argocd-diff hydrate"
  argocd-diff --no-hydrate --base base-manifests --head head-manifests

Available Commands:
  completion  Generate the autocompletion script for the specified shell
  help        Help about any command
  hydrate     Render ArgoCD applications into Kubernetes manifests

Flags:
      --base string                      Base checkout of the GitOps repository: a directory or a .zip of one (default "base")
      --head string                      Head checkout of the GitOps repository: a directory or a .zip of one (default "head")
      --applications string              ArgoCD Application file inside each checkout, as "helm template" of an app-of-apps chart writes it (default "applications.yaml")
      --no-hydrate                       Base and head are already rendered manifest trees, as "argocd-diff hydrate" writes them; diff them as they are
      --kube-version string              Kubernetes version to render Helm charts for (default "1.35.6")
      --api-versions strings             API versions the clusters serve beyond Kubernetes' own, as group/version or group/version/Kind, which charts see in .Capabilities.APIVersions; may be repeated or comma-separated
      --charts-dir string                Directory pulled Helm charts are kept in between runs (default "cache")
      --repo-url string                  URL of the repository the checkout is of, which tells $<ref>/ value files and paths from other repositories apart (default: the repository the Application's ref sources name)
      --ref-repo <url>=<dir>             Checkout of another repository to read $<ref>/ value files from, as <url>=<dir>: a ref source from <url> lends the files in <dir> and is not counted when the checkout's repository is worked out, so <url> cannot also be --repo-url; may be repeated
      --kustomize-build-options string   Flags for kustomize build, as argocd-cm's kustomize.buildOptions: --enable-helm (runs the helm binary), --helm-command <binary>, --load-restrictor LoadRestrictionsNone or LoadRestrictionsRootOnly
      --skip-unrenderable                Skip sources ArgoCD would reject, or that can't be placed in the checkout, with a warning instead of failing; plugin sources are always skipped
      --rendered-dir string              Keep the rendered manifests of both sides here, as base/ and head/, for other tools to scan (default: a temporary directory)
      --report string                    HTML report to write (default "diff.html")
      --summary string                   Markdown summary to write, for a pull request comment (default: none)
      --context int                      Unchanged lines the report keeps around each change (default 3)
      --full-text-limit int              Largest modified file, in lines, whose whole text the report embeds so context can be expanded (-1: never) (default 2000)
      --title string                     Title of the report (default: "<repo> #<pr-number>", or the two paths)
      --repo string                      Repository as owner/name, shown in the report header (default: $GITHUB_REPOSITORY)
      --pr-number int                    Pull request number, shown in the report header (default: from $GITHUB_REF or $GITHUB_PR_NUMBER)
      --pr-title string                  Pull request title, shown in the report header
      --pr-url string                    Link from the report header to the pull request (default: github.com/<repo>/pull/<pr-number>)
      --base-ref string                  Base branch, shown in the report header (default: $GITHUB_BASE_REF)
      --head-ref string                  Head branch, shown in the report header (default: $GITHUB_HEAD_REF)
      --author string                    Pull request author, shown in the report header
  -h, --help                             help for argocd-diff
  -v, --version                          version for argocd-diff

Use "argocd-diff [command] --help" for more information about a command.
```
 
## The report
 
The report opens with an overview: how many manifests change, in which
applications and clusters, and which kinds. Below it, the changed files are
grouped by application. You get:
 
- unified or side-by-side view
- expandable context around each change
- filters by status, application, project, cluster and kind
- highlighting of changes within a line
- folding of repeated changes: when several files carry the same change, as
  after a chart bump on many clusters, each one says so and the report can
  close all but the first
- a link to each file: the address bar follows the file you jump to
- a warning that lists the sources that weren't rendered, and why, and the
  resources rendered more than once, of which ArgoCD keeps only the last
  copy
- dark mode and keyboard navigation

The page loads nothing from the network, fonts included.

Only `.yaml` and `.yml` files are included.
 
### Header
 
The header shows the repo, PR, branches and author. In GitHub Actions most of
this is filled in for you:
 
| Flag          | Comes from                                                    |
| ------------- | ------------------------------------------------------------- |
| `--repo`      | `GITHUB_REPOSITORY`                                           |
| `--base-ref`  | `GITHUB_BASE_REF`                                             |
| `--head-ref`  | `GITHUB_HEAD_REF`                                             |
| `--pr-number` | `GITHUB_REF` on `pull_request` events, or `GITHUB_PR_NUMBER`  |
 
So you usually only need to pass `--pr-title` and `--author`. Use `--title`
to override the generated title and `--pr-url` to override the PR link.
 
### Labels
 
Each file is tagged with:
 
- the Application it belongs to (its `metadata.name`, which is also the first
  folder in the file's path)
- that Application's project (`spec.project`)
- its destination cluster (`spec.destination.name`)
### Context
 
`--context` controls how many unchanged lines appear around each change
(default 3). `--full-text-limit` sets the largest file, in lines, whose full
text is embedded so you can expand context in the browser (default 2000).
 
### Size
 
The diff is embedded as JSON and drawn in the browser, and only what's on
screen gets rendered. Reports with hundreds of changed manifests stay small
and fast.

### Secrets

Every value under a Secret's `data` and `stringData` is redacted before the
diff is made. Each value becomes a short HMAC of the Secret, the key and the
value, keyed by a random key made for the run, such as
`***REDACTED:3f9a1c0e***`. A changed value shows as a changed line, and an
unchanged one doesn't, but the value itself can't be read, and values can't
be compared between runs. `argocd-diff hydrate` writes `***REDACTED***` for
every value.
 
### Markdown summary
 
`--summary <file>` writes a short Markdown summary for a PR comment:
 
- a totals line, e.g. "11 manifests changed: 4 added, 6 modified, 1 deleted"
- a table with one row per application, project and cluster (collapsed if it
  has more than eight rows, and cut at 300, with the rest in the report)
- a warning that lists the sources that weren't rendered, and why, and the
  resources rendered more than once, with the first twenty of each in the
  summary and the rest in the report

If the PR doesn't change any rendered output, the summary says so in one
line, followed by that warning when there is one.
 
## Diffing previously rendered trees
 
With `--no-hydrate`, `--base` and `--head` are treated as trees already
written by `argocd-diff hydrate`, and they're compared as-is:
 
```bash
argocd-diff --no-hydrate --base base-manifests --head head-manifests
```
 
Project and cluster labels are read from an `applications.yaml` at the root
of each tree, if there is one. Without it, files are still grouped by
Application; only the project and cluster labels are left blank.
 
## Rendering only
 
`argocd-diff hydrate` renders a single checkout into a tree of manifests.
Use it for the rendered manifests pattern, for review tools that read plain
manifests, or to diff later with `--no-hydrate`.
 
Run it from inside the checkout, since source paths are relative to the
current directory.
 
```console
$ argocd-diff hydrate --help
Render the ArgoCD Applications of one checkout into the Kubernetes manifests
they would deploy. No ArgoCD instance is needed.

Helm charts are pulled from their repository, or read from the checkout,
and templated. Directories of plain manifests are read as they are.
Kustomizations are built. Plugin sources are skipped with a warning. Secret
values are redacted.

Source paths in the Applications are relative to the working directory, so
run it from the checkout. So are $<ref>/ paths in valueFiles, unless the
ref source's repository is given with --ref-repo. Each application is
written to <rendered-dir>/<application>/<namespace>/<Kind>/<name>.yaml, or
to <rendered-dir>/<application>/<Kind>/<name>.yaml for a cluster-scoped
object. Objects that would share a file are set apart by their API group
after the kind, or by a number after the name. An object an application
renders more than once is written once, from its last copy, as ArgoCD keeps
it.

Usage:
  argocd-diff hydrate [flags]

Examples:
  argocd-diff hydrate
  argocd-diff hydrate --applications manifests/applications.yaml --rendered-dir rendered --kube-version 1.35.6

Flags:
      --applications string              ArgoCD Application file to render (default "applications.yaml")
      --rendered-dir string              Directory to write the rendered manifests to (default "rendered")
      --kube-version string              Kubernetes version to render Helm charts for (default "1.35.6")
      --api-versions strings             API versions the clusters serve beyond Kubernetes' own, as group/version or group/version/Kind, which charts see in .Capabilities.APIVersions; may be repeated or comma-separated
      --charts-dir string                Directory pulled Helm charts are kept in between runs (default "cache")
      --repo-url string                  URL of the repository the checkout is of, which tells $<ref>/ value files and paths from other repositories apart (default: the repository the Application's ref sources name)
      --ref-repo <url>=<dir>             Checkout of another repository to read $<ref>/ value files from, as <url>=<dir>: a ref source from <url> lends the files in <dir> and is not counted when the checkout's repository is worked out, so <url> cannot also be --repo-url; may be repeated
      --kustomize-build-options string   Flags for kustomize build, as argocd-cm's kustomize.buildOptions: --enable-helm (runs the helm binary), --helm-command <binary>, --load-restrictor LoadRestrictionsNone or LoadRestrictionsRootOnly
      --skip-unrenderable                Skip sources ArgoCD would reject, or that can't be placed in the checkout, with a warning instead of failing; plugin sources are always skipped
  -h, --help                             help for hydrate
```
 
Progress goes to stderr. On error, it prints the error once and exits with
status 1.
 
## GitHub Action
 
This repo also works as a GitHub Action. It installs the release matching the
tag you reference:
 
```yaml
- uses: actions/checkout@v7
  with:
    ref: ${{ github.event.pull_request.base.sha }}
    path: base
- uses: actions/checkout@v7
  with:
    path: head
- run: |
    for side in base head; do
      helm template "$side" > "$side/applications.yaml"
    done
- uses: kazysgurskas/argocd-diff@v1.6.0
- run: argocd-diff --summary diff.md --pr-title "$PR_TITLE" --author "$AUTHOR"
  env:
    PR_TITLE: ${{ github.event.pull_request.title }}
    AUTHOR: ${{ github.event.pull_request.user.login }}
```
 
If you pin the action to a commit SHA, tell it which release to install:
 
```yaml
- uses: kazysgurskas/argocd-diff@<sha> # v1.6.0
  with:
    version: v1.6.0
```
 
Then publish `diff.html` somewhere reviewers can open it (e.g. a workflow artifact
or object storage) and post `diff.md` as a PR comment.
  
For a complete example, see the workflow in
[docs/gitops-workflow.md](docs/gitops-workflow.md).
 
## Smoke test
 
`make smoke` runs argocd-diff against the example in
[`test/smoke/`](test/smoke/) (two checkouts of a small GitOps repo) and
writes `test/smoke/out/example/diff.html`. `./test/smoke/run.sh fleet` runs
a second example, a rollout to four clusters. To try it with your own
scenarios, see [test/smoke/README.md](test/smoke/README.md).

`go test` renders the example as well and compares the output with golden
files, so any change to what argocd-diff renders shows up as a diff of
`internal/cmd/testdata/golden`.
 
## Docker
 
Run the image as your own user, so that the files it writes into the
mounted directory belong to you:

```bash
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/workspace" -w /workspace \
  ghcr.io/kazysgurskas/argocd-diff:1.6.0 --summary diff.md
```

`make docker` builds the image locally, for the machine's architecture.
 
## License
 
Licensed under the [Apache License](LICENSE).
 
## Contributing
 
Contributions are welcome! Feel free to open a pull request.
