# MCP inventory: which servers go through mcp-beaver

Input to COI-4984. Read 2026-12-27 from the seat inventory (agentic-os-kai `config/mcporter.json` at `3fbcbdde`) and coilyco/deploy `services/` at `6403f21`. **Through** means the deploy service runs the `ghcr.io/coilyco/mcp-beaver` image.

## Through mcp-beaver

* **chat, discord, honeycomb, jev, linear, redis, seed, sentry, trello, web, wolfram** - one pod each in k3s. `web` also runs its own image.
* **google-coilyco-ai** - an allowlist in front of the upstream Google Workspace server (`serve-upstream`).
* **comfyui-mcp, exa, youtube** - deployed through it, but the seat inventory lists none of them.

## In the cluster, not through it

* **eco, node_stats (per host), sirens_echo** - their own image behind a NodePort. I did not confirm what serves the `sirens_echo` `turn` tool.
* **steam, lunch_money** - oauth2-proxy and nginx front the pod, with no mcp-beaver image. Proxying needs `serve-upstream` in front of whatever sits there, unread.
* **enshrouded** - runs on the tower, no deploy service.

## Hosted and local

* **notion** - hosted, public, OAuth signed in once in Kai's browser. Proxying needs `serve-upstream` with a consented user token (`refresh_token` grant, docs/oauth2.md). The first consent is interactive.
* **playwright (per role), treehouse, blender, blender_3026, comfyui** - stdio processes beside the seat. mcp-beaver serves network HTTP only.

## Exceptions proposed

* **treehouse** - the seat's own daemon. A hop out and back adds nothing to count.
* **playwright** - drives a browser on the seat host, under a per-role profile.
* **blender, blender_3026** - a GUI session on a workstation. The tower route is the open part.
* **notion** - the one hosted exception until consent is solved.

## Not measured

Proxied against direct latency. COI-4730's first board read supplies it, and the order (most used first) waits on it.
