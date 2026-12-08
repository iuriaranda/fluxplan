# fluxplan
Go tool that validates Flux GitOps PR changes and reports one live diff, capacity and rollout-impact report

## Status

fluxplan runs `flate test` against a GitOps checkout and reports whether
rendering passed. With a base revision, it also reports the offline rendered diff.
It runs flate as a separate executable with an allowlisted environment and
enables egress restrictions by default in GitHub Actions.

## Usage

Build with `go build ./cmd/fluxplan` and install flate on your PATH, or choose
its executable with `--flate`. Run `./fluxplan --path ./gitops --base main --output-dir ./reports`
to check a checkout. Run `./fluxplan version` to print the version.

Flags override environment variables, which override defaults.

| Flag | Environment variable | Default |
| --- | --- | --- |
| `--path` | `FLUXPLAN_PATH` | Current directory |
| `--base` | `FLUXPLAN_BASE` | Empty (skip the rendered diff) |
| `--max-comment-bytes` | `FLUXPLAN_MAX_COMMENT_BYTES` | 60000 (positive integer) |
| `--report-url` | `FLUXPLAN_REPORT_URL` | Empty (refer to the workflow artifact by filename) |
| `--full` | `FLUXPLAN_FULL` | False |
| `-o`, `--output` | `FLUXPLAN_OUTPUT` | `markdown` |
| `--output-dir` | `FLUXPLAN_OUTPUT_DIR` | Current directory |
| `--flate` | `FLUXPLAN_FLATE` | `flate` on PATH |
| `--restrict-egress` | `FLUXPLAN_RESTRICT_EGRESS` | True when `GITHUB_ACTIONS=true` |

The output directory contains `comment.md`, `report-full.md`, and
`changes.json`. Standard output prints `comment.md` by default. Use `--full`
for `report-full.md` or `-o json` for `changes.json`. JSON output takes
precedence when both options are set. When rendering fails, both Markdown
reports start with the failure and its reason.

The comment budget counts UTF-8 bytes. fluxplan shortens individual diffs,
then omits diff bodies or the Details section as needed. The summary table,
warnings, and live checks are always included. If the summary alone exceeds
the budget, `comment.md` contains the complete summary and a notice and can
exceed the budget. Long rendering logs keep their first and last lines in `comment.md`, with a marker for the omitted lines.
`report-full.md` keeps every diff and the full rendering log. Pass the URL of
the uploaded report artifact with `--report-url` to link to it from truncation
notices.

Markdown reports strip ANSI escapes and invisible control and format
characters (bidi, zero-width, soft hyphen, tag characters, line and paragraph
separators) from pull-request text. Text that could become Markdown, a link,
or a mention is shown as inline code. Collapsible headings use escaped HTML
text. YAML and renderer logs use fences longer than any backtick run in their
content.

`changes.json` is raw, unescaped data from the pull request. It keeps control
characters such as the C1 character U+009B (the 8-bit CSI), so escape it
before you show it anywhere.

Exit code `0` means success. Exit code `1` means rendering failed or flate's
diff output was unreadable. Exit code `2` means a usage, renderer startup,
or output error.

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
a Secret or rollout lookup failed while the rest of the report completed, and `failed`
means the render check or offline diff failed. Both `ok` and `partial` exit
with code 0. A `failed` report exits with code 1.

The base copy is capped at 512 MiB of regular file data and 100,000 archive
entries. Exceeding either cap produces a Secret listing warning.

fluxplan handles SIGINT and SIGTERM during rendering only to clean up. It
cancels its flate and git child processes, removes its temporary base copy
and placeholder supply directories, and exits with code 130 or 143,
respectively, without writing reports. Signals before the first temporary
directory exists use the default behaviour.

Before creating either temporary directory, fluxplan removes
`fluxplan-base-*` and `fluxplan-placeholder-*` directories directly under
the temporary root whose modification time is older than one hour. It only
removes directories owned by the current user.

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
to the workload's namespace. An empty `namespaceSelector` matches all
namespaces, and non-empty selectors require live namespace labels and are
skipped offline. The report also flags suspended Flux owners and
reconcile-disabled workloads.

Each workload gets at most one warning per kind. Readiness and PVC warnings
list up to three names, and host port warnings list up to five ports, with
a count when more items are affected. Rollout warnings never fail the run.

Fluxplan runs one extra
`flate build --only-kinds=PersistentVolumeClaim,Kustomization,HelmRelease`
against the head checkout when a workload is new or its pod template changed.
Replica-only and deletion-only diffs skip that lookup. If the lookup fails,
the report is partial and checks that only use the diff still run.

Workloads with warnings appear first. The posted comment lists up to 20
workloads and drops entries from the end to fit `--max-comment-bytes`, keeping
the summary counts and an omission note. The full report and JSON list up to
200 workloads. Summary counts cover all findings.

## Placeholder inputs

When flate reports a missing `postBuild.substituteFrom` Secret or ConfigMap,
fluxplan looks for the referenced document in the head render tree and, with
`--base`, also checks the base revision. Only documents with a top-level `sops`
mapping are eligible. For each kind and name, fluxplan prefers a document
whose namespace exactly matches the reference and falls back to a document
without a namespace. Within either match, the first document in sorted file
order wins. Fluxplan reads only the key names and supplies the value
`placeholder` for each key, combining keys found on both sides. Keys must
contain 1–253 characters from `[-._a-zA-Z0-9]`, and the key `.` and keys
starting with `..` are invalid. An invalid key or an unresolved input fails
the render check.

fluxplan writes the supply file outside the render tree and Git checkout and
removes it when the run ends. The reports list the placeholder references.
Values behind placeholders and changes to those values are not shown.

## Redaction

fluxplan redacts SOPS `ENC[...]` values, age encrypted blocks and private
keys, PEM private key blocks, and credential-like key/value pairs. It matches
credential keys by case-insensitive suffixes such as `password`, `token`,
and `api_key`, including the final part of namespaced keys such as
`vault.example.com/api-key`. Redaction covers YAML block scalar bodies,
including escaped multiline text, and string and number items in credential
arrays. Booleans such as `automountServiceAccountToken: true` stay visible.
For environment entries, a credential-like `name` hides its `value` and
leaves `valueFrom` visible. URL passwords are redacted while usernames and
hosts stay visible. Redaction applies to the comment, the full report,
`changes.json`, stdout, and stderr, including renderer failure logs.

Repeat `--redact-key PATTERN` to add RE2 key suffix patterns, or set
`FLUXPLAN_REDACT_KEYS` to one pattern per line. Surrounding whitespace is
trimmed, including carriage returns in CRLF lines, and blank lines are
ignored. If you supply the flag, its patterns replace the environment list.
Both options extend the built-in suffixes.

Redaction is best effort for plaintext credentials outside Secret objects,
including those in ConfigMaps, container arguments, and environment variables.
A credential under a harmless-looking key can still appear. Keep workflow
artifact retention short, for example 14 days.

## flate version

fluxplan runs flate as a separate program. The container image will bundle the
version pinned by `FLATE_VERSION` in [the CI workflow](.github/workflows/ci.yml).
Manual users should use that same version. The [escape canary suite](test/escape)
verifies file confinement for the pinned release.

Run the suite locally with `go test -tags flate ./test/...` and flate on PATH,
or set `FLATE_BIN` to the executable.
