# Smoke test

This directory lets you run `argocd-diff hydrate` and `argocd-diff` end to
end, without a cluster or a real GitOps repository.

```console
$ make smoke          # or ./test/smoke/run.sh
open .../test/smoke/out/example/diff.html
```

## The example scenario

`example/` is committed. `base/` and `head/` are two checkouts of a GitOps
repository, and each has an `applications.yaml` with five applications. The
script runs `argocd-diff` once, which hydrates both checkouts and diffs
them.

The changes between base and head are:

- `myapp`: a migration from Ingress to the Gateway API. An `Ingress` is
  deleted. An `HTTPRoute`, a `ServiceAccount`, a `PodDisruptionBudget` and
  a `NetworkPolicy` are added. A `Deployment`, a `Service`, a `ConfigMap`,
  a `Secret` and a `HorizontalPodAutoscaler` are modified.
- `otherapp`: an image bump.
- `chartapp`: an image and replica bump through `values-stage.yaml`, and a
  memory limit bump through `overrides/chartapp.yaml`, which is a file from
  the `ref: values` source. Both modify the `Deployment`. A
  `ServiceAccount` is also added. `chartapp` depends on the `common`
  library chart next to it through `file://`. Each run builds that
  dependency in a temporary copy of the chart, so the example itself isn't
  modified.
- `kustomizeapp`: it has a `kustomization.yaml`, so it is detected as
  Kustomize and built with the kustomize library. Its image bump modifies
  one more `Deployment`.
- `pluginapp`: it has a plugin source, which isn't rendered, so the report
  and the summary warn about it.

## The fleet scenario

```console
$ ./test/smoke/run.sh fleet
open .../test/smoke/out/fleet/diff.html
```

`fleet/` is a second committed scenario. It shows the report for a change
that reaches several clusters. One `web` chart is deployed to a stage
cluster and three prod clusters, each with its own values file. The head
checkout bumps the image, adds zone spreading and a `PodDisruptionBudget`
in the chart, and raises the replicas of one prod cluster. As a result,
most files repeat a change that another file already shows, and the report
folds them. One `Deployment` and one `HorizontalPodAutoscaler` differ from
the rest.

The scenario also has:

- a `ClusterRole` and a `Namespace`, which are cluster-scoped
- an application that only base has, which shows as two deleted files
- an application that only head has. It is a `PrometheusRule` of more than
  400 lines, and the report cuts it off until you ask for the rest.
- a `ConfigMap` line that is long enough to need wrapping

The `pr-title` file in a scenario directory sets the title in the report
header.

## Your own scenarios

Everything that a run produces goes under `out/` and `cache/`. `out/` has
the rendered trees as `base/` and `head/`, `diff.html` and `diff.md`. Both
directories are gitignored, and so is `local/`. Put your own scenarios in
`local/`, for example two checkouts of a real repository with their
`applications.yaml`, and run `./test/smoke/run.sh local/<name>`.

## Golden files

`go test ./internal/cmd` also renders `example/`, together with one more
application whose chart is pulled from a Helm repository that the test
serves. It compares the rendered trees and `diff.md` with the golden files
in `internal/cmd/testdata/golden`. After you change the example, or the way
anything is rendered, update the golden files and review their diff:

```console
$ go test ./internal/cmd -run TestRootMatchesGolden -update
```
