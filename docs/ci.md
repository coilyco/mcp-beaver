# CI, image, and packaging

[`.github/workflows/ci.yml`](../.github/workflows/ci.yml) gates and publishes: a **gate** that builds, vets, and tests the runtime and validates the chart and examples on every push and pull request, and a **publish** step that, on a push to `main` or a manual dispatch of `main`, builds the image, publishes it under the full source sha, and verifies the remote manifest.

**gate.** It runs on `ubuntu-latest` with Go from `go.mod`, plus `just` and `yq` from the agentic-os `setup-ci` action. umbra is a public GitHub module, so no private-module setting is needed. After `go build`, `go vet`, and `go test` comes `just lint-examples`, so nothing passes on a laptop and differs here. A Redis service backs the live Redis tests, which skip without one. The chart and its render tests live in deploy ([chart.md](chart.md)).

**publish.** It runs after the gate, on `push` or `workflow_dispatch` at `refs/heads/main`, never for a pull request, with `packages: write` and no cluster credential. The manual path recovers a commit whose push did not queue Actions. `scripts/publish-image.sh` logs in with the job token through password-stdin and a temporary Docker config, pushes one source-sha tag, and `docker manifest inspect` must resolve that exact reference before the job succeeds. `scripts/image-impact.sh` first skips a revision that changed no runtime input since the last published image. There is no `:latest`, since the fleet keys rollouts by sha.

**live example.** [`live-example.yml`](../.github/workflows/live-example.yml) calls the Open Library example against its real upstream weekly and on demand. It gates nothing, so a third-party outage never blocks a merge.

## Image

One [`Dockerfile`](../Dockerfile) builds the generic distroless nonroot runtime. The spec is mounted or COPYed in and named on the command line, so one binary drives every `.mcp.kdl`. The image is `ghcr.io/coilyco/mcp-beaver:<full-source-sha>`, single-architecture, published on a `main` push that changes a runtime input. Once pushed, the job sends deploy a `mcp-beaver-published` dispatch, and deploy's `mcp-beaver-bump` moves every release's pin to it through a pull request it merges on green. Flux applies it.

Examples: `github-issues.mcp.kdl` (five guarded issue tools scoped to the `coilyco` and `coilysiren` owners), `skillsmp.mcp.kdl`, and the upstream and sidecar guardfiles.

**Not yet built.** `action` composition, one tool chaining ops, waits on opcore exposing a composed chain. Tool-name disambiguation is open, since `verb_resource` is lossy when a resource has its own separator and unprefixed across mounted servers.

See [release.md](release.md) for binaries and [chart.md](chart.md) for the chart, which lives in deploy.
