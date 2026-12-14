# Guardfile controls on the proxy

The sibling nodes an `mcp-upstream` guardfile states. REST half: [guardfile-controls.md](guardfile-controls.md). Parse and credential: [upstream.md](upstream.md). Every node is checked **offline** against the declared allowlist, so a control naming an unserved tool is a `lint` error.

**`icon`.** As in spec mode.

**`server-info`.** On by default, so `mcp_beaver_info` answers on every deployment. It reports name, mode, and inventory, reaches no upstream, and skips the rate limiter. `server-info name="..."` renames it, `disabled` removes it, and a name colliding with an allowlisted tool is a startup error.

**`confirm`.** `confirm "<tool>" message="..."` gates one proxied tool behind a Multi Round-Trip Request: the first call returns an elicitation and the upstream is reached only on a retry with an explicit accept. Per tool. A `withhold` stub or the info tool reaches no upstream, so confirming it wraps nothing.

**`rate-limit`.** The per-server outbound bucket, on proxied tools only. It sits inside the confirmation gate and the pins. `store redis`, `bucket`, and queueing read as beside `wrap`.

**`pin`.** `--pin <tool>.<arg>=<value>` or a `pin` node fixes one argument of one proxied tool, applied by the wrapper.
- **Exact values, never overridden** - another value is refused, not corrected, since rewriting would mislead the model. The refusal names the caller's value, never the resolved one, since an `env` pin holds a secret.

Example: `pin "get_author_feed" { argument "actor" env "BSKY_ACTOR" }`. The child names the surface: `argument` fixes a forwarded argument, `query` (REST only) an outgoing query parameter, mismatches refused. The value is `env`, `file`, `literal`, or a minted `oauth2` client, resolved per call. A `--pin` flag states `literal`, never beside a node. `from="query:<parameter>"` takes one query parameter out of a resolved URL, for a credential embedded in a private feed or signed link. A non-URL or missing parameter fails the call.

**`readmit-text`.** `readmit-text reason="..."`, or `--readmit-text`, off by default, also re-advertises a `readOnlyHint` tool reworded in its description, title, annotations, output schema, or input schema text. Arguments are judged as before. Hosted text reaches agent context, so use it for trusted vendors only.

**`serve-files "/attachments/"`.** `GET` and `HEAD` under it reach the upstream with no credential and no header but `Range`, so download links open outside the pod. A prefix over the MCP endpoint refuses to boot.

**`response-limit bytes=N`.** A `tools/call` reply over N becomes a tool error and is not read, so one large file cannot exhaust the pod. The upstream has still run the call.

## Not projected

`resource`, `prompt`, `app`, `cache`, `extract`, `reject-empty*`, `ignore-undeclared-arguments`, `forward-header`, and `set` serve or shape what opcore builds from a grant. A proxy forwards the upstream's contract verbatim, so stating one fails closed.
