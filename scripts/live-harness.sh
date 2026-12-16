#!/usr/bin/env bash
# Kind-based live integration harness for fluxplan.
#
# Usage: scripts/live-harness.sh [all|up|seed|test|down|pins]
#
#   all   up, seed and test, then down (default). LIVE_KEEP=1 skips down.
#   up    create the kind cluster and local OCI registry, install Flux and
#         the dry-run-only test identity, and write its kubeconfig.
#   seed  commit the fixture base to a git repository, push it as an OCI
#         artifact, and let Flux reconcile it.
#   test  run the live Go tests as the test identity.
#   down  delete the cluster, the registry and the work directory.
#   pins  print the pinned kind and Flux versions.
#
# Requires docker, git, go, kubectl, and kind and flux at the pinned versions.
set -euo pipefail

# renovate: datasource=github-releases depName=kubernetes-sigs/kind
KIND_VERSION=v0.33.0
# renovate: datasource=github-releases depName=fluxcd/flux2
FLUX_VERSION=2.10.1
# Check the pre-built node images in the kind release notes when upgrading kind.
# renovate: datasource=docker
KIND_NODE_IMAGE=kindest/node:v1.34.11@sha256:44e222ee2132dab25ff87301682f89eb82c7880ea3a1bf543bfe9708fd08d67d
# renovate: datasource=docker
REGISTRY_IMAGE=registry:3.1.3@sha256:29172d09b5bc18e830ee72cb587f969766f6305b479daacab52575e1bbc27469

cluster=fluxplan-live
registry=fluxplan-live-registry
registry_port=5001
root=$(cd "$(dirname "$0")/.." && pwd)
testdata="$root/test/live/testdata"
work=${LIVE_WORKDIR:-${TMPDIR:-/tmp}/fluxplan-live}
# A trailing slash makes the shell follow a symlink in a -L test, so drop it.
# "/" becomes empty, which check_work refuses.
work=${work%"${work##*[!/]}"}
# A final "." or ".." names a directory that the -L test does not see through,
# so link/. would pass as a plain directory. Refuse it rather than resolve it.
work_unsafe=""
case "$work" in
  . | .. | */. | */..) work_unsafe=1 ;;
esac
admin="$work/admin.kubeconfig"
reader="$work/reader.kubeconfig"
marker=".fluxplan-live-harness"
summary=""

# The harness only uses a work directory it created, marked by a file, so
# down never deletes something else, such as LIVE_WORKDIR=$HOME.
check_work() {
  if [ -n "$work_unsafe" ]; then
    log "refusing work directory $work: it ends in . or .. (set LIVE_WORKDIR to a new directory)"
    return 1
  fi
  if [ -z "$work" ]; then
    log "refusing an empty work directory (set LIVE_WORKDIR to a new directory)"
    return 1
  fi
  if [ -e "$work" ] || [ -L "$work" ]; then
    if [ ! -f "$work/$marker" ] || [ -L "$work" ]; then
      log "refusing work directory $work: it exists and was not created by the harness (set LIVE_WORKDIR to a new directory)"
      return 1
    fi
  fi
}

claim_work() {
  check_work || return 1
  mkdir -p "$work"
  (umask 077 && : > "$work/$marker")
  chmod 700 "$work"
}

log() { echo "live-harness: $*"; }

timed() { # phase command...
  local phase=$1 start=$SECONDS
  shift
  "$@"
  local took=$((SECONDS - start))
  log "$phase took ${took}s"
  summary+="| $phase | ${took}s |"$'\n'
}

check_tools() {
  local got
  got=$(kind version | awk '{print $2}')
  [ "$got" = "$KIND_VERSION" ] || { log "kind $got found, but the harness needs kind $KIND_VERSION"; return 1; }
  got=$(flux version --client | awk '{print $NF}')
  [ "$got" = "v$FLUX_VERSION" ] || { log "flux $got found, but the harness needs flux v$FLUX_VERSION"; return 1; }
}

up() {
  check_tools
  claim_work
  kind create cluster --name "$cluster" --image "$KIND_NODE_IMAGE" --kubeconfig "$admin" --wait 120s
  docker run -d --restart=always --name "$registry" --network kind -p "127.0.0.1:$registry_port:5000" "$REGISTRY_IMAGE" >/dev/null
  flux install --kubeconfig "$admin" --components=source-controller,kustomize-controller,helm-controller
  kubectl --kubeconfig "$admin" apply -f - < "$testdata/identity.yaml"
  write_reader_kubeconfig
}

# The reader kubeconfig holds a short-lived token for the test identity. The
# token is written straight to a private file and never printed or passed as a
# command-line argument.
write_reader_kubeconfig() {
  local server ca token
  server=$(kubectl --kubeconfig "$admin" config view --minify --raw -o 'jsonpath={.clusters[0].cluster.server}')
  ca=$(kubectl --kubeconfig "$admin" config view --minify --raw -o 'jsonpath={.clusters[0].cluster.certificate-authority-data}')
  token=$(kubectl --kubeconfig "$admin" -n fluxplan-live create token fluxplan-ci --duration=1h)
  (
    umask 077
    cat > "$reader" <<KUBECONFIG
apiVersion: v1
kind: Config
current-context: fluxplan-ci
clusters:
- name: $cluster
  cluster:
    server: $server
    certificate-authority-data: $ca
users:
- name: fluxplan-ci
  user:
    token: $token
contexts:
- name: fluxplan-ci
  context:
    cluster: $cluster
    user: fluxplan-ci
KUBECONFIG
  )
}

seed() {
  local repo="$work/fixture" sha address
  # Only the harness's own work directory may be cleared.
  if [ -n "$work_unsafe" ] || [ ! -f "$work/$marker" ] || [ -L "$work" ]; then
    log "refusing to seed in $work: it was not created by the harness (run the up phase first)"
    return 1
  fi
  rm -rf "$repo"
  cp -R "$testdata/fixture/base" "$repo"
  git -C "$repo" init -q -b main
  git -C "$repo" add -A
  git -C "$repo" -c user.name=fluxplan-live -c user.email=fluxplan-live@example.invalid -c commit.gpgsign=false commit -q -m base
  sha=$(git -C "$repo" rev-parse HEAD)
  for _ in $(seq 1 30); do
    curl -fsS "http://127.0.0.1:$registry_port/v2/" >/dev/null 2>&1 && break
    sleep 1
  done
  flux push artifact "oci://127.0.0.1:$registry_port/fixture:base" --path="$repo" --source=fluxplan-live-fixture --revision="main@sha1:$sha" --insecure-registry
  address=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$registry")
  sed "s|REGISTRY|$address:5000|" "$testdata/sync.yaml" | kubectl --kubeconfig "$admin" apply -f -
  kubectl --kubeconfig "$admin" -n flux-system wait kustomization/apps --for=condition=Ready --timeout=180s
  # Scale the Deployment as a HorizontalPodAutoscaler would, so that a field
  # manager other than kustomize-controller owns spec.replicas.
  kubectl --kubeconfig "$admin" -n fixture scale deployment/web --replicas=2
  # Objects of three HelmReleases, as helm-controller would leave them: server
  # side apply (an Apply entry), client-side apply (an Update entry) and a
  # method that cannot be told (another manager). The harness has no chart.
  kubectl --kubeconfig "$admin" apply --server-side --field-manager=helm-controller -f "$testdata/helm/ssa.yaml"
  kubectl --kubeconfig "$admin" apply --field-manager=helm-controller -f "$testdata/helm/csa.yaml"
  kubectl --kubeconfig "$admin" apply --server-side --field-manager=other-tool -f "$testdata/helm/unknown.yaml"
  echo "main@sha1:$sha" > "$work/base-revision"
}

run_tests() {
  (cd "$root" && FLUXPLAN_LIVE_KUBECONFIG="$reader" FLUXPLAN_LIVE_BASE_REVISION="$(cat "$work/base-revision")" \
    go test -tags live -count=1 ./test/live/... -v)
}

down() {
  kind delete cluster --name "$cluster" || true
  docker rm -f "$registry" >/dev/null 2>&1 || true
  if [ -z "$work_unsafe" ] && [ -d "$work" ] && [ -f "$work/$marker" ] && [ ! -L "$work" ]; then
    rm -rf -- "$work"
  elif [ -n "$work_unsafe" ] || [ -e "$work" ] || [ -L "$work" ]; then
    log "refusing to delete work directory $work: it was not created by the harness (set LIVE_WORKDIR to a new directory)"
    return 1
  fi
}

report() {
  local code=$?
  log "total took $((SECONDS - started))s"
  summary+="| total | $((SECONDS - started))s |"$'\n'
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    printf '### Live harness timing\n\n| Phase | Time |\n| --- | --- |\n%s' "$summary" >> "$GITHUB_STEP_SUMMARY"
  fi
  if [ "${LIVE_KEEP:-}" != 1 ]; then
    down
  else
    log "kept cluster $cluster; reader kubeconfig: $reader"
  fi
  return "$code"
}

case "${1:-all}" in
  pins)
    echo "kind-version=$KIND_VERSION"
    echo "flux-version=$FLUX_VERSION"
    ;;
  up) up ;;
  seed) seed ;;
  test) run_tests ;;
  down) down ;;
  all)
    # Refuse before the trap exists: report runs down, which must never delete
    # a cluster kept by an earlier LIVE_KEEP=1 run on behalf of a refused run.
    check_tools
    check_work
    started=$SECONDS
    trap report EXIT
    timed up up
    timed seed seed
    timed test run_tests
    ;;
  *)
    echo "usage: $0 [all|up|seed|test|down|pins]" >&2
    exit 2
    ;;
esac
