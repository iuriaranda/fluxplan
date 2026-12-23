# Run fluxplan on a pull request

Homelab needs a live comparison. Kubeboat compares the PR merge
commit with its base offline. Both examples assume the GitOps
tree starts at the repository root. Set the action's `path`
input if it lives in a subdirectory.

Pin the action to the full commit that contains `action.yml`.
The v0.1.0 tag contains the image source but predates the action.
Let Renovate track the action commit pin in each caller.

## Homelab · require a live result

Use a Linux runner with a route to the API server. Give the job
a trusted kubeconfig for a dedicated CI identity. For example,
store the file contents in the `FLUXPLAN_KUBECONFIG` secret.
Restrict credentialed runs to trusted contributors.

Keep the file outside the checkout and render tree, including
after resolving symlinks. The example writes to the runner's
temporary action home, mounted at `/github/home`. A runner
that mounts its temp directory at `/github/runner_temp` can
also place the file there. Pass the **container path** in
`kubeconfig`. Never put the file in the workspace.

```yaml
name: Homelab live plan
on: pull_request
permissions:
  contents: read
jobs:
  plan:
    runs-on: ubuntu-latest
    steps:
      # actions/checkout v7.0.1
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          fetch-depth: 0
          persist-credentials: false
      - name: Prepare kubeconfig
        env:
          CONFIG: ${{ secrets.FLUXPLAN_KUBECONFIG }}
        run: |
          set -eu
          umask 077
          dir="$RUNNER_TEMP/_github_home/.kube"
          mkdir -p "$dir"
          test -n "$CONFIG"
          printf '%s' "$CONFIG" > "$dir/config"
      # f808d8c adds the signed container action (PR #114).
      - uses: iuriaranda/fluxplan@f808d8c6fd029476a5debd4ba22c465db97d8ada
        id: plan
        with:
          base: ${{ github.event.pull_request.base.sha }}
          output-dir: plan
          mode: live
          kubeconfig: /github/home/.kube/config
      - name: Require live checks
        if: ${{ !cancelled() }}
        env:
          LIVE: ${{ steps.plan.outputs.live-status }}
          WHY: ${{ steps.plan.outputs.live-status-reason }}
        run: |
          printf 'Live check (%s): %s\n' "$LIVE" "$WHY"
          test "$LIVE" = ok
      - name: Remove kubeconfig
        if: always()
        run: rm -f "$RUNNER_TEMP/_github_home/.kube/config"
```

Explicit live mode fails the run if it cannot reach the cluster.
In auto mode a connectivity failure can produce a successful
offline report with `live-status: fallback`. A refused cluster
read can yield `live-status: failed` and a partial report.
Homelab fails its job on **both fallback and failed**. Requiring
`ok` also catches a missing output or an unexpected offline run.

## Kubeboat · run offline

Kubeboat needs neither a cluster connection nor a kubeconfig.
Expect `live-status: offline`. Fetch the base history so fluxplan
can render both revisions.

```yaml
name: Kubeboat offline plan
on: pull_request
permissions:
  contents: read
jobs:
  plan:
    runs-on: ubuntu-latest
    steps:
      # actions/checkout v7.0.1
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          fetch-depth: 0
          persist-credentials: false
      # f808d8c adds the signed container action (PR #114).
      - uses: iuriaranda/fluxplan@f808d8c6fd029476a5debd4ba22c465db97d8ada
        id: plan
        with:
          base: ${{ github.event.pull_request.base.sha }}
          output-dir: plan
          mode: offline
```

## Post one comment per PR

For either workflow, grant `pull-requests: write` alongside
`contents: read` when the caller may comment. Append this item
to the job's `steps`. The stable header identifies the comment
to update on subsequent pushes. Fork PRs normally have a
read-only token, so the step skips them.

```yaml
- name: Update fluxplan comment
  if: >-
    !cancelled() &&
    steps.plan.outputs.comment-path != '' &&
    github.event.pull_request.head.repo.full_name ==
    github.repository &&
    github.actor != 'dependabot[bot]'
  # sticky-pull-request-comment v2.9.4
  uses: marocchino/sticky-pull-request-comment@773744901bac0e8cbb5a0dc842800d45e9b2b405
  with:
    header: fluxplan
    path: ${{ steps.plan.outputs.comment-path }}
```

The caller posts the file even when a reportable check fails.
For artifacts, upload only the files from `report-path` and
`json-path`. Set a short retention period, such as
`retention-days: 14`. Reports can include plain ConfigMap
values and workload arguments.

## Verify the image behind the action pin

Read `runs.image` in [the pinned action][action]. Copy the
digest after `@sha256:` into the command below (split here
for readability). Verify that exact digest against the
release workflow identity before adopting or updating the pin.

```sh
image=ghcr.io/iuriaranda/fluxplan
digest=9e3c9271187bc3d668b4936249ed741
digest=${digest}92483b7b69239975401c55104919ae63e
repo=https://github.com/iuriaranda/fluxplan
workflow=$repo/.github/workflows/release.yml
issuer=https://token.actions.githubusercontent.com
cosign verify \
  --certificate-identity "$workflow@refs/tags/v0.1.0" \
  --certificate-oidc-issuer "$issuer" \
  "$image@sha256:$digest"
```

## Grant live access and enforce dry-run writes

Grant discovery reads, including `/version` and OpenAPI,
and permission to list namespaces for the probe. Scope
`get`, `create` and `patch` to the kinds being compared.
Server-side apply needs the write verbs even for dry runs.
Keep core Secrets inaccessible and omit privileges to manage
RBAC or admission policy.

Grant list access for the live checks the caller uses:

- Kustomizations and HelmReleases for Flux inventories.
- CRDs for cluster schemas.
- Nodes, Pods and Jobs for capacity and CronJob checks.
- PVCs, PVs, StorageClasses and CSIStorageCapacities for storage.
- PodDisruptionBudgets for drain safety.

RBAC alone permits persistent writes with those same verbs.
Bind a fail-closed ValidatingAdmissionPolicy to the CI
identity with the binding action `Deny`. Require
`request.dryRun == true` on mutations. See the [example
role, policy and binding][identity] and [live checks][live].

Check enforcement outside fluxplan in a disposable namespace.
Using the CI identity, apply a harmless test ConfigMap with
`kubectl apply --server-side --dry-run=server -f probe.yaml`.
It should pass. Repeat without `--dry-run=server` and require
a denial **from the dry-run-only policy**. As an administrator,
confirm the ConfigMap is absent. If it exists, remove it and
fix the binding before issuing the CI credential. The
[live harness][harness] exercises this separately in kind.
Fluxplan itself never probes with a persistent write.

[action]: https://github.com/iuriaranda/fluxplan/blob/f808d8c6fd029476a5debd4ba22c465db97d8ada/action.yml
[identity]: ../test/live/testdata/identity.yaml
[live]: ../README.md#live-mode
[harness]: live-harness.md
