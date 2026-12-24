# PRD: fluxplan

## Problem Statement

A pull request to a Flux GitOps repository changes manifests, but the reviewer cannot easily see what will actually change on the cluster, whether the manifests are valid, whether the changed workloads will restart, whether that restart means downtime, and whether the cluster has room for the new requests. Today those answers come from several workflows built from bash and Python scripts (closed predecessor workflows in private consumer repositories (reference actions and live and offline consumers)). They are hard to maintain and cannot be run locally.

## Solution

**fluxplan** is a new Go command-line tool, in the new public MIT repo iuriaranda/fluxplan. One run validates the pull request's manifest changes and writes **one report**. The report becomes **one GitHub comment**, posted by the calling workflow. The report covers:

1. Validation of the rendered manifests.
2. A diff of the rendered manifests: against the live cluster when the cluster is reachable (live mode), or against the base branch when it is not (offline mode).
3. The resource changes and the projected cluster capacity.
4. Workload rollouts and their likely impact (downtime expected, surge blocked), plus a separate drain-safety note for PodDisruptionBudgets.

The same command runs manually and prints the same report.

```mermaid
flowchart LR
  PR[GitOps checkout<br/>PR merge commit] --> FP[fluxplan]
  FLATE[flate binary] -->|build / test / diff| FP
  K8S[(Live cluster<br/>read + dry-run)] -.->|live mode only| FP
  FP --> C[comment.md<br/>posted comment]
  FP --> F[report-full.md<br/>full report artifact]
  FP --> J[changes.json]
  C --> S[Caller workflow<br/>sticky comment]
```

Trust boundaries: the GitOps checkout is pull request content and is untrusted. The live cluster is reached with the caller's kubeconfig. The image bundles a third-party binary (flate).

## User Stories

1. As a reviewer, I want one comment that lists every resource the pull request changes, with its action and owning Flux object, so that I can see the blast radius at a glance.
2. As a reviewer, I want to know which workloads will roll and whether that means downtime, so that I can judge the risk before merging, and see in a separate drain-safety note which HA workloads lack a PodDisruptionBudget.
3. As a reviewer, I want to see whether the changed workloads fit on the cluster per node, including storage, so that a merge does not leave pods pending.
4. As a maintainer of a repo without cluster access from CI , I want validation and a rendered diff against the base branch, with the live sections clearly marked as skipped, so that offline repos get the same report shape.
5. As a developer, I want to run fluxplan locally with my own kubeconfig and get the same report as CI, so that I can check a change before pushing.
6. As a maintainer, I want the tool and its bundled flate version pinned and verifiable, so that CI runs a known set of binaries.

## Implementation Decisions

Each decision below was made by the project on 2026-12-08 unless marked "default".

### Scope and reference

- **New tool, new repo.** fluxplan is built from scratch in iuriaranda/fluxplan (public, MIT). The predecessor bash-and-Python actions approach is dropped; those consumer pull requests are closed. A branch of the reference-actions repository is the reference implementation for behaviour and comment layout.
- **Parity.** The report keeps the same content and layout as the reference comments. Byte-identical output is not required.
- **Consumers.** A repository with live cluster access from CI first (live mode), then a repository without cluster access from CI (offline mode, Kubernetes 1.29.4). The live-consumer workflow fails when `live-status` is `fallback` or `failed` (SR-9, D2e, project decision 2026-12-08).
- **Out of scope: write-denied probe.** The reference `assert-write-denied` probe is not part of fluxplan.

### Rendering and engines

- **flate is the only external renderer binary (D1, project decision 2026-12-08).** fluxplan shells out to `flate` for all rendering and offline checks: `flate build` for Kustomizations and HelmReleases (`flate build hr` for a single HelmRelease), `flate test` for the offline render test, and `flate diff -o json` for the offline rendered diff against the base branch. flate renders Flux Kustomizations, HelmReleases and ResourceSets. The flux CLI is not used. flate is AGPL-3.0, so it must not be linked into the MIT code: it runs as a separate process.
- **Renderer decision (D1).** The project decided flate only, provided a side-by-side render on offline consumer fixture matched, as it did on live consumer fixture. Both renders were run locally on 2026-12-08 (flux 2.10.1 `build kustomization --recursive --local-sources --dry-run` against flate 0.8.2 `build`):
  - **Live consumer fixture**: flux 130 objects, flate 240. Every non-Secret, non-CRD object flux rendered was in flate's output (0 missing). The other 127 are HelmRelease output. Secrets and CRDs were missing only because of flate's default skip list.
  - **Offline consumer fixture** (Kubernetes 1.29.4): flux 95 objects, flate 172 with `--skip-kinds=` empty. 0 objects only in flux, apart from an empty document in flux's output. The 95 shared objects have identical content, excluding Secret data. The 77 extra objects are HelmRelease output (73 labelled by the helm-controller, 4 more are cert-manager Helm hooks).
  - **Input requirement.** Without help, flate exits 1 on the offline consumer fixture: `Secret flux-system/cluster-config not found`, and the `components` Kustomization is blocked, because that Secret is SOPS-encrypted and flate treats SOPS-encrypted keys as missing (flate `README.md:71`). With a supplied placeholder Secret (`--supply`), the render matches. fluxplan therefore generates placeholder inputs (below). Objects built from a placeholder carry the value `placeholder` and the report says so.
- **Placeholder inputs (default, new).** When flate reports that a `postBuild.substituteFrom` Secret or ConfigMap is not found, and a document with that name exists in the tree (for example a SOPS Secret), fluxplan writes a temporary `--supply` file outside the tree with the same keys and the value `placeholder`. If no such document exists, the missing input is a render error. The report lists each placeholder reference.
- **Placeholder file safety (SR-11, D3b, project decision 2026-12-08).** fluxplan writes the `--supply` file with a YAML encoder, never by string templating. It reads only the key names of the referenced Secret or ConfigMap document in the tree and validates each key with the Kubernetes rule for ConfigMap and Secret keys: `[-._a-zA-Z0-9]+`, not `.` or `..`, not starting with `..`, at most 253 characters (GT-48; Kubernetes `IsConfigMapKey`). The rule excludes every character that could change YAML structure. A key that fails makes the run a render error. The file is written outside the tree, under the temporary directory, and removed at exit. The report lists each placeholder reference and says that changes to values behind a placeholder are not shown.
- **The live diff is computed by fluxplan, natively.** There is one live-diff engine: fluxplan sends the rendered desired objects to the cluster as a client-go server-side dry-run apply and compares the returned object with the live object. fluxplan does not use `flux diff`. Deletions come from the Flux Kustomization inventory and the HelmRelease inventory, as in the reference.
- **Renderer egress and environment (SR-3, project decision 2026-12-08).** In CI, fluxplan passes `--restrict-egress` to flate, which blocks fetches to private, loopback, link-local and metadata addresses. flate's guard does not cover SSH git or a configured HTTP proxy. fluxplan runs flate with a scrubbed environment that does not pass tokens through (for example `GITHUB_TOKEN` and the Actions runtime token). With flux gone, no other renderer needs a source-URL comparison. Remaining risk: a pull request can still name a public or SSH source that flate fetches.
- **kubeconform is imported as a Go library** (`github.com/yannh/kubeconform/pkg/validator`, Apache-2.0), not run as a binary. Its maintainers describe the library API as not yet stable, so the version is pinned and upgrades are checked by tests.
- **Everything else is native Go.** All other bash, Python, kubectl and yq logic from the reference is rewritten in Go: YAML handling, sanitizing, per-resource diffs, comment rendering, capacity and rollout analysis, and cluster access through client-go. (Changed 2026-12-08 by the project: redactor removed. The reference's redaction is not ported.)
- **Live diff uses server-side dry-run, with the apply semantics of the owning controller:**
  - **Kustomization-owned objects.** kustomize-controller applies with server-side apply and forced field ownership (`fluxcd/pkg/ssa` `dryRunApply` sets `client.ForceOwnership`). fluxplan's dry-run therefore sets `force=true`, with field manager `kustomize-controller`. Without it, the dry-run fails with a conflict wherever another manager owns a field, for example an HPA on `spec.replicas`.
  - **HelmRelease-owned objects, server-side apply.** Since Flux 2.8 (helm-controller with Helm 4), new releases use server-side apply, and an existing release uses it only when `spec.upgrade.serverSideApply: enabled` is set. fluxplan's dry-run then uses server-side apply with field manager `helm-controller` (helm-controller sets Helm's managed-fields manager to its controller name).
  - **HelmRelease-owned objects, client-side apply.** Existing releases keep client-side apply while `spec.upgrade.serverSideApply` is `auto` (the default) and the release was installed with client-side apply. Helm records the method in its release storage, which is kept in Secrets that the CI identity cannot read. fluxplan therefore infers the method from the live object's `metadata.managedFields`: an `Apply` entry for manager `helm-controller` means server-side apply, and an `Update` entry means client-side apply. Client-side apply uses Helm's three-way merge against the previous release manifest, which is also in that Secret. fluxplan cannot reproduce it, so for client-side-apply releases, and when the method cannot be determined, fluxplan compares the desired and live objects directly and marks the live diff of that HelmRelease as **approximate**: a field that the chart removed may still be live and show as changed or unchanged instead of removed. None of the six HelmReleases in the live consumer fixture set `serverSideApply`, so existing live-consumer Helm releases are likely on client-side apply. **Decision (project, 2026-12-08):** accept the approximate live diff for client-side-apply HelmReleases. The report marks it clearly as approximate, next to that HelmRelease.
  - The returned object is what the apiserver would store, so defaults are on both sides of the diff. The CI identity needs only read and dry-run rights, protected by the caller's dry-run-only admission policy.
- **One dry-run-only client wrapper (SR-2, project decision 2026-12-08).** Every request fluxplan sends to the cluster goes through one client wrapper. It allows only get, list and apply with `dryRun=All`. A unit test asserts that no request without dry-run is ever issued. The docs state that callers keep the dry-run-only admission policy, and that they can check it out of band. The write-denied probe stays out of scope.
- **File-escape control (SR-1, SR-8, D3c, project decision 2026-12-08).** flate refuses file references that leave the tree ("path escapes tree", flate `internal/engine/tree/tree.go:18`). A canary run on 2026-12-08 showed flate 0.8.2 blocks all seven escape forms with no content leaked.
  - **Primary control: escape-test canary suite.** A test suite in the fluxplan repository runs the seven forms against the bundled flate: relative `../` resources, a symlink to an outside file, generator `envs`, generator `files`, `patches[].path`, `replacements[].path`, and a component that references outside files. Each test puts a canary file outside the tree and asserts that flate exits non-zero and that the canary content is absent from the output. The suite runs in CI on every flate bump that Renovate opens, so a flate release that weakens confinement fails before it is used. The docs say that manual users should use the bundled flate version.
  - **Optional and later: custom sandbox checker.** A checker that parses kustomization files before flate runs is not part of the first slices. If it is built later, it copies the checkout into a temporary sandbox and rejects paths, symlinks and local sources outside the repository root. It inspects the fields that name a file or directory: `resources`, `components`, `bases`, `crds`, `configurations`, `generators`, `transformers`, `validators`, `patches[].path`, `patchesStrategicMerge` (path entries), `patchesJson6902[].path`, `replacements[].path`, `configMapGenerator[]` and `secretGenerator[]` `files`, `envs` and `env`, `openapi.path`, `helmCharts[]` `valuesFile` and `additionalValuesFiles`, `helmGlobals` `chartHome` and `configHome`, and `helmChartInflationGenerator[]` `chartHome`, `helmHome` and `values`. It resolves symlinks and rejects unknown file-reference fields. Until then, flate's confinement and the canary suite are the control.
- **Secret, RBAC and admission policy objects are dropped** before any cluster call, as in the reference. RBAC and admission policy objects are also left out of the report, apart from a count. Secrets are listed by name and action only, as below. The reference CI role cannot dry-run them, and it grants no access to core Secrets.
- **Secrets: created and deleted only (O5, D2a superseded by D3a, project decision 2026-12-08).** fluxplan reports Secrets by identity only: kind, namespace and name, with the owning Flux object and an action of `created` or `deleted`. It never compares Secret contents, and it has no `changed` state for Secrets. A Secret present on both sides is not listed.
  - **Where the identities come from: a separate `flate build --only-kinds=Secret` call** for the base and the head. flate removes `Secret` from its skip list when `--only-kinds` names it, and emits only Secret documents (flate `internal/cli/build.go:57-58`, `:107-109`). No other flate call renders Secrets: the main render, `flate diff` and `flate test` keep flate's default skip list (`Secret,CustomResourceDefinition`), so Secret values never pass through the diff output.
  - **Reduced while streaming.** fluxplan reads this output from a pipe and parses it one document at a time. From each Secret document it keeps only kind, namespace, name and the owning Flux object (the Flux owner labels), and discards the rest before the next document is read. No Secret value is copied, compared, hashed, logged or written. The child process output is never stored in a file. **Stderr and errors (SR-13, project decision 2026-12-08).** fluxplan discards the stderr of this call (Changed 2026-12-08 by the project: redactor removed; there is no redaction step to pass it through), and a parse error reports only the document index and kind, never the document or a line from it. **Canary test:** the identity call runs on a fixture with a canary Secret value, and the test asserts that the canary appears in no comment, report, JSON, log, error message or artifact, including when the parse fails.
  - **Action.** `created` when the Secret identity is new in the head. `deleted` when it is gone from the head. In offline mode the comparison is against the base render. In live mode it is against the inventories of the Flux Kustomizations and HelmReleases in the cluster, which list the objects Flux applied, including Secrets, by identity and without content. The reference left Secret deletions out of its inventory comparison, so this is new and needs a test.
  - **Caveat.** Secret value changes are never shown. A changed Secret value, plain or SOPS-encrypted, is not reported. A substituted value behind a placeholder cannot be seen either. The report says this once, next to the Secret rows.
  - **No cache.** flate runs without `--cache-dir`, and fluxplan removes `FLATE_CACHE_DIR` from the child environment. Without it, flate stores no render cache (tested with flate 0.8.2). If a cache directory is ever set, fluxplan puts it under the runner temp directory and removes it at exit. It never goes into `actions/cache` (SR-12).
  - **No data shown.** No Secret data, keys or per-Secret diff are shown. Secret objects are still dropped before any cluster call. This resolves SR-10 (no flate output that fluxplan keeps or posts contains Secret values from a diff) and SR-12 (no render cache).

### Modes

- **Live mode** runs when fluxplan can reach the cluster through the kubeconfig. It produces the live diff, capacity and live rollout facts.
- **Offline mode** runs without cluster access. It produces validation and a rendered diff between the base branch and the pull request. The live sections (live diff, capacity, live rollout facts) appear in the report, clearly marked as skipped with the reason.
- **Mode selection** is explicit (`--mode auto|live|offline`, default `auto`). In `auto`, fluxplan runs live mode if the kubeconfig connects, and offline mode otherwise.
- **Unreachable cluster (O1, project decision 2026-12-08).** (Changed 2026-12-08 by the project: explicit live fails instead of falling back.) In `auto` mode, if the cluster cannot be reached or there is no usable kubeconfig, fluxplan produces an offline report instead of failing. The exit code follows the normal failure policy. In explicit `--mode live`, the same cases fail the run: exit code 1, `live-status` is `failed`, and `status` in `changes.json` is `failed`. The fallback is made visible in two ways:
  - a prominent warning at the top of the comment, above the summary table, for example "⚠️ **Live check skipped:** could not reach the cluster at `<API server from kubeconfig>`. This report is offline only.";
  - a step output `live-status` with values `ok`, `fallback`, `offline` or `failed`, plus `live-status-reason`. A caller that wants the live check to be mandatory fails its job when `live-status` is `fallback` or `failed`.
- **Fallback implications.** A fallback is a degraded check: the live diff, capacity and live rollout facts are missing, while the job can still be green. The prominent warning and the output keep it from being silent. Two cases are distinguished:
  - **Cluster unreachable** (network, timeout, DNS): fallback to offline.
  - **Cluster reached but the live read is forbidden** (RBAC): this is a configuration error of the CI identity, not an outage. It is reported as a failure of the live sections, with the generic message plus `rbac-hint`, and is not silently turned into an offline report. It still follows the failure policy, so it does not change the exit code unless validation or rendering failed.
  An attacker who can make the cluster unreachable, for example by breaking the cluster connectivity path, can suppress the live sections. They cannot change the offline result, and the warning shows the downgrade.
- **Caller guidance (SR-9, D2e, project decision 2026-12-08).** The live-consumer workflow fails its job when `live-status` is `fallback` or `failed`, so a broken cluster path or a refused live read cannot produce a green but incomplete check. The offline-consumer workflow runs offline (`live-status` is `offline`), so it never falls back. Other callers choose for themselves. The docs record this guidance.

### Validation

- **What is validated:** the manifests as rendered by flate (Kustomizations and Helm charts), against Kubernetes schemas and CRD schemas.
- **CRD schemas come from the cluster in live mode.** fluxplan lists the cluster's CustomResourceDefinitions (client-go) and converts each version's OpenAPI v3 schema to JSON Schema for kubeconform.
- **Offline mode uses a pinned schema catalog** (Kubernetes schemas for the configured Kubernetes version, plus a CRD catalog), pinned by commit and managed by Renovate.
- **Missing schemas** are ignored, as in the reference default, and counted in the report.

### Report and comment

- **One report, two files.** fluxplan writes the posted comment (`comment.md`) and the full report (`report-full.md`). The full report is uploaded by the caller as a workflow artifact.
- **Size (D2c, project decision 2026-12-08).** The summary and findings always fit inside GitHub's comment limit. GitHub rejects comment bodies over 65,536 characters (API error text; GitHub documents no first-party number, and it is not confirmed whether the limit counts characters or bytes). fluxplan therefore counts UTF-8 bytes and keeps the comment body under a safety budget of 60,000 bytes (default). Per-resource diffs are truncated first, with a link to the full report artifact.
- **Layout (default).** The at-a-glance summary table comes first: every affected resource with action (created, changed, deleted; Secrets only created or deleted), kind, namespace/name and owning Flux object (Kustomization or HelmRelease). Per-resource drill-down follows in collapsible `<details>` sections.
- **Phone-readable (default).** Short lines, no wide code blocks, no Mermaid.
- **Failed render.** If validation or rendering fails, the comment says so at the top, with the reason and a link to the logs. This replaces the caller-side "Render failed" fallback in the closed offline-consumer pull request.
- **Fallback warning placement.** When the live check falls back to offline, the fallback warning is the first thing in the comment, above the summary table.
- **Untrusted text is escaped (SR-4, project decision 2026-12-08).** fluxplan escapes Markdown and HTML control characters in all pull-request-derived text (resource names, annotations, chart values, renderer logs), strips ANSI escapes, puts log excerpts in fenced blocks with a fence longer than any backtick run inside, and never emits raw HTML except the `<details>`/`<summary>` tags it generates itself.
- **Comment posting is the caller's job.** fluxplan only writes Markdown and step outputs. The calling workflow posts the sticky comment.
- **Secrets (default).** Secret objects are reduced to their identity (kind, namespace, name), and their contents are never written out. fluxplan does not decrypt SOPS values. Changed 2026-12-08 by the project: redactor removed: fluxplan no longer redacts values in its outputs. It makes sure that it never pulls real secret values in the first place: Secrets are listed by name only, SOPS inputs become placeholders, live mode never reads Secret contents, and flate runs with a scrubbed environment.
- **Redaction limits (SR-5, project decision 2026-12-08).** Changed 2026-12-08 by the project: redactor removed. Credentials that sit in plain manifests are already leaked in source, so redacting them is not fluxplan's job. The redactor, the `--redact-key` flag and `FLUXPLAN_REDACT_KEYS` are gone, and redaction can come back later if needed. The caller is still advised to use short artifact retention (the closed consumer workflows used 14 days, not the reference actions; D2d, project decision 2026-12-08).

### Rollout impact

- **Rollout.** A change to the pod template of a Deployment, StatefulSet or DaemonSet means the workload rolls. A new workload and a deleted workload are reported too.
- **Downtime expected (corrected mechanism).** Downtime is expected when:
  - the effective `maxUnavailable` is at least the replica count;
  - the update strategy is `Recreate`; or
  - the workload is a 1-replica StatefulSet, because a StatefulSet deletes a pod and recreates it with the same ordinal.
  A 1-replica Deployment with the default `RollingUpdate` (`maxSurge` 25% rounds up to 1, `maxUnavailable` 25% rounds down to 0) starts the new pod first and stops the old one only after the new one is ready, so it is not flagged. This corrects the earlier wording "when the workload has 1 replica, or its update strategy is `Recreate`", which came from the project's 2026-12-08 decision. The intent stays the same: flag downtime risk, and distinguish single-replica from HA workloads.
- **Surge blocked (new warning).** When a rollout relies on a surge pod, fluxplan warns if the surge pod cannot start next to the old one: a `ReadWriteOnce` or `ReadWriteOncePod` PVC (Multi-Attach), a `hostPort`, or required pod anti-affinity that leaves no other eligible node.
- **Rollout availability is judged from the workload's own settings:** `maxUnavailable`, `maxSurge` and readiness probes. Without a readiness probe, Kubernetes treats a started container as ready, so the old pod can be stopped before the new one serves traffic. A rollout that relies on a surge pod without readiness probes is reported as a warning.
- **DaemonSets and StatefulSets** are listed with their update strategy (`RollingUpdate` with its parameters, or `OnDelete`). A DaemonSet's default `RollingUpdate` has `maxUnavailable: 1` and `maxSurge: 0`, so each node's pod is replaced in place.
- **Drain safety note (moved from rollout impact).** PodDisruptionBudgets do not gate Deployment or StatefulSet rollouts, which do not use the Eviction API. They matter for node drains. The report has a separate "Drain safety" note: an HA workload (more than 1 replica) without a PodDisruptionBudget, or with a PodDisruptionBudget that allows no disruptions (`disruptionsAllowed: 0`), is listed there as a warning (O2, project decision 2026-12-08). This replaces the earlier "HA without a PodDisruptionBudget is a warning" under rollout impact.
- **Suspended owners.** Workloads whose owning Kustomization or HelmRelease is suspended, or that are marked reconcile-disabled, are reported as held back, as a warning (reference behaviour).

### Capacity

- **Per-node fit, as in the reference.** Requests versus allocatable per node, honouring taints and tolerations, node selectors and required node affinity, unschedulable nodes, rollout surge, and PVC storage against persistent volumes and CSI storage capacity.
- **Verdict.** "fit" or "no fit" for the workloads the pull request changes, with compact usage bars and a one-line summary of the request changes.

### Failure policy

- **Exit non-zero only on validation errors or render errors.**
- **Downtime, surge-blocked, drain-safety and capacity issues are warnings** in the report. They do not fail the run.
- **A fallback from live to offline (O1) is a warning**, shown at the top of the comment and in the `live-status` output. It does not fail the run. In explicit `--mode live`, an unreachable cluster or no usable kubeconfig fails the run with exit code 1 (Changed 2026-12-08 by the project: explicit live fails instead of falling back).

### Cluster access and auth

- **The caller establishes cluster authentication and connectivity** before fluxplan runs (for example VPN or OIDC cluster connectivity). fluxplan contains nothing auth-specific.
- **The API server address comes from the kubeconfig.** There is no separate API server input.
- **One `rbac-hint` input.** Optional site-specific advice, appended to the generic message when a live read is forbidden.
- **Kubeconfig location (O3, project decision 2026-12-08).** The kubeconfig must live outside the rendered tree. For the Docker container action, the runner mounts the workspace at `/github/workspace`, the runner temp directory at `/github/runner_temp`, and a temporary home at `/github/home`. The caller writes the kubeconfig under `/github/home/.kube/config` (host path `$RUNNER_TEMP/_github_home/.kube/config`) or under `/github/runner_temp`, never inside the workspace checkout, and passes its path through the `kubeconfig` input. Placement alone does not stop a kustomization from reading it with `../` paths, so flate's tree confinement is the control that rejects such references. The escape-test canary suite checks it on every flate bump.

### Configuration and manual use

- **Flags and environment variables only**, no config file. Each action input maps 1:1 to a flag and an environment variable.
- **Step outputs.** fluxplan writes the paths of the posted comment, the full report and the JSON change records, the overall status, and `live-status` (`ok`, `fallback`, `offline` or `failed`) with `live-status-reason`.
- **Manual runs** print the posted comment Markdown to stdout by default. `--full` prints the full report. `-o json` prints the change records.
- **Command shape (proposed):** a single main command, `fluxplan`, produces the whole report. The only subcommand is `fluxplan version`.

### Distribution

- **Container image `ghcr.io/iuriaranda/fluxplan`**, linux amd64 and arm64, signed with keyless cosign. It contains fluxplan plus a pinned `flate`. It carries an AGPL-3.0 notice and a pointer to the flate source pinned to the exact bundled flate version or commit, and it includes flate's license text (SR-7, project decision 2026-12-08).
- **Standalone release binaries** of fluxplan for manual use, with checksums. Users bring their own `flate`.
- **Workflows call fluxplan through a Docker container action** in the fluxplan repo, whose `action.yml` pins the image by digest.
- **Signature verification (SR-6, project decision 2026-12-08).** The docs explain how to verify the image signature with `cosign verify` and the release workflow identity. Releases include build provenance attestations. A CI check confirms that the digest in `action.yml` matches a signed release.
- **Renovate** manages versions: the action commit pin in consumers, the image digest in `action.yml`, the bundled flate version, and the schema catalog pin.
- **Releases** use Semantic Versioning with `v` tags.

### Build method (for the issues later)

- Codex on a box clone, Go TDD in vertical slices, one pull request per slice. Current stable Go (default).

## Testing Decisions

- **Good tests** check behaviour through the surface callers use: the CLI run function called with arguments and environment, and the report files it writes. They do not check internal helpers.
- **Seams:**
  1. **CLI run function** (`run(args, env, stdout, stderr) → exit code`). flate is behind a process boundary, so tests use fake executables or recorded outputs. The cluster is behind client-go, so tests use a fake dynamic client, envtest, or a kind cluster in CI.
  2. **Report rendering:** change records in, Markdown out. The reference golden comments in the predecessor reference-actions repo (`tests/golden/{flate,live-generic,live-fixture}`) are the oracle for content and layout.
- **Ported cases.** The reference's 51 Python unittest cases (cluster diff, capacity, golden comments) are ported as Go table tests where the behaviour is kept.
- **Integration.** A fixture GitOps repo (base and head commits) for offline mode. A kind cluster with Flux, seeded with the base, for live mode: live diff, capacity, rollouts and RBAC-denied paths.
- **Secret canary tests.** Changed 2026-12-08 by the project: redactor removed. Fixtures with Secret objects and SOPS values assert that no secret value appears in any output. Credential-like strings in plain manifests are no longer redacted or tested. This includes the Secret identity call and its failure paths (SR-13).
- **End of each slice:** `go test -race -count=1 ./...`, vet and lint.

## Out of Scope

- The write-denied admission probe.
- Posting the GitHub comment (the caller does it).
- Cluster authentication and connectivity (the caller does it).
- Secrets as rendered inputs. SOPS decryption is not required: fluxplan supplies placeholder inputs for missing `substituteFrom` Secrets and ConfigMaps (see "Placeholder inputs").
- Importing flate as a Go library (it is AGPL-3.0, so it is only run as a separate process).
- Migrating live-consumer and offline-consumer workflows (separate follow-up work after the first release).

## Further Notes

### Reference material

- Reference implementation: branch of the predecessor reference-actions repository (behaviour and comment layout oracle).

### Decisions on the open questions (project, 2026-12-08 02:06)

All open questions are closed.

- **O1. Unreachable cluster in `live` or `auto` mode.** (Changed 2026-12-08 by the project: explicit live fails instead of falling back.) Decided: in `auto`, fall back to an offline report with a clear warning, not a failure. In explicit `--mode live`, fail the run with exit code 1 and `live-status=failed`. The warning is at the top of the comment, and the `live-status` output lets callers choose to fail. A cluster that is reached but forbids the live read is reported as a live-section failure, not as a fallback. See "Modes".
- **O2. PDB allowing zero disruptions.** Decided: accept. It is a drain-safety warning. See "Rollout impact".
- **O3. Kubeconfig location for the container action.** Decided: accept. The kubeconfig lives outside the rendered tree, under `/github/home` or `/github/runner_temp`. See "Cluster access and auth".
- **O4. Client-side-apply HelmReleases.** Decided: accept the approximate live diff, clearly marked approximate. See "Rendering and engines".
- **O5. Secrets listed by name and action.** Decided: accept. See "Rendering and engines".

### Security review fixes (project, 2026-12-08 02:06)

All seven fixes from the [security review of 2026-12-08](security-review/2026-12-08-fluxplan.md) are applied as written: SR-1 render sandbox, SR-2 dry-run-only client wrapper, SR-3 renderer egress and environment, SR-4 Markdown escaping, SR-5 redaction limits (Changed 2026-12-08 by the project: redactor removed), SR-6 signature verification, SR-7 AGPL source pointer.

### Decisions on the ground-truth and contrarian findings (project, 2026-12-08)

- **D1. flate only, no flux binary.** Decided, on the condition that a side-by-side render on offline consumer fixture matches. It matched, with one input requirement (see "Rendering and engines", "Renderer decision"). Reports: [ground-truth](ground-truth/2026-12-08-fluxplan.md), [contrarian](contrarian/2026-12-08-fluxplan.md).
- **D2a. Secrets from flate.** Secrets are compared from the flate render, run with `--skip-kinds=CustomResourceDefinition`, reduced to identity plus a hash. See "Secrets are listed by name and action only". (Superseded by D3a: `changed` detection and the keyed HMAC are dropped.)
- **D2b. Sandbox field list.** The sandbox check lists the full set of fields it checks. See "Render sandbox against file escapes". (Superseded by D3c: the checker is optional and later.)
- **D2c. Comment limit in UTF-8 bytes.** See "Report and comment", "Size".
- **D2d. Retention wording.** The 14-day artifact retention lived in the closed consumer workflows, not in the reference actions. See "Redaction limits".
- **D2e. Live consumer fails on fallback.** The live-consumer workflow fails when `live-status` is `fallback` or `failed`. See "Consumers" and "Modes".

### Defaults added in revision 3 (confirmed by the project, revision 4)

- **Placeholder inputs.** flate treats SOPS-encrypted keys as missing, so a Kustomization whose `postBuild.substituteFrom` names a SOPS Secret is blocked (the offline consumer fixture's `components` Kustomization). fluxplan generates a placeholder `--supply` file outside the tree for each such reference, using the keys found in the tree's Secret document and the value `placeholder`. See "Rendering and engines".
- **Comment budget.** 60,000 bytes (a safety margin under 65,536).

### Decisions on the revision 3 findings (project, 2026-12-08, revision 4)

- **D3a. Secrets: created and deleted only.** fluxplan reports only `created` and `deleted` Secrets, by identity (kind, namespace, name, owning Flux object, action). `changed` detection and the keyed HMAC are dropped. fluxplan never needs Secret contents. Secret value changes are never shown. Reports: [security review, revision 3](security-review/2026-12-08-fluxplan-revision-3.md), [contrarian, revision 3](contrarian/2026-12-08-fluxplan-revision-3.md). See "Secrets: created and deleted only".
- **D3b. SR-11 fix applied, and SR-10 and SR-12.** The placeholder `--supply` file is written with a YAML encoder and its key names are validated. No flate call passes a skip list that includes Secrets, and flate runs without a render cache, which is removed at exit if it exists. See "Placeholder inputs" and "Secrets: created and deleted only".
- **D3c. Sandbox: canary suite first.** The escape-test canary suite (the seven forms) is the primary regression control. It runs in CI on every flate bump that Renovate opens. The custom sandbox checker is optional and later, not in the first slices. See "File-escape control".
- **D3d. Defaults kept.** Placeholder Secrets for unreadable `substituteFrom` Secrets, and the 60,000-byte UTF-8 comment budget. The per-run hash goes away with D3a.

### Leftover fixes from the revision 4 re-runs (project, 2026-12-08)

- **D4a. GT-48.** Placeholder key names use the Kubernetes key rule `[-._a-zA-Z0-9]+`. See "Placeholder file safety".
- **D4b. SR-13.** The stderr of the `flate build --only-kinds=Secret` identity call is discarded (Changed 2026-12-08 by the project: redactor removed), parser errors show only the document index and kind, and a canary test covers it. See "Secrets: created and deleted only".

### Kustomization live drift (project, 2026-12-23)

After a successful dry run, kustomize-controller can take over fields owned by
`kubectl` (Apply and Update), `before-first-apply` (Update), and its own
Update manager. The live comparison accounts for these fields locally using
the live managed fields and the head render. It shows removals of fields absent
from Git that only those managers own. Fluxplan does not write to the cluster
to model the takeover. HelmRelease objects use their existing comparison.
