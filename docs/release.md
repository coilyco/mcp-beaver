# Releasing mcp-beaver

Two artifacts leave this repo on two cadences. **The OCI image** is published by `ci.yml` on every main push, keyed by full source sha, and is how the fleet runs beaver ([ci.md](ci.md)). **The binaries** are published by `release.yml` when a revision changes what the binary ships, and are how a person installs beaver. This page covers the binaries.

## Installing

Take a binary and `SHA256SUMS` from the [releases page](https://github.com/coilyco/mcp-beaver/releases):

```sh
curl -fsSLO https://github.com/coilyco/mcp-beaver/releases/latest/download/mcp-beaver-linux-amd64
shasum -a 256 -c SHA256SUMS --ignore-missing && chmod +x mcp-beaver-linux-amd64 && ./mcp-beaver-linux-amd64 version
```

macOS (Apple Silicon, Intel) and Linux (x86-64, arm64), all static (`CGO_ENABLED=0`). The release is cut with the coilyco-ops App token, so the repo needs the `COILYCO_OPS_APP_ID` and `COILYCO_OPS_APP_PRIVATE_KEY_BASE64` secrets, and the App installed on it.

## What the train does

`release.yml` runs on every push to `main` and validates with `just test`. Whether it publishes is `just release-impact`'s answer. A revision touching `cmd/`, `internal/`, `go.mod`, `go.sum`, or `.goreleaser.yaml` publishes, and anything else validates and stops, so a docs or chart commit never mints an identical version. It compares from the previous release tag, not the pushed range, so a shipped change after an unpublished revision still publishes. Publishing bumps the tag, then GoReleaser ([`.goreleaser.yaml`](../.goreleaser.yaml)) builds and checksums four binaries and creates the GitHub release. The tag and release steps are agentic-os's shared composite actions, consumed by ref.

## Rehearsal

Tagging `vX.Y.Z-rc.N` runs [`goreleaser.yml`](../.github/workflows/goreleaser.yml), a prerelease of the same build. Use the latest release's `X.Y.Z`, on a commit with no unreleased shipped change.

## Versions

Every automatic release is a **minor** bump, and nothing in commit history can escalate it. A **major** is hand-driven by dispatching with `bump: major`:

```sh
gh workflow run release.yml --repo coilyco/mcp-beaver --ref main -f bump=major
```

A dispatch always publishes whatever the classifier says, so it is also the retry path after a run that failed post-tagging (pass an explicit `tag` to retry an existing one, and dispatch with `--ref` set to it, because GoReleaser releases only the commit its tag points at). While a `.release-major` file exists, a push validates and stops so a minor cannot take the next number, and a dispatch ignores the hold. Delete the file once the major is out.

**The version stamp.** `internal/mcpserver.Version` is `dev` except where a build stamps it with `-X`: the tag in a release, the source sha in the image. One target feeds `mcp-beaver version` and the `serverInfo` version in every handshake, so they cannot disagree.
