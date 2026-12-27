# Generating the directory

`mcp-beaver directory -o <dir>` sweeps the official MCP registry and writes what its servers actually serve: a record of the sweep, one `mcp-upstream` guardfile per answering server, and two pages indexing them. It is `pull` run across the registry, plus the pages (mcp-beaver#121).

```sh
mcp-beaver directory -o out                          # the whole registry, read-only
mcp-beaver directory -o out --limit 40 --scope all   # the first 40 listed, every declared tool
mcp-beaver directory -o out2 --from out/sweep.json   # re-render offline from an earlier sweep
mcp-beaver directory -o site --names examples/directory-names.txt --base-url https://dir.example
```

## What it writes

- **`sweep.json`** - every listed server, answered or not, with state, description, published date, repository, and each tool's name, description, and `readOnlyHint` as declared (absent stays absent). It is the only input the rest needs, so `--from` re-renders without the network.
- **`guardfiles/<name>.mcp.kdl`** - one per answering server, `/` written `__`, through `pull`'s renderer and parsed back before writing. `pull`'s rules hold: allow on the hint never the name, no `withhold`, no guessing.
- **`index.html`** and **`guardfiles.html`** - counts and one row per answering server (tools split read-only, mutating, undeclared, with `annotation-coverage`), the refusals with their state, and every guardfile grouped by coverage.

## How it runs

1. `GET <registry>/v0/servers?limit=100` following `nextCursor`, keeping `isLatest` `active` entries with a `streamable-http` remote, one per name. `--limit` caps the count.
2. Probe each as `pull` does, `--concurrency` at a time, `--timeout` each (30s). A refusal is that server's state (`HTTP 401`, `timeout`, the transport's words), never the sweep's failure.
3. Record, emit, and render from the record.

No credential is presented. Counts use the hint, not a name, because name screening missed 6 of 24 real mutators (mcp-beaver#118).

## A curated list (COI-178)

`--names <file>` (one registry name per line, `#` comments) with `--base-url` sweeps only those names and adds `servers/<name>.html`, `sitemap.xml`, and `hydrate.js`. A name the registry cannot front keeps its page with the reason. `--names` excludes `--limit` and `--from`, and `--from` re-renders a curated record offline.

A page is complete HTML with the sweep's date. `just directory-wasm <dir>` builds `pull.wasm` beside it, and the script re-pulls that server in the reader's browser, or keeps the snapshot and says why. The sweep reads each server's CORS preflight (`content-type`, `mcp-protocol-version`, `mcp-session-id`) and records `browser: allowed` or `blocked: <why>`, so a blocked page loads no script.

The wasm unit is `internal/pullcore`, the anonymous half of `pull` without the cloud SDKs (21 MB, 4.8 MB gzipped, fetched once the page is idle). See [pull.md](pull.md) and [upstream.md](upstream.md).
