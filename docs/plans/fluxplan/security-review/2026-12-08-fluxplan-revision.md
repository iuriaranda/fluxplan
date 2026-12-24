# Security review: fluxplan, revision 2 (2026-12-08)

**Verdict:** PASS
**Gate:** No critical or high finding is open. Issues are still not published: ground-truth and contrarian run next, per the plan workflow.
**Previous review:** [2026-12-08-fluxplan.md](2026-12-08-fluxplan.md) (MITIGATE, SR-1 to SR-7 open). The project decided on 2026-12-08 at 02:06 to apply all seven fixes as written.
**Clones:** predecessor reference-actions (shallow clone) (reference), home-operations/flate@618e44b (v0.8.2), fluxcd/flux2@23dcfe9 (v2.10.1), fluxcd/pkg@3a999db, helm-controller (default branch, shallow), the live consumer fixture (shallow clone).

## Summary

The revised PRD records the project's decisions: all seven security fixes, and the closed questions O1 to O5. Each of SR-1 to SR-7 now has a matching decision in the PRD. The revision adds one new behaviour with a security angle: when the cluster is unreachable, a live or auto run falls back to an offline report (O1). The PRD makes the fallback visible at the top of the comment and in a `live-status` output, so it is not silent. No new critical, high or medium finding. Two low findings remain, both about how completely a control is specified.

## Trust boundaries

| Boundary | Crosses | Assets | Control | Verified |
| --- | --- | --- | --- | --- |
| PR content → renderers | kustomize paths, symlinks, generator files, source URLs | files readable by the job, runner network reach | SR-1 render sandbox check; SR-3 flate `--restrict-egress`, scrubbed child environment, warning on new remote sources | flate tree confinement exists (flate `internal/engine/tree/tree.go:18`, "path escapes tree"). flux build read outside the checkout in the earlier canary test. flate `--restrict-egress`: `internal/cli/common.go:114` |
| fluxplan → live cluster | dry-run apply of rendered objects | cluster state | SR-2 one dry-run-only client wrapper; caller RBAC and admission policy | The live consumer fixture CI role has no Secrets, delete, bind or escalate. Policy requires `request.dryRun == true` |
| fluxplan → public outputs | comment, artifact, JSON, logs | secret values, PR-controlled text | SR-4 Markdown escaping; SR-5 redaction limits; Secrets listed by name and action only | Reference `redact_text`, `split_skipped` |
| registry → CI job | image with bundled flux and flate | binary integrity | digest pin, cosign signature, SR-6 verification docs and provenance, SR-7 AGPL source pointer | Digest pinning supported in `runs.image` |
| live → offline fallback | mode decision | completeness of the check | prominent warning, `live-status` output | PRD "Modes" |

## Findings

### SR-1 high — flux renders files outside the checkout into the report

- **Where:** "Render sandbox against file escapes (SR-1, project decision 2026-12-08)".
- **Status:** fixed in PRD. The sandbox check rejects paths, symlinks and local sources outside the repository root before flux runs, for the head and base trees, with canary tests.

### SR-2 medium — objects sent to the cluster are not checked before the request

- **Where:** "One dry-run-only client wrapper (SR-2, project decision 2026-12-08)".
- **Status:** fixed in PRD.

### SR-3 medium — renderers fetch sources named by the pull request

- **Where:** "Renderer egress and environment (SR-3, project decision 2026-12-08)".
- **Status:** fixed in PRD. Residual, stated in the PRD: the flate guard does not cover SSH git or a configured proxy, and flux relies on the warning for new or changed remote sources.

### SR-4 medium — untrusted text rendered as Markdown

- **Where:** "Untrusted text is escaped (SR-4, project decision 2026-12-08)".
- **Status:** fixed in PRD.

### SR-5 low — pattern-based redaction

- **Where:** "Redaction limits (SR-5, project decision 2026-12-08)".
- **Status:** fixed in PRD.

### SR-6 low — image signature not verified by consumers

- **Where:** "Signature verification (SR-6, project decision 2026-12-08)".
- **Status:** fixed in PRD.

### SR-7 low — AGPL-3.0 flate bundled in the image

- **Where:** Distribution, AGPL notice pinned to the bundled version, license text included.
- **Status:** fixed in PRD.

### SR-8 low — the render sandbox check is specified by outcome, not by coverage

- **Where:** "Render sandbox against file escapes (SR-1 …)": "rejects the run as a render error if any kustomization in the tree references a path outside the repository root, if a symlink resolves outside it, or if any source uses a local path outside the root."
- **Threat:** Kustomize reads files through many fields: `resources`, `components`, `bases`, `patches[].path`, `configMapGenerator`/`secretGenerator` `files` and `envs`, `generators`, `replacements[].path`, `openapi.path`, `helmCharts`, and CRDs. A checker that misses one field lets a pull request read a file outside the checkout through it. The earlier canary test showed `configMapGenerator` envs escaping. Also, flux may write generated files into the build directory, so the check must run on the copy that flux builds.
- **Fix:** Add one sentence: the sandbox check parses every kustomization file and inspects every field that names a file or directory, resolves symlinks, and rejects unknown file-reference fields rather than ignoring them. Name the field list in the implementation issue, with one canary test per field.
- **Status:** open (low)

### SR-9 low — a live-to-offline fallback can hide a missing live check

- **Where:** "Unreachable cluster falls back to offline (O1, project decision 2026-12-08)".
- **Threat:** A live job whose cluster path is broken (for example a connectivity outage or a misconfigured kubeconfig path) still produces a green offline report. A reviewer who does not read the top warning, and a caller that does not check `live-status`, may treat it as a full live check. Someone who can break the cluster path can suppress the live sections.
- **Fix:** None required beyond the PRD: the warning is prominent and the output exists. Recommend that the live-consumer caller workflow fails, or at least annotates, when `live-status` is `fallback`. Record this as caller guidance in the docs.
- **Status:** open (low)

## Not applicable

- Identity and acting-as-caller: fluxplan has no users of its own.
- Tenant isolation: single-owner repos and clusters.
- Personal data: none processed.
- Prompt injection into agents: fluxplan does not call an LLM.

## Notes for ground-truth

- O5 says a changed Secret can be detected "if the renderers leave out Secret content". Whether flux and flate keep, drop or blank Secret data in their rendered output decides whether `changed` can be reported. Check both renderers.
- The container-action mount paths (`/github/workspace`, `/github/runner_temp`, `/github/home`) come from the actions/runner source (`ContainerActionHandler.cs:193-198`).
