# Releasing fluxplan

Enable **Allow GitHub Actions to create and approve pull requests** in the
repository's Actions settings. The workflows use the built-in `GITHUB_TOKEN`.
Repository rules must allow version tag creation. Disable automatic deletion of
merged head branches so a failed release keeps its candidate branch for a retry.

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
   runs, the signed candidate, and the trees of the approved and merged commits.
4. The finish workflow verifies the merged pin, points the final image tag at
   the tested digest, tags the merge commit, and dispatches **Release** on the
   version tag. A tag pushed with the built-in token does not trigger a push workflow.
   **Release** verifies the final image tag against the committed pin, signs the
   same digest under the tag identity, and publishes the GitHub release with
   its standalone archives. The release PR receives a status comment with the
   result. After publication, the workflow deletes the candidate branch.
