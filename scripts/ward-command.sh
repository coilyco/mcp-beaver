#!/usr/bin/env bash
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

action="${1:-}"
shift || true

case "$action" in
  build)
    go build ./...
    # The browser build is its own target, which `./...` never compiles.
    GOOS=js GOARCH=wasm go build -o /dev/null ./cmd/pull-wasm
    ;;
  test)
    go test ./...
    ;;
  vet)
    go vet ./...
    GOOS=js GOARCH=wasm go vet ./cmd/pull-wasm ./internal/pullcore
    ;;
  tidy)
    go mod tidy
    ;;
  fmt)
    gofmt -w cmd internal
    ;;
  serve-example)
    go run ./cmd/mcp-beaver serve examples/skillsmp.mcp.kdl --http "${1:-:18080}"
    ;;
  directory)
    go run ./cmd/mcp-beaver directory "$@"
    ;;
  directory-wasm)
    # The browser half of a curated directory: pull.wasm and its Go shim.
    # Pass the directory `directory --names ... -o <dir>` wrote.
    out="${1:?directory-wasm needs the directory to write into}"
    mkdir -p "${out}"
    GOOS=js GOARCH=wasm go build -trimpath -ldflags='-s -w' -o "${out}/pull.wasm" ./cmd/pull-wasm
    cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" "${out}/wasm_exec.js"
    ;;
  lint-examples)
    # A broken committed example is worse than a missing one, and --methods
    # surfaces verb-fallthrough warnings on stderr as it goes.
    status=0
    for spec in examples/*.mcp.kdl; do
      echo "== ${spec}"
      go run ./cmd/mcp-beaver lint --methods "${spec}" || status=1
    done
    exit "${status}"
    ;;
  pin-umbra)
    ref="${1:-v0.122.0}"
    go get "github.com/coilyco/umbra@${ref}"
    go mod tidy
    ;;
  *)
    echo "unknown action: $action" >&2
    exit 2
    ;;
esac
