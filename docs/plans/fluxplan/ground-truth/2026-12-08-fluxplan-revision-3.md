# Ground truth: fluxplan PRD, revision 3 (2026-12-08)

**Plan:** [PRD.md](../PRD.md) at `1a12af0` (branch `docs-fluxplan-prd`).
**Previous report:** [2026-12-08-fluxplan.md](2026-12-08-fluxplan.md) (GT-1 to GT-34).
**Method:** sequential checks by one agent against shallow clones, primary docs and local runs of flux 2.10.1 and flate 0.8.2 on a throwaway fixture repo and on read-only local clones of the live consumer fixture and the offline consumer fixture. Not independent subagent reviews.

**Clones** (under `.agents_source/`, git-ignored): flate `618e44b` (v0.8.2), flux2 `23dcfe9` (v2.10.1), fluxcd/pkg `3a999db`, helm-controller `1146382`, kustomize-controller `9ed68b7`, helm `d0eb124`, kustomize `168971a` (kustomize/v5.7.1), kubeconform `0563200`, runner `34c96b7`, cosign `7e6aad1`, konflate `c7ab2b3`.

## Summary

- **MISMATCH: 0.** The two mismatches of the first report (GT-17, GT-18) are fixed: the PRD now says flate keeps plain values and SOPS ciphertext, and that flate skips Secrets by default.
- **UNCERTAIN: 1.** GT-30 (GitHub comment limit) is unchanged. The PRD now words it as an unconfirmed limit, counts UTF-8 bytes and keeps a 60,000-byte budget.
- **VERIFIED: 14 new or changed claims**, listed below. Claims about the flux CLI (old GT-1, GT-2, GT-7, GT-21) are no longer in the PRD. Other claims from the first report are unchanged.
- **New runtime findings that affect the design** (security review SR-10, SR-12, and one PRD-visible gap): see "Findings from the runs".

## New and changed claims

| ID | Verdict | Claim (PRD section) | Evidence |
| --- | --- | --- | --- |
| GT-35 | VERIFIED | flate renders Kustomizations, HelmReleases and ResourceSets ("flate is the only external renderer binary") | flate `README.md:65`. Runs: the live consumer fixture and the offline consumer fixture (below) |
| GT-36 | VERIFIED | flate has `build`, `build hr`, `test` and `diff -o json` | `flate build --help` lists `hr`; `flate test --help`; flate `internal/engine/diff/format.go:38`; `flate diff --help` |
| GT-37 | VERIFIED | `--skip-kinds=CustomResourceDefinition` overrides flate's default skip list `Secret,CustomResourceDefinition`, so Secrets render | flate `internal/cli/common.go:115-121`; `flate build --help`. Runs: the live consumer fixture renders 9 Secrets, the offline consumer fixture 5 |
| GT-38 | VERIFIED | flate keeps plain Secret values as written and SOPS values as `ENC[...]` ciphertext | Fixture: `password: CANARY-PLAIN` and `ENC[AES256_GCM,…]` in `flate build` output. On the live consumer fixture, `ghcr-secret` renders `ENC[...]` in flate and `{"mask":"**SOPS**"}` in flux |
| GT-39 | VERIFIED | flate treats SOPS-encrypted keys as missing, which blocks a Kustomization whose `postBuild.substituteFrom` Secret is SOPS-encrypted | flate `README.md:71`. On the offline consumer fixture, `flate build` exits 1 with `Secret flux-system/cluster-config not found`, `components` blocked; `flate test` reports `blocked by flux-system/cluster-config (not found)` |
| GT-40 | VERIFIED | A `--supply` placeholder Secret fixes it | `flate build --help` (`--supply`: "Read reference-only YAML objects"). On the offline consumer fixture with a placeholder `cluster-config` Secret: exit 0, 172 objects |
| GT-41 | VERIFIED | flate refuses file references outside the tree | flate `internal/engine/tree/tree.go:18` (`ErrEscape`). Canary run, 7 forms blocked, no content leaked: relative `../` resource, symlink, generator `envs`, generator `files`, `patches[].path`, `replacements[].path`, component with an outside resource |
| GT-42 | VERIFIED | Live consumer fixture: flux 130 objects, flate 240; no non-Secret, non-CRD object only in flux; 127 extra are HelmRelease output ("Renderer decision") | `flux build kustomization flux-system --recursive --local-sources … --dry-run` against `flate build -p . --skip-kinds=Secret,CustomResourceDefinition`, compared by kind/namespace/name |
| GT-43 | VERIFIED | Offline consumer fixture: flux 95 objects, flate 172 (`--skip-kinds=` empty, with placeholder `--supply`); 0 objects only in flux apart from an empty document; the 95 shared objects are identical excluding Secret data; the 77 extra are HelmRelease output (73 with the helm-controller label, 4 cert-manager Helm hooks identified by `helm.sh/hook`) | Same commands on the offline consumer fixture (Kubernetes 1.29.4); object-by-object JSON comparison with Secret `data` and `stringData` removed: 95 shared, 0 different |
| GT-44 | VERIFIED | The sandbox field list names real kustomize fields | kustomize `api/types/kustomization.go:42-150` (`resources`, `components`, `bases`, `crds`, `configurations`, `generators`, `transformers`, `validators`, `patches`, `patchesStrategicMerge`, `patchesJson6902`, `replacements`, `configMapGenerator`, `secretGenerator`, `openapi`, `helmCharts`, `helmGlobals`, `helmChartInflationGenerator`); `kvpairsources.go:23,30,35` (`files`, `envs`, `env`); `patch.go:14`; `replacementfield.go:8`; `helmchartargs.go:23,34,64,69,113,116,117`; `api/krusty/kustomizer.go:79-80` (`openapi.path` loaded from disk); `Component` kind accepted (`kustomization_test.go:183`). The PRD list matches |
| GT-45 | VERIFIED | `--cache-dir` stores fetched sources and renders | flate `internal/cli/common.go:130`. Fixture: the cache holds a `kustomize-render` entry |
| GT-46 | VERIFIED | The reference consumer workflows used 14-day artifact retention (corrects the earlier "reference used 14 days") | a live-consumer cluster-diff workflow (`retention-days: 14`), from the closed live-consumer pull request. It is not in the predecessor reference-actions repo. The offline-consumer workflow was not re-checked here (no clone access), so it is unchecked |
| GT-47 | VERIFIED (currency) | Current versions: flate `v0.8.2`, Go `go1.27.4` | GitHub releases of home-operations/flate and https://go.dev/VERSION?m=text, observed 2026-12-08. The PRD pins no number for Go and pins flate by Renovate |
| GT-30 | UNCERTAIN | GitHub rejects comment bodies over 65,536 characters; characters or bytes is unconfirmed | The API error text "Body is too long (maximum is 65536 characters)" is quoted in GitHub's community discussion #41331 (https://github.com/orgs/community/discussions/41331) and many issues. The GitHub REST OpenAPI description (`rest-api-description`, `api.github.com.json`) has no `65536`. The PRD now treats it as unconfirmed, counts UTF-8 bytes and uses a 60,000-byte budget, so the claim no longer carries a risk |

Unchanged and not re-run: GT-3 to GT-6, GT-8 to GT-16, GT-19, GT-20, GT-22 to GT-29, GT-31 to GT-34 (see the first report). GT-5 and GT-6 now carry the SR-3 control alone, with no flux comparison.

## Findings from the runs

1. **flate alone matches flux on both consumers, with one input requirement.** On the offline consumer fixture flate fails by itself (GT-39) and needs a placeholder for a SOPS-encrypted `substituteFrom` Secret (GT-40). The PRD records this as "Placeholder inputs". the live consumer fixture needs no placeholder.
2. **`flate diff` prints plain Secret diffs when Secrets are included.** With `--skip-kinds=CustomResourceDefinition` the JSON, human and GitHub formats contain changed plain Secret values (fixture: four matches in `-o json`). With flate's default skip list there are none. Security review SR-10 covers it.
3. **flate's render cache holds plain Secret values**, with or without the Secret skip (GT-45). Security review SR-12 covers it.
4. **Substituted values differ in flate.** With a placeholder, `${VAR}` references in rendered objects become `placeholder`, where flux left `${VAR}` in place (flux output kept three `${MOSQUITTO_USERNAME}` strings, all in Secret data). On the offline consumer fixture this changed no non-Secret object.

## Proposed fixes (not applied)

1. **SR-10:** say which flate commands get the Secret-including skip list: only the `flate build` call that feeds the Secret reducer. `flate diff` and `flate test` keep the default skip list.
2. **SR-12:** run flate without `--cache-dir` by default, or with a cache under the runner temp directory that is removed at exit. Never put it in `actions/cache`.
3. **SR-11:** build the placeholder `--supply` file with a YAML encoder and validate key names.
4. **GT-30:** nothing required. The PRD is already worded safely. Optionally drop the 60,000-byte default or keep it.
5. **Retention source:** the offline-consumer PR's workflow was not re-read. Check it if the "consumer workflows used 14 days" wording must cover the offline consumer fixture as well.
