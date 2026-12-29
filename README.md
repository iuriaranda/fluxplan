# fluxplan
Go tool that validates Flux GitOps PR changes and reports one live diff, capacity and rollout-impact report

## Status

fluxplan runs `flate test` against a GitOps checkout and reports whether
rendering passed and validates the rendered manifests. With a base revision, it
also reports the offline rendered diff.
It runs flate as a separate executable with an allowlisted environment and
enables egress restrictions by default in GitHub Actions.

## Usage

Build with `go build ./cmd/fluxplan` and install flate on your PATH, or choose
its executable with `--flate`. Run `./fluxplan --path ./gitops --base main --output-dir ./reports`
to check a checkout. Run `./fluxplan version` to print the version.

## GitHub Actions

The release tag points to the commit that pins its signed image.

The GitOps tree is assumed to start at the repository root.
Set the action's `path` input when it lives in a subdirectory.

### Require a live result

Use a Linux runner with a route to the API server.
Give the job a trusted kubeconfig for a dedicated CI identity.
For example, store the file contents in a repository secret such as
`FLUXPLAN_KUBECONFIG`.
Restrict credentialed runs to trusted contributors.

Keep the kubeconfig outside the checkout and render tree, including
after resolving symlinks.
The example writes under the runner's temporary action home,
mounted at `/github/home`.
A runner that mounts its temp directory at `/github/runner_temp`
can also place the file there.
Pass the **container path** in `kubeconfig`.
Never put the file in the workspace.

```yaml
name: Live cluster plan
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
      - uses: iuriaranda/fluxplan@v0.6.1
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

Explicit `--mode live` fails the run if it cannot reach the cluster.
In `auto` mode a connectivity failure can produce a successful offline
report with `live-status: fallback`.
A refused cluster read can yield `live-status: failed` and a partial
report.
When live checks are required, fail the job when `live-status` is
`fallback` or `failed`, not only when it is not `ok`.
Requiring `ok` also catches a missing output or an unexpected offline run.

### Run offline

A repository without cluster access from CI needs neither a kubeconfig
nor a live probe.
Use `--mode offline` and expect `live-status: offline`.
Fetch the base revision so fluxplan can render both sides.

```yaml
name: Offline cluster plan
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
      - uses: iuriaranda/fluxplan@v0.6.1
        id: plan
        with:
          base: ${{ github.event.pull_request.base.sha }}
          output-dir: plan
          mode: offline
```

### Post one comment per pull request

Grant `pull-requests: write` alongside `contents: read` when the
workflow may comment.
Append this step to the job.
The stable header identifies the comment to update on later pushes.
Fork pull requests normally have a read-only token, so the step skips
them.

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

Post the comment even when a reportable check fails.
For artifacts, upload only the files from `report-path` and `json-path`.
Set a short retention period, such as `retention-days: 14`.
Reports can include plain ConfigMap values and workload arguments.

### Verify the image behind the action pin

Read `runs.image` in [the pinned action][action-pin].
Copy the digest after `@sha256:` into the command below.
Verify that exact digest against the release workflow identity before
adopting or updating the pin.

```sh
image=ghcr.io/iuriaranda/fluxplan
digest=a621009561ca53a095e057bf832291ab5e7362ec0bf3b85b142d27d6326c4dbd
repo=https://github.com/iuriaranda/fluxplan
workflow=$repo/.github/workflows/release.yml
issuer=https://token.actions.githubusercontent.com
cosign verify \
  --certificate-identity "$workflow@refs/tags/v0.6.1" \
  --certificate-oidc-issuer "$issuer" \
  "$image@sha256:$digest"
```

### Grant live access and enforce dry-run writes

Grant discovery reads, including `/version` and OpenAPI,
and permission to list namespaces for the probe.
Scope `get`, `create` and `patch` to the kinds being compared.
Server-side apply needs the write verbs even for dry runs.
Keep core Secrets inaccessible and omit privileges to manage RBAC or
admission policy.

Grant list access for the live checks the workflow uses:

- Kustomizations and HelmReleases for Flux inventories.
- CRDs for cluster schemas.
- Nodes, Pods and Jobs for capacity and CronJob checks.
- PVCs, PVs, StorageClasses and CSIStorageCapacities for storage.
- PodDisruptionBudgets for drain safety.

RBAC alone permits persistent writes with those same verbs.
Bind a fail-closed ValidatingAdmissionPolicy to the CI identity with
the binding action `Deny`.
Require `request.dryRun == true` on mutations.
See the [example role, policy and binding][identity] and
[live mode](#live-mode) in this document.

Check enforcement outside fluxplan in a disposable namespace.
Using the CI identity, apply a harmless test ConfigMap with
`kubectl apply --server-side --dry-run=server -f probe.yaml`.
It should pass.
Repeat without `--dry-run=server` and require a denial **from the
dry-run-only policy**.
As an administrator, confirm the ConfigMap is absent.
If it exists, remove it and fix the binding before issuing the CI
credential.
The [live harness](docs/live-harness.md) exercises this separately in
kind.
fluxplan itself never probes with a persistent write.

[action-pin]: https://github.com/iuriaranda/fluxplan/blob/v0.6.1/action.yml
[identity]: test/live/testdata/identity.yaml

## Install a release binary

Releases publish standalone binaries for Linux and macOS, on amd64 and arm64, with a `checksums.txt` file. Download the archive for your platform and the checksums from the [releases page](https://github.com/iuriaranda/fluxplan/releases), then verify and unpack it:

```sh
sha256sum -c checksums.txt --ignore-missing
tar -xzf fluxplan_v1.2.3_linux_amd64.tar.gz
./fluxplan_v1.2.3_linux_amd64/fluxplan version
```

On macOS use `shasum -a 256 -c checksums.txt --ignore-missing` instead of `sha256sum`. Replace the version and platform in the file name with yours.

Release archives and `checksums.txt` also carry GitHub build provenance attestations. With the [GitHub CLI](https://cli.github.com/), verify that the downloaded archive was built by `.github/workflows/release.yml`:

```sh
gh attestation verify fluxplan_v1.2.3_linux_amd64.tar.gz \
  --repo iuriaranda/fluxplan \
  --signer-workflow iuriaranda/fluxplan/.github/workflows/release.yml
```

The release archives contain fluxplan only. Install `flate` yourself and put it on your PATH, or point `--flate` at it. `fluxplan version` prints the release tag, such as `v1.2.3`, or `dev` for a build from source.

Flags override environment variables, which override defaults.

| Flag | Environment variable | Default |
| --- | --- | --- |
| `--path` | `FLUXPLAN_PATH` | Current directory |
| `--base` | `FLUXPLAN_BASE` | Empty (skip the rendered diff offline; in live mode, show the live diff without deletions) |
| `--max-comment-bytes` | `FLUXPLAN_MAX_COMMENT_BYTES` | 60000 (positive integer) |
| `--report-url` | `FLUXPLAN_REPORT_URL` | Empty (refer to the workflow artifact by filename) |
| `--full` | `FLUXPLAN_FULL` | False |
| `-o`, `--output` | `FLUXPLAN_OUTPUT` | `markdown` |
| `--output-dir` | `FLUXPLAN_OUTPUT_DIR` | Current directory |
| `--flate` | `FLUXPLAN_FLATE` | `flate` on PATH |
| `--kubernetes-version` | `FLUXPLAN_KUBERNETES_VERSION` | `1.35.0` |
| `--schema-location` (repeatable) | `FLUXPLAN_SCHEMA_LOCATIONS` (newline separated) | Pinned catalogs |
| `--restrict-egress` | `FLUXPLAN_RESTRICT_EGRESS` | True when `GITHUB_ACTIONS=true` |

The output directory contains `comment.md`, `report-full.md`, and
`changes.json`. Standard output prints `comment.md` by default. Use `--full`
for `report-full.md` or `-o json` for `changes.json`. JSON output takes
precedence when both options are set. When rendering fails, both Markdown
reports show the failure and its reason near the top.

The Markdown reports start with the render check, then a Cluster section.
When the cluster answers, that section names the host, the Kubernetes version
when it is known, and that access is read-only. It also says that the rendered
diff compares those objects with the cluster, and where deletions and Secret
rows come from. When the live check is skipped, failed, or offline, the same
section says so. The Capacity section shows CPU and memory request bars in a
code block, with the used percentage of allocatable capacity and the change.

The comment budget counts UTF-8 bytes. fluxplan shortens individual diffs,
then omits diff bodies or the Details section as needed. Validation findings
are limited in the comment and may be shortened further to fit. Warnings and
the Cluster section are always included. When the posted summary is over the budget,
the summary table in `comment.md` keeps the most rows that fit and ends with a
"+N more in the full report" line. `report-full.md` and `changes.json` keep
every row. Validation findings get room before table rows, so the table can
also lose rows to make room for findings. If the summary without table rows is
still over the budget, `comment.md` keeps no table rows and a notice, and can
exceed the budget. Long rendering logs keep their first and last lines in `comment.md`, with a marker for the omitted lines.
`report-full.md` keeps every diff and the full rendering log. Pass the URL of
the uploaded report artifact with `--report-url` to link to it from truncation
notices.

Markdown reports strip ANSI escapes and invisible control and format
characters (bidi, zero-width, soft hyphen, tag characters, line and paragraph
separators) and Unicode `Default_Ignorable_Code_Point` characters (variation
selectors, the combining grapheme joiner, Hangul fillers, unassigned tag code
points) from pull-request text. A changed value that contained any of them is
shown with each one written as `\uXXXX`. Text that could become Markdown, a link,
or a mention is shown as inline code. Collapsible headings use escaped HTML
text. YAML and renderer logs use fences longer than any backtick run in their
content.

`changes.json` is raw, unescaped data from the pull request. It keeps control
characters such as the C1 character U+009B (the 8-bit CSI), so escape it
before you show it anywhere.

Exit code `0` means success. Exit code `1` means rendering or validation
failed, an explicit `--mode live` could not reach the cluster, or flate's diff output was unreadable. Exit code `2` means a usage,
renderer startup, or output error.

## Validation

After `flate test` passes, fluxplan validates the head's rendered manifests
with kubeconform, with or without `--base`. Secret documents are skipped.
An explicit null on a field whose schema does not allow null is treated as
unset, matching Kubernetes. A null the schema marks nullable stays a null.
A wrong non-null type is still invalid.
Missing schemas are counted by group and kind without failing the run. Invalid
resources or validation setup failures exit with code `1`; the rendered diff
is still included when available. An invalid Kubernetes version is a usage
error (exit `2`). Supply the version as `MAJOR.MINOR.PATCH`.

The default catalogs are `yannh/kubernetes-json-schema` and
`datreeio/CRDs-catalog`, pinned to commits in `internal/cli/schemas.go` and
tracked by Renovate. Validation downloads schemas from
`raw.githubusercontent.com` by default. The `--restrict-egress` flag applies
only to flate. To validate without network access, pass `--schema-location`
with a local mirror directory or a kubeconform schema path template. Custom
locations replace both pinned catalogs. Repeating `--schema-location` sets
the entire list and overrides `FLUXPLAN_SCHEMA_LOCATIONS`.

### Schemas from the cluster

When the live probe succeeds (`live-status` is `ok`) and the render has at least
one document, custom resources are validated against the CRDs of the cluster,
not against `datreeio/CRDs-catalog`. fluxplan lists
`GET /apis/apiextensions.k8s.io/v1/customresourcedefinitions` in pages of 100
through the guarded transport, so the identity needs only `list` on
`customresourcedefinitions` in `apiextensions.k8s.io`. The response is limited
to 64 MiB per page and 128 MiB in total, and a version with `served: false` is
left out. fluxplan converts the `openAPIV3Schema` of every CRD version to a
draft 7 JSON Schema, writes the result to a private temporary directory, and
removes it after the run. The conversion turns `nullable` into a `null` type,
keeps `x-kubernetes-int-or-string` as "integer or string", and turns boolean
`exclusiveMinimum` and `exclusiveMaximum` into numbers. It drops the other
`x-kubernetes-*` keys, so CEL `x-kubernetes-validations` are not evaluated.
Like the pinned catalog, it rejects unknown fields: an object below the root
that has `properties` gets `additionalProperties: false`, unless it sets
`additionalProperties` or `x-kubernetes-preserve-unknown-fields: true`. The
root and `metadata` stay open.

In live mode, fluxplan reads the cluster's `/openapi/v3` discovery index and
loads each group/version document as needed. Built-in kinds use the schema
advertised for their group, version and kind. Healthy cluster schema reads
need no catalog requests. If OpenAPI cannot be read, the validation report
gives the reason (`validation.openAPIUnavailable` in `changes.json`) and
uses the pinned Kubernetes catalog, or your configured schema locations.

A CRD version that cannot be converted is skipped as "no schema" and counted
in `validation.clusterSchemas.unconvertible`, with its CRD name, version and
a fixed reason (at most 50 are listed).

The CRDs that the head renders override the cluster's CRDs for the same group
and kind, and `validation.clusterSchemas.fromRender` counts their versions. So
a CRD that the change updates is validated against its new schema, and a CRD
that the change adds has one too. Without such an override, an updated CRD is
validated against the version that is still on the cluster: a new required field
or enum value then fails, and a removed one passes, until the CRD is applied.

If the CRDs cannot be listed, validation keeps the pinned catalogs and the
report says why (`validation.clusterSchemas.unavailable`). A refusal (HTTP 401
or 403) is a configuration problem, like a refused probe: `live-status` becomes
`failed`, the report status becomes `partial`, and the Cluster section shows the
RBAC hint. Other failures leave `live-status` at `ok`. Offline mode and the
auto-mode fallback validate as before.

fluxplan downloads remote schemas itself and gives kubeconform a local copy.
A resource whose kind, API group or version is not a plain name is invalid,
with the fixed message "resource kind/apiVersion is not a plain name". The
same applies when a top-level key (also inside List items) matches `kind` or
`apiVersion` case-insensitively but is spelled differently, such as `KIND` or
a `Kind` written with U+212A or a `!!binary` key, and when kubeconform's own
reading of the kind or apiVersion differs from the exact keys. fluxplan
expands Lists the way kubeconform does at every depth, including a List nested
in another List and an `Items` key spelled differently. A rejected resource is
listed with its kind, namespace and name when those are plain names. A document
that kubeconform cannot convert, such as one with a `.inf` value, is invalid
with the message "resource could not be parsed". Remote schema locations must use
`https`, and a placeholder in a remote location must start a path segment. Schema downloads, including every redirect
and every `$ref` inside a schema, must stay under the configured catalog
prefixes or inside a local schema directory. Downloads refuse `http://` and
`file://` references, and refuse connections to loopback, link-local, private,
unspecified and multicast addresses, and other special-use ranges such as
`100.64.0.0/10`, `198.18.0.0/15`, `192.0.0.0/24`, `0.0.0.0/8`, `240.0.0.0/4`,
`2002::/16`, the NAT64 prefixes, the IPv4 documentation ranges
(`192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`), `192.88.99.0/24`,
SIIT IPv4-translated addresses (`::ffff:0:0:0/96`) and deprecated
IPv4-compatible IPv6 addresses (`::/96`). Schema downloads do not use a proxy, and
each request has a 30-second timeout. One schema document is limited to
32 MiB, and one run loads at most 10000 schema documents and 512 MiB in
total. If a schema cannot be downloaded, the report says "schemas could not
be downloaded", validation stops, and the run fails. If the schema host
resolves to a blocked address, the report names that address instead. Networks
that use a fake-IP proxy (`198.18.0.0/15`) or shared address space
(`100.64.0.0/10`) can hit this; pass `--schema-location` with a local mirror
to validate without network access. If a limit is exceeded,
the report says "schema download limit exceeded" instead. The schema URLs reveal resource kinds, API groups and versions to the
schema host.

## Live mode

| Flag | Environment variable | Default |
| --- | --- | --- |
| `--mode` | `FLUXPLAN_MODE` | `auto` |
| `--kubeconfig` | `FLUXPLAN_KUBECONFIG` | First path in `KUBECONFIG`, then `$HOME/.kube/config` if it exists |
| `--rbac-hint` | `FLUXPLAN_RBAC_HINT` | Empty |

| Mode | Behavior |
| --- | --- |
| `auto` | Probe when a kubeconfig is available. Otherwise run offline. |
| `live` | Probe the cluster. A missing or unusable kubeconfig, or an unreachable cluster, fails the run. |
| `offline` | Run without contacting the cluster. |

The caller establishes connectivity and authentication. Write the kubeconfig
outside the checkout and the rendered tree, for example under
`/github/home/.kube/config` or `/github/runner_temp` in the container action.
fluxplan checks the path after resolving symlinks. Treat the kubeconfig as
trusted caller input. Client-go honors its authentication settings, and exec
plugins run with fluxplan's environment.

Before rendering, fluxplan requests `GET /version` and lists namespaces with
`GET /api/v1/namespaces?limit=1` to check read permission. The probe uses a
15-second request context. When the probe succeeds, fluxplan also computes the
live diff for objects that a Kustomization owns. The capacity check lists
nodes and pods, and lists Jobs when a CronJob changes. It projects CPU and
memory requests against each eligible node, including temporary rollout surge.
When a pull request adds or grows PersistentVolumeClaims, including StatefulSet
`volumeClaimTemplates`, it also lists PersistentVolumeClaims, PersistentVolumes,
StorageClasses and CSIStorageCapacities, which needs `list` on those. A new
claim fits when an available PersistentVolume matches its class, size, access
modes, volume mode and selector, or else when its StorageClass has a
provisioner and any CSIStorageCapacity that the driver reports for the class,
on a Ready node's topology, holds the request. A class that reports no capacity
is trusted. A resized claim needs a StorageClass that allows volume expansion.
A claim that cannot be satisfied makes the verdict `no fit` and the reason names
the claim. The Capacity section shows CPU and memory request bars, the used
share of allocatable capacity, and the change with its share of capacity, and
warns if the changed workloads do not fit. Offline runs mark capacity, including
storage, as skipped.

The live diff renders the head with flate, then sends each rendered object to
the API server as a server-side dry-run apply with `force=true` and diffs the
object that comes back, which carries the server's defaults, against the live
object. Objects of a Kustomization apply as the field manager
`kustomize-controller`. A field that another manager owns, such as
`spec.replicas` under a HorizontalPodAutoscaler, takes the rendered value and
does not cause a conflict. Objects of a HelmRelease apply as `helm-controller`.
Secrets are never sent. Role, ClusterRole, RoleBinding and ClusterRoleBinding
objects are counted but not sent, because a dry run of them needs `escalate`
and `bind`. Admission policy objects are counted but not sent.

A HelmRelease that helm-controller applies server-side gets an exact diff. One
that applies client-side cannot be reproduced, because Helm's three-way merge
needs the previous release manifest, which is in a Secret that the CI identity
cannot read. fluxplan infers the method from the live objects' managed fields:
an `Apply` entry for `helm-controller` means server-side and an `Update` entry
means client-side. For a client-side release, or when the method cannot be
determined, a field that the chart removed can still be live and show as
unchanged. Those rows are marked `(approximate)` next to the HelmRelease in the
summary and the drill-down. A release with no live objects is all created rows
and is exact, but one whose live objects could not be read is `unknown`. A
rendered HelmRelease with `spec.upgrade.serverSideApply: disabled` is
client-side, whatever the managed fields say, because helm-controller reads the
last release's method only for `auto`. fluxplan copies the metadata that Helm
adds to every object it applies (the `meta.helm.sh/release-name` and
`meta.helm.sh/release-namespace` annotations and the
`app.kubernetes.io/managed-by` label) from the live object into the dry-run
object, since flate's render has none of it and a server-side apply would
otherwise show it as removed. One warning line names the approximate releases
that have rows, at most five, and the rest are counted.

Helm hook objects (`helm.sh/hook`) are not compared and are counted: flate gives
them no owner labels, helm-controller does not apply them, and Helm usually
deletes them after they run, so a comparison would list them as created on
every run. The report says "Helm hooks not compared: N".

Objects that Flux does not apply are counted and not compared:
`kustomize.toolkit.fluxcd.io/ssa: Ignore`, `ssa: IfNotPresent` on an object that
already exists, and `kustomize.toolkit.fluxcd.io/reconcile: disabled`, each as an
annotation or a label. An object marked `IfNotPresent` that is missing is still
a created row. These markers do not apply to HelmRelease-owned objects.

Deletions come from the Flux inventories. fluxplan lists every Kustomization
(`status.inventory`) and every HelmRelease (`status.inventory`, Flux 2.8 and
later) and reports an object that an inventory lists and the head no longer
renders as deleted, with the owner that applied it. An inventory entry has a
namespace, a name, a group and a kind and no content, so a deleted row is known
by identity and has no drill-down. Secrets are included the same way, by
identity, and a Secret that the head adds and that no inventory lists is a
created row. fluxplan never reads a Secret in the cluster. Deleted Role,
ClusterRole, RoleBinding and ClusterRoleBinding objects and deleted admission
policy objects are counted and not listed. A cluster-scoped kind has no
namespace. CustomResourceDefinitions are compared by identity too, so a CRD that
the head still renders is not a deletion.

Only the owners that the head renders are compared, because an inventory of a
Kustomization that is not in the render describes something the checkout does
not. There is one exception. When a compared inventory lists a Kustomization or
a HelmRelease that the head no longer renders, Flux removes it and what it
applied, so its own inventory is read too, down the tree, and its objects are
deleted rows owned by the removed Kustomization or HelmRelease. With `--base`,
the base rows for those objects are not repeated.

The live report lists retained objects under "Not pruned" and records the
reason in `heldBack` in `changes.json`. Kustomize respects the annotation or
label `kustomize.toolkit.fluxcd.io/prune: disabled`. Helm respects the
annotation `helm.sh/resource-policy: keep`.

For owners the head renders, the head's `spec.suspend` and `spec.prune` apply.
Suspended owners keep their objects, as do Kustomizations with pruning off.
For a removed owner, suspension in
the cluster always keeps its objects. Otherwise a removed Kustomization's
`spec.deletionPolicy` determines what happens. `Orphan` keeps everything,
`Delete` and `WaitForTermination` delete regardless of `spec.prune`, and
`MirrorPrune` (the default) keeps objects when `spec.prune` is false.

The markers are read with a GET of each deleted object, at most 200 per
run. A Secret is never read, so its markers are not checked, and an object that
the cluster does not return is not checked either. `optOutUnchecked` counts both,
and the report says so. For a HelmRelease, the same GET checks CRD ownership.
A `meta.helm.sh/release-name` annotation or `app.kubernetes.io/managed-by: Helm`
label identifies a templated CRD, which follows the usual keep policy. Without
either marker, fluxplan skips the CRD because Helm leaves chart `crds/` entries
in place. An unreadable CRD is reported as deleted and counted as unchecked.

An owner that has no `status.inventory` says nothing about what it applied. That
is a Kustomization that has not reconciled, and a HelmRelease that has not
installed, upgraded or rolled back under Flux 2.8 or later. The report lists it
in `noInventory`, sets `status` to `partial`, does not show Secrets of that
owner as created, and, with `--base`, takes that owner's deletions from the
offline comparison. An object that the head moves to another owner is not a
deletion. An inventory entry that cannot be parsed makes `status` `partial`.
When the inventories cannot be read, for example because the CI identity cannot
list Kustomizations, `status` is `partial` and the report says why. The same
holds when the head's Secrets and CRDs cannot be listed. With `--base`, the
deletions and the Secret rows then come from the offline comparison as before,
and without it no deletions are shown. A head that renders no Flux owner compares
no inventory, and the report says so (`noFluxOwner`). With `--base` the offline
comparison supplies the deletions. A Secret that no label ties to an owner has an
empty owner. Each row in `changes.json` has a `source` of `live` or `base`.

An object that cannot be compared, for example because the cluster refuses the
dry run, is listed with a fixed reason and sets `status` to `partial`. The CI
identity needs `create` and `patch` for the kinds that it compares, and `list`
for Kustomizations and HelmReleases. The transport guard still allows only reads and dry-run applies.

For Kustomization objects, the live diff uses managed field ownership to show
undeclared fields Flux would remove after taking them over from `kubectl`
(Apply or Update), `before-first-apply` (Update), or kustomize-controller's
own Update entries. It makes this comparison locally. Fields another controller
still owns are retained. When the recorded ownership cannot be interpreted
with the available schema, the report uses the server's dry-run result.

`changes.json` includes `live.status` and `live.reason`. When
`GITHUB_OUTPUT` is set, fluxplan also appends `live-status` and
`live-status-reason` as single-line values.

| `live-status` | Reason |
| --- | --- |
| `ok` | The cluster answered a read-only probe. |
| `offline` | Offline mode was selected or auto mode found no kubeconfig. |
| `fallback` | In `auto` mode, a kubeconfig error or connectivity problem prevented the probe. The reason identifies the failure category. |
| `failed` | The cluster returned HTTP 401 or 403, or `--mode live` could not reach the cluster. |

A fallback puts a warning first in both Markdown reports. It shows only the
server's scheme and host, including its port when present. When no usable kubeconfig is available (none configured, missing or unreadable), the warning says "no usable kubeconfig" instead. The warning counts against the
comment budget. If the budget is smaller than the warning, the comment keeps
the whole warning. The full report retains the complete render result.

On HTTP 401 or 403, the Cluster section reports the refusal and appends
the optional RBAC hint. The hint is flattened to one line and
limited to 500 UTF-8 bytes. A refusal changes an otherwise successful report
to `partial`. A refusal (401 or 403) or an `auto`-mode fallback leaves the exit code governed by the render and validation results. An explicit `--mode live` that cannot use or reach the cluster fails the run: exit code `1`, `live-status=failed`, `status` `failed` in `changes.json`, and a fixed `❌ **The live check failed:** …` banner first in both Markdown reports. Callers should fail their job when `live-status` is `fallback` or `failed`. A repository without cluster access from CI typically runs with `--mode offline`.

Every cluster request goes through a guarded transport. It allows GET for
reads, lists, watches, and discovery, and allows server-side apply PATCH
only with the exact content type `application/apply-patch+yaml` and exactly
one `dryRun=All` query parameter. It blocks other methods and patch types,
method-override headers, and protocol upgrades such as exec, attach, and
port forwarding. The guard also refuses, without trying to interpret them, requests whose decoded path has a `.` or `..` segment (including `%2e` forms) or whose escaped path has an encoded slash (`%2F`), because the guard and the API server could read them differently. Any request whose path names core Secrets is blocked, including a server-side dry-run apply, because its response would contain the live Secret data. fluxplan never reads core Secret contents. Callers keep
their dry-run-only admission policy and can verify its enforcement out of band.

The live integration tests run against a kind cluster with Flux. See
[docs/live-harness.md](docs/live-harness.md) to run them locally or add a
live fixture.

## Secrets

The offline report lists created and deleted Secrets by identity and owning
Flux object. Secret value changes are never shown, and a Secret that exists on
both sides is not listed. fluxplan reads Secret names with a separate
`flate build --only-kinds=Secret` call for the head and for the base. It
renders the base from a temporary archive of the base revision, skipping
symlinks, so `git` must be on PATH. It discards stderr from that call, and a
parse error names only the document number. If listing Secrets fails, the
report shows a warning above the summary table.

In `changes.json`, `ok` means the requested checks completed, `partial` means
a live read or Secret or rollout lookup failed while the rest of the report completed, and `failed`
means the render check or offline diff failed, validation failed,
or an explicit `--mode live` could not reach the cluster. Both `ok` and `partial` exit
with code 0. A `failed` report exits with code 1.

The base copy is capped at 512 MiB of regular file data and 100,000 archive
entries. Exceeding either cap produces a Secret listing warning.

fluxplan handles SIGINT and SIGTERM during the whole render run, from the live
probe through rendering and the base copy. It cancels the probe request and its
flate and git child processes, removes its temporary base copy, placeholder
supply and schema cache directories, and exits with code 130 or 143,
respectively, without writing reports. A child process that keeps its output
open is abandoned 5 seconds after the cancel. A child that exits successfully but leaves
its pipes open, through a process it started, also ends 5 seconds later, with
`exec.ErrWaitDelay`. A second signal doesn't wait for the first cleanup: it
makes one best-effort removal of the temporary directories, then exits.

Before creating a temporary directory, fluxplan removes `fluxplan-base-*`,
`fluxplan-placeholder-*` and `fluxplan-schemas-*` directories whose modification
time is older than 24 hours. It looks in the temporary root, or in the parent of
the checkout for the base copy and placeholder supply when `TMPDIR` points inside
the checkout. It only removes directories owned by the current user. A run that
lasts longer than 24 hours can lose its directories if the same user starts
another run, and on platforms without Unix file ownership the sweep removes
nothing. fluxplan builds for Windows, but the releases and the tests cover
Linux and macOS only.

The base copy comes from `git archive`, so it leaves out paths marked
`export-ignore` in `.gitattributes` and the contents of submodules. A Secret
that only lives there shows as created, because it is missing from the base
copy.

## Rollout impact

With `--base`, fluxplan checks the offline diff for Deployment, StatefulSet,
and DaemonSet pod template changes. Fluxplan passes its own `--strip-attr` list
to flate to omit Helm chart metadata while preserving checksum annotations
for rollout analysis. A checksum-only change can trigger a rollout entry.
The rendered diff table and details omit checksum annotations.

The `--strip-attr` list still hides `helm.sh/chart`, `app.kubernetes.io/version`
and `chart`. A change only to the pod-template `helm.sh/chart` label rolls the
pods, but fluxplan does not report it: the diff shows no change and the rollout
section has no entry.

The section lists new and deleted workloads, rolling template changes, and
template changes held by `OnDelete` or by a StatefulSet partition that covers
every replica. Replica-only changes and updates to referenced ConfigMaps or
Secrets leave the rollout section quiet when the pod template is unchanged.

The report warns about Recreate Deployments, RollingUpdate Deployments that
can take down all known replicas, and single-replica StatefulSets. When the
manifest omits `spec.replicas`, the count is unknown offline and percentage
limits are shown as configured. For rollouts that rely on a surge pod, the
report checks exclusive PVC access modes, host ports, required pod
anti-affinity, and missing readiness probes. A DaemonSet surge checks
ReadWriteOncePod claims because both pods are on the same node.

Anti-affinity warnings distinguish node-level separation
(`kubernetes.io/hostname`) from other topology domains. A term must apply
to the workload's namespace. Kubernetes applies a term to the union of
`namespaces` and `namespaceSelector`. A `namespaces` list that names the
workload's namespace is enough, even with a selector. An empty
`namespaceSelector` matches all namespaces even when `namespaces` lists others.
That covers `{}`, `{matchLabels: {}}` and `{matchExpressions: []}`. Other
selectors require live namespace labels and are skipped offline. The report also
flags suspended Flux owners and reconcile-disabled workloads. A deleted
workload under a suspended owner, or one marked reconcile-disabled, gets the same
warning, because Flux does not prune it and it keeps running. In live mode the
inventory comparison does not list such a workload as deleted at all, and the
"Not pruned" list takes its place. Flux also skips
the prune in two other cases, and a deleted workload then gets a "Not pruned"
warning that it will keep running after the change merges: the workload has the
annotation or label `kustomize.toolkit.fluxcd.io/prune: disabled`, or the
Kustomization that applies it sets `spec.prune: false`. The report checks only
that Kustomization, which is the parent that flate reports or the one named by
the Flux labels on the workload. A HelmRelease removes its own objects, so its
workloads are not checked for `prune: false`.

Each workload gets at most one warning per kind. Readiness and PVC warnings
list up to three names, and host port warnings list up to five ports, with
a count when more items are affected. Rollout warnings never fail the run.

Fluxplan runs one extra
`flate build --only-kinds=PersistentVolumeClaim,Kustomization,HelmRelease`
against the head checkout when a workload is new, deleted, or its pod template
changed. Replica-only diffs skip that lookup. If the lookup fails,
the report is partial and checks that only use the diff still run.

Workloads with warnings appear first. The posted comment lists up to 20
workloads and drops entries from the end to fit `--max-comment-bytes`, keeping
the summary counts and an omission note. When the validation summary and the
rendered diff table already use the whole budget, the comment keeps the counts
and lists no entries, so the rollout section adds only a few hundred bytes. The
summary table is shortened to fit the budget, as described above. The full report and JSON list up to 200 workloads. Summary counts cover
all findings.

## Drain safety

PodDisruptionBudgets do not gate rollouts. They matter for node drains, so
they get their own "Drain safety" note, separate from rollout impact.

- The note lists each changed or new Deployment or StatefulSet with more than
  one replica that no PodDisruptionBudget selects. It reads the
  PodDisruptionBudgets from the same flate lookup that the rollout checks use.
  A PodDisruptionBudget in another namespace does not count. A null selector
  selects no pods, and an empty selector selects every pod in the namespace.
- An unchanged HA workload is also listed when a PDB was removed or its selector
  changed and no remaining PDB selects the workload. The entry gives the reason.
- A DaemonSet has no replica count offline, so it is not listed.
- A deleted workload is not listed.
- When connected, fluxplan lists live PodDisruptionBudgets in each namespace
  containing a changed or new HA workload or one that lost PDB coverage. This requires the `list` verb on
  `poddisruptionbudgets` in the `policy` API group. The note warns for each
  budget reporting `status.disruptionsAllowed: 0` and names namespaces where
  the read failed. Offline and fallback reports mark this check as skipped.
- If the flate lookup fails, the note says it could not check for missing
  PodDisruptionBudgets. The live status check runs independently. If no
  rollout check needed the lookup, the run stays `ok` instead of becoming
  `partial`.
- The posted comment lists up to 20 workloads and the full report and
  `changes.json` up to 200, followed by an "and N more" line. When the comment
  has no room for a drain entry, it says how many workloads have no
  PodDisruptionBudget and, when the full report is capped, how many the full
  report lists.
  `omittedMissingPodDisruptionBudget` in `changes.json` counts the entries
  past 200.
- Drain safety warnings do not fail the run.

`changes.json` has a `drainSafety` object with `missingPodDisruptionBudget`.

## Placeholder inputs

When flate reports a missing `postBuild.substituteFrom` Secret or ConfigMap,
fluxplan looks for the referenced document in the head render tree and, with
`--base`, also checks the base revision. Only documents with a top-level `sops`
mapping are eligible. For each kind and name, fluxplan prefers a document
whose namespace exactly matches the reference and falls back to a document
without a namespace. When several documents of the same kind, name and match
level exist, fluxplan combines their key names. Fluxplan reads only the key
names and supplies the value `placeholder` for each key, combining keys found
on both sides. When flate lists several missing inputs for one Kustomization,
fluxplan supplies all of them in one round. After 5 rounds with new inputs,
fluxplan stops and says so before the flate output. Keys must
contain 1–253 characters from `[-._a-zA-Z0-9]`, and the key `.` and keys
starting with `..` are invalid. An invalid key or an unresolved input fails
the render check.

fluxplan writes the supply file outside the render tree and Git checkout and
removes it when the run ends. The reports list the placeholder references.
Values behind placeholders and changes to those values are not shown.

## How fluxplan avoids real secrets

fluxplan does not redact credentials in its output. A credential that sits in
a plain manifest is already in source control, so hiding it in the report is
not fluxplan's job. Instead, fluxplan avoids pulling real secret values in the
first place:

- **Secrets are listed by name only.** The diff drops Secret rows. A separate
  `flate build --only-kinds=Secret` call, for the head and for the base, is
  decoded for apiVersion, kind, name, namespace and labels, and no other field
  is read. The report shows created and deleted Secrets by identity, never their values.
- **SOPS values become placeholders, with no decryption.** For a missing
  `postBuild.substituteFrom` input that is a SOPS-encrypted document, fluxplan
  reads only the key names and supplies the value `placeholder` for each. It
  contains no SOPS or age code and never decrypts anything.
- **Live mode never reads Secret contents.** The cluster guard blocks every
  request whose path names core Secrets, for every method, including a
  server-side dry-run apply. A deleted Secret is known from a Flux inventory,
  by name only.
- **flate runs with a scrubbed environment.** fluxplan passes flate only
  `PATH`, `HOME`, the temporary directory, locale and proxy variables, the TLS
  certificate locations and a few config and cache directories. Variables such
  as `SOPS_AGE_KEY`, `KUBECONFIG` and tokens are not passed on.

Plain values in other manifests, such as ConfigMaps, container arguments and
environment variables, appear in the report as they are. Keep workflow artifact
retention short, for example 14 days.

## Signed container image

Each release tag publishes a Linux image for amd64 and arm64. Set `tag` to
the release you intend to run. With crane, cosign, GitHub CLI and Docker installed,
verify its signature against the tag-specific
release workflow identity, then use the verified digest for the run.

```sh
set -e
tag=v0.6.1
image=ghcr.io/iuriaranda/fluxplan
digest=$(crane digest "$image:$tag")
cosign verify \
  --certificate-identity "https://github.com/iuriaranda/fluxplan/.github/workflows/release.yml@refs/tags/$tag" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com "$image@$digest"
gh attestation verify "oci://$image@$digest" --repo iuriaranda/fluxplan
docker run --rm "$image@$digest" version
```

The bundled flate license, AGPL-3.0 notice and matching source link are in
`/usr/share/licenses/flate/`.

## flate version

fluxplan runs flate as a separate program. The container image bundles the
version pinned by `FLATE_VERSION` in [scripts/flate-pin.sh](scripts/flate-pin.sh).
Manual users should use that same version. The [escape canary suite](test/escape)
verifies file confinement for the pinned release.

Run the suite locally with `go test -tags flate ./test/...` and flate on PATH,
or set `FLATE_BIN` to the executable.
