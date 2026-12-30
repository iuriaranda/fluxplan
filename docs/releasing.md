# Releasing fluxplan

Enable **Allow GitHub Actions to create and approve pull requests** in the
repository's Actions settings. The workflows use the built-in `GITHUB_TOKEN`.
Repository rules must allow version tag creation. Keep **Immutable releases**
disabled: **Release** attaches the assets after the release is published.
Automatic deletion of merged head branches is fine: Finish release reads the
approved commit from `refs/pull/<n>/head`.

Tags and releases are created only through GitHub releases. Do not push version
tags or create them with the Git refs API.

1. Run **Prepare release candidate** from current main with a new version such
   as `v0.3.0`. Native runners build and test each architecture with the final
   binary version. The workflow publishes and signs the multi-platform index
   as `v0.3.0-rc.1`, updates the action pin and README examples, and records
   the digest in the commit on `release-v0.3.0`. It opens the release PR from
   that commit as `github-actions[bot]`.
2. Approve the waiting pull request workflow runs so CI can start. GitHub.com
   requires approval from a user with write access for these runs when the
   built-in token opens or updates the PR. CI checks the pin against the
   candidate tag, verifies the candidate workflow signature, and exercises the
   pinned action.
3. Once CI and Live integration succeed on the current head, approve that head
   as the repository owner and merge the PR. Keep main at the candidate's base
   until the merge. The finish workflow checks the approval, both workflow
   runs on the release pull request head, the signed candidate, and the trees
   of the approved and merged commits.
4. The finish workflow verifies the merged pin and points the final image tag
   at the tested digest. It then runs `gh release create --target` on the merge
   commit, which creates the version tag and publishes the release with
   generated notes, and dispatches **Release** on that tag. A tag created with
   the built-in token does not trigger a push workflow. **Release** verifies the
   final image tag against the committed pin, signs the same digest under the
   tag identity, and attaches the standalone archives to the release, which has
   no assets until then. The release PR receives a status comment with the
   result. After the assets are attached, the workflow deletes the candidate
   branch.

If the release pull request is already merged and Finish release did not
complete, resume it from **Actions → Finish release → Run workflow**. Choose
`main` and enter the merged pull request number. The resumed run applies the
same checks as the automatic merge run and refuses a pull request that is not
merged, not based on `main`, not opened from `release-v*` in this repository,
or not opened by `github-actions[bot]`. Do not rerun a failed Finish release
run from the original merge event; start a new workflow dispatch from `main`
instead.

A resumed run keeps a release that already exists for the merge commit and only
dispatches **Release**. It creates the release when the tag is on the merge
commit without one. It stops if the tag points to another commit, or if the
version has a draft release.

GitHub refuses a tag created with `GITHUB_TOKEN` when `.github/workflows` on
the release merge commit differs from current `main`. Finish release compares
those trees before promoting the image or writing anything else. If they
differ, it stops. Unless the version tag is already on the merge commit, a new
release candidate must be prepared from current `main`.

## When the tag exists but Release did not complete

If **Release** failed, rerun its failed jobs. If it never started, or Finish
release can no longer continue because the workflow files on `main` have
changed, run it on the existing tag from **Actions → Release → Run workflow**,
choosing the version tag, or with:

```bash
gh workflow run release.yml --ref refs/tags/v0.3.0
```

This uses the existing tag and release. Do not delete or push the tag.

Until that version tag exists, CI on other pull requests and on `main` accepts
the candidate workflow signature for the pinned digest, provided the digest
matches `v0.3.0-rc.1`. After the tag exists, CI requires the **Release**
workflow signature for `refs/tags/v0.3.0`. An unpublished pin whose version
will never be tagged keeps using that candidate check.

## Recovering v0.6.0

`v0.6.0` was merged as `bac27e4` and never tagged. After the Finish release
fix is on `main`, that commit's workflow files differ from `main`, so
`v0.6.0` cannot be published from `bac27e4`. Do not resume pull request 139
and do not reuse `v0.6.0`: preparing `v0.6.0` again would replace
`v0.6.0-rc.1` while `main` still pins the current digest, and CI would fail.

1. From current `main`, run **Prepare release candidate** with version
   `v0.6.1`.
2. Approve the waiting pull request workflow runs, wait for CI and Live
   integration, approve the release pull request head, and merge it.
3. Finish release then publishes `v0.6.1` in the normal way.

Until that release pull request merges, `main` keeps the unpublished
`v0.6.0` pin. CI accepts the `v0.6.0-rc.1` candidate signature for that
digest because `refs/tags/v0.6.0` does not exist.
