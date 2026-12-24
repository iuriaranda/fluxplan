# Contrarian review: fluxplan PRD, revision 3 (2026-12-08)

**Verdict:** SIMPLIFY
**Plan:** [PRD.md](../PRD.md) at `1a12af0`. Previous review: [2026-12-08-fluxplan.md](2026-12-08-fluxplan.md) (SIMPLIFY: drop the flux binary). Inputs: [ground-truth, revision 3](../ground-truth/2026-12-08-fluxplan-revision-3.md), [security review, revision 3](../security-review/2026-12-08-fluxplan-revision-3.md) (PASS, SR-10 to SR-12 open).
**Method:** necessity re-derived from the clones, konflate (`c7ab2b3`) and local renders of the live consumer fixture and the offline consumer fixture. No PRD change is applied.

## What the previous SIMPLIFY asked for, and what happened

The flux binary is gone from the PRD. The offline consumer fixture side-by-side render matched (flux 95 objects, flate 172, 0 only in flux, the 95 shared objects identical excluding Secret data). The renderer part of the earlier verdict is settled.

## 1. Necessity

Unchanged: no existing tool gives one report with live diff, capacity and rollout impact. flate diffs offline only, `flux diff` has no structured output and one object per call, konflate is an AGPL server with no live diff or capacity. **No KILL.**

## 2. Simplest path, second pass

| | PRD proposal | Cheaper existing-path alternative | Delta needed by the goal? |
| --- | --- | --- | --- |
| Escape control | Own sandbox check: copy the tree, parse every kustomization and component, check about 20 file-reference fields, resolve symlinks, reject unknown fields, with a unit test over the kustomize type (SR-1, SR-8) | flate's own confinement (flate `internal/engine/tree/tree.go:18`) plus a canary suite in fluxplan CI that runs on every flate version bump (Renovate PR) and fails if any of the 7 escape forms leaks | No. The goal does not name it. flate blocked all 7 forms on 2026-12-08, and a canary suite catches a regression at the one moment flate changes |
| Secret `changed` | Render Secrets, reduce to identity plus keyed HMAC, compare base and head (D2a) | List Secrets by identity with `created` and `deleted` only, from presence in the render and the inventory; no plain Secret values ever read | Marginal. See below |
| Placeholder inputs | Generate a `--supply` file from tree Secret keys | None cheaper. The offline consumer fixture needs it | Yes |

**The sandbox.** The PRD's reason is that "the escape rules belong to a third-party binary". That is a reason to test the binary, not to re-implement its checks. The static checker needs a field list that must follow kustomize releases (the PRD adds a test to catch drift), and it still covers only what its parser knows. Two points favour keeping something: kustomize's own load restrictor is off in flate (`internal/engine/kustomize/krusty/build.go:37`, `LoadRestrictionsNone`), so flate's tree filesystem is the only barrier; and a standalone user may bring a different flate. The first is answered by the canary suite. The second concerns manual runs on the user's own checkout, which is not the CI threat. The project asked for the field list in D2b, so this is a project decision to keep or drop.

**Secret `changed`.** What it buys on the two consumers:

- Live consumer fixture: all 9 repo Secrets are SOPS ciphertext (every value starts with `ENC[`). `changed` therefore means "the ciphertext changed", which any re-encryption causes, and cannot say whether the plaintext changed. The two chart-generated Secrets contain no repo values.
- Offline consumer fixture: 5 Secrets have values substituted from the placeholder `cluster-config`, so base and head are both `placeholder`. A real value change is invisible. `changed` can only show a key or structure change.

What it costs: the plain Secret values enter fluxplan's memory, which produced two of the three new security findings (SR-10: `flate diff` prints plain Secret diffs if the skip list is overridden; SR-12: the flate cache holds Secret values), plus the HMAC and the redaction tests. The cheaper path keeps `created` and `deleted`. A middle path keeps `changed` for values that start with `ENC[` only and drops the rest, but still needs the Secrets rendered. This is a small simplification, not a blocker.

## 3. Complexity budget

| New subsystem | Justification in PRD | Status |
| --- | --- | --- |
| Repo, image, release binaries, container action, cosign, Renovate | Pinned and verifiable binaries | justified |
| One renderer (flate) | D1 with measured parity | justified (was the first SIMPLIFY) |
| Static sandbox checker (about 20 fields, unknown-field rejection, drift test) | Third-party escape rules; second layer | **weak**: flate blocks all 7 forms; a canary suite covers regressions |
| Secret reduction with keyed HMAC | D2a | weak for the benefit (see above), and the source of SR-10 and SR-12 |
| Placeholder `--supply` generator | Needed for the offline consumer fixture | justified, with SR-11 hardening open |
| Native live diff (client-go server-side dry-run) | Per-owner apply semantics, structured records | justified |
| kubeconform library, CRD-to-JSON-Schema conversion in live mode, pinned catalog offline | Goal item 1 | justified |
| Capacity and rollout analysis | Goal items 3 and 4 | justified |
| Fallback modes with `live-status` | O1 | justified |

## 4. Simulated reviewer objection

"You said flate refuses every escape and your own test proved it. So why does fluxplan also parse every kustomization file and track kustomize's field list forever? Put the seven canaries in CI and bump flate through Renovate. And if all you can say about a Secret is that its ciphertext changed, drop `changed` and stop handling Secret values at all."

## Proposed fixes (not applied)

1. **Replace the static sandbox checker with a canary suite.** Keep the temporary copy only if a canary shows it adds protection. Add the seven forms from this report and one per field the project wants covered. Run the suite in fluxplan CI on every flate bump. If the project keeps the checker for defence in depth (D2b), mark it as optional in the first release and ship the canary suite first.
2. **Reduce D2a to identity and `created`/`deleted`**, or to `changed` for `ENC[...]` values only. This removes SR-10 and SR-12 at the root. If D2a stays, apply the SR-10 to SR-12 fixes from the security review.
3. **Say in the report that Secrets behind a placeholder cannot show value changes** , so `unchanged` is not read as "no change".
