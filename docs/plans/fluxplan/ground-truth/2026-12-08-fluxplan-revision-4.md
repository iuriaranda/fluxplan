# Ground truth: fluxplan PRD, revision 4 (2026-12-08)

**Plan:** [PRD.md](../PRD.md) at `16589e0` (branch `docs-fluxplan-prd`).
**Previous reports:** [2026-12-08-fluxplan.md](2026-12-08-fluxplan.md), [revision 3](2026-12-08-fluxplan-revision-3.md).
**Method:** sequential checks by one agent against shallow clones, official docs and local runs of flate 0.8.2 on throwaway fixtures. Not independent subagent reviews.

**Clones** (under `.agents_source/`, git-ignored): flate `618e44b` (v0.8.2), flux2 `23dcfe9`, kustomize-controller `9ed68b7`, helm-controller `1146382`, kustomize `168971a`, kubeconform `0563200`, runner `34c96b7`, cosign `7e6aad1`, the offline consumer fixture, the live consumer fixture.

## Summary

- **MISMATCH: 1.** GT-48: the placeholder key pattern is stricter than Kubernetes allows.
- **UNCERTAIN: 1.** GT-30 (GitHub comment limit), unchanged and already worded safely in the PRD.
- **VERIFIED: 8 new or changed claims** (GT-49 to GT-56).

## New and changed claims

| ID | Verdict | Claim (PRD section) | Evidence |
| --- | --- | --- | --- |
| GT-48 | **MISMATCH** | Placeholder key names are validated against `[A-Za-z_][A-Za-z0-9_]*` ("Placeholder file safety") | Kubernetes allows ConfigMap and Secret keys made of alphanumerics, `-`, `_` or `.` (`[-._a-zA-Z0-9]+`): https://kubernetes.io/docs/concepts/configuration/configmap/ ("Each key under the `data` or the `binaryData` field must consist of alphanumeric characters, `-`, `_` or `.`"); kubernetes/apimachinery `pkg/util/validation/validation.go` (`configMapKeyFmt`). The PRD pattern rejects `-`, `.` and a leading digit. the offline consumer fixture `cluster-config` Secret keys (`CLOUDFLARE_API_TOKEN`, `MOSQUITTO_USERNAME`, `MOSQUITTO_PASSWORD`, `MOSQUITTO_PASSWD_FILE`, `VPN_CLIENT_ID`, `VPN_CLIENT_SECRET`) all match, so the offline consumer fixture works today. A valid key such as `my-key` or `app.conf` would turn into a render error |
| GT-49 | VERIFIED | `flate build --only-kinds=Secret` removes `Secret` from the skip list and emits only Secret documents | flate `internal/cli/build.go:21` (flag), `:57-58` (skip list adjusted when `--only-kinds` is set), `:107-109` (output filter). `flate build --help` lists `--only-kinds`. Fixture run: exit 0, only `kind: Secret` documents |
| GT-50 | VERIFIED | `--only-kinds` exists only on `flate build` | present in `flate build --help`; absent from `flate diff --help` and `flate test --help` (0 matches each) |
| GT-51 | VERIFIED | The identity call still emits Secret values | fixture: `flate build --only-kinds=Secret -o json` contains `stringData` with the plain canary (2 matches). See security review SR-13 |
| GT-52 | VERIFIED | Flux inventories list applied objects by identity, including kind, and carry no content | kustomize-controller `api/v1/inventory_types.go:27-33`; helm-controller `api/v2/inventory_types.go:36-43`; both use `ID` in the form `<namespace>_<name>_<group>_<kind>` |
| GT-53 | VERIFIED | The reference left Secret deletions out of its inventory comparison because Secrets cannot be read or dry-run, not because the inventory lacks them | the predecessor reference-actions repo ("Secret and RBAC kinds are not returned. They cannot be read or dry-run by this identity") |
| GT-54 | VERIFIED | Without `--cache-dir`, flate stores no render cache | `--cache-dir` has an empty default (`flate build --help`). Runs: no flate cache directory appeared under `~/.cache` or `/tmp` after `flate build` on the fixture and on the offline consumer fixture |
| GT-55 | VERIFIED | flate refuses the seven file-escape forms | flate `internal/engine/tree/tree.go:18`; canary run of 2026-12-08 (relative `../`, symlink, generator `envs`, generator `files`, `patches[].path`, `replacements[].path`, component with outside resource): all exit 1, no leak |
| GT-56 | VERIFIED | flate renders Kustomizations and HelmReleases, so it is the only renderer | flate `README.md:65`; the live consumer fixture and the offline consumer fixture side-by-side renders (revision 3 report, GT-42, GT-43) |
| GT-30 | UNCERTAIN | GitHub comment limit of 65,536 | unchanged from revision 3; the PRD counts UTF-8 bytes with a 60,000-byte budget |

Unchanged and not re-run: all earlier VERIFIED claims that the PRD still makes (revision 3 report).

## Proposed fixes (not applied)

1. **GT-48:** use the Kubernetes key rule instead of the SR-11 pattern: `[-._a-zA-Z0-9]+`, and reject `.`, `..` and keys starting with `..`, as Kubernetes does. It keeps the security goal (no YAML structure characters such as `:`, `#`, newline or quotes) and accepts every valid key. Alternative: keep the strict pattern and document that keys with `-` or `.` are a render error.
2. **GT-30:** nothing required.

## Addendum (2026-12-08, after the project's leftover decisions)

GT-48 is fixed in the PRD (D4a): placeholder keys use the Kubernetes rule `[-._a-zA-Z0-9]+`, not `.` or `..`, not starting with `..`, at most 253 characters. The 253 limit comes from `DNS1123SubdomainMaxLength` in the `IsConfigMapKey` function of kubernetes/apimachinery `pkg/util/validation/validation.go` (the same file the report cites). GT-48 verdict: fixed. Not a full re-run.
