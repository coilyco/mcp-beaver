#!/bin/sh
# Call the one public example against its real upstream. See docs/ci.md.
set -eu

addr=127.0.0.1:18090
dir=$(mktemp -d)
pid=
trap '[ -z "$pid" ] || kill "$pid" 2>/dev/null || true; rm -rf "$dir"' EXIT

go build -o "$dir/mcp-beaver" ./cmd/mcp-beaver
"$dir/mcp-beaver" serve examples/openlibrary.mcp.kdl --http "$addr" >"$dir/server.log" 2>&1 &
pid=$!
curl -sf --retry 10 --retry-connrefused --retry-delay 1 -o /dev/null "http://$addr/healthz"

curl -sS -m 60 -X POST "http://$addr/api/search_book" \
  -H 'Content-Type: application/json' -d '{"q":"dune","limit":1}' >"$dir/reply.json"

if ! jq -e '.structuredContent.result.docs[0] | .title and .author_key' "$dir/reply.json" >/dev/null; then
  echo "live example: search_book did not return a title and an author_key"
  cat "$dir/reply.json" "$dir/server.log"
  exit 1
fi
echo "live example: ok"
