# The guarded passthrough proxy

`mcp-beaver serve-upstream --upstream <mcp-url>` snapshots a streamable-HTTP MCP upstream's served tool contracts and exposes them over MCP and HTTP: an exact `--tool` allowlist, or `--serve-all` minus denies, the deploy default since COI-3937.

- **Projection** - each served tool becomes one MCP tool and one HTTP endpoint with its contract. An unknown tool is a tool error, not a wider surface.
- **Drift** - each call, and every 10 idle minutes, compares a tool with its accepted contract. A `readOnlyHint` tool gaining only optional arguments is re-advertised, any other change refuses that tool alone, and each sends one `alert=true` Sentry event (COI-3608).
- **One session** - calls and the drift check share one, as Node upstreams reject a second, keeping its stream (#80) and never a caller's protocol version (#85).
- **Survival** - time-to-first-byte bounds a call, never `Client.Timeout`. A lost session is replaced next call, and `--connect-timeout` retries the first connect.
- **Credentials** - `--upstream-header 'Authorization=Bearer {env:TOKEN}'` presents a header from one `{provider:address}` span, keeping the value out of argv and any error. Minted: [oauth2.md](oauth2.md).

**`lint-upstream`** runs the serving path's `ValidateAllowlist`, failing an empty, duplicate, or absent entry. `--read-only heuristic` screens names for mutation verbs, and `strict` (needs `--upstream`) fails a tool lacking `readOnlyHint`. `--deny-check` fails a served tool, live or `--from <tools.json>`, that no `deny` or `accept` names and that states `destructiveHint: true` or, unless `readOnlyHint`, carries a send, money, or delete word (`denyWords`).

## As a guardfile

One reviewable file for `serve-upstream`, `lint`, and `lint-upstream`, refused beside flags. `pull` writes one ([pull.md](pull.md)), and the chart mounts one ([chart.md](chart.md)).

```kdl
serve all
deny "send_email" class="send-as-owner" reason="Mails as the owner."
accept "archive_thread" reason="Undoable."
mcp-upstream "example/mail" { url "https://mail.example/mcp" }
```

`url` is `--upstream`, a `can` is a `--tool`, and `auth` is `--upstream-header`. umbra owns that body (`mcpverb.ParseUpstream`): `auth` serves `header-token`, `bearer`, and `none`, refusing `query-param` and a second value source rather than drop a secret. Beaver owns the siblings ([upstream-controls.md](upstream-controls.md) and below), and any other fails closed.

**`serve all`** retires read-only allowlists widened tool by tool.

- **Grammar** - `serve all` refuses a `can`. A `deny` `class` is `send-as-owner`, `money`, or `irreversible-delete`, and `reason` is required. Each has a flag. No allowlist without `serve all` still refuses.
- **At connect** the listing minus denies is served and the controls are checked. `lint` prints `*`.
- **A later tool** passes unless it states `destructiveHint: true` with no `accept` or `deny`. Then it is withheld and logged once ([refusals.md](refusals.md)).
