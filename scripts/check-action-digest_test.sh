#!/usr/bin/env bash
set -euo pipefail
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cat > "$work/cosign" <<'STUB'
#!/usr/bin/env bash
set -eu
[[ "$1" == verify && "$2" == --certificate-identity && "$3" == "$IDENTITY" &&
   "$4" == --certificate-oidc-issuer && "$5" == https://token.actions.githubusercontent.com &&
   "$6" == "ghcr.io/iuriaranda/fluxplan@sha256:$SIGNED" ]]
STUB
chmod +x "$work/cosign"
export PATH="$work:$PATH"
SIGNED=$(printf '%064d' 1)
export IDENTITY=https://github.com/iuriaranda/fluxplan/.github/workflows/release.yml@refs/tags/v1.2.3
export SIGNED
sed -E "s/currentValue=v[^ ]+/currentValue=v1.2.3/; s/@sha256:[a-f0-9]{64}/@sha256:$SIGNED/" action.yml > "$work/signed.yml"
python3 scripts/check-action-digest.py "$work/signed.yml"
sed "s/$SIGNED/$(printf '%064d' 2)/" "$work/signed.yml" > "$work/unsigned.yml"
if python3 scripts/check-action-digest.py "$work/unsigned.yml"; then exit 1; fi
sed s/v1.2.3/v2.0.0/ "$work/signed.yml" > "$work/wrong-release.yml"
if python3 scripts/check-action-digest.py "$work/wrong-release.yml"; then exit 1; fi

cat > "$work/skopeo" <<'STUB'
#!/usr/bin/env bash
set -eu
[[ "$*" == 'inspect --raw docker://ghcr.io/iuriaranda/fluxplan:v1.2.3-rc.1' ]]
printf 'candidate index'
STUB
chmod +x "$work/skopeo"
IDENTITY=https://github.com/iuriaranda/fluxplan/.github/workflows/release-candidate.yml@refs/heads/main
candidate=$(printf 'candidate index' | sha256sum | cut -d' ' -f1)
sed "s/$SIGNED/$candidate/" "$work/signed.yml" > "$work/candidate.yml"
SIGNED=$candidate
python3 scripts/check-action-digest.py "$work/candidate.yml" --release-branch release-v1.2.3
python3 scripts/check-action-digest.py "$work/candidate.yml" --candidate
# Even a signed digest must match the current candidate tag.
SIGNED=$(printf '%064d' 1)
if python3 scripts/check-action-digest.py "$work/signed.yml" --release-branch release-v1.2.3; then exit 1; fi
if python3 scripts/check-action-digest.py "$work/signed.yml" --candidate; then exit 1; fi
