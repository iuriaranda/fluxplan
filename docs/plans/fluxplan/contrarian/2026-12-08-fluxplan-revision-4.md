# Contrarian review: fluxplan PRD, revision 4 (2026-12-08)

**Verdict:** BUILD
**Plan:** [PRD.md](../PRD.md) at `16589e0`. Previous reviews: [2026-12-08-fluxplan.md](2026-12-08-fluxplan.md) (SIMPLIFY), [revision 3](2026-12-08-fluxplan-revision-3.md) (SIMPLIFY). Inputs: [security review, revision 4](../security-review/2026-12-08-fluxplan-revision-4.md) (PASS, SR-13 low open), [ground-truth, revision 4](../ground-truth/2026-12-08-fluxplan-revision-4.md) (GT-48 mismatch).
**Method:** necessity re-derived from the clones and from local flate runs. No PRD change is applied.

## What the previous SIMPLIFY asked for, and what happened

| Earlier point | Revision 4 |
| --- | --- |
| Replace the static sandbox checker with a canary suite | done (D3c): canary suite is primary, checker optional and later |
| Reduce Secret `changed` to identity and `created`/`deleted` | done (D3a): `changed` and the keyed HMAC are dropped |
| Say that Secrets behind a placeholder cannot show value changes | done: the caveat is in "Secrets: created and deleted only" |

## 1. Necessity

Unchanged: no existing tool gives one report with live diff, capacity and rollout impact. flate's diff is offline only, `flux diff` has no structured output, and konflate is an AGPL server. **No KILL.**

## 2. Simplest path, third pass

| | PRD proposal | Cheaper alternative | Delta needed? |
| --- | --- | --- | --- |
| Secret identities (created/deleted) | Extra `flate build --only-kinds=Secret` run for base and head, streamed and reduced to identity | In live mode, the Flux inventories list applied objects by identity, including Secrets (kustomize-controller `api/v1/inventory_types.go:27-33`), and the head render already exists. For offline mode, the base-branch comparison needs the base render | Partly. The extra run is needed for the offline base and head comparison. In live mode, inventory plus head identity still needs the head identity. A scan of the Git tree for `kind: Secret` would miss chart-generated Secrets, so it is not equivalent |
| File escapes | Canary suite in CI on every flate bump | none cheaper | yes |
| Placeholder inputs | Generated `--supply` file | none cheaper; the offline consumer fixture needs it | yes |

The extra identity run is small: one more flate process per side, and its output is filtered by flate to Secret documents. It is justified by the requirement to list created and deleted Secrets, including those a chart generates.

## 3. Complexity budget

| New subsystem | Justification in PRD | Status |
| --- | --- | --- |
| Repo, image, releases, container action, cosign, Renovate | Pinned and verifiable binaries | justified |
| One renderer (flate) | D1, measured parity | justified |
| Escape-test canary suite | D3c | justified |
| Custom sandbox checker | optional, later | not in first slices |
| Secret identity run | D3a | justified, with SR-13 residual |
| Placeholder `--supply` generator | the offline consumer fixture | justified; key pattern too strict (GT-48) |
| Native live diff, validation, capacity, rollout analysis, fallback modes | goals | justified |

## 4. Simulated reviewer objection

"You removed the Secret comparison, good. But you still run flate a second time just to learn which Secrets exist, and that run still prints their values into a pipe. Is one more process and one more place where values pass through worth a list of created and deleted Secret names?"

Answer from the sources: yes, if created and deleted Secrets must include chart-generated ones. The inventories and the Git tree do not give both sides in offline mode.

## Proposed fixes (not applied)

1. **GT-48:** widen the placeholder key pattern to the Kubernetes rule `[-._a-zA-Z0-9]+`.
2. **SR-13:** discard or redact the identity call's stderr, and make parser errors report only the document index and kind.
3. No simplification is proposed.

## Addendum (2026-12-08, after the project's leftover decisions)

Both proposed fixes are applied in the PRD (D4a, D4b). The verdict stays BUILD. Not a full re-run.
