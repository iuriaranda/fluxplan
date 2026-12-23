# Live integration harness

The live harness tests fluxplan against a real API server. It creates a
[kind](https://kind.sigs.k8s.io/) cluster, installs Flux, and lets Flux
reconcile the base commit of a fixture GitOps repository. The Go tests in
`test/live` then run as a test identity that may only read and send dry-run
requests.

## What the harness sets up

- A kind cluster named `fluxplan-live`, from a node image pinned by digest in
  `scripts/live-harness-pins.sh`.
- A local OCI registry container on the kind network, also pinned by digest.
- Flux's source-controller, kustomize-controller and helm-controller, at the
  version of the pinned Flux CLI. helm-controller is there for its CRDs; no
  HelmRelease is reconciled.
- The fixture repository: `test/live/testdata/fixture/base` is committed to a
  fresh git repository, pushed to the registry with `flux push artifact` and
  the revision `main@sha1:<commit>`, and reconciled by the `apps`
  Kustomization from `test/live/testdata/sync.yaml`. It holds a Namespace, two
  ConfigMaps, a Deployment with zero replicas and a Secret that holds a
  placeholder and no credential. The head checkouts of the live tests keep all
  of them, except in the tests that delete resources, which drop some. The
  `apps` Kustomization's `status.inventory` lists all of them. After Flux is ready, the
  harness scales the Deployment to two replicas as a HorizontalPodAutoscaler
  would, so a field manager other than `kustomize-controller` owns
  `spec.replicas`. The seed also applies one ConfigMap for each of three
  HelmReleases (`test/live/testdata/helm`), as helm-controller would leave
  them: server-side apply, client-side apply, and another manager so that the
  method cannot be told.
- The test identity from `test/live/testdata/identity.yaml`: the service
  account `fluxplan-live/fluxplan-ci`. It can get, list and watch common
  resources and Flux objects, and create and patch some of them for
  server-side dry-run apply. It has no access to core Secrets. A
  ValidatingAdmissionPolicy denies every request from it that is not a dry
  run.
- `reader.kubeconfig` in the work directory, with a token for the test
  identity that expires after one hour. The token is written to a private file
  and is never printed.

The live diff tests run `fluxplan --mode live` against a head checkout that
they write, so they need flate: set `FLATE_BIN`, or put `flate` on `PATH`. The
CI job installs it.

The tests use `cluster.NewConfig`, so every request goes through fluxplan's
dry-run-only guard. One test also uses a client without the guard, to show
that the cluster itself denies a write from the test identity.

`FLUXPLAN_LIVE_KUBECONFIG` must only ever be the harness's reader file. The
test that sends writes without the guard checks this before any write. It
refuses to run unless the kubeconfig's current context is `fluxplan-ci`, its
cluster is `fluxplan-live`, its server is on loopback, and a SelfSubjectReview
returns `system:serviceaccount:fluxplan-live:fluxplan-ci`. The admission
policy lets the test identity create a SelfSubjectReview, because that only
reports the caller's identity. If a write is unexpectedly accepted, a cleanup
deletes the `written` ConfigMap through the admin kubeconfig next to the
reader file. It does so only when that admin kubeconfig names a loopback server
that is the reader's own server, and it does nothing when no write was
accepted. A `localhost` server counts as loopback only if every address it
resolves to is loopback.

## Dependency updates

Renovate opens PRs for kind, the Flux CLI, and the tags and digests of both
container images in `scripts/live-harness-pins.sh`. The `kind` job runs the harness
on each PR. When upgrading kind, check its [release notes](https://github.com/kubernetes-sigs/kind/releases)
for a pre-built node image matching the Kubernetes minor you test against. Renovate
limits node updates to 1.34. Update that rule in `renovate.json5` when
changing minors.

## Run it locally

You need Docker, git, Go, kubectl, and kind and the Flux CLI at the versions
that `bash scripts/live-harness.sh pins` prints.

```sh
kind_version=$(bash scripts/live-harness.sh pins | sed -n 's/^kind-version=//p')
go install "sigs.k8s.io/kind@$kind_version"
bash scripts/live-harness.sh
```

This creates the cluster, seeds it, runs the tests and deletes the cluster.
Each phase and the total time are printed at the end. To keep the cluster for
debugging, run `LIVE_KEEP=1 bash scripts/live-harness.sh`, then:

```sh
bash scripts/live-harness.sh test   # run the tests again
bash scripts/live-harness.sh down   # delete the cluster and registry
```

The work directory is `$TMPDIR/fluxplan-live`, or `LIVE_WORKDIR` if set.

The harness only uses a work directory that it created, which it marks with a
`.fluxplan-live-harness` file. It refuses a `LIVE_WORKDIR` that already exists
without that marker, and `down` never deletes such a directory. Trailing
slashes are dropped from `LIVE_WORKDIR` and a symlink is refused, so
`<symlink>/` is no way around the check. A final `.` or `..` is refused, because
`<symlink>/.` is not itself a symlink. `seed` clears only a marked work
directory, and `all` checks the work directory and the tool versions before it
sets up the cleanup that runs `down`, so a refused run never deletes a cluster
that `LIVE_KEEP=1` kept.

## In CI

The `Live integration` workflow runs the harness on every pull request and on
pushes to `main`, with a 15-minute timeout. The phase times are in the job's
step summary. It is not a required check.

## Add a live fixture

1. Add or change manifests under `test/live/testdata/fixture/base`. Every
   directory that Flux should apply must be reachable from the `apps`
   Kustomization path, or add another Kustomization to
   `test/live/testdata/sync.yaml`.
2. If a test needs to read a new kind of resource, grant `get`, `list` and
   `watch` for it in `test/live/testdata/identity.yaml`, and `create` and
   `patch` if it needs a dry-run apply. Never grant access to core Secrets.
3. Add a test in `test/live` with the `live` build tag. Use `cluster.NewConfig`
   with `FLUXPLAN_LIVE_KUBECONFIG`, so the request goes through the guard.
4. Run `bash scripts/live-harness.sh` locally, or push and check the
   `Live integration` workflow.

Never put real credentials in the fixture. The harness creates the only
token it uses.
