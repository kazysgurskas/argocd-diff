#!/usr/bin/env bash
# Generates a GitOps repository with a given number of ArgoCD Applications.
# The result is a bare repository with two branches, main and change, and a
# checkout of each branch:
#
#   ./test/bench/fixture.sh <applications> <dir> <repo-url>
#
#   <dir>/repo.git        the bare repository, to serve at <repo-url>
#   <dir>/base-branch     a checkout of main
#   <dir>/target-branch   a checkout of change
#
# argocd-diff-preview reads the checkouts from directories with these names.
#
# The Applications use four kinds of source in turn:
#
#   podinfo-N  the podinfo chart from its Helm repository, with a values file
#              that comes from this repository through a ref source
#   web-N      a chart in this repository, with a values file outside it
#   api-N      a kustomization over a shared base
#   worker-N   a directory of plain manifests
#
# Four consecutive Applications, one of each kind, form a group. The change
# branch changes one group in every ten (a chart bump, an image tag in a
# values file, a kustomize image and a ConfigMap) and adds one Application.
set -euo pipefail

if [ $# -ne 3 ]; then
  echo "usage: $0 <applications> <dir> <repo-url>" >&2
  exit 2
fi
count=$1
dir=$2
repo_url=$3

rm -rf "$dir"
work=$dir/work
mkdir -p "$work"
cd "$work"

podinfo_version=6.7.0
podinfo_head_version=6.7.1

# emit copies its standard input to its standard output. Unlike cat, it
# doesn't start a process, so writing thousands of files stays fast.
emit() {
  local content
  IFS= read -r -d '' content || true
  printf '%s' "$content"
}

# changed is true for the Applications that the change branch changes.
changed() {
  [ $(($1 / 4 % 10)) -eq 0 ]
}

application() {
  local name=$1 spec=$2
  emit <<EOF
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: $name
  namespace: argocd
spec:
  project: default
  destination:
    server: https://kubernetes.default.svc
    namespace: $name
  syncPolicy:
    syncOptions:
      - CreateNamespace=true
$spec
EOF
}

podinfo() {
  local i=$1 version=$2 replicas=$3
  application "podinfo-$i" "  sources:
    - repoURL: https://stefanprodan.github.io/podinfo
      chart: podinfo
      targetRevision: $version
      helm:
        releaseName: podinfo
        skipTests: true
        valueFiles:
          - \$values/values/podinfo-$i.yaml
    - repoURL: $repo_url
      targetRevision: main
      ref: values" >>applications.yaml
  emit >"values/podinfo-$i.yaml" <<EOF
replicaCount: $replicas
ui:
  message: podinfo $i
resources:
  requests:
    cpu: 10m
    memory: 16Mi
EOF
}

web() {
  local i=$1 tag=$2
  application "web-$i" "  source:
    repoURL: $repo_url
    targetRevision: main
    path: charts/web
    helm:
      releaseName: web
      valueFiles:
        - ../../values/web-$i.yaml" >>applications.yaml
  emit >"values/web-$i.yaml" <<EOF
image:
  tag: "$tag"
replicas: 2
env:
  LOG_LEVEL: info
  INSTANCE: web-$i
EOF
}

api() {
  local i=$1 tag=$2
  application "api-$i" "  source:
    repoURL: $repo_url
    targetRevision: main
    path: apps/api-$i" >>applications.yaml
  mkdir -p "apps/api-$i"
  emit >"apps/api-$i/kustomization.yaml" <<EOF
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
namespace: api-$i
resources:
  - ../../bases/api
images:
  - name: example/api
    newTag: "$tag"
labels:
  - pairs:
      instance: api-$i
EOF
}

worker() {
  local i=$1 batch=$2
  application "worker-$i" "  source:
    repoURL: $repo_url
    targetRevision: main
    path: apps/worker-$i" >>applications.yaml
  mkdir -p "apps/worker-$i"
  emit >"apps/worker-$i/deployment.yaml" <<EOF
apiVersion: apps/v1
kind: Deployment
metadata:
  name: worker
  namespace: worker-$i
spec:
  replicas: 1
  selector:
    matchLabels:
      app: worker
  template:
    metadata:
      labels:
        app: worker
    spec:
      containers:
        - name: worker
          image: example/worker:1.0.0
          envFrom:
            - configMapRef:
                name: worker
EOF
  emit >"apps/worker-$i/configmap.yaml" <<EOF
apiVersion: v1
kind: ConfigMap
metadata:
  name: worker
  namespace: worker-$i
data:
  BATCH_SIZE: "$batch"
  QUEUE: jobs-$i
EOF
}

# generate writes applications.yaml and every file that it refers to. It
# writes them for the main branch when $1 is base, and for the change branch
# otherwise.
generate() {
  local side=$1
  rm -rf applications.yaml values apps
  mkdir -p values apps
  local i last=$((count - 1))
  if [ "$side" = head ]; then
    last=$count
  fi
  for i in $(seq 0 "$last"); do
    local bump=false
    if [ "$side" = head ] && changed "$i"; then
      bump=true
    fi
    case $((i % 4)) in
      0) if $bump; then podinfo "$i" $podinfo_head_version 2; else podinfo "$i" $podinfo_version 1; fi ;;
      1) if $bump; then web "$i" 1.1.0; else web "$i" 1.0.0; fi ;;
      2) if $bump; then api "$i" 1.1.0; else api "$i" 1.0.0; fi ;;
      3) if $bump; then worker "$i" 200; else worker "$i" 100; fi ;;
    esac
  done
}

mkdir -p charts/web/templates bases/api
emit >charts/web/Chart.yaml <<'EOF'
apiVersion: v2
name: web
version: 1.0.0
EOF
emit >charts/web/values.yaml <<'EOF'
image:
  repository: example/web
  tag: latest
replicas: 1
env: {}
EOF
emit >charts/web/templates/deployment.yaml <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ .Release.Name }}
  labels:
    app.kubernetes.io/name: {{ .Release.Name }}
    app.kubernetes.io/version: {{ .Values.image.tag | quote }}
spec:
  replicas: {{ .Values.replicas }}
  selector:
    matchLabels:
      app.kubernetes.io/name: {{ .Release.Name }}
  template:
    metadata:
      labels:
        app.kubernetes.io/name: {{ .Release.Name }}
      annotations:
        checksum/config: {{ include (print $.Template.BasePath "/configmap.yaml") . | sha256sum }}
    spec:
      containers:
        - name: web
          image: "{{ .Values.image.repository }}:{{ .Values.image.tag }}"
          envFrom:
            - configMapRef:
                name: {{ .Release.Name }}
          ports:
            - containerPort: 8080
EOF
emit >charts/web/templates/configmap.yaml <<'EOF'
apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}
data:
  {{- range $key, $value := .Values.env }}
  {{ $key }}: {{ $value | quote }}
  {{- end }}
EOF
emit >charts/web/templates/service.yaml <<'EOF'
apiVersion: v1
kind: Service
metadata:
  name: {{ .Release.Name }}
spec:
  selector:
    app.kubernetes.io/name: {{ .Release.Name }}
  ports:
    - port: 80
      targetPort: 8080
EOF
emit >bases/api/kustomization.yaml <<'EOF'
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - deployment.yaml
  - service.yaml
EOF
emit >bases/api/deployment.yaml <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata:
  name: api
spec:
  replicas: 2
  selector:
    matchLabels:
      app: api
  template:
    metadata:
      labels:
        app: api
    spec:
      containers:
        - name: api
          image: example/api:latest
          ports:
            - containerPort: 8080
EOF
emit >bases/api/service.yaml <<'EOF'
apiVersion: v1
kind: Service
metadata:
  name: api
spec:
  selector:
    app: api
  ports:
    - port: 80
      targetPort: 8080
EOF

git init -q -b main
git config user.name bench
git config user.email bench@example.com
generate base
git add -A
git commit -q -m "base: $count applications"
git checkout -q -b change
generate head
git add -A
git commit -q -m "head: change one group in ten, add one application"

# --no-local copies the objects through Git's transport. Without it, a local
# clone hard-links the object files, and some of them are lost in a
# repository with thousands of files.
git clone -q --no-local --bare "$work" "$dir/repo.git"
git clone -q --no-local -b main "$dir/repo.git" "$dir/base-branch"
git clone -q --no-local -b change "$dir/repo.git" "$dir/target-branch"
rm -rf "$work"
git -C "$dir/repo.git" symbolic-ref HEAD refs/heads/main
