# The chart

mcp-beaver ships one runtime image and no chart of its own. Every release runs
`coilyco/deploy`'s `charts/ingress-public-authed`, the one chart since COI-3937.
Its values reference is deploy's `ingress-public-authed` skill. The image is spec-opaque:
the chart mounts the `.mcp.kdl` without parsing it, and the spec never reaches into the chart.

## How the runtime's modes map to it

- **Spec mode** mounts the guardfile at `/spec/<specName>.mcp.kdl` and runs `serve` on it. A
  swagger-resolved guardfile's API document rides beside it as `apiDocument`
  ([spec-mode.md](spec-mode.md)), and each `app file=` widget as a `widgets` entry ([apps.md](apps.md)).
- **Upstream mode** takes either the `upstream` values (URL, exact `tools`, `pins`, `headers`,
  `oauth2Clients`), or an `mcp-upstream` guardfile in `spec`, mounted and passed to
  `serve-upstream`. A guardfile is how `serve all` with named denies deploys ([upstream.md](upstream.md)).
  The chart refuses the two together, as `serve-upstream` does.
- **Sidecars.** `extraContainers` works in both modes. Upstream mode wraps a co-located MCP
  that `serve-upstream` snapshots and proxies. Since the container is digest-pinned beside
  the long-lived session, its tool list cannot drift underneath it. Spec mode wraps a
  co-located plain-HTTP service with `base-url` at `127.0.0.1`.
- **`redis-mcp`.** A sidecar run as `command: [redis-mcp]` with `REDIS_ADDR` and `REDIS_PASSWORD`, loopback only, guarded by `examples/redis-upstream.mcp.kdl`.
- **Readiness with a spec-mode sidecar.** mcp-beaver binds at once and answers `tools/list`
  while the sidecar still loads, so gate readiness on the sidecar's own port, which the pod
  shares, or the pod goes Ready with its data plane down.

## What a deployed proxy shows clients

A guardfile in `spec` is the only way to state these, and the flags state none.

- **A pin leaves the schema.** Its argument is gone from `properties` and `required` in `tools/list`. The call still injects it, accepts the pinned value, and refuses any other.
- **`description-prefix "Acts as kai@example.com."`** leads every served description, info tool and stubs included, at most 200 characters. It names the account, so two connectors for different accounts cannot be confused.
- **`tool-description "search" "Search the index."`** replaces one served tool's text (500 characters, under any prefix). **`upstream-header "Authorization" "Bearer {env:ID}:{env:KEY}"`** is `--upstream-header`, so one header joins several sources where `auth` takes one.
- **`instructions`** sets the `initialize` text.

Drift is judged on the upstream's own schema, so none of this changes a verdict.

## Verify

Render offline with `helm template` from a deploy checkout, then `GET /healthz` and one `tools/list` live.
deploy's `just test-ingress-public-authed-chart` covers the guardfile-upstream, widget, API-document and `oauth2Clients` shapes.
