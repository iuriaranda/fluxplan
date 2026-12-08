# PRD: fluxplan

## Problem Statement

A pull request to a Flux GitOps repository changes manifests, but the reviewer cannot easily see what will actually change on the cluster, whether the manifests are valid, whether the changed workloads will restart, whether that restart means downtime, and whether the cluster has room for the new requests. Today those answers come from several workflows built from bash and Python scripts (the closed iuriaranda/flux-ci-actions#1, used by the closed iuriaranda/homelab#191 and iuriaranda/kubeboat#157). They are hard to maintain and cannot be run locally.

## Solution

**fluxplan** is a new Go command-line tool, in the new public MIT repo iuriaranda/fluxplan. One run validates the pull request's manifest changes and writes **one report**. The report becomes **one GitHub comment**, posted by the calling workflow. The report covers:

1. Validation of the rendered manifests.
2. A diff of the rendered manifests: against the live cluster when the cluster is reachable (live mode), or against the base branch when it is not (offline mode).
3. The resource changes and the projected cluster capacity.
4. Workload rollouts and their likely impact: downtime expected, or HA at risk without a PodDisruptionBudget.

The same command runs manually and prints the same report.

```mermaid
flowchart LR
  PR[GitOps checkout<br/>PR merge commit] --> FP[fluxplan]
  FLUX[flux binary] -->|build / diff| FP
  FLATE[flate binary] -->|build hr / test / diff| FP
  K8S[(Live cluster<br/>read + dry-run)] -.->|live mode only| FP
  FP --> C[comment.md<br/>posted comment]
  FP --> F[report-full.md<br/>full report artifact]
  FP --> J[changes.json]
  C --> S[Caller workflow<br/>sticky comment]
```

Trust boundaries: the GitOps checkout is pull request content and is untrusted. The live cluster is reached with the caller's kubeconfig. The image bundles third-party binaries (flux, flate).

## User Stories

1. As a reviewer, I want one comment that lists every resource the pull request changes, with its action and owning Flux object, so that I can see the blast radius at a glance.
2. As a reviewer, I want to know which workloads will roll and whether that means downtime (single replica or Recreate) or leaves an HA workload without a PodDisruptionBudget, so that I can judge the risk before merging.
3. As a reviewer, I want to see whether the changed workloads fit on the cluster per node, including storage, so that a merge does not leave pods pending.
4. As a maintainer of a repo without cluster access from CI (kubeboat), I want validation and a rendered diff against the base branch, with the live sections clearly marked as skipped, so that offline repos get the same report shape.
5. As a developer, I want to run fluxplan locally with my own kubeconfig and get the same report as CI, so that I can check a change before pushing.
6. As a maintainer, I want the tool and its bundled flux and flate versions pinned and verifiable, so that CI runs a known set of binaries.

## Implementation Decisions

Each decision below was made by Iuri on 2026-12-08 unless marked "default".

### Scope and reference

- **New tool, new repo.** fluxplan is built from scratch in iuriaranda/fluxplan (public, MIT). The flux-ci-actions approach is dropped: iuriaranda/flux-ci-actions#1, iuriaranda/homelab#191 and iuriaranda/kubeboat#157 are closed. The branch of flux-ci-actions#1 (head `b4c5b68`) is the reference implementation for behaviour and comment layout.
- **Parity.** The report keeps the same content and layout as the reference comments. Byte-identical output is not required.
- **Consumers.** homelab first (live mode), then kubeboat (offline mode, Kubernetes 1.29.4).
- **Out of scope: write-denied probe.** The reference `assert-write-denied` probe is not part of fluxplan.

### Rendering and engines

- **flux and flate are external binaries used for rendering and offline checks.** fluxplan shells out to `flux` for the recursive offline Kustomization build (`flux build kustomization --recursive --local-sources --dry-run`) and to `flate` for HelmRelease rendering (`flate build hr`), the offline render test (`flate test`) and the offline rendered diff against the base branch (`flate diff -o json`). The flux build and diff internals live under `internal/` and cannot be imported. flate is AGPL-3.0, so it must not be linked into the MIT code.
- **The live diff is computed by fluxplan, natively.** There is one live-diff engine: fluxplan sends the rendered desired objects to the cluster as a client-go server-side dry-run apply and compares the returned object with the live object. fluxplan does not call `flux diff`. Deletions come from the Flux Kustomization inventory and the HelmRelease inventory, as in the reference.
- **kubeconform is imported as a Go library** (`github.com/yannh/kubeconform/pkg/validator`, Apache-2.0), not run as a binary. Its maintainers describe the library API as not yet stable, so the version is pinned and upgrades are checked by tests.
- **Everything else is native Go.** All other bash, Python, kubectl and yq logic from the reference is rewritten in Go: YAML handling, sanitizing, redaction, per-resource diffs, comment rendering, capacity and rollout analysis, and cluster access through client-go.
- **Live diff uses server-side dry-run, with the apply semantics of the owning controller:**
  - **Kustomization-owned objects.** kustomize-controller applies with server-side apply and forced field ownership (`fluxcd/pkg/ssa` `dryRunApply` sets `client.ForceOwnership`). fluxplan's dry-run therefore sets `force=true`, with field manager `kustomize-controller`. Without it, the dry-run fails with a conflict wherever another manager owns a field, for example an HPA on `spec.replicas`.
  - **HelmRelease-owned objects, server-side apply.** Since Flux 2.8 (helm-controller with Helm 4), new releases use server-side apply, and an existing release uses it only when `spec.upgrade.serverSideApply: enabled` is set. fluxplan's dry-run then uses server-side apply with field manager `helm-controller` (helm-controller sets Helm's managed-fields manager to its controller name).
  - **HelmRelease-owned objects, client-side apply.** Existing releases keep client-side apply while `spec.upgrade.serverSideApply` is `auto` (the default) and the release was installed with client-side apply. Helm records the method in its release storage, which is kept in Secrets that the CI identity cannot read. fluxplan therefore infers the method from the live object's `metadata.managedFields`: an `Apply` entry for manager `helm-controller` means server-side apply, and an `Update` entry means client-side apply. Client-side apply uses Helm's three-way merge against the previous release manifest, which is also in that Secret. fluxplan cannot reproduce it, so for client-side-apply releases, and when the method cannot be determined, fluxplan compares the desired and live objects directly and marks the live diff of that HelmRelease as **approximate**: a field that the chart removed may still be live and show as changed or unchanged instead of removed. None of the six HelmReleases in homelab sets `serverSideApply`, so existing homelab releases are likely on client-side apply (see open question O4).
  - The returned object is what the apiserver would store, so defaults are on both sides of the diff. The CI identity needs only read and dry-run rights, protected by the caller's dry-run-only admission policy.
- **Secret, RBAC and admission policy objects are dropped** before any cluster call and before any output, as in the reference. The reference CI role cannot dry-run them, and it grants no access to core Secrets.
- **Dropped Secrets are listed by identity only (review suggestion, proposed).** A dropped Secret still appears in the summary table by kind, namespace and name, with its owning Flux object. Its action is `created` or `deleted` when it is new in the rendered head or gone from it (or gone from the Flux inventory). Whether an existing Secret's content changed cannot be told without reading the Secret, which the CI identity cannot do, so it is shown as "present, content not compared". No Secret data or keys are shown.

### Modes

- **Live mode** runs when fluxplan can reach the cluster through the kubeconfig. It produces the live diff, capacity and live rollout facts.
- **Offline mode** runs without cluster access. It produces validation and a rendered diff between the base branch and the pull request. The live sections (live diff, capacity, live rollout facts) appear in the report, clearly marked as skipped with the reason.
- **Mode selection** is explicit (`--mode auto|live|offline`, default `auto`). In `auto`, fluxplan runs live mode if the kubeconfig connects, and offline mode otherwise. See open question O1 for how `auto` treats a configured but unreachable cluster.

### Validation

- **What is validated:** the manifests as rendered by the Flux and Helm renderers, against Kubernetes schemas and CRD schemas.
- **CRD schemas come from the cluster in live mode.** fluxplan lists the cluster's CustomResourceDefinitions (client-go) and converts each version's OpenAPI v3 schema to JSON Schema for kubeconform.
- **Offline mode uses a pinned schema catalog** (Kubernetes schemas for the configured Kubernetes version, plus a CRD catalog), pinned by commit and managed by Renovate.
- **Missing schemas** are ignored, as in the reference default, and counted in the report.

### Report and comment

- **One report, two files.** fluxplan writes the posted comment (`comment.md`) and the full report (`report-full.md`). The full report is uploaded by the caller as a workflow artifact.
- **Size.** The summary and findings always fit inside GitHub's comment size limit (65,536 characters). Per-resource diffs are truncated first, with a link to the full report artifact.
- **Layout (default).** The at-a-glance summary table comes first: every affected resource with action (created, changed, deleted), kind, namespace/name and owning Flux object (Kustomization or HelmRelease). Per-resource drill-down follows in collapsible `<details>` sections.
- **Phone-readable (default).** Short lines, no wide code blocks, no Mermaid.
- **Failed render.** If validation or rendering fails, the comment says so at the top, with the reason and a link to the logs. This replaces the caller-side "Render failed" fallback in the closed kubeboat PR.
- **Comment posting is the caller's job.** fluxplan only writes Markdown and step outputs. The calling workflow posts the sticky comment.
- **Secrets (default).** Secret values are always redacted in every output: comments, full report, JSON, logs and artifacts. Secret objects are dropped. SOPS `ENC[...]` values, age blocks and credential-like key/value pairs in logs and errors are redacted, as in the reference.

### Rollout impact

- **Rollout.** A change to the pod template of a Deployment, StatefulSet or DaemonSet means the workload rolls. A new workload and a deleted workload are reported too.
- **Downtime expected (corrected mechanism).** Downtime is expected when:
  - the effective `maxUnavailable` is at least the replica count;
  - the update strategy is `Recreate`; or
  - the workload is a 1-replica StatefulSet, because a StatefulSet deletes a pod and recreates it with the same ordinal.
  A 1-replica Deployment with the default `RollingUpdate` (`maxSurge` 25% rounds up to 1, `maxUnavailable` 25% rounds down to 0) starts the new pod first and stops the old one only after the new one is ready, so it is not flagged. This corrects the earlier wording "when the workload has 1 replica, or its update strategy is `Recreate`", which came from Iuri's 2026-12-08 decision. The intent stays the same: flag downtime risk, and distinguish single-replica from HA workloads.
- **Surge blocked (new warning).** When a rollout relies on a surge pod, fluxplan warns if the surge pod cannot start next to the old one: a `ReadWriteOnce` or `ReadWriteOncePod` PVC (Multi-Attach), a `hostPort`, or required pod anti-affinity that leaves no other eligible node.
- **Rollout availability is judged from the workload's own settings:** `maxUnavailable`, `maxSurge` and readiness probes. Without a readiness probe, Kubernetes treats a started container as ready, so the old pod can be stopped before the new one serves traffic. A rollout that relies on a surge pod without readiness probes is reported as a warning.
- **DaemonSets and StatefulSets** are listed with their update strategy (`RollingUpdate` with its parameters, or `OnDelete`). A DaemonSet's default `RollingUpdate` has `maxUnavailable: 1` and `maxSurge: 0`, so each node's pod is replaced in place.
- **Drain safety note (moved from rollout impact).** PodDisruptionBudgets do not gate Deployment or StatefulSet rollouts, which do not use the Eviction API. They matter for node drains. The report has a separate "Drain safety" note: an HA workload (more than 1 replica) without a PodDisruptionBudget, or with a PodDisruptionBudget that allows no disruptions, is listed there as a warning. This replaces the earlier "HA without a PodDisruptionBudget is a warning" under rollout impact.
- **Suspended owners.** Workloads whose owning Kustomization or HelmRelease is suspended, or that are marked reconcile-disabled, are reported as held back, as a warning (reference behaviour).

### Capacity

- **Per-node fit, as in the reference.** Requests versus allocatable per node, honouring taints and tolerations, node selectors and required node affinity, unschedulable nodes, rollout surge, and PVC storage against persistent volumes and CSI storage capacity.
- **Verdict.** "fit" or "no fit" for the workloads the pull request changes, with compact usage bars and a one-line summary of the request changes.

### Failure policy

- **Exit non-zero only on validation errors or render errors.**
- **Downtime, surge-blocked, drain-safety and capacity issues are warnings** in the report. They do not fail the run.

### Cluster access and auth

- **The caller establishes cluster authentication and connectivity** before fluxplan runs (for homelab: Tailscale OIDC). fluxplan contains nothing auth-specific.
- **The API server address comes from the kubeconfig.** There is no separate API server input.
- **One `rbac-hint` input.** Optional site-specific advice, appended to the generic message when a live read is forbidden.

### Configuration and manual use

- **Flags and environment variables only**, no config file. Each action input maps 1:1 to a flag and an environment variable.
- **Manual runs** print the posted comment Markdown to stdout by default. `--full` prints the full report. `-o json` prints the change records.
- **Command shape (proposed):** a single main command, `fluxplan`, produces the whole report. The only subcommand is `fluxplan version`.

### Distribution

- **Container image `ghcr.io/iuriaranda/fluxplan`**, linux amd64 and arm64, signed with keyless cosign. It contains fluxplan plus pinned `flux` and `flate`. It carries an AGPL-3.0 notice and a pointer to the flate source for the bundled flate version.
- **Standalone release binaries** of fluxplan for manual use, with checksums. Users bring their own `flux` and `flate`.
- **Workflows call fluxplan through a Docker container action** in the fluxplan repo, whose `action.yml` pins the image by digest.
- **Renovate** manages versions: the action commit pin in consumers, the image digest in `action.yml`, the bundled flux and flate versions, and the schema catalog pin.
- **Releases** use Semantic Versioning with `v` tags.

### Build method (for the issues later)

- Codex on a box clone, Go TDD in vertical slices, one pull request per slice. Current stable Go (default).

## Testing Decisions

- **Good tests** check behaviour through the surface callers use: the CLI run function called with arguments and environment, and the report files it writes. They do not check internal helpers.
- **Seams:**
  1. **CLI run function** (`run(args, env, stdout, stderr) → exit code`). flux and flate are behind a process boundary, so tests use fake executables or recorded outputs. The cluster is behind client-go, so tests use a fake dynamic client, envtest, or a kind cluster in CI.
  2. **Report rendering:** change records in, Markdown out. The reference golden comments in flux-ci-actions (`tests/golden/{flate,live-generic,live-homelab}`) are the oracle for content and layout.
- **Ported cases.** The reference's 51 Python unittest cases (cluster diff, capacity, golden comments) are ported as Go table tests where the behaviour is kept.
- **Integration.** A fixture GitOps repo (base and head commits) for offline mode. A kind cluster with Flux, seeded with the base, for live mode: live diff, capacity, rollouts and RBAC-denied paths.
- **Redaction tests.** Fixtures with Secret objects, SOPS values and credential-like strings assert that no secret value appears in any output.
- **End of each slice:** `go test -race -count=1 ./...`, vet and lint.

## Out of Scope

- The write-denied admission probe.
- Posting the GitHub comment (the caller does it).
- Cluster authentication and connectivity (the caller does it).
- Secrets as rendered inputs. SOPS decryption is not required: missing Secret inputs are tolerated.
- Importing flux or flate as Go libraries.
- Migrating homelab and kubeboat workflows (separate follow-up work after the first release).

## Further Notes

### Reference material

- Reference implementation: branch of iuriaranda/flux-ci-actions#1, head `b4c5b68`.

### Open questions

- **O1. `auto` mode when a cluster is configured but unreachable.** Proposed: if the kubeconfig names a cluster and the connection fails, report the live sections as failed (not skipped) and exit non-zero, because the caller asked for live results. If no kubeconfig is present, run offline mode. An explicit `--mode live` always fails when the cluster is unreachable.
- **O2. HA workload with a PodDisruptionBudget that allows no disruptions** (`disruptionsAllowed: 0`, for example `minAvailable` equal to replicas). Proposed: list it in the drain-safety note as a warning, because a node drain would be blocked. It does not affect rollouts. (Corrected: the earlier wording said "a rollout would stall".)
- **O3. Kubeconfig inside the container action.** A Docker container action sees the workspace, a temporary `/github/home` and the runner temp directory, but not the runner user's `~/.kube/config`. Proposed: the caller writes the kubeconfig under the runner temp directory or `/github/home`, never inside the GitOps checkout, and passes its path through the `kubeconfig` input.
- **O4. HelmReleases on client-side apply.** None of the six HelmReleases in homelab sets `spec.upgrade.serverSideApply`, so existing releases are likely on client-side apply, and their live diff would be marked approximate. Proposed: accept the approximate live diff for those releases. The alternative is for homelab to set `spec.upgrade.serverSideApply: enabled`, which changes how Flux applies those releases and is a separate change.
- **O5. Dropped Secrets listed by identity (review suggestion).** Proposed: adopt it as written in "Rendering and engines". It adds information without exposing Secret data.
