# Security review: fluxplan, revision 4 (2026-12-08)

**Verdict:** PASS
**Gate:** No critical or high finding is open. One new low (SR-13) is open with a proposed fix that is not applied.
**Previous reviews:** [2026-12-08-fluxplan.md](2026-12-08-fluxplan.md) (MITIGATE), [revision 2](2026-12-08-fluxplan-revision.md) (PASS), [revision 3](2026-12-08-fluxplan-revision-3.md) (PASS; SR-10 medium, SR-11 low, SR-12 low open).
**PRD revision reviewed:** `16589e0` (Secrets: created and deleted only; SR-11 fix; canary suite primary).
**Clones:** home-operations/flate@618e44b (v0.8.2), kustomize-controller@9ed68b7, helm-controller@1146382, kubernetes-sigs/kustomize@168971a, the offline consumer fixture (shallow clone), the live consumer fixture (shallow clone). Runtime checks used flate 0.8.2 on throwaway fixtures, local only.

## Summary

Revision 4 removes the reason for two of the three new findings from revision 3. There is no Secret `changed` detection, so no skip list that includes Secrets is needed, and no hash. The new design adds one separate `flate build --only-kinds=Secret` call. That call still writes whole Secret documents, values included, to its stdout pipe. The PRD's sentence "No other flate call renders Secrets" holds for `flate diff`, the main render and `flate test`, but not for this identity call. The values are discarded while streaming, so the remaining exposure is in memory and in the pipe, not in any stored or posted output (SR-13). SR-11 and SR-12 are fixed in the PRD. The canary suite replaces the custom sandbox checker as the primary escape control.

## Trust boundaries

| Boundary | Crosses | Assets | Control | Verified |
| --- | --- | --- | --- | --- |
| PR content → flate | kustomize paths, symlinks, generator files, patches, source URLs | files readable by the job, network reach | flate tree confinement; escape-test canary suite on every flate bump; `--restrict-egress`; scrubbed environment | flate `internal/engine/tree/tree.go:18`. Canary run of 2026-12-08: 7 forms blocked, no leak. Plugins off: `internal/engine/kustomize/krusty/build.go:38` |
| flate → fluxplan pipe (identity call) | whole Secret documents | Secret values | reduce while streaming to kind, namespace, name, owner | `flate build --only-kinds=Secret -o json` includes `stringData` values (fixture, 2 canary matches). See SR-13 |
| flate → disk | render cache | Secret values | no `--cache-dir`; `FLATE_CACHE_DIR` removed from child environment; cache removed at exit | flate default has no cache directory: no `flate` cache dir found after runs; `--cache-dir` is empty by default (`flate build --help`) |
| fluxplan → placeholder file | key names from a tree Secret document | file structure of `--supply` | YAML encoder; key pattern `[A-Za-z_][A-Za-z0-9_]*`; outside the tree; removed at exit | The offline consumer fixture `cluster-config` keys all match the pattern |
| fluxplan → live cluster | dry-run apply; inventory reads | cluster state | SR-2 dry-run-only wrapper; caller RBAC and admission policy | inventory lists object references only, `kustomize-controller/api/v1/inventory_types.go:27-33` (`<namespace>_<name>_<group>_<kind>`), helm-controller `api/v2/inventory_types.go:37-40` |
| fluxplan → public outputs | comment, artifact, JSON, logs | Secret values, PR text | identity and action only; SR-4, SR-5 | `flate diff` with default skip list contains no Secret canary (revision 3 test) |
| live → offline fallback | mode decision | completeness | warning, `live-status`, live-consumer workflow fails on `fallback` | unchanged |

## Findings

### SR-1 high — flux renders files outside the checkout
- **Status:** fixed in PRD. The flux binary is gone. The escape-test canary suite (seven forms) is now the primary regression control (D3c). Residual: the canary suite only covers the seven known forms and only runs when CI runs, so a new escape form in a later flate release that is not in the suite is not caught. The custom checker stays optional.

### SR-2 to SR-7
- **Status:** fixed in PRD, unchanged.

### SR-8 low — sandbox check specified by outcome, not coverage
- **Status:** closed by decision. The checker is optional and later (D3c). The field list stays in the PRD for that later work.

### SR-9 low — live-to-offline fallback can hide a missing live check
- **Status:** fixed in PRD (D2e).

### SR-10 medium — `flate diff` with Secrets included prints plain Secret diffs
- **Status:** resolved by D3a. No flate call uses a skip list that includes Secrets. `flate diff` and `flate test` keep the default skip list. The identity call is a separate `flate build --only-kinds=Secret`. The diff output never carries Secret values. What remains is the pipe of that identity call, recorded as SR-13.

### SR-11 low — placeholder inputs can mask a real change and are written from PR-controlled names
- **Status:** fixed in PRD. YAML encoder, key-name validation, file outside the tree, removed at exit, report note that values behind a placeholder are not shown.

### SR-12 low — flate's render cache holds plain Secret values
- **Status:** fixed in PRD. No `--cache-dir`, `FLATE_CACHE_DIR` removed from the child environment, cache removed at exit if set, never in `actions/cache`. Checked: no default flate cache directory.

### SR-13 low — the Secret identity call emits whole Secret documents into the pipe
- **Where:** "Secrets: created and deleted only": "a separate `flate build --only-kinds=Secret` call" and "Reduced while streaming".
- **Threat:** `flate build --only-kinds=Secret` writes complete Secret documents, with plain values and SOPS ciphertext, to stdout (fixture). fluxplan reads them from a pipe and keeps only identity fields, but the YAML or JSON parser holds each full document in memory until it is discarded. A crash dump, a debug log of child output, or an error message that quotes the document could expose values. The PRD says values are never logged or written, but does not say what happens to the child process's stderr or to parser errors that include the offending line.
- **Fix:** Add: flate's stderr for the identity call is discarded or passed through the redaction step; parser errors report only the document index and kind, never the document; a canary test runs the identity call with a canary Secret and asserts the canary is absent from all fluxplan outputs, logs and errors. Optionally, note that `--only-kinds` is an output filter and does not stop flate rendering other kinds internally (`internal/cli/build.go:107-109`).
- **Status:** open (low). Not applied.

## Not applicable

- Identity and acting-as-caller: fluxplan has no users of its own.
- Tenant isolation: single-owner repos and clusters.
- Personal data: none processed.
- Prompt injection into agents: fluxplan does not call an LLM.

## Notes for ground-truth

- The PRD says live-mode Secret `deleted` comes from the inventories of the Flux Kustomizations and HelmReleases. Check that inventory entries carry the kind, and that the reference's choice to leave Secret deletions out was about reading Secret content, not about the inventory lacking them.
- `--only-kinds` exists for `flate build` only (not for `flate diff` or `flate test`). Check that the PRD uses it only there.

## Addendum (2026-12-08, after the project's leftover decisions)

SR-13 is fixed in the PRD (D4b): stderr of the identity call is discarded or redacted, parse errors show only the document index and kind, and a canary test covers the success and failure paths. SR-13 status: fixed in PRD. The verdict stays PASS, with no open finding. Not a full re-run.
