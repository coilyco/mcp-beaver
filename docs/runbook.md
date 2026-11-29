# Runbook

Production mcp-beaver (COI-3937). sysadmin-senior owns runtime and alerts, eng-platform the code and chart. Each release is a Flux HelmRelease in `flux-system` named for its service, rendered from deploy's one chart ([chart.md](chart.md)). Read the cluster through the node-stats MCP or `aosguard ops`.

## What pages

- **A beaver stops answering.** Gatus on kai-server probes each tailnet beaver's NodePort `/healthz` every 30s. Three failures send Sentry `fleet-heartbeats` an event fingerprinted `http-<port>-<service>-beaver`, and recovery resolves it. Sirens-lane beavers and suspended releases have no check.
- **A crash or upstream drift.** The runtime's `SENTRY_DSN` reports a failed start, a serve-loop error, a panic, or a changed upstream contract ([telemetry.md](telemetry.md)).

## A release rolled back

A failed install or upgrade retries twice, then Helm rolls back and `cleanupOnFail` removes what it made. A pod that never serves `/healthz` fails Helm's wait, so a bad image, guardfile or secret becomes a rollback, not an outage. Read the HelmRelease's events for the reason, then the new pod's logs: the startup line names mode, spec and tool count, and a refusal is `outcome=tool_error`. Fix it in deploy and merge on green. To hold a release, commit `suspend: true` in `_flux/<service>.yaml`. To undo a merge, revert it on deploy's `main`.

## A failing upstream

Upstream mode connects at startup within `upstream.connectTimeout`, so an unreachable upstream keeps the pod unready and rolls back as above. Later failures show as `tool_error` on calls while `/healthz` stays green, so check the upstream and its credential.

## Rotating a secret

Each `secret` entry names an SSM parameter, which an ExternalSecret copies hourly, and the runtime reads its environment once at start. Change the parameter, then run deploy's `scripts/force-sync-secret.sh <namespace> <externalsecret> <deployment>` on kai-server, which syncs, waits, and restarts.

## Adding a deny

Under `serve all` a tool is served unless denied ([upstream.md](upstream.md)). Add `deny "<tool>" class="<send-as-owner|money|irreversible-delete>" reason="<why>"` to deploy's guardfile, or `accept "<tool>" reason="<why>"` for one that only looks risky. `lint-upstream --deny-check` fails a send, money or delete tool neither names. A destructive tool the upstream adds later is withheld, with one `upstream tool withheld` log, until one does.

## A new image

A push to `main` publishes `:<sha>` and dispatches deploy's `mcp-beaver-bump`, which moves every pin and merges its pull request on green ([ci.md](ci.md)). If it fails, read its log, then re-run it with the sha or open the pull request for its `bot/mcp-beaver-<sha12>` branch by hand.
