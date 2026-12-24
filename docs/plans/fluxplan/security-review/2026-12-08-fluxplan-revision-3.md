# Security review: fluxplan, revision 3 (2026-12-08)

**Verdict:** PASS
**Gate:** No critical or high finding is open. One new medium (SR-10) and two new lows (SR-11, SR-12) are open, each with a small PRD fix proposed below and not applied. The project decides before to-issues, which has not run.
**Previous reviews:** [2026-12-08-fluxplan.md](2026-12-08-fluxplan.md) (MITIGATE), [2026-12-08-fluxplan-revision.md](2026-12-08-fluxplan-revision.md) (PASS; SR-8 and SR-9 open).
**PRD revision reviewed:** `1a12af0` (flate only, Secrets from flate, sandbox field list, comment budget in bytes, caller fails on fallback).
**Clones:** home-operations/flate@618e44b (v0.8.2), fluxcd/flux2@23dcfe9 (v2.10.1), kubernetes-sigs/kustomize@168971a (kustomize/v5.7.1), fluxcd/helm-controller@1146382, actions/runner@34c96b7, the live consumer fixture (shallow clone), the offline consumer fixture (shallow clone). Runtime checks used flate 0.8.2 on throwaway fixtures under `/tmp`, local only.

## Summary

Dropping the flux binary removes one renderer, one trust boundary and the SR-3 source-URL comparison. It also leaves flate as the only code that reads the pull request's files. flate 0.8.2 blocked every file-escape form in a canary run. The part that adds risk is the Secret decision: to compare Secrets, fluxplan now makes flate render them, and flate then holds plain Secret values in its output, its diff and its on-disk cache. The PRD covers the comparison itself well (reduce at once, keyed in-memory hash, pipe not file). It does not say which flate commands get the Secret-including skip list, and `flate diff` leaks plain Secret diffs when it does (SR-10).

## Trust boundaries

| Boundary | Crosses | Assets | Control | Verified |
| --- | --- | --- | --- | --- |
| PR content → flate | kustomize paths, symlinks, generator files, patches, source URLs | files readable by the job, runner network reach | flate tree confinement; SR-1/SR-8 sandbox check as a second layer; SR-3 `--restrict-egress`, scrubbed environment | flate `internal/engine/tree/tree.go:18` (`path escapes tree`). Plugins and helm inflation are off: `internal/engine/kustomize/krusty/build.go:37-38` (`DisabledPluginConfig()`, built-ins only). Kustomize's own `LoadRestrictionsNone` is set at `:37`, so confinement rests on the tree filesystem. Canary run (below) |
| flate output → fluxplan memory | rendered Secrets with plain values | Secret values | reduce at once to identity plus keyed in-memory hash; pipe, not file | PRD "Secrets are listed by name and action only". `flate build --skip-kinds=CustomResourceDefinition` emits plain Secret values (fixture) |
| flate → disk | render cache | Secret values | cache outside workspace and artifacts, never uploaded | `--cache-dir` stores `kustomize-render` entries that contain plain Secret values, with or without the Secret skip (fixture). See SR-12 |
| fluxplan → live cluster | dry-run apply of rendered objects | cluster state | SR-2 dry-run-only client wrapper; caller RBAC and admission policy | unchanged from revision 2 |
| fluxplan → public outputs | comment, artifact, JSON, logs | Secret values, PR-controlled text | SR-4 escaping; SR-5 redaction limits; identity and action only | `flate diff -o json --skip-kinds=CustomResourceDefinition` contains plain Secret values (fixture). See SR-10 |
| registry → CI job | image with bundled flate | binary integrity | digest pin, cosign, SR-6, SR-7 | unchanged |
| live → offline fallback | mode decision | completeness | warning, `live-status`, live-consumer workflow fails on `fallback` (SR-9) | PRD "Caller guidance" |

Canary run on flate 0.8.2 (all exit 1, no canary content in output): relative `../` resource, symlink to an outside file, `configMapGenerator` `envs`, `configMapGenerator` `files`, `patches[].path`, `replacements[].path`, component referencing an outside file.

## Findings

### SR-1 high — flux renders files outside the checkout
- **Status:** fixed in PRD, now moot for the renderer. The flux binary is gone. flate refuses all seven tested escape forms. The sandbox check stays as a second layer.

### SR-2 medium — objects sent to the cluster are not checked
- **Status:** fixed in PRD.

### SR-3 medium — renderers fetch sources named by the pull request
- **Status:** fixed in PRD, narrower. flux and its source-URL comparison are gone. Residual (stated in the PRD): flate's guard does not cover SSH git or a configured proxy, and a public source named by the PR is still fetched.

### SR-4 medium, SR-5 low, SR-6 low, SR-7 low
- **Status:** fixed in PRD. SR-5 now also fixes the retention wording (D2d). SR-7 now covers one bundled binary.

### SR-8 low — sandbox check specified by outcome, not coverage
- **Status:** fixed in PRD. The PRD lists the fields, resolves symlinks, rejects unknown file-reference fields and adds a unit test over the kustomize `Kustomization` type. Checked against kustomize `api/types/kustomization.go`, `kvpairsources.go:23,30,35`, `patch.go:14`, `replacementfield.go:8`, `helmchartargs.go:23,34,64,69`, `api/krusty/kustomizer.go:79-80`. No file-reference field is missing from the PRD list.

### SR-9 low — live-to-offline fallback can hide a missing live check
- **Status:** fixed in PRD (D2e). The live-consumer workflow fails when `live-status` is `fallback`. Residual: someone who can break the cluster path can fail the live-consumer check (availability only).

### SR-10 medium — `flate diff` with Secrets included prints plain Secret diffs
- **Where:** "Secrets are listed by name and action only": "fluxplan runs flate with `--skip-kinds=CustomResourceDefinition`", together with "the offline rendered diff against the base branch (`flate diff -o json`)".
- **Threat:** The PRD does not say which flate commands get the override. If `flate diff` gets it, the JSON, the human and the GitHub outputs contain the changed Secret's plain values (fixture: `-password: …` and `+password: …` lines, and four matches for the canary in `-o json`). fluxplan could then put them in the comment, the full report, the artifact or logs. Redaction (SR-5) is best effort and would be the only barrier. With flate's default skip list the same diff contains none.
- **Fix:** Add to the PRD: the Secret-including skip list is passed only to the `flate build` call whose output goes straight into the Secret reducer. `flate diff` and `flate test` keep flate's default skip list. A test with a canary Secret asserts the canary appears in no output.
- **Status:** open (medium). Not applied.

### SR-11 low — placeholder inputs can mask a real change and are written from PR-controlled names
- **Where:** "Placeholder inputs (default, new)".
- **Threat:** The temporary `--supply` file takes key names from a Secret document in the pull request. A key name with YAML or newline content could change the file's structure if it is built by string templating. Also, every placeholder gives the same value on both sides, so a real change to a substituted value that lands in a non-Secret object (for example a hostname) is invisible. The PRD says the report lists the placeholders, which covers visibility but not the masking.
- **Fix:** Build the file with a YAML encoder, validate key names against `[A-Za-z_][A-Za-z0-9_]*`, and state in the report that changes to values behind a placeholder are not shown.
- **Status:** open (low). Not applied.

### SR-12 low — flate's render cache holds plain Secret values
- **Where:** "Reduced at once": "The flate cache directory is outside the workspace and artifact paths and is never uploaded".
- **Threat:** `--cache-dir` stores `kustomize-render` entries (flate `internal/cli/common.go:130`, "Store fetched sources and renders"). A fixture run showed plain Secret values in a cache blob, even with flate's default Secret skip. A cache saved with `actions/cache` or left on a shared runner exposes them. The values are mostly already in the repository, but substituted values are not.
- **Fix:** By default run flate without `--cache-dir`, or with one under the runner temp directory that fluxplan removes at exit. Add to the docs that this directory must not go into `actions/cache`.
- **Status:** open (low). Not applied.

## Not applicable

- Identity and acting-as-caller: fluxplan has no users of its own.
- Tenant isolation: single-owner repos and clusters.
- Personal data: none processed.
- Prompt injection into agents: fluxplan does not call an LLM.

## Notes for ground-truth

- GT-17 and GT-18 of the first ground-truth report are the reason for the Secret decision. This revision keeps them correct: flate keeps plain values and ciphertext, and skips Secrets by default.
- The PRD counts 77 extra objects on the offline consumer fixture as HelmRelease output. Of these, 4 (cert-manager hooks) lack the helm-controller label and are identified by their `helm.sh/hook` annotation.
