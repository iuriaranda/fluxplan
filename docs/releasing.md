# Releasing fluxplan

Configure `RELEASE_BOT_TOKEN` as a fine-grained token for a dedicated bot
account with repository access, Actions read, Contents write and Pull requests
write. Give the bot permission to create the release tag and merge through
the normal protected-branch rules. Using a separate account lets iuriaranda
approve its pull requests. Its branch pushes and tag pushes trigger Actions.

Run **Prepare release candidate** from current main and enter a new version
such as `v0.3.0`. The native runners build and test each architecture with
the final binary version. The workflow publishes and signs the multi-platform
index as `v0.3.0-rc.1` and records its digest in the release PR's first commit.

Wait for CI, approve the current head as iuriaranda, then comment exactly
`/release`. Keep main at the candidate's base while finishing the release.
The workflow promotes the index, pins the action and updates the examples.
CI verifies the candidate identity and exercises the new action. If branch
protection requires a fresh approval after the pin push, approve that head
and comment again. The workflow checks the existing pin on retry.

The workflow squash-merges the PR and verifies the resulting tree and
published digest before tagging that commit. The tag workflow signs the
same digest under its tag identity and publishes the standalone archives.
