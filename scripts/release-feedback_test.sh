#!/usr/bin/env bash
set -euo pipefail
script=$(realpath "$(dirname "$0")/release-feedback.sh")
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
export PATH="$PWD:$PATH" GITHUB_REPOSITORY=owner/project GITHUB_SERVER_URL=https://github.com
export TAG=v1.2.3 GITHUB_SHA=abc123
cat > gh <<'STUB'
#!/usr/bin/env bash
set -eu
case "$*" in
  "api --paginate repos/owner/project/commits/abc123/pulls")
    echo '[{"number":17,"merged_at":"today","base":{"ref":"main"},"head":{"ref":"release-v1.2.3","repo":{"full_name":"owner/project"}},"merge_commit_sha":"abc123"}]' ;;
  "api --paginate repos/owner/project/issues/17/comments")
    if [[ -f body ]]; then
      jq -n --rawfile body body '[{id:42,user:{login:"github-actions[bot]"},body:$body}]'
    else
      echo '[]'
    fi ;;
  "api --method POST repos/owner/project/issues/17/comments "*)
    [[ ! -f body ]]
    echo POST >> calls
    printf '%s' "${6#body=}" > body ;;
  "api --method PATCH repos/owner/project/issues/comments/42 "*)
    echo PATCH >> calls
    printf '%s' "${6#body=}" > body ;;
  *) exit 1 ;;
esac
STUB
chmod +x gh
unset PR
bash "$script" published 2> log
grep -q 'comment not found' log
PR=17 bash "$script" started
grep -q 'started' body
PR=17 bash "$script" failed 'image promotion'
grep -q 'failed during image promotion' body
PR=17 bash "$script" started
bash "$script" failed 'sign-image'
grep -q 'failed during sign-image' body
digest=sha256:$(printf '%064d' 0)
echo "  image: docker://ghcr.io/owner/project@$digest" > action.yml
bash "$script" published
test "$(cat calls)" = $'POST\nPATCH\nPATCH\nPATCH\nPATCH'
grep -Fq "[v1.2.3](https://github.com/owner/project/releases/tag/v1.2.3)" body
grep -Fq "ghcr.io/owner/project@$digest" body
grep -Fq "$GITHUB_SHA" body
