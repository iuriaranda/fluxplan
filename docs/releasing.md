# Releasing fluxplan

Enable **Allow GitHub Actions to create and approve pull requests** in the
repository's Actions settings. The workflows use the built-in `GITHUB_TOKEN`.
Repository rules must allow the squash merge and version tag creation.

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
   as the repository owner and comment exactly `/release`. Keep main at the candidate's
   base. The finish workflow checks the approval, CI, and signed candidate,
   then points the final image tag at the tested digest and squash-merges the
   pinned PR. Each release adds one commit to main.
4. The finish workflow verifies the squash commit's pin against the published
   digest, tags that commit, and explicitly dispatches **Release** on the tag
   ref. A tag pushed with the built-in token does not trigger a push workflow.
   **Release** verifies the final image tag against the committed pin, signs the
   same digest under the tag identity, and publishes the GitHub release with
   its standalone archives.
