#!/usr/bin/env bash
set -euo pipefail

python3 - <<'PY'
from pathlib import Path
import yaml

workflow = yaml.load(Path(".github/workflows/finish-release.yml").read_text(), Loader=yaml.BaseLoader)
assert workflow["on"] == {"pull_request": {"branches": ["main"], "types": ["closed"]}}
condition = workflow["jobs"]["finish"]["if"]
assert "github.event.pull_request.merged &&" in condition
assert "startsWith(github.event.pull_request.head.ref, 'release-')" in condition
PY

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export PATH="$work:$PATH" GITHUB_REPOSITORY=owner/project PR=17 BRANCH=release-v1.2.3
export calls="$work/calls" reviews="$work/reviews"

cat > "$work/gh" <<'STUB'
#!/usr/bin/env bash
set -eu
echo "$*" >> "$calls"
case "$*" in
  "api repos/owner/project/pulls/17")
    echo '{"merged":true,"base":{"ref":"main"},"head":{"sha":"abc","ref":"release-v1.2.3","repo":{"full_name":"owner/project"}},"user":{"login":"github-actions[bot]"}}' ;;
  "api --paginate --slurp repos/owner/project/pulls/17/reviews") cat "$reviews" ;;
  "api --paginate repos/owner/project/issues/17/comments")
    echo '[{"id":42,"user":{"login":"github-actions[bot]"},"body":"<!-- fluxplan-release-feedback: v1.2.3 -->"}]' ;;
  "api --method PATCH repos/owner/project/issues/comments/42 "*) ;;
  *) exit 1 ;;
esac
STUB
# Approval must fail before any tag or registry operation.
cat > "$work/git" <<'STUB'
#!/usr/bin/env bash
echo "$0 $*" >> "$calls"
exit 1
STUB
chmod +x "$work/gh" "$work/git"
ln -s git "$work/docker"
for response in '[[]]' '[[{"author_association":"OWNER","state":"APPROVED","commit_id":"older"}]]'; do
  echo "$response" > "$reviews"
  : > "$calls"
  if bash scripts/finish-release.sh > "$work/log" 2>&1; then
    echo "Expected release to fail without owner approval on the merged head" >&2
    exit 1
  fi
  grep -Fq 'failed during repository owner approval' "$work/log"
  grep -Fq 'api --method PATCH repos/owner/project/issues/comments/42' "$calls"
  grep -Fq 'failed during repository owner approval' "$calls"
  if grep -Eq 'workflow run|--method POST|/(git|docker) ' "$calls"; then
    echo "Unexpected operation after a failed approval check" >&2
    exit 1
  fi
done
