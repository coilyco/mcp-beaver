# OAuth2: a credential this runtime mints

Every other value mcp-beaver presents is **read** from somewhere. An OAuth upstream holds nothing until a token is fetched, so `oauth2-client` declares it, and `value oauth2 "<name>"` or `{oauth2:<name>}` presents it. The default grant is `client_credentials`: umbra's `pkg/tokenmint` mints, caches, and renews ahead of expiry.

## Spec mode

```kdl
oauth2-client "vendor" { token-url "https://auth.vendor.example/oauth/token"; client-id "mcp-beaver"; client-secret env "VENDOR_CLIENT_SECRET"; scope "read:things" }
wrap ward mcp things { base-url "https://api.vendor.example/v1"; auth bearer { value oauth2 "vendor" }; can get thing { path "/things/{id}" } }
```

`client-secret` is a `<provider> "<address>"` pair, so rotating it needs no restart. `client-id` takes a literal or that pair. `auth-style` is `basic` (default) or `post`.

## Upstream mode

`serve-upstream` takes a flag, and the chart's `upstream.oauth2Clients` carries the entries. The secret is a `{provider:address}` span, since a literal would sit in argv:

```sh
--oauth2-client 'name=vendor,token-url=https://auth.vendor.example/oauth/token,client-id=mcp-beaver,client-secret={env:VENDOR_CLIENT_SECRET}' \
--upstream-header 'Authorization=Bearer {oauth2:vendor}'
```

## A consented user token

`grant "refresh_token"` plus `refresh-token <provider> "<address>"` mints from a token consented once elsewhere. A rotated one lives only in memory and raises a Sentry alert (COI-3887).

## Signing in through the server

`grant "authorization_code"` adds `authorize-url`, `redirect-url` (ending `/oauth/callback`) and `store redis env "<NAME>"`, for `serve` (`examples/spotify-login.mcp.kdl`) and `serve-upstream` (`examples/notion-login.mcp.kdl`).

- With nobody signed in, a call refuses with a one-time URL (PKCE, 10 minutes), and `GET /oauth/login` redirects to the same URL. The example's `app` node makes a button of it.
- `registration-url` replaces `client-id` and `client-secret`: the first sign-in registers a public client (RFC 7591) and the store keeps it. `resource` adds the RFC 8707 indicator. A changed `redirect-url` is refused until the stored client and token are deleted.
- `serve-upstream` listens first: until a token exists only `/healthz`, `/oauth/login` and the callback answer and the rest is 503. It polls the store, then connects and swaps the proxy in, retrying a failed connect every 10 seconds.
- **One account per deployment.** The first sign-in owns it, so keep `/mcp`, `/oauth/login` and the callback behind your own authentication. Tokens sit in Redis in plain text, so use one nothing else reads. Rotations are written back. To change accounts, delete `mcp-beaver:oauth2:<server>:<name>:token`.

## Fails closed

- A `token-url` that is not https, or loopback http, is refused.
- `{oauth2:typo}` naming no declared client is a build error.
- `/admin/describe` reports clients by name only.
