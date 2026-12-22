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

argocd-diff shows how a pull request changes the Kubernetes manifests that
your ArgoCD Applications produce. It doesn't need an ArgoCD server, a
cluster or a kubeconfig.

It reads the Application resources from a checkout of your GitOps
repository and renders them the way ArgoCD's repo server does. Helm charts
are downloaded, or read from the checkout, and templated with the Helm 4
SDK. Helm 4 is the major version that ArgoCD uses. Directories of plain
manifests are used as they are. Secret values are redacted.

The only network requests go to the chart repositories that your
Applications and charts reference. Downloaded charts are cached between
runs.

Give it the base and the head of a pull request. It renders both, compares
them, and writes:

- a self-contained **HTML report** for reviewers
- a **Markdown summary** that you can post as a pull request comment

![The HTML report: an overview of the applications and kinds that a change affects, a sidebar with the changed manifests grouped by application, and a unified diff that highlights the changes within a line](docs/report.png)

### Supported features

- Helm charts from HTTP and OCI repositories.
- Helm charts at a path in the repository. Their dependencies are built the
  way `helm dependency build` builds them. When a symbolic link is used in
  a chart, it is followed only if its target is inside the checkout. If the
  link points to anything else, the run fails.
- Helm hooks and CRDs. The output matches `helm template --include-crds`,
  and the `helm.skipCrds`, `helm.skipTests` and
  `helm.skipSchemaValidation` settings are supported.
- Helm values from `valueFiles`, `values`, `valuesObject`, `parameters`
  and `fileParameters`. They are applied in the same order as ArgoCD passes
  them to `helm template`. Build environment variables in parameters, such
  as `$ARGOCD_APP_NAME`, aren't substituted.
- Directories of plain manifests. The `.yaml`, `.yml` and `.json` files are
  selected the same way as in ArgoCD. The `recurse`, `include`, `exclude`
  and `disableExtensionFilter` settings and the
  `+argocd:skip-file-rendering` marker are supported. Jsonnet files aren't
  evaluated, and the report and the summary list them as not rendered. A
  symbolic link is followed only if it points to a file inside the
  checkout.
- Kustomizations, built with the kustomize library. These `kustomize:`
  settings of the Application are supported: `namePrefix`, `nameSuffix`,
  `namespace`, `images`, `commonLabels`, `commonAnnotations`, `replicas`,
  `patches` and `components`.
- Single-source and multi-source Applications, including `$<ref>/…` value
  files from a `ref` source.
- Source overrides in the `.argocd-source.yaml` and
  `.argocd-source-<application>.yaml` files of the repository. Argo CD
  Image Updater can write these files. They are read from the directory of
  a source with a `path`.

Plugin sources aren't rendered. They are skipped, and the report and the
summary list them, so you can tell a source that wasn't rendered from a
source that didn't change. ApplicationSets aren't expanded into
Applications, and they are listed in the same way.

Private chart registries work the same way as with `helm pull`: log in
first with `helm registry login` or a Docker credential helper.

## Comparison with other tools

[argocd-diff-preview](https://github.com/dag-andersen/argocd-diff-preview)
and [argo-diff](https://github.com/vince-riv/argo-diff) show the same kind
of diff on a pull request. The difference is that they use a running ArgoCD
to render the manifests:

| Tool | Rendering | Comparison | Requirements |
|---|---|---|---|
| argocd-diff | Helm SDK and kustomize library, inside the tool itself | Base branch and head branch | The binary and access to the chart repositories |
| argocd-diff-preview | ArgoCD, in a kind cluster that it creates or in an existing cluster | Base branch and head branch | Docker and kind, or a cluster with ArgoCD installed. The cluster must be able to reach the Git repository. |
| argo-diff | The ArgoCD instance that deploys your Applications | Head branch and the live state of the cluster | An API token for that ArgoCD instance, and a GitHub token or GitHub App. It runs as a webhook service or as a GitHub Action. |

Rendering with ArgoCD itself gives the most accurate result. Config
management plugins work, and argocd-diff-preview also expands
ApplicationSets. argocd-diff skips plugin sources and reads only
Applications, so you have to render an ApplicationSet into Applications
first. In return, argocd-diff is faster and doesn't need a cluster.

### Benchmark

The table shows the median wall-clock time of a complete run. The
repositories are generated, and the pull request changes one Application in
every ten.

| Tool | Mode | 10 apps | 50 apps | 200 apps | 1,000 apps | 2,000 apps |
|---|---|---:|---:|---:|---:|---:|
| argocd-diff | charts cached | **57 ms** | **154 ms** | **552 ms** | **2.5 s** | **5.1 s** |
| argocd-diff | empty cache | 516 ms | 604 ms | 971 ms | 3.0 s | 5.4 s |
| argocd-diff | Docker image, charts cached | 208 ms | 293 ms | 639 ms | 2.5 s | 4.4 s |
| argocd-diff-preview | ephemeral cluster (the default) | 65 s | 64 s | 76 s | 83 s | 100 s |
| argocd-diff-preview | reused cluster, `server-api` | 1.0 s | 1.7 s | 3.9 s | 16 s | 68 s |
| argocd-diff-preview | reused cluster, `repo-server-api` | 1.4 s | 4.1 s | 15 s | 184s | 257 s |
| argo-diff | `argocd` CLI calls against a running ArgoCD | 563 ms | 1.9 s | 8.3 s | 39 s | 87 s |

- The reused-cluster rows and the argo-diff row don't include the cost of
  keeping ArgoCD running between pull requests.
- argo-diff runs only on a GitHub pull request. Its row measures the
  `argocd` calls that it makes, and leaves out its GitHub API calls and the
  comment that it posts.
- The `repo-server-api` run with 1,000 Applications failed because the Helm
  repository reset the chart downloads.
- argocd-diff used at most 143 MiB of memory. With 2,000 Applications, the
  kind node that argocd-diff-preview ran on used 6 GiB.

To run the benchmark yourself, see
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

**Verifying a download:** starting with v1.7.0, the release archives and
the image have build provenance attestations:

```bash
gh attestation verify argocd-diff-v1.7.0-linux-amd64.tar.gz -R kazysgurskas/argocd-diff
gh attestation verify oci://ghcr.io/kazysgurskas/argocd-diff:1.7.0 -R kazysgurskas/argocd-diff
```

**GitHub Actions:** use this repository as an action. See
[GitHub Action](#github-action).

## Usage

1. Check out the base of the pull request into `base/` and its head into
   `head/`.
2. In each checkout, render your ArgoCD Application resources into
   `applications.yaml`, for example with `helm template` on an app-of-apps
   chart.
3. Run:

   ```bash
   argocd-diff --summary diff.md --pr-title "$PR_TITLE" --author "$AUTHOR"
   ```

This writes the report to `diff.html` and the summary to `diff.md`.

Notes:

- **Source types:** the type of a source is decided by ArgoCD's rules. An
  explicit `helm:`, `kustomize:`, `directory:` or `plugin:` block decides
  it, and `chart:` means Helm. Otherwise argocd-diff looks at the files in
  the path. A kustomization file means Kustomize, a `Chart.yaml` means
  Helm, and anything else is treated as plain manifests. Plugin sources are
  skipped with a warning. An Application with a `sourceHydrator` is
  rendered from its `drySource`.
- **Paths:** the `path:` of a source is relative to the checkout. A `ref`
  source that also has a `path` is rendered, as in ArgoCD.
- **Value files:** value files and the paths in `fileParameters` are
  relative to the chart. A path that starts with `/` is relative to the
  root of the chart's repository, which is the chart itself for a chart
  from a Helm repository. A `$<ref>/<file>` path is relative to the root of
  the repository of the source with that `ref`. That repository must be the
  checkout's repository, or one that you pass with `--ref-repo`. A path
  can't leave its repository, as in ArgoCD. Glob patterns and URLs aren't
  supported.
- **Value files from another repository:** `--ref-repo <url>=<dir>` reads
  the `$<ref>/…` files of the repository `<url>` from the directory
  `<dir>`. The same directory is used for base and head. This repository
  is always a different one from the checkout's, so it can't be the same as
  `--repo-url`.
- **The checkout's repository:** argocd-diff has to know which repository
  is checked out, because it can read only the sources and `$<ref>/…`
  files of that repository from the checkout. If you pass `--repo-url`,
  that is the repository. Otherwise it is the repository of the
  Application's `ref` sources, not counting the ones passed with
  `--ref-repo`. If those `ref` sources use different repositories, it is
  the repository of the `ref: values` source. If there is no `ref: values` source either,
  argocd-diff can't tell which repository is checked out, so it can't
  resolve source paths or `$<ref>/…` value files. Pass `--repo-url` in
  that case. Repositories are compared by host and path, so the HTTPS and
  SSH URLs of the same repository match. A source with a `path` in a
  different repository is skipped with a warning.
- **Kustomize:** builds use the defaults of `kustomize build`. Files can be
  loaded only from inside the kustomization directory, and plugins and
  `helmCharts` don't run. `--kustomize-build-options` takes the same string
  as `kustomize.buildOptions` in argocd-cm. It supports `--enable-helm`,
  `--helm-command` and `--load-restrictor`, and rejects other flags.
  `--enable-helm` runs the `helm` binary, or the binary set with
  `--helm-command`. The Application's `kustomize:` settings are applied in
  memory, so the checkout isn't modified. If a label or annotation is set
  both in the kustomization and in the Application, the build fails unless
  `forceCommonLabels` or `forceCommonAnnotations` is set, as in ArgoCD.
  `kustomize.version` is ignored with a warning. Build environment
  variables such as `${ARGOCD_APP_NAME}` aren't substituted, and
  `commonAnnotationsEnvsubst` only produces a warning.
- **Unrenderable sources:** by default, the run fails on a source that
  ArgoCD would reject, or that can't be resolved in the checkout. This
  makes sure that a broken Application doesn't show up as "no changes".
  These sources are:
  - a source that sets more than one source type
  - `chart:` on a source that isn't Helm
  - `chart:` on a `ref` source
  - two sources with the same `ref`
  - a source with an `.argocd-source.yaml` file that doesn't parse
  - a `$<ref>/` value file whose ref doesn't exist, or whose repository is
    neither the checkout's nor passed with `--ref-repo`
  - a value file at a URL, or `valueFiles` with a glob pattern
  - a source path or a value file that is outside its own repository
  - a source path or a `$<ref>/` value file that can't be resolved because
    argocd-diff can't tell which repository is checked out
  - a `kustomize:` label or annotation that the kustomization already
    sets, without the force setting

  With `--skip-unrenderable`, these sources are skipped instead, and the
  report and the summary list them with the reason. A chart that fails to
  template or a kustomization that fails to build always fails the run.
- **Inputs and outputs:** `--base`, `--head` and `--applications` set the
  inputs. `--report` and `--summary` set the outputs.
- **Keeping rendered manifests:** `--rendered-dir` saves the rendered
  manifests of both sides, as `base/` and `head/`, so that other tools such
  as kubeconform can scan them. Without it, they are written to a temporary
  directory.
- **API versions:** ArgoCD tells a chart which API versions the destination
  cluster serves. argocd-diff has no cluster to ask, so
  `.Capabilities.APIVersions` contains only the APIs built into Kubernetes
  and the ones you pass with `--api-versions`. Without that flag, a chart
  that renders an object only when its API is installed, such as a
  `ServiceMonitor`, leaves the object out. To pass the API versions of a
  cluster, use `--api-versions "$(kubectl api-versions | paste -sd, -)"`.
  A source's `helm.apiVersions` or `kustomize.apiVersions` replaces the
  list, and its `helm.kubeVersion` or `kustomize.kubeVersion` replaces
  `--kube-version`, as in ArgoCD.
- **Kubernetes version:** charts are rendered for the version set with
  `--kube-version`, because there is no cluster to ask. If the
  `kubeVersion` constraint of a chart excludes that version, the run fails
  with an error that says so.
- **Namespace:** charts are rendered for the namespace in `helm.namespace`.
  If this is not set, it is the destination namespace of the Application.
  If neither is set, it is `default`, as with `helm template`.
- **Random values:** some charts call `randAlphaNum`, `uuidv4`, `now` or
  another function that returns a different result on every render. Those
  lines show as changed in every diff. The same charts render differently
  every time in ArgoCD too. When the random part is in a resource name, as
  in the test Pods of some charts, the file shows as deleted and added
  again. Set `helm.skipTests` to leave test hooks out. A random password in
  a Secret is redacted, but its line still shows as changed.
- **Lists:** a list, such as an object of `kind: List`, is replaced by the
  objects in it, as in ArgoCD. Each object gets its own file, and Secrets
  in a list are redacted.
- **Chart cache:** downloaded charts are stored in `--charts-dir`, by
  repository, chart and version. A chart with an exact version is
  downloaded only once. A `targetRevision` that is a range, such as
  `1.2.*`, or that is empty, which means the latest version, is resolved on
  every run, as in ArgoCD. It is resolved only once per run, so every
  Application that uses it gets the same chart in both base and head. Cache
  this directory in CI.
- **Speed:** Applications are rendered in parallel, one per CPU. Base and
  head are rendered at the same time.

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

The report starts with an overview: how many manifests changed, in which
applications and clusters, and of which kinds. Below the overview, the
changed files are grouped by application. The report has:

- a unified view and a side-by-side view
- context around each change that you can expand
- filters by status, application, project, cluster and kind
- highlighting of the changes within a line
- folding of repeated changes. When several files have the same change, for
  example after a chart bump on many clusters, each file is marked, and you
  can collapse all of them except the first.
- a link to each file. The address bar updates when you jump to a file.
- a warning that lists the sources that weren't rendered, with the reason,
  and the resources that were rendered more than once. ArgoCD keeps only
  the last copy of such a resource.
- dark mode and keyboard navigation

The page doesn't load anything from the network, not even fonts.

The report includes only `.yaml` and `.yml` files.

### Header

The header shows the repository, the pull request, the branches and the
author. In GitHub Actions, most of these are filled in automatically:

| Flag          | Environment variable                                          |
| ------------- | ------------------------------------------------------------- |
| `--repo`      | `GITHUB_REPOSITORY`                                           |
| `--base-ref`  | `GITHUB_BASE_REF`                                             |
| `--head-ref`  | `GITHUB_HEAD_REF`                                             |
| `--pr-number` | `GITHUB_REF` on `pull_request` events, or `GITHUB_PR_NUMBER`  |

You usually need to pass only `--pr-title` and `--author`. Use `--title` to
override the generated title and `--pr-url` to override the link to the
pull request.

### Labels

Each file is labeled with:

- the Application that it belongs to. This is the Application's
  `metadata.name`, which is also the first directory in the file's path.
- the project of that Application (`spec.project`)
- the destination cluster of that Application (`spec.destination.name`)

### Context

`--context` sets how many unchanged lines are shown around each change. The
default is 3.

The report embeds the full text of a modified file, so that you can expand
the context in the browser. `--full-text-limit` sets the largest file, in
lines, that this is done for. The default is 2000.

### Size

The diff is embedded in the page as JSON and drawn in the browser. Only the
part that is on screen is drawn, so a report with hundreds of changed
manifests stays small and fast.

### Secrets

Every value under `data` and `stringData` of a Secret is redacted before
the diff is made. Each value is replaced with a short HMAC, such as
`***REDACTED:3f9a1c0e***`. The HMAC covers the Secret's namespace and name,
the data key and the value. It uses a random key that is generated for each
run.

A changed value shows as a changed line, and an unchanged value doesn't.
The value itself can't be read, and redacted values from different runs
can't be compared.

`argocd-diff hydrate` writes `***REDACTED***` for every value.

### Markdown summary

`--summary <file>` writes a short Markdown summary for a pull request
comment. It has:

- a line with the totals, for example "11 manifests changed: 4 added, 6
  modified, 1 deleted"
- a table with one row per application, project and cluster. The table is
  collapsed when it has more than eight rows, and it stops at 300 rows. The
  report has the rest.
- a warning that lists the sources that weren't rendered, with the reason,
  and the resources that were rendered more than once. The summary lists
  the first twenty of each, and the report has the rest.

If the pull request doesn't change any rendered output, the summary says so
in one line. The warning follows that line when there is one.

## Diffing previously rendered trees

With `--no-hydrate`, `--base` and `--head` are trees that
`argocd-diff hydrate` has already written. They are compared as they are:

```bash
argocd-diff --no-hydrate --base base-manifests --head head-manifests
```

The project and cluster labels are read from `applications.yaml` at the
root of each tree, if the file exists. Without it, the files are still
grouped by Application, but the project and cluster labels are empty.

## Rendering only

`argocd-diff hydrate` renders a single checkout into a tree of manifests.
Use it for the rendered manifests pattern, for review tools that read plain
manifests, or to diff later with `--no-hydrate`.

Run it from inside the checkout, because source paths are relative to the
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

Progress is logged to stderr. If the run fails, it prints the error once
and exits with status 1.

## GitHub Action

This repository is also a GitHub Action. The action installs the release
that matches the tag you reference:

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

Then publish `diff.html` where reviewers can open it, for example as a
workflow artifact or in object storage, and post `diff.md` as a pull
request comment.

For a complete example, see the workflow in
[docs/gitops-workflow.md](docs/gitops-workflow.md).

## Smoke test

`make smoke` runs argocd-diff on the example in
[`test/smoke/`](test/smoke/), which is two checkouts of a small GitOps
repository, and writes `test/smoke/out/example/diff.html`.
`./test/smoke/run.sh fleet` runs a second example, a rollout to four
clusters. To add your own scenarios, see
[test/smoke/README.md](test/smoke/README.md).

`go test` also renders the example and compares the output with golden
files. Any change in what argocd-diff renders shows up as a diff in
`internal/cmd/testdata/golden`.

## Docker

Run the image as your own user, so that the files it writes into the
mounted directory belong to you:

```bash
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/workspace" -w /workspace \
  ghcr.io/kazysgurskas/argocd-diff:1.6.0 --summary diff.md
```

`make docker` builds the image locally for your machine's architecture.

## License

Licensed under the [Apache License](LICENSE).

## Contributing

Contributions are welcome. Please open a pull request.
