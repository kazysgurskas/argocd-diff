# A pull request workflow for a GitOps monorepo

The workflow below runs on a pull request and does the following:

1. Finds the applications that changed, so that only those are rendered.
2. Renders the ArgoCD Application resources of the base and the head of the
   pull request with the repository's app-of-apps chart.
3. Runs `argocd-diff`, which hydrates both sides and writes the HTML report
   and the Markdown summary.
4. Validates and scans the rendered head manifests with kubeconform,
   kube-linter and checkov.
5. Uploads the report to object storage and signs a link to it.
6. Posts the summary and the link as a pull request comment, and updates
   the same comment on later pushes.

The workflow comes from a repository that has one directory per application
under `apps/` and `infra/`. Each directory has an `app.yaml`, and an
app-of-apps Helm chart at the root turns these files into ArgoCD Application
resources. The chart takes a glob of the `app.yaml` files to render as a
value. Step 2 uses that value to render only the changed applications. Adapt
this step to the way your repository produces its Applications. argocd-diff
needs only the resulting YAML.

For a complete GitOps repository setup, see
[argocd-gitops-example](https://github.com/kazysgurskas/argocd-gitops-example).

```yaml
name: validate

on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]
    paths:
      - 'apps/**'
      - 'infra/**'

jobs:
  validate:
    if: ${{ !contains(github.event.pull_request.labels.*.name, 'skip-ci') }}
    runs-on: ubuntu-latest

    permissions:
      id-token: write      # authenticate to the cloud with OIDC
      pull-requests: write # post the comment
      contents: read

    env:
      KUBE_VERSION: '1.35.6'

    steps:
      - name: Checkout
        uses: actions/checkout@v7
        with:
          fetch-depth: 0

      # Only the applications that the pull request changes are rendered.
      # This step turns the changed files into their application directories.
      - name: Get changed files
        id: changed-files
        uses: tj-actions/changed-files@v47
        with:
          base_sha: ${{ github.event.pull_request.base.sha }}
          dir_names: "true"
          dir_names_max_depth: '2'
          files: |
            apps/**
            infra/**

      - name: Get changed apps
        id: changed-apps
        env:
          ALL_CHANGED_FILES: ${{ steps.changed-files.outputs.all_changed_files }}
        run: |
          set -euo pipefail
          set -f  # no glob expansion while word-splitting $ALL_CHANGED_FILES
          apps=""
          for f in $ALL_CHANGED_FILES; do
            case "$f" in
              apps/*|infra/*) ;;
              *) echo "Refusing unexpected path: $f" >&2; exit 1 ;;
            esac
            case "$f" in
              *[!a-zA-Z0-9._/-]*) echo "Refusing unsafe path: $f" >&2; exit 1 ;;
            esac
            apps="${apps:+$apps,}$f/app.yaml"
          done
          echo "apps=$apps" >> "$GITHUB_OUTPUT"

      # Downloaded charts are cached between runs. Chart versions are set in
      # the app.yaml files, so the key changes when any app.yaml changes.
      - name: Generate cache key from all app.yaml files
        id: cache-key
        run: |
          hash=$(find apps infra -name app.yaml -type f -exec sha256sum {} \; | sort | sha256sum | cut -d' ' -f1)
          echo "key=charts-${hash}" >> "$GITHUB_OUTPUT"

      - name: Cache Helm charts
        uses: actions/cache@v4
        with:
          path: charts
          key: ${{ github.repository }}/${{ steps.cache-key.outputs.key }}
          restore-keys: |
            ${{ github.repository }}/charts-

      # Private charts are in a cloud registry. Authenticate with OIDC and
      # register the credential helper, so that argocd-diff can pull them the
      # same way as helm pull. Remove these steps if all your charts are
      # public.
      - name: Set up Cloud SDK
        uses: google-github-actions/setup-gcloud@v3

      - name: Authenticate to Google Cloud
        uses: google-github-actions/auth@v3
        with:
          workload_identity_provider: projects/000000000000/locations/global/workloadIdentityPools/github/providers/example
          project_id: example-project

      - name: Register gcloud as a Docker credential helper
        run: gcloud auth configure-docker REGION-docker.pkg.dev

      - name: Setup Helm
        uses: azure/setup-helm@v5
        with:
          version: '3.17.0'

      - name: Setup argocd-diff
        uses: kazysgurskas/argocd-diff@v1.6.0

      # Check out the base and the head of the pull request into separate
      # directories. Then render the Application resources of each one into
      # applications.yaml at its root, where argocd-diff expects the file.
      - name: Checkout base
        uses: actions/checkout@v7
        with:
          ref: ${{ github.event.pull_request.base.sha }}
          path: base

      - name: Checkout head
        uses: actions/checkout@v7
        with:
          ref: ${{ github.sha }}
          path: head

      - name: Generate ArgoCD Application manifests
        env:
          APPS: ${{ steps.changed-apps.outputs.apps }}
        run: |
          for side in base head; do
            printf 'appsGlob: "{%s}"\n' "$APPS" | helm template -f - "$side" > "$side/applications.yaml"
          done

      # Hydrate base/ and head/ without an ArgoCD instance and diff the
      # rendered manifests. The rendered trees are saved under rendered/ for
      # the scanners below.
      - name: Render and diff manifests
        env:
          PR_TITLE: ${{ github.event.pull_request.title }}
          AUTHOR: ${{ github.event.pull_request.user.login }}
        run: |
          argocd-diff \
            --kube-version "$KUBE_VERSION" \
            --charts-dir charts \
            --rendered-dir rendered \
            --report manifest-diff.html \
            --summary manifest-diff.md \
            --pr-title "$PR_TITLE" \
            --author "$AUTHOR"

      # The rendered head is plain YAML, so any manifest scanner can read it.
      - name: Setup kubeconform
        uses: bmuschko/setup-kubeconform@v1
        with:
          kubeconform-version: '0.6.7'

      - name: Validate manifests with kubeconform
        run: |
          kubeconform \
            -skip CustomResourceDefinition \
            -ignore-missing-schemas \
            -schema-location default \
            -schema-location 'https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json' \
            -summary \
            rendered/head

      - name: Run kube-linter
        uses: stackrox/kube-linter-action@v1
        with:
          config: .github/kubelinter-config.yaml
          directory: rendered/head/

      - name: Run checkov
        uses: bridgecrewio/checkov-action@v12
        with:
          directory: rendered/head/
          config_file: .github/checkov-config.yaml
          output_format: cli
          skip_results_upload: true

      # The report is one self-contained HTML file, so any static host works.
      # Here it is uploaded to a private bucket, and the comment links to it
      # with a signed URL that expires. Signing needs a service account key,
      # so this step authenticates again.
      - name: Authenticate to Google Cloud for signing
        uses: google-github-actions/auth@v3
        with:
          credentials_json: ${{ secrets.GCP_SA_KEY }}

      - name: Upload the report and sign a link to it
        id: upload
        env:
          PR_NUMBER: ${{ github.event.pull_request.number }}
          COMMIT_SHA: ${{ github.event.pull_request.head.sha }}
        run: |
          name="pr-${PR_NUMBER}-${COMMIT_SHA:0:7}.html"
          gcloud storage cp manifest-diff.html "gs://example-manifest-diffs/${name}"
          url=$(gcloud storage sign-url "gs://example-manifest-diffs/${name}" \
            --region=REGION \
            --duration=7d \
            --private-key-file="$GOOGLE_GHA_CREDS_PATH" \
            --format="value(signed_url)")
          echo "url=${url}" >> "$GITHUB_OUTPUT"
          echo "expires=$(date -u -d '+7 days' +%Y-%m-%d)" >> "$GITHUB_OUTPUT"

      # Each pull request gets one comment. It is found by its marker and
      # replaced on every push. The same text is written to the job summary.
      - name: Compose the comment
        env:
          DIFF_URL: ${{ steps.upload.outputs.url }}
          EXPIRES: ${{ steps.upload.outputs.expires }}
          COMMIT_SHA: ${{ github.event.pull_request.head.sha }}
          COMMIT_URL: ${{ github.server_url }}/${{ github.repository }}/commit/${{ github.event.pull_request.head.sha }}
          RUN_URL: ${{ github.server_url }}/${{ github.repository }}/actions/runs/${{ github.run_id }}
        run: |
          {
            echo '<!-- manifest-diff-comment -->'
            echo '### Rendered manifest diff'
            echo
            cat manifest-diff.md
            echo
            echo "**[View the full diff](${DIFF_URL})**"
            echo
            echo "<sub>Commit [\`${COMMIT_SHA:0:7}\`](${COMMIT_URL}) · link expires ${EXPIRES} · [workflow run](${RUN_URL})</sub>"
          } > comment.md
          cat comment.md >> "$GITHUB_STEP_SUMMARY"

      - name: Find the previous comment
        id: find-comment
        uses: peter-evans/find-comment@v4
        with:
          issue-number: ${{ github.event.pull_request.number }}
          body-includes: '<!-- manifest-diff-comment -->'

      - name: Comment on the pull request
        uses: peter-evans/create-or-update-comment@v5
        with:
          comment-id: ${{ steps.find-comment.outputs.comment-id }}
          issue-number: ${{ github.event.pull_request.number }}
          edit-mode: replace
          body-path: comment.md
```

## Notes

**Pin actions by commit SHA** in a real repository. The example uses tags
because they are easier to read. When the argocd-diff action is pinned to a
SHA, it also needs `with: version: v1.6.0`, because a SHA doesn't tell the
action which release to install.

**Rendering only the changed applications** keeps a run short in a
repository with hundreds of applications. The summary table then lists only
what the pull request changed. The cost is the "Get changed apps" step. Its
output is inserted into a Helm value, so the step also rejects paths with
unexpected characters. If your repository is small, render everything.
argocd-diff reports no changes for the applications that didn't change.

**The head checkout is the merge commit.** On a `pull_request` event,
`github.sha` is the commit that GitHub creates by merging the pull request
into its base. The diff therefore shows what the merge would change, not
how the branch differs from its base.

**Private registries** are the only part that needs credentials. argocd-diff
pulls charts with the Helm SDK, so anything that works for `helm pull` works
here: a Docker credential helper, as in the example, or `helm registry
login`. The workflow doesn't connect to ArgoCD or to a cluster.

**The scanners read `rendered/head`.** This is the tree that
`--rendered-dir` saves. Without that flag, the trees are written to a
temporary directory, which is deleted when argocd-diff exits.

**Hosting the report.** The HTML file is self-contained, so a workflow
artifact also works, and it needs no cloud account. Upload
`manifest-diff.html` with `actions/upload-artifact` and link to
`steps.<id>.outputs.artifact-url` in the comment. With the bucket and the
signed URL, reviewers get a page that opens in the browser instead of a zip
file to download. The workflow in
[argocd-gitops-example](https://github.com/kazysgurskas/argocd-gitops-example)
uses an artifact.

**The comment marker** `<!-- manifest-diff-comment -->` lets later pushes
find the comment and replace it, instead of adding a new comment each time.
