#!/usr/bin/env bash
# Tests for scripts/live-harness.sh. Run: bash scripts/live-harness_test.sh
# Stub kind, docker, flux, kubectl and go record their calls, so no cluster is needed.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
script="$here/live-harness.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "ok: $*"; }

canary="synthetic-token-canary-0123456789"
mkdir -p "$tmp/bin"
stub() { # name body
  printf '#!/usr/bin/env bash\necho "%s $*" >> "$CALLS"\n%s\n' "$1" "$2" > "$tmp/bin/$1"
  chmod +x "$tmp/bin/$1"
}
stub kind 'case "$1" in version) echo "kind ${STUB_KIND_VERSION:-v0.33.0} go1.27.5 linux/amd64";; esac'
stub flux 'case "$1" in version) echo "flux: v${STUB_FLUX_VERSION:-2.10.1}";; esac'
stub docker 'case "$1" in inspect) echo 172.18.0.9;; esac'
stub kubectl 'case "$*" in
  *"create token"*) echo "'"$canary"'";;
  *"jsonpath={.clusters[0].cluster.server}"*) echo https://127.0.0.1:6443;;
  *"certificate-authority-data"*) echo Q0EtREFUQQ==;;
  *"apply -f -"*) cat >> "$APPLIED";;
esac'
stub curl 'exit 0'
stub go 'if [ "${STUB_GO_FAIL:-}" = 1 ]; then exit 3; fi'

run() { # dir args...
  local dir=$1; shift
  mkdir -p "$dir"
  : > "$dir/calls"; : > "$dir/applied"; : > "$dir/summary"
  local code=0
  (cd "$here/.." && env PATH="$tmp/bin:$PATH" CALLS="$dir/calls" APPLIED="$dir/applied" \
    GITHUB_STEP_SUMMARY="$dir/summary" LIVE_WORKDIR="$dir/work" "$@" bash "$script" "${ARGS[@]}") \
    > "$dir/out" 2>&1 || code=$?
  echo "$code" > "$dir/code"
}

# pins prints the tool versions for the CI install steps.
ARGS=(pins); run "$tmp/pins"
grep -qx 'kind-version=v0.33.0' "$tmp/pins/out" || { cat "$tmp/pins/out"; fail "pins must print kind-version"; }
grep -qx 'flux-version=2.10.1' "$tmp/pins/out" || fail "pins must print flux-version"
pass "pins prints the kind and Flux versions"

# A full run creates a pinned cluster, seeds the base commit, runs the live tests and tears down.
ARGS=(all); run "$tmp/all"
d="$tmp/all"
[ "$(cat "$d/code")" = 0 ] || { cat "$d/out"; fail "all: expected exit 0"; }
grep -Eq '^kind create cluster .*--image kindest/node:v[0-9.]+@sha256:[0-9a-f]{64}' "$d/calls" || { cat "$d/calls"; fail "kind node image must be pinned by digest"; }
grep -Eq '^docker run .*registry:[0-9.]+@sha256:[0-9a-f]{64}' "$d/calls" || fail "registry image must be pinned by digest"
grep -Eq '^flux install .*--components=source-controller,kustomize-controller,helm-controller' "$d/calls" || fail "flux install must install the source, kustomize and helm controllers"
grep -Eq '^flux push artifact oci://127\.0\.0\.1:5001/fixture:base .*--revision=main@sha1:[0-9a-f]{40}' "$d/calls" || { cat "$d/calls"; fail "the fixture base commit must be pushed with its revision"; }
grep -q 'url: oci://172.18.0.9:5000/fixture' "$d/applied" || { cat "$d/applied"; fail "the OCIRepository must point at the registry on the kind network"; }
grep -q 'kind: ValidatingAdmissionPolicy$' "$d/applied" || fail "the dry-run-only admission policy must be applied"
grep -Eq '^kubectl .*wait .*kustomization/apps' "$d/calls" || fail "seed must wait for the Kustomization"
grep -Eq '^kubectl .*apply --server-side --field-manager=helm-controller -f .*/helm/ssa.yaml' "$d/calls" || { cat "$d/calls"; fail "seed must apply the server-side release object as helm-controller"; }
grep -Eq '^kubectl .*apply --field-manager=helm-controller -f .*/helm/csa.yaml' "$d/calls" || fail "seed must apply the client-side release object as helm-controller"
grep -Eq '^kubectl .*apply --server-side --field-manager=other-tool -f .*/helm/unknown.yaml' "$d/calls" || fail "seed must apply the undetermined release object as another manager"
grep -Eq '^kubectl .*-n fixture scale deployment/web --replicas=2' "$d/calls" || { cat "$d/calls"; fail "seed must scale the Deployment so another field manager owns spec.replicas"; }
grep -Eq '^go test -tags live -count=1 \./test/live/\.\.\.' "$d/calls" || fail "the live tests must run"
grep -Eq '^kind delete cluster --name fluxplan-live' "$d/calls" || fail "the cluster must be deleted after the run"
grep -Eq '^docker rm -f fluxplan-live-registry' "$d/calls" || fail "the registry must be removed after the run"
pass "all creates a pinned cluster, seeds the base, runs the tests and tears down"

for phase in up seed test total; do
  grep -Eq "^live-harness: $phase took [0-9]+s$" "$d/out" || { cat "$d/out"; fail "the $phase time must be reported"; }
  grep -Eq "^\| $phase \| [0-9]+s \|$" "$d/summary" || { cat "$d/summary"; fail "the $phase time must be in the step summary"; }
done
pass "each phase and the total time are reported in the log and the step summary"

# The reader token goes into a private kubeconfig and is never printed.
! grep -q "$canary" "$d/out" || fail "the token must not be printed"
! grep -q "$canary" "$d/calls" || fail "the token must not be passed on a command line"
pass "the reader token is never printed or passed as an argument"

# LIVE_KEEP=1 keeps the cluster and the reader kubeconfig for local debugging.
ARGS=(all); run "$tmp/keep" LIVE_KEEP=1
d="$tmp/keep"
[ "$(cat "$d/code")" = 0 ] || { cat "$d/out"; fail "keep: expected exit 0"; }
! grep -q '^kind delete' "$d/calls" || fail "LIVE_KEEP=1 must keep the cluster"
kc="$d/work/reader.kubeconfig"
[ -f "$kc" ] || fail "the reader kubeconfig must exist"
[ "$(stat -c %a "$kc")" = 600 ] || fail "the reader kubeconfig must be private"
grep -q "token: $canary" "$kc" || fail "the reader kubeconfig must hold the token"
grep -q 'server: https://127.0.0.1:6443' "$kc" || fail "the reader kubeconfig must name the cluster"
pass "LIVE_KEEP=1 keeps the cluster and a private reader kubeconfig"

# A failing test phase fails the run and still tears down.
ARGS=(all); run "$tmp/fail" STUB_GO_FAIL=1
d="$tmp/fail"
[ "$(cat "$d/code")" != 0 ] || fail "a failing test must fail the run"
grep -q '^kind delete cluster' "$d/calls" || fail "teardown must run after a failure"
pass "a failing test fails the run and still tears down"

# A kind or Flux version other than the pin is refused before any cluster is created.
for pair in "STUB_KIND_VERSION=v0.30.0 kind" "STUB_FLUX_VERSION=2.9.0 flux"; do
  set -- $pair
  ARGS=(up); run "$tmp/pin-$2" "$1"
  d="$tmp/pin-$2"
  [ "$(cat "$d/code")" != 0 ] || fail "$2: a different version must be refused"
  ! grep -q '^kind create' "$d/calls" || fail "$2: no cluster may be created with a different version"
  grep -q "$2" "$d/out" || fail "$2: the error must name the tool"
done
pass "a kind or Flux version other than the pin is refused"

# down must not delete a LIVE_WORKDIR that the harness does not own.
other="$tmp/not-owned"
mkdir -p "$other"
echo keep > "$other/user-file"
ARGS=(down); run "$tmp/unowned" LIVE_WORKDIR="$other"
d="$tmp/unowned"
[ "$(cat "$d/code")" != 0 ] || fail "down must refuse a work directory without the harness marker"
[ -f "$other/user-file" ] || fail "down deleted a directory the harness does not own"
grep -q "LIVE_WORKDIR" "$d/out" || { cat "$d/out"; fail "the error must name LIVE_WORKDIR"; }
pass "down refuses to delete a work directory the harness does not own"

# up must refuse a LIVE_WORKDIR that already exists and is not the harness's.
ARGS=(up); run "$tmp/unowned-up" LIVE_WORKDIR="$other"
d="$tmp/unowned-up"
[ "$(cat "$d/code")" != 0 ] || fail "up must refuse an existing work directory without the harness marker"
! grep -q '^kind create' "$d/calls" || fail "no cluster may be created for an unowned work directory"
[ -f "$other/user-file" ] || fail "up changed a directory the harness does not own"
pass "up refuses an existing work directory the harness does not own"

# A work directory created by the harness carries a marker and is deleted.
owned="$tmp/owned/fluxplan-live"
ARGS=(all); run "$tmp/ownedrun" LIVE_WORKDIR="$owned"
d="$tmp/ownedrun"
[ "$(cat "$d/code")" = 0 ] || { cat "$d/out"; fail "owned: expected exit 0"; }
[ ! -e "$owned" ] || fail "down must delete the work directory the harness created"
pass "down deletes a work directory the harness created"
